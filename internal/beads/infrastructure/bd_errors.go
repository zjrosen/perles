package infrastructure

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// bdExitMigrationFrozen is bd's exit code for a write refused because a
// MIGRATION-FREEZE marker is active (cmd/bd/errors.go ExitMigrationFrozen).
const bdExitMigrationFrozen = 14

// maxBDMessageRunes caps bd's text in an error so it stays toast-sized.
const maxBDMessageRunes = 500

// Hints prefixed to bd's own text for failure classes perles can name.
const (
	hintMigrate = "beads database needs a one-way schema migration: back up .beads, then run `bd migrate schema`"
	// hintMigrateRemote names no migrating command: which step is right
	// (migrate with --force and push, pull, or pull first) depends on where
	// this clone stands against its remote, and the bare `bd migrate schema`
	// prints bd's stop for it without migrating (bd 1.4 and 1.5).
	hintMigrateRemote = "beads database needs a schema migration, and only one clone of its Dolt remote may run it: " +
		"run `bd migrate schema` in a terminal and follow the steps bd prints for this clone"
	hintMigrateShared = "beads database needs a one-way schema migration, and every client of its Dolt server shares it: " +
		"upgrade bd on each client, then run `bd migrate schema` once"
	hintUpgradeBD         = "bd is older than the beads database: upgrade bd"
	hintFrozen            = "workspace is frozen for a migration: retry once it finishes"
	hintDolt              = "Dolt ≥ 2.6.0 required: upgrade dolt (and restart the Dolt server)"
	hintTimeout           = "bd may be waiting on a workspace lock or migrating the database; retry shortly"
	hintNoServerSelection = "nothing selects server mode for this workspace's .beads/dolt server data: " +
		"set dolt.mode: server in .beads/config.yaml (or BEADS_DOLT_SERVER_MODE=1)"
)

// bdError is a failed bd invocation. Its message keeps bd's own explanation
// (flattened to one line) behind an actionable hint for known failure classes.
type bdError struct {
	// Command is the bd command that failed, e.g. "update" or "comments add".
	Command string
	// Message is bd's explanation, extracted from stderr or JSON output.
	Message string
	// Hint is perles' actionable hint for a known failure class, or "".
	Hint string
	// ExitCode is bd's exit status (-1 if bd did not run to completion).
	ExitCode int
	// TimedOut reports that bd was killed after Timeout.
	TimedOut bool
	Timeout  time.Duration

	cause error
}

func (e *bdError) Error() string {
	var b strings.Builder
	b.WriteString("bd ")
	b.WriteString(e.Command)
	if e.TimedOut {
		fmt.Fprintf(&b, " timed out after %s", e.Timeout)
	} else {
		b.WriteString(" failed")
	}
	// "bd <cmd> failed: <hint> — <bd's text>", or "...: <bd's text>" without a hint.
	detail := e.Message
	if detail == "" && e.cause != nil && !e.TimedOut {
		detail = e.cause.Error()
	}
	if e.Hint != "" {
		b.WriteString(": ")
		b.WriteString(e.Hint)
		if detail != "" {
			b.WriteString(" — ")
			b.WriteString(detail)
		}
	} else if detail != "" {
		b.WriteString(": ")
		b.WriteString(detail)
	}
	return b.String()
}

func (e *bdError) Unwrap() error { return e.cause }

// IsBDError reports whether err is, or wraps, the error of a failed bd
// invocation, as a BDRunner from NewBDRunner returns it: bd's own text behind
// perles' hint for a known failure class. errors.Is(err, exec.ErrNotFound)
// then tells that bd is not on PATH.
func IsBDError(err error) bool {
	_, ok := errors.AsType[*bdError](err)
	return ok
}

