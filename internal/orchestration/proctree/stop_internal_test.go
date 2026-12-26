package proctree

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeTree records the signals stop sends and when.
type fakeTree struct {
	mu      sync.Mutex
	calls   []string
	at      []time.Time
	exitOn  string // "term": the tree exits on terminate; "": only kill ends it
	isAlive bool
	termErr error
	killErr error
}

func (f *fakeTree) record(c string) {
	f.calls = append(f.calls, c)
	f.at = append(f.at, time.Now())
}

func (f *fakeTree) terminate() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("term")
	if f.exitOn == "term" {
		f.isAlive = false
	}
	return f.termErr
}

func (f *fakeTree) kill() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("kill")
	f.isAlive = false
	return f.killErr
}

func (f *fakeTree) alive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.isAlive
}

func TestStop_SIGTERMThenSIGKILLAfterGrace(t *testing.T) {
	f := &fakeTree{isAlive: true}
	const grace = 150 * time.Millisecond

	start := time.Now()
	require.NoError(t, stop(f, grace))

	require.Equal(t, []string{"term", "kill"}, f.calls, "order: SIGTERM first, SIGKILL second")
	require.GreaterOrEqual(t, f.at[1].Sub(start), grace, "SIGKILL only after the grace period")
	require.Less(t, f.at[0].Sub(start), grace, "SIGTERM is sent at once")
}

func TestStop_ExitsOnSIGTERM_NotKilled(t *testing.T) {
	f := &fakeTree{isAlive: true, exitOn: "term"}

	start := time.Now()
	require.NoError(t, stop(f, time.Minute))

	require.Equal(t, []string{"term"}, f.calls, "a tree that exits on SIGTERM is never SIGKILLed")
	require.Less(t, time.Since(start), time.Second)
}

func TestStop_ExitsDuringGrace_NotKilled(t *testing.T) {
	f := &fakeTree{isAlive: true}
	go func() {
		time.Sleep(50 * time.Millisecond)
		f.mu.Lock()
		f.isAlive = false
		f.mu.Unlock()
	}()

	require.NoError(t, stop(f, time.Minute))
	require.Equal(t, []string{"term"}, f.calls)
}

func TestStop_AlreadyGone(t *testing.T) {
	f := &fakeTree{isAlive: false}
	require.NoError(t, stop(f, time.Minute))
	require.Equal(t, []string{"term"}, f.calls)
}

func TestStop_Errors(t *testing.T) {
	termErr := errors.New("term failed")
	killErr := errors.New("kill failed")
	f := &fakeTree{isAlive: true, termErr: termErr, killErr: killErr}

	err := stop(f, 10*time.Millisecond)
	require.ErrorIs(t, err, termErr)
	require.ErrorIs(t, err, killErr)
	require.Equal(t, []string{"term", "kill"}, f.calls, "a failed SIGTERM still escalates")
}
