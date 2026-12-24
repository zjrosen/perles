package adapter

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	infrabeads "github.com/zjrosen/perles/internal/beads/infrastructure"
)

func TestExternalBlockers_AsksBDOnlyWithExternalBlockers(t *testing.T) {
	var listings int
	run := func(_ context.Context, req infrabeads.BDRequest) (string, error) {
		listings++
		require.Equal(t, []string{"--readonly", "blocked", "--json"}, req.Args)
		return `[{"id":"a-1","blocked_by":["external:p:cap"]},{"id":"a-2","blocked_by":["a-9"]}]`, nil
	}
	has := false
	x := &externalBlockers{has: func(context.Context) (bool, error) { return has, nil }, run: run}

	ids, err := x.get(context.Background())
	require.NoError(t, err)
	require.Empty(t, ids)
	require.Zero(t, listings, "no external: blocker, no bd")

	has = true
	_, _ = x.get(context.Background())
	require.Zero(t, listings, "the verdict is kept until invalidated")

	x.invalidate()
	ids, err = x.get(context.Background())
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"a-1": true}, ids)
	_, _ = x.get(context.Background())
	require.Equal(t, 1, listings)
}

func TestExternalBlockers_FailureIsKeptUntilInvalidated(t *testing.T) {
	var listings int
	run := func(context.Context, infrabeads.BDRequest) (string, error) {
		listings++
		return "", errors.New("bd not found")
	}
	x := &externalBlockers{has: func(context.Context) (bool, error) { return true, nil }, run: run}

	_, err := x.get(context.Background())
	require.Error(t, err)
	ids, err := x.get(context.Background())
	require.NoError(t, err)
	require.Empty(t, ids)
	require.Equal(t, 1, listings, "one attempt until the next flush")

	x.invalidate()
	_, err = x.get(context.Background())
	require.Error(t, err)
	require.Equal(t, 2, listings)
}
