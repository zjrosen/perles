package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/zjrosen/perles/internal/log"
)

// This file reads bd's stored is_blocked flags for an embedded-workspace
// snapshot. perles never computes the flag: it takes bd's answer, so
// `blocked = true` and `ready = true` follow bd's rules (custom done statuses,
// blockedness flowing down parent-child, waits-for gates) exactly as server
// mode, which reads the column directly, does.
//
// Two bd reads can answer, both --readonly and bounded by
// snapshotSourceTimeout:
//
//   - The listing, `bd --readonly blocked --json`, on every bd (>= 1.0.5),
//     and the only read before bd 1.4.0. It lists the issues whose stored
//     flag is set and for which bd can name a blocker. A set flag with no
//     nameable blocker is a stale flag, the listing's only divergence from
//     the column. Repair stale flags with bd recompute-blocked / bd doctor
//     --fix where available.
//   - The upgrade, `bd --readonly blocked --flags --raw --json`, which answers
//     the stored column itself for the IDs on stdin. It exists from bd
//     v1.4.0-rc.1 on (no 1.3.x release has it), so support is detected once
//     per BlockedFlagSource.
//
// bd >= 1.4.0 also applies its external-dependency policy: an issue with an
// unsatisfied external: blocker is blocked and not ready, although its stored
// flag is clear. Whether a blocker is satisfied depends on other projects'
// databases, so perles takes bd's verdict from the listing, which names each
// unsatisfied external: blocker in blocked_by (ReadExternallyBlockedIDs), and
// only for a snapshot with an external: blocker.

// blockedListingArgs is the listing: the blocked rows with their blockers.
var blockedListingArgs = []string{"--readonly", "blocked", "--json"}

// blockedFlagsArgs asks for the stored column for the IDs on stdin. --flags
// comes before --raw because cobra reports only the first unknown flag, so a
// bd without either says "unknown flag: --flags".
var blockedFlagsArgs = []string{"--readonly", "blocked", "--flags", "--raw", "--json"}

// blockingDepTypes are the dependency types through which bd sets an issue's
// own flag (beads issueops/blocked_consistency.go): blocks and
// conditional-blocks to an open target, parent-child to a blocked parent, and
// a blocking waits-for gate.
var blockingDepTypes = []string{"blocks", "conditional-blocks", "waits-for", "parent-child"}

// externalRefPrefix starts a cross-project dependency target.
const externalRefPrefix = "external:"

// externalPolicyDepTypes are the dependency types bd's external-dependency
// policy reads (beads types.DependencyType.IsBlockingEdge).
var externalPolicyDepTypes = []string{"blocks", "conditional-blocks", "waits-for"}

// blockedFlagSupport is whether the installed bd has `blocked --flags --raw`.
type blockedFlagSupport int32

const (
	blockedFlagsUnknown blockedFlagSupport = iota
	blockedFlagsSupported
	blockedFlagsUnsupported
)

// BlockedFlagSource reads the issues whose stored is_blocked flag bd reports
// set, for one snapshot backend. It remembers for its lifetime whether the
// installed bd has `blocked --flags --raw`, so a bd older than 1.4.0 is sent
// the failing probe at most once. It is safe for concurrent use. Create it with
// NewBlockedFlagSource; the zero value is not usable.
type BlockedFlagSource struct {
	run     BDRunner
	support atomic.Int32 // a blockedFlagSupport
	// probing holds a token while a call with unknown support asks bd for
	// --flags, so concurrent first builds probe one at a time and the later
	// ones see the result.
	probing chan struct{}
}

// NewBlockedFlagSource returns a BlockedFlagSource that runs bd through run.
// It has not yet asked bd whether --flags is supported.
func NewBlockedFlagSource(run BDRunner) *BlockedFlagSource {
	return &BlockedFlagSource{run: run, probing: make(chan struct{}, 1)}
}

// ReadBlockedIDs returns the IDs of issues whose stored is_blocked flag bd
// reports set, for a snapshot of issues (the decoded export).
//
// Only candidates can carry the flag: issues that are not closed or pinned
// and have at least one outgoing blocks, conditional-blocks, waits-for or
// parent-child edge. Without candidates bd is not run and the set is empty.
// Otherwise, while --flags is supported or untested, the candidate IDs go to
// `bd --readonly blocked --flags --raw --json` on stdin, and when an issue
// has an external: blocker, the issues bd's external-dependency policy blocks
// are added (ReadExternallyBlockedIDs). When bd rejects exactly --flags or
// --raw as an unknown flag, that is remembered and this and every later call
// use the listing alone: such a bd has no external-dependency policy. Any
// other bd failure is run's error unchanged (for NewBDRunner, the translated
// *bdError).
func (s *BlockedFlagSource) ReadBlockedIDs(ctx context.Context, issues []ExportIssue) (map[string]bool, error) {
	candidates := blockedFlagCandidates(issues)
	if len(candidates) == 0 {
		// Every row the listing or --flags can report set is a candidate.
		return map[string]bool{}, nil
	}
	if s.supportState() != blockedFlagsUnsupported {
		ids, supported, err := s.readFlags(ctx, candidates)
		if err != nil {
			return nil, err
		}
		if supported {
			if !hasExternalBlocker(issues) {
				return ids, nil
			}
			external, err := ReadExternallyBlockedIDs(ctx, s.run)
			if err != nil {
				return nil, err
			}
			for id := range external {
				ids[id] = true
			}
			return ids, nil
		}
	}
	ids, _, err := readBlockedListing(ctx, s.run)
	return ids, err
}