// newBDError builds the error for a failed invocation of bd with args.
func newBDError(args []string, out bdOutput, timeout time.Duration) *bdError {
	e := &bdError{
		Command:  bdCommandName(args),
		ExitCode: out.ExitCode,
		TimedOut: out.TimedOut,
		Timeout:  timeout,
		cause:    out.Err,
	}
	if out.Err != nil && errors.Is(out.Err, exec.ErrNotFound) {
		e.Message = "bd CLI not found on PATH"
		return e
	}

	failure := parseBDFailure(out.Stdout, out.Stderr)
	message := failure.message()
	if out.TimedOut {
		e.Hint = hintTimeout
	} else {
		e.Hint = classifyBDFailure(failure, out.ExitCode)
		if e.Hint == "" && len(failure.hints) > 0 {
			// bd's own hint is only worth repeating when perles has none:
			// on the classified refusals it is a long agent directive.
			message = joinNonEmpty(message, "Hint: "+strings.Join(failure.hints, " "))
		}
	}
	e.Message = truncateRunes(collapseWhitespace(message), maxBDMessageRunes)
	if e.Message == "" && out.Err == nil && !out.TimedOut {
		e.Message = fmt.Sprintf("exit status %d", out.ExitCode)
	}
	return e
}

// bdValueGlobalFlags are bd's global flags that take their value as the next
// argument when it is not attached with "=" (cmd/bd/main.go), including the
// hidden --format.
var bdValueGlobalFlags = []string{"--actor", "--database", "--db", "-C", "--directory", "--dolt-auto-commit", "--format", "--mem-profile"}

// bdCommandName names the bd command in args for error messages, skipping
// the global flags before it: {"--readonly", "export", "--all"} is "export".
// args with no command after the flags are named by their first argument.
func bdCommandName(args []string) string {
	if len(args) == 0 {
		return "command"
	}
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if slices.Contains(bdValueGlobalFlags, args[i]) {
			i++ // the flag's value
		}
		i++
	}
	if i >= len(args) {
		return args[0]
	}
	command := args[i]
	if i+1 < len(args) && args[i+1] == "add" && (command == "comments" || command == "dep") {
		return command + " add"
	}
	return command
}

// bdFailure is what perles could read out of a failed invocation's output.
type bdFailure struct {
	// prose holds the non-JSON stderr lines, prefixes such as "Error: " removed.
	prose []string
	// errors holds error/message strings from JSON error objects (the
	// per-issue failed[].error entries when present, else error or message).
	errors []string
	// hints holds hint strings from JSON error objects.
	hints []string
	// keys holds the top-level keys of JSON error objects (e.g. migrate_consent).
	keys map[string]bool
}

// parseBDFailure reads bd's explanation from a failed invocation. stderr is
// read in full (prose lines and JSON objects, compact or indented); stdout is
// read for JSON error objects only, which is where --json sends flag and
// argument errors (HandleErrorRespectJSON).
func parseBDFailure(stdout, stderr string) bdFailure {
	f := bdFailure{keys: map[string]bool{}}
	f.scan(stderr, true)
	f.scan(stdout, false)
	return f
}

// scan walks s line by line, decoding any JSON object that starts a line and
// collecting the remaining lines as prose when keepProse is set. bd's
// advisories (isBDAdvisoryLine, unconfinedServerWarning) are left out of the
// prose: bd prints them on every command, so in a failure they only push its
// refusal back and past maxBDMessageRunes.
func (f *bdFailure) scan(s string, keepProse bool) {
	// held is an unconfined-server warning block read so far. It is dropped
	// once its remedy line ends it, and kept as prose if it does not end as
	// bd's block does, so that a changed warning never hides a refusal.
	var held []string
	keep := func(lines ...string) {
		for _, l := range lines {
			if p := cleanProseLine(l); p != "" {
				f.prose = append(f.prose, p)
			}
		}
	}
	for s != "" {
		line, rest, _ := strings.Cut(s, "\n")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "{") {
			start := strings.Index(s, "{")
			dec := json.NewDecoder(strings.NewReader(s[start:]))
			var obj map[string]any
			if err := dec.Decode(&obj); err == nil {
				f.addJSON(obj)
				s = s[start+int(dec.InputOffset()):]
				continue
			}
		}
		if keepProse {
			switch {
			case held != nil:
				held = append(held, trimmed)
				if unconfinedServerWarningEnd(trimmed) {
					held = nil
				} else if len(held) >= unconfinedServerWarningMaxLines {
					keep(held...)
					held = nil
				}
			case unconfinedServerWarningStart(trimmed):
				held = []string{trimmed}
			case isBDAdvisoryLine(trimmed):
			default:
				keep(trimmed)
			}
		}
		s = rest
	}
	keep(held...)
}

