package adapter

import (
	"context"
	"sync"

	infrabeads "github.com/zjrosen/perles/internal/beads/infrastructure"
)

// externalBlockers is server mode's verdict of bd's external-dependency
// policy (bd >= 1.4.0): an issue with an unsatisfied external: blocker is
// blocked and not ready. Perles reads the Dolt tables itself, but whether such
// a blocker is satisfied depends on other projects' databases, so it asks bd
// (infrabeads.ReadExternallyBlockedIDs), and only while the database has an
// external: blocker. The answer is kept until FlushCaches, like the query
// results built from it. A failed read is kept as "none" until then, so a
// missing or failing bd costs one attempt, not one per query.
type externalBlockers struct {
	// has reports whether the database has an external: blocker
	// ((*bql.Executor).HasExternalBlockers).
	has func(context.Context) (bool, error)
	run infrabeads.BDRunner

	mu    sync.Mutex
	ids   map[string]bool
	valid bool
}

// get returns the externally blocked issue IDs.
func (x *externalBlockers) get(ctx context.Context) (map[string]bool, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.valid {
		return x.ids, nil
	}
	ids, err := x.read(ctx)
	x.ids, x.valid = ids, true
	return ids, err
}

func (x *externalBlockers) read(ctx context.Context) (map[string]bool, error) {
	has, err := x.has(ctx)
	if err != nil || !has {
		return nil, err
	}
	return infrabeads.ReadExternallyBlockedIDs(ctx, x.run)
}

// invalidate drops the kept verdict.
func (x *externalBlockers) invalidate() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.ids, x.valid = nil, false
}