// ReadExternallyBlockedIDs returns the issues bd's external-dependency policy
// (bd >= 1.4.0) blocks: the rows of `bd --readonly blocked --json` whose
// blocked_by names an external: ref. A bd without the policy lists none.
func ReadExternallyBlockedIDs(ctx context.Context, run BDRunner) (map[string]bool, error) {
	_, external, err := readBlockedListing(ctx, run)
	return external, err
}

// hasExternalBlocker reports whether an issue that is not closed or pinned has
// a dependency the external-dependency policy reads: a blocks,
// conditional-blocks or waits-for edge to an external: ref.
func hasExternalBlocker(issues []ExportIssue) bool {
	for i := range issues {
		issue := &issues[i]
		if issue.Status == "closed" || issue.Status == "pinned" {
			continue
		}
		if slices.ContainsFunc(issue.Dependencies, func(d ExportDependency) bool {
			return strings.HasPrefix(d.DependsOnID, externalRefPrefix) && slices.Contains(externalPolicyDepTypes, d.Type)
		}) {
			return true
		}
	}
	return false
}

func (s *BlockedFlagSource) supportState() blockedFlagSupport {
	return blockedFlagSupport(s.support.Load())
}

// readFlags runs `bd blocked --flags --raw` on candidates. supported is false,
// with no error, when bd rejected --flags or --raw (now remembered) or another
// call found that out, before this one read the support state or while it
// waited to probe.
func (s *BlockedFlagSource) readFlags(ctx context.Context, candidates []string) (ids map[string]bool, supported bool, err error) {
	switch s.supportState() {
	case blockedFlagsUnsupported:
		// Another call's probe failed since ReadBlockedIDs read the state.
		return nil, false, nil
	case blockedFlagsUnknown:
		select {
		case s.probing <- struct{}{}:
			defer func() { <-s.probing }()
		case <-ctx.Done():
			return nil, false, context.Cause(ctx)
		}
		// The probe that held the token may have settled the question.
		if s.supportState() == blockedFlagsUnsupported {
			return nil, false, nil
		}
	}

	out, err := s.run(ctx, BDRequest{
		Args:    slices.Clone(blockedFlagsArgs),
		Stdin:   strings.Join(candidates, "\n") + "\n",
		Timeout: snapshotSourceTimeout,
	})
	if err != nil {
		if flag := unknownFlagName(err); flag == "--flags" || flag == "--raw" {
			s.support.Store(int32(blockedFlagsUnsupported))
			log.Info(log.CatBeads, "bd has no blocked --flags --raw; reading blocked flags from the bd blocked listing",
				"unknownFlag", flag)
			return nil, false, nil
		}
		return nil, false, err
	}
	ids, err = parseBlockedFlags(out)
	if err != nil {
		return nil, false, fmt.Errorf("parsing bd blocked --flags output: %w", err)
	}
	s.support.CompareAndSwap(int32(blockedFlagsUnknown), int32(blockedFlagsSupported))
	return ids, true, nil
}

// readBlockedListing runs the listing and returns its IDs, and those of the
// rows that name an external: blocker.
func readBlockedListing(ctx context.Context, run BDRunner) (ids, external map[string]bool, err error) {
	out, err := run(ctx, BDRequest{Args: slices.Clone(blockedListingArgs), Timeout: snapshotSourceTimeout})
	if err != nil {
		return nil, nil, err
	}
	ids, external, err = parseBlockedListing(out)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing bd blocked output: %w", err)
	}
	return ids, external, nil
}

// blockedFlagCandidates returns, in export order, the IDs of the issues that
// are not closed or pinned and have an outgoing dependency of a
// blockingDepTypes type. bd sets the flag only through such edges, and
// isBlockedFlagExpr ignores it on closed and pinned issues.
func blockedFlagCandidates(issues []ExportIssue) []string {
	var candidates []string
	for i := range issues {
		issue := &issues[i]
		if issue.Status == "closed" || issue.Status == "pinned" {
			continue
		}
		if slices.ContainsFunc(issue.Dependencies, func(d ExportDependency) bool {
			return slices.Contains(blockingDepTypes, d.Type)
		}) {
			candidates = append(candidates, issue.ID)
		}
	}
	return candidates
}

// parseBlockedListing parses `bd blocked --json`, an array of issues with
// blocked_by, into the set of listed IDs and the set of those whose blocked_by
// names an external: ref. bd >= 1.4.0 lists an issue its external-dependency
// policy blocks, with each unsatisfied external: blocker in blocked_by, even
// when its stored flag is clear; older bd never names one.
func parseBlockedListing(out string) (ids, external map[string]bool, err error) {
	payload, err := bdJSONPayload(out)
	if err != nil {
		return nil, nil, err
	}
	var rows []struct {
		ID        string   `json:"id"`
		BlockedBy []string `json:"blocked_by"`
	}
	if err := json.Unmarshal(payload, &rows); err != nil {
		return nil, nil, err
	}
	ids = make(map[string]bool, len(rows))
	external = map[string]bool{}
	for _, row := range rows {
		if row.ID == "" {
			continue
		}
		ids[row.ID] = true
		if slices.ContainsFunc(row.BlockedBy, func(b string) bool { return strings.HasPrefix(b, externalRefPrefix) }) {
			external[row.ID] = true
		}
	}
	return ids, external, nil
}

// parseBlockedFlags parses `bd blocked --flags --json`,
// [{"id": ..., "is_blocked": bool}], into the set of IDs whose flag is set.
func parseBlockedFlags(out string) (map[string]bool, error) {
	payload, err := bdJSONPayload(out)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID        string `json:"id"`
		IsBlocked bool   `json:"is_blocked"`
	}
	if err := json.Unmarshal(payload, &rows); err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ID != "" && row.IsBlocked {
			ids[row.ID] = true
		}
	}
	return ids, nil
}