// isBDAdvisoryLine reports whether line is one of bd's one-line notices
// about a setting it ignored ("beads: ignoring KEY from .beads/.env (...)",
// a relative BEADS_SHARED_SERVER_DIR, a workspace-stored mail.delegate).
func isBDAdvisoryLine(line string) bool {
	return strings.HasPrefix(line, "beads: ignoring ")
}

// bd >= 1.4.1 warns, on every command, about a bd-managed Dolt server that an
// older bd started without secure_file_priv (beads doltsecure
// UnconfinedWarning). Each of its three forms starts with a "Warning:" line
// naming secure_file_priv and ends, at most five lines later, with the
// indented restart command.
const unconfinedServerWarningMaxLines = 5

func unconfinedServerWarningStart(line string) bool {
	return strings.HasPrefix(line, "Warning: ") && strings.Contains(line, "without secure_file_priv")
}

func unconfinedServerWarningEnd(line string) bool {
	return line == "bd dolt stop" || line == "bd dolt stop && bd dolt start"
}

// addJSON records an error object, unwrapping the BD_JSON_ENVELOPE shape.
// Objects without error, message or failed keys (e.g. an issue printed on
// stdout before the failure) are ignored.
func (f *bdFailure) addJSON(obj map[string]any) {
	if data, ok := obj["data"].(map[string]any); ok {
		if _, versioned := obj["schema_version"]; versioned {
			for k, v := range obj {
				if k != "data" && k != "schema_version" {
					data[k] = v
				}
			}
			obj = data
		}
	}
	_, hasError := obj["error"]
	_, hasMessage := obj["message"]
	_, hasFailed := obj["failed"]
	if !hasError && !hasMessage && !hasFailed {
		return
	}
	for k := range obj {
		f.keys[k] = true
	}

	var perIssue []string
	if failed, ok := obj["failed"].([]any); ok {
		for _, item := range failed {
			if m, ok := item.(map[string]any); ok {
				if s := jsonString(m["error"]); s != "" {
					perIssue = append(perIssue, s)
				}
			}
		}
	}
	switch {
	case len(perIssue) > 0:
		f.errors = append(f.errors, perIssue...)
	case jsonString(obj["error"]) != "":
		f.errors = append(f.errors, jsonString(obj["error"]))
	case jsonString(obj["message"]) != "":
		f.errors = append(f.errors, jsonString(obj["message"]))
	}
	if h := jsonString(obj["hint"]); h != "" {
		f.hints = append(f.hints, h)
	}
}

// message joins the prose with the JSON errors the prose does not already
// say (bd often prints a refusal as prose and again in a JSON summary).
func (f bdFailure) message() string {
	parts := append([]string(nil), f.prose...)
	for _, msg := range f.errors {
		if !textCovers(strings.Join(parts, " "), msg) {
			parts = append(parts, msg)
		}
	}
	return collapseWhitespace(strings.Join(parts, " "))
}

// text is everything bd said, for classification.
func (f bdFailure) text() string {
	return strings.Join(append(append(append([]string(nil), f.prose...), f.errors...), f.hints...), " ")
}

// textCovers reports whether have already contains msg, or msg minus a
// leading "context: " prefix (e.g. "updating issue: <refusal>").
func textCovers(have, msg string) bool {
	if have == "" {
		return false
	}
	msg = collapseWhitespace(msg)
	have = collapseWhitespace(have)
	if strings.Contains(have, msg) {
		return true
	}
	if _, tail, ok := strings.Cut(msg, ": "); ok && tail != "" {
		return strings.Contains(have, tail)
	}
	return false
}

