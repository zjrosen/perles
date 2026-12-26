package handler

import (
	"io"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/internal/fakecli/fakeclitest"
	"github.com/zjrosen/perles/internal/orchestration/proctree"
)

// startForkingCLI starts fakecli in its own process tree, as client.SpawnBuilder
// starts every CLI, with a forked child that ignores SIGTERM and holds stdout.
func startForkingCLI(t *testing.T) (*exec.Cmd, *proctree.Tree, map[string]int) {
	t.Helper()
	cmd := exec.Command(fakeclitest.Build(t), "-fork", "-ignore-term")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	proctree.Prepare(cmd)
	require.NoError(t, cmd.Start())
	tree, err := proctree.Attach(cmd)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, tree.Release()) })

	pids := fakeclitest.ReadReady(t, stdout, 10*time.Second, "cli", "child")
	fakeclitest.KillOnCleanup(t, pids["cli"], pids["child"])
	go func() { _, _ = io.Copy(io.Discard, stdout) }() //nolint:errcheck // drain only
	return cmd, tree, pids
}

// The /stop --force path kills the CLI's forked grandchild too (D14).
func TestKillProcess_KillsForkedGrandchild(t *testing.T) {
	cmd, _, pids := startForkingCLI(t)

	require.NoError(t, killProcess(pids["cli"]))

	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	select {
	case err := <-waitErr:
		require.Error(t, err, "the cli was killed, not exited")
	case <-time.After(10 * time.Second):
		t.Fatal("cli still running after killProcess")
	}
	fakeclitest.RequireGone(t, 5*time.Second, pids["cli"], pids["child"])
}

func TestKillProcess_AlreadyExited_NoError(t *testing.T) {
	cmd, tree, pids := startForkingCLI(t)
	require.NoError(t, killProcess(pids["cli"]))
	require.Error(t, cmd.Wait())
	require.NoError(t, tree.Release())
	fakeclitest.RequireGone(t, 5*time.Second, pids["child"])

	require.NoError(t, killProcess(pids["cli"]), "killing an exited process is not an error")
}

// A stale PID (the CLI was waited for and its tree released; the PID may now be
// another process's) is never killed: here an unrelated live process holds it.
func TestKillProcess_StalePID_LeavesUnrelatedProcessAlone(t *testing.T) {
	unrelated := exec.Command(fakeclitest.Build(t)) // not started through proctree
	stdout, err := unrelated.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, unrelated.Start())
	// Runs after the KillOnCleanup below (cleanups run last-in first-out).
	t.Cleanup(func() {
		_, _ = io.Copy(io.Discard, stdout) //nolint:errcheck // drain only
		_ = unrelated.Wait()               //nolint:errcheck // reap only
	})
	pid := fakeclitest.ReadReady(t, stdout, 10*time.Second, "cli")["cli"]
	fakeclitest.KillOnCleanup(t, pid)

	require.NoError(t, killProcess(pid))
	time.Sleep(50 * time.Millisecond)
	require.True(t, proctree.Alive(pid), "a PID that is not an attached CLI tree must not be killed")
}
