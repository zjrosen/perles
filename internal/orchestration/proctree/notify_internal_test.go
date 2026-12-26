//go:build !windows

package proctree

import (
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// raise sends sig to this test process; notifyExit has it registered, so the
// process is not terminated.
func raise(t *testing.T, sig syscall.Signal) {
	t.Helper()
	require.NoError(t, syscall.Kill(os.Getpid(), sig))
}

func TestNotifyExit_FirstSignalQuitsOnce_SecondForcesExit(t *testing.T) {
	var quits, befores atomic.Int32
	var gotSig atomic.Value
	exited := make(chan int, 1)
	stop := notifyExit(
		func(s os.Signal) { gotSig.Store(s); quits.Add(1) },
		func() { befores.Add(1) },
		func(code int) { exited <- code },
		[]os.Signal{syscall.SIGHUP, syscall.SIGTERM},
	)
	defer stop()

	raise(t, syscall.SIGHUP)
	require.Eventually(t, func() bool { return quits.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
	require.Equal(t, syscall.SIGHUP, gotSig.Load())

	// A second signal does not quit again: it kills every tree and exits.
	f := &fakeLive{}
	register(-1001, f)
	defer unregister(-1001, f)
	raise(t, syscall.SIGTERM)
	select {
	case code := <-exited:
		require.Equal(t, 128+int(syscall.SIGTERM), code)
	case <-time.After(5 * time.Second):
		t.Fatal("second signal did not force the exit")
	}
	require.Equal(t, int32(1), quits.Load(), "quit is called exactly once")
	require.Equal(t, int32(1), befores.Load())
	require.Equal(t, []time.Duration{0}, f.stops(), "the force path stops every tree with no grace")
}

func TestNotifyExit_StoppedBeforeAnySignal(t *testing.T) {
	stop := notifyExit(func(os.Signal) { t.Error("quit after stop") }, nil,
		func(int) { t.Error("exit after stop") }, []os.Signal{syscall.SIGHUP})
	stop()
	stop() // idempotent
}

func TestNotifyExit_StoppedAfterQuit(t *testing.T) {
	quit := make(chan struct{})
	stop := notifyExit(func(os.Signal) { close(quit) }, nil,
		func(int) { t.Error("exit after stop") }, []os.Signal{syscall.SIGHUP})
	raise(t, syscall.SIGHUP)
	<-quit
	stop()
}

// The exported NotifyExit watches SIGHUP and SIGTERM (plus any extra signal).
func TestNotifyExit_Public(t *testing.T) {
	quit := make(chan os.Signal, 1)
	stop := NotifyExit(func(s os.Signal) { quit <- s }, nil, syscall.SIGUSR1)
	defer stop()

	raise(t, syscall.SIGUSR1)
	select {
	case s := <-quit:
		require.Equal(t, syscall.SIGUSR1, s)
	case <-time.After(5 * time.Second):
		t.Fatal("quit not called")
	}
}

type otherSignal struct{}

func (otherSignal) String() string { return "other" }
func (otherSignal) Signal()        {}

func TestExitCode(t *testing.T) {
	require.Equal(t, 129, exitCode(syscall.SIGHUP))
	require.Equal(t, 1, exitCode(otherSignal{}))
}

func TestScrubOwnerEnv(t *testing.T) {
	t.Setenv(OwnerEnvKey, "123")
	inherited, err := scrubOwnerEnv()
	require.NoError(t, err)
	require.True(t, inherited, "an inherited marker means a re-exec")
	_, still := os.LookupEnv(OwnerEnvKey)
	require.False(t, still, "the marker is gone from the environment children get")

	inherited, err = scrubOwnerEnv()
	require.NoError(t, err)
	require.False(t, inherited)
	require.NoError(t, DetachFromOwner(), "nothing to detach from: no re-exec")
}

func TestSignalGroup_EPERM(t *testing.T) {
	orig := sysKill
	t.Cleanup(func() { sysKill = orig })
	sysKill = func(int, syscall.Signal) error { return syscall.EPERM }

	// A group with a live member we may not signal: the EPERM is real.
	require.ErrorIs(t, signalGroup(syscall.Getpgrp(), 0), syscall.EPERM)
	// A group of only zombies (darwin's EPERM), here one that doesn't exist.
	require.NoError(t, signalGroup(1<<22+12345, 0))
	require.Error(t, signalGroup(0, 0), "invalid group")

	sysKill = func(int, syscall.Signal) error { return syscall.ESRCH }
	require.NoError(t, signalGroup(syscall.Getpgrp(), 0), "a group that is gone")
}

func TestReleasedTree_SignalsNothing(t *testing.T) {
	orig := sysKill
	t.Cleanup(func() { sysKill = orig })
	var calls atomic.Int32
	sysKill = func(int, syscall.Signal) error { calls.Add(1); return nil }

	tr := &Tree{pid: 1<<22 + 4242, released: true}
	require.NoError(t, tr.terminate())
	require.NoError(t, tr.kill())
	require.False(t, tr.alive())
	require.NoError(t, tr.Release())
	require.Zero(t, calls.Load())
}