// classifyBDFailure returns an actionable hint for failure classes perles can
// name: a migration freeze, a bd older than the database, a database that
// needs a schema migration, a Dolt server that is too old, or a server data
// directory nothing selects server mode for.
func classifyBDFailure(f bdFailure, exitCode int) string {
	lower := strings.ToLower(f.text())
	switch {
	case strings.Contains(lower, ".beads/dolt without a server selection"):
		// beads #7861 (main after 1.4.2): a non-empty .beads/dolt with no
		// embedded repository, which bd would otherwise open as a new empty
		// embedded database. bd's text names the cross-era guide, but the
		// fix is selecting the server the data belongs to.
		return hintNoServerSelection
	case exitCode == bdExitMigrationFrozen,
		strings.Contains(lower, "frozen for migration"),
		strings.Contains(lower, "migration-freeze"):
		return hintFrozen
	case f.keys["schema_skew"],
		strings.Contains(lower, "binary knows up to"),
		strings.Contains(lower, "schema version mismatch") && strings.Contains(lower, " ahead"):
		return hintUpgradeBD
	case f.keys["remote_migrate_gate"],
		strings.Contains(lower, "remote-backed"),
		strings.Contains(lower, "shared server database"):
		// bd's remote-migrate gate. A database with a Dolt remote ignores the
		// bare `bd migrate schema` as consent: one designated clone migrates
		// with --force and pushes, the others pull, and a clone behind its
		// remote pulls first (beads #4259, #6575, #8975). A shared server with
		// no remote takes the bare verb once every client is upgraded (#5920).
		if strings.Contains(lower, "shared server database") && !strings.Contains(lower, "remote-backed") {
			return hintMigrateShared
		}
		return hintMigrateRemote
	case strings.Contains(lower, "gateway server owns"):
		// The gateway's administrator migrates it, and bd's text says so.
		return ""
	case f.keys["migrate_consent"],
		containsAny(lower,
			"without explicit consent",
			"bd migrate schema",
			"pending migration",
			"pending schema migration",
			"binary expects v"):
		return hintMigrate
	case strings.Contains(lower, "bd requires dolt"),
		strings.Contains(lower, "dolt") && strings.Contains(lower, "2.6.0") &&
			containsAny(lower, "or newer", "older than", "below", "upgrade"):
		return hintDolt
	}
	return ""
}

// isNotesOverwriteRefusal reports whether err is bd refusing to replace
// existing notes without --force (beads >= 1.3.2 notes-overwrite fence).
func isNotesOverwriteRefusal(err error) bool {
	e, ok := errors.AsType[*bdError](err)
	if !ok {
		return false
	}
	lower := strings.ToLower(e.Message)
	return containsAny(lower, "notes_overwrite", "append-notes", "would replace existing notes") ||
		(strings.Contains(lower, "--force") && strings.Contains(lower, "notes"))
}

// isUnknownFlag reports whether err is bd rejecting flag as unknown (the
// flag predates or postdates the installed bd).
func isUnknownFlag(err error, flag string) bool {
	e, ok := errors.AsType[*bdError](err)
	if !ok {
		return false
	}
	lower := strings.ToLower(e.Message)
	return strings.Contains(lower, "unknown flag") && strings.Contains(lower, strings.ToLower(flag))
}

// unknownFlagPrefix starts cobra's refusal of an unknown long flag, e.g.
// "Error: unknown flag: --flags" (pflag reports only the first one).
const unknownFlagPrefix = "unknown flag: "

// unknownFlagName returns the flag bd rejected as unknown, exactly as named
// after "unknown flag: " in a *bdError ("--flags" for "unknown flag: --flags"),
// or "" when err is not such a refusal. Unlike isUnknownFlag it does not
// match substrings, so a caller can tell --flags from --flagsx.
func unknownFlagName(err error) string {
	e, ok := errors.AsType[*bdError](err)
	if !ok {
		return ""
	}
	_, rest, found := strings.Cut(e.Message, unknownFlagPrefix)
	if !found {
		return ""
	}
	name, _, _ := strings.Cut(rest, " ")
	return strings.TrimRight(name, `.,;:'")`)
}

// isUnknownCommand reports whether err is bd rejecting name as an unknown command.
func isUnknownCommand(err error, name string) bool {
	e, ok := errors.AsType[*bdError](err)
	if !ok {
		return false
	}
	return strings.Contains(strings.ToLower(e.Message), `unknown command "`+strings.ToLower(name)+`"`)
}

// cleanProseLine strips bd's error-line decorations and drops lines that
// carry no information for a perles user.
func cleanProseLine(line string) string {
	line = strings.TrimSpace(line)
	if line == "" {
		return ""
	}
	lower := strings.ToLower(line)
	if strings.HasPrefix(lower, "note: bd --json output format will change") ||
		(strings.HasPrefix(lower, "run '") && strings.Contains(lower, "--help")) {
		return ""
	}
	for _, prefix := range []string{"⛔ ERROR:", "ERROR:", "Error:", "error:"} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(rest)
		}
	}
	return line
}

func jsonString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func joinNonEmpty(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + " " + b
	}
}
