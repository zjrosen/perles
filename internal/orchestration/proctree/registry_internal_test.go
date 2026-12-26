package proctree

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeLive is a registered tree that records what it was asked to do.
type fakeLive struct {
	mu      sync.Mutex
	grace   []time.Duration
	kills   int
	stopErr error
	killErr error
}

func (f *fakeLive) Stop(grace time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grace = append(f.grace, grace)
	return f.stopErr
}

func (f *fakeLive) kill() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kills++
	return f.killErr
}

func (f *fakeLive) stops() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.grace...)
}

func TestStopAll_AggregatesErrors(t *testing.T) {
	errA := errorString("tree A failed")
	errB := errorString("tree B failed")
	a, b, ok := &fakeLive{stopErr: errA}, &fakeLive{stopErr: errB}, &fakeLive{}
	for pid, f := range map[int]*fakeLive{-2001: a, -2002: b, -2003: ok} {
		register(pid, f)
		t.Cleanup(func() { unregister(pid, f) })
	}

	err := StopAll(time.Second)
	require.ErrorIs(t, err, errA)
	require.ErrorIs(t, err, errB)
	for _, f := range []*fakeLive{a, b, ok} {
		require.Equal(t, []time.Duration{time.Second}, f.stops(), "every tree is stopped once with the grace")
	}
}

func TestStopAll_NoTrees(t *testing.T) {
	require.NoError(t, StopAll(time.Second))
}

// KillPID only consults the registry, so a made-up PID is safe here.
func TestKillPID_RegisteredTree(t *testing.T) {
	const pid = 1<<22 + 3001
	f := &fakeLive{killErr: errorString("kill failed")}
	register(pid, f)
	t.Cleanup(func() { unregister(pid, f) })

	require.EqualError(t, KillPID(pid), "kill failed")
	require.Equal(t, 1, f.kills)

	unregister(pid, &fakeLive{}) // someone else's entry: a no-op
	require.Error(t, KillPID(pid))
	unregister(pid, f)
	require.NoError(t, KillPID(pid), "released: left alone")
	require.Equal(t, 2, f.kills)
}

type errorString string

func (e errorString) Error() string { return string(e) }
