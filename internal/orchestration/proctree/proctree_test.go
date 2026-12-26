package proctree_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/internal/fakecli/fakeclitest"
	"github.com/zjrosen/perles/internal/orchestration/proctree"
)

const readyTimeout = 10 * time.Second

// startTree starts fakecli with args in its own tree, the way
// client.SpawnBuilder does, and returns the tree, the cmd and the ready PIDs.
func startTree(t *testing.T, roles []string, args ...string) (*proctree.Tree, *exec.Cmd, map[string]int) {
	t.Helper()
	cmd := exec.Command(fakeclitest.Build(t), args...)
	// The test owns the pipe, as SpawnBuilder does. cmd.Wait closes a StdoutPipe
	// under the drain below, and on Windows that close can hang until a forked
	// child holding stdout exits.
	stdout, stdoutW, err := os.Pipe()
	require.NoError(t, err)
	cmd.Stdout = stdoutW
	proctree.Prepare(cmd)
	startErr := cmd.Start()
	require.NoError(t, stdoutW.Close()) // the cli has its own copy
	require.NoError(t, startErr)
	tree, err := proctree.Attach(cmd)
	if err != nil {
		require.NoError(t, cmd.Process.Kill())
		require.Error(t, cmd.Wait())
		t.Fatalf("attach: %v", err)
	}
	pids := fakeclitest.ReadReady(t, stdout, readyTimeout, roles...)
	for _, pid := range pids {
		fakeclitest.KillOnCleanup(t, pid)
	}
	// Keep draining so a write never blocks on a full pipe; EOF comes once the
	// whole tree has exited.
	go func() {
		_, _ = io.Copy(io.Discard, stdout) //nolint:errcheck // drain only
		_ = stdout.Close()                 //nolint:errcheck // read end, already at EOF
	}()
	return tree, cmd, pids
}

func waitExit(t *testing.T, cmd *exec.Cmd) *os.ProcessState {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait() //nolint:errcheck // exit status is read from ProcessState
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("cmd did not exit")
	}
	return cmd.ProcessState
}

// D14: a CLI that forks a child holding stdout is ended, child included.
func TestStop_ForkedChildHoldingStdout_EndsWholeTree(t *testing.T) {
	tree, cmd, pids := startTree(t, []string{"cli", "child"}, "-fork")

	const grace = 2 * time.Second
	start := time.Now()
	require.NoError(t, tree.Stop(grace))
	state := waitExit(t, cmd)
	fakeclitest.RequireGone(t, 5*time.Second, pids["child"])
	require.Less(t, time.Since(start), grace+5*time.Second)

	if runtime.GOOS != "windows" {
		// Exited on SIGTERM by itself: never SIGKILLed.
		require.True(t, state.Exited(), "cli was killed by a signal: %v", state)
		require.Equal(t, 0, state.ExitCode())
		require.Less(t, time.Since(start), grace, "a tree that exits on SIGTERM must not wait out the grace period")
	}
	require.NoError(t, tree.Release())
}

func TestStop_IgnoresSIGTERM_KilledOnlyAfterGrace(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "signals.log")
	tree, cmd, pids := startTree(t, []string{"cli", "child"}, "-fork", "-ignore-term", "-signal-log", logPath)

	const grace = 300 * time.Millisecond
	start := time.Now()
	require.NoError(t, tree.Stop(grace))
	elapsed := time.Since(start)
	waitExit(t, cmd)
	fakeclitest.RequireGone(t, 5*time.Second, pids["child"])
	require.NoError(t, tree.Release())

	if runtime.GOOS == "windows" {
		// The job is terminated at once: there is no SIGTERM to ignore.
		require.Less(t, elapsed, grace+5*time.Second)
		return
	}
	require.GreaterOrEqual(t, elapsed, grace, "SIGKILL was sent before the grace period ended")
	require.Equal(t, -1, cmd.ProcessState.ExitCode(), "cli should have been ended by a signal")
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Contains(t, string(data), "TERM cli", "SIGTERM must reach the cli before SIGKILL")
	require.Contains(t, string(data), "TERM child", "SIGTERM must reach the whole group")
}

func TestRelease_KillsDescendantLeftAfterNormalExit(t *testing.T) {
	tree, cmd, pids := startTree(t, []string{"cli", "child"}, "-fork", "-exit")

	state := waitExit(t, cmd)
	require.Equal(t, 0, state.ExitCode())
	require.True(t, proctree.Alive(pids["child"]), "child should outlive the cli until Release")

	require.NoError(t, tree.Release())
	fakeclitest.RequireGone(t, 5*time.Second, pids["child"])
	require.NoError(t, tree.Release(), "Release is idempotent")
}

func TestKillPID_KillsWholeTree(t *testing.T) {
	tree, cmd, pids := startTree(t, []string{"cli", "child"}, "-fork", "-ignore-term")

	require.NoError(t, proctree.KillPID(pids["cli"]))
	waitExit(t, cmd)
	fakeclitest.RequireGone(t, 5*time.Second, pids["child"])
	require.NoError(t, tree.Release())
}

func TestKillPID_AlreadyExited_NoError(t *testing.T) {
	tree, cmd, pids := startTree(t, []string{"cli"}, "-exit")
	waitExit(t, cmd)
	require.NoError(t, proctree.KillPID(pids["cli"]), "exited but not yet released")
	require.NoError(t, tree.Release())

	require.NoError(t, proctree.KillPID(pids["cli"]), "released")
	require.NoError(t, tree.Stop(100*time.Millisecond), "Stop on a released tree")
}

// A PID that is not an attached, unreleased tree is never signalled: once a
// CLI has been reaped its PID may belong to an unrelated process.
func TestKillPID_UnregisteredPID_LeftAlone(t *testing.T) {
	cmd := exec.Command(fakeclitest.Build(t)) // not Prepared or Attached
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	pid := fakeclitest.ReadReady(t, stdout, readyTimeout, "cli")["cli"]
	fakeclitest.KillOnCleanup(t, pid)

	require.NoError(t, proctree.KillPID(pid))
	time.Sleep(50 * time.Millisecond)
	require.True(t, proctree.Alive(pid), "an unregistered PID must not be killed")
}

func TestStopAll_StopsEveryTree(t *testing.T) {
	_, cmd1, pids1 := startTree(t, []string{"cli", "child"}, "-fork")
	_, cmd2, pids2 := startTree(t, []string{"cli", "child"}, "-fork", "-ignore-term")

	require.NoError(t, proctree.StopAll(300*time.Millisecond))
	waitExit(t, cmd1)
	waitExit(t, cmd2)
	fakeclitest.RequireGone(t, 5*time.Second, pids1["child"], pids2["child"])
}

func TestKillPID_InvalidPID(t *testing.T) {
	require.Error(t, proctree.KillPID(0))
	require.Error(t, proctree.KillPID(-1))
}

func TestAlive(t *testing.T) {
	require.True(t, proctree.Alive(os.Getpid()))
	require.False(t, proctree.Alive(0))
	require.False(t, proctree.Alive(-5))
}

func TestAttach_NotStarted(t *testing.T) {
	_, err := proctree.Attach(exec.Command("fakecli-never-started"))
	require.Error(t, err)
}

func TestOwnerEnv(t *testing.T) {
	env := proctree.OwnerEnv()
	require.True(t, strings.HasPrefix(env, proctree.OwnerEnvKey+"="))
	require.True(t, strings.HasSuffix(env, "="+strconv.Itoa(os.Getpid())))
}

// The reclaim kill: a dead owner's agent and the agent's child are ended.
func TestKillOrphans_DeadOwnersWholeTree(t *testing.T) {
	owner := exec.Command(fakeclitest.Build(t), "-owner")
	stdout, err := owner.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, owner.Start())
	pids := fakeclitest.ReadReady(t, stdout, readyTimeout, "cli", "agent", "child")
	fakeclitest.KillOnCleanup(t, pids["agent"], pids["child"])

	// The owner dies without stopping its agent (SIGKILL: no cleanup runs).
	require.NoError(t, owner.Process.Kill())
	waitExit(t, owner)
	if runtime.GOOS != "windows" {
		// On Linux Pdeathsig may already have killed the agent, but the
		// agent's own child is an orphan until the reclaim kills it.
		require.True(t, proctree.Alive(pids["child"]), "child should outlive the owner until reclaim")
	}

	n, err := proctree.KillOrphans(pids["cli"])
	require.NoError(t, err)
	fakeclitest.RequireGone(t, 5*time.Second, pids["agent"], pids["child"])
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		require.GreaterOrEqual(t, n, 1, "the orphans carry the owner marker")
	}

	n, err = proctree.KillOrphans(pids["cli"])
	require.NoError(t, err)
	require.Zero(t, n, "nothing is left to kill")
}

func TestKillOrphans_InvalidOwner(t *testing.T) {
	_, err := proctree.KillOrphans(0)
	require.Error(t, err)
}

// Closing the terminal (SIGHUP) or a kill (SIGTERM) makes a perles-like owner
// stop its agent trees before it exits: a CLI in its own process group gets
// no SIGHUP from the terminal itself.
func TestNotifyExit_StopsOwnersTrees(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGHUP/SIGTERM on Windows; the kill-on-close job ends the tree")
	}
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			owner := exec.Command(fakeclitest.Build(t), "-owner")
			stdout, err := owner.StdoutPipe()
			require.NoError(t, err)
			require.NoError(t, owner.Start())
			pids := fakeclitest.ReadReady(t, stdout, readyTimeout, "cli", "agent", "child")
			fakeclitest.KillOnCleanup(t, pids["cli"], pids["agent"], pids["child"])
			go func() { _, _ = io.Copy(io.Discard, stdout) }() //nolint:errcheck // drain only

			require.NoError(t, owner.Process.Signal(sig))
			state := waitExit(t, owner)
			require.Equal(t, 0, state.ExitCode(), "the owner stopped its trees and exited")
			fakeclitest.RequireGone(t, 5*time.Second, pids["agent"], pids["child"])
		})
	}
}

// A process started with another owner's marker (a perles run from another
// perles's agent shell) drops it, so that owner's reclaim never kills it.
func TestDetachFromOwner_NotKilledByOuterReclaim(t *testing.T) {
	const outerOwner = 4194399 // only used as the marker's value
	start := func(args ...string) int {
		cmd := exec.Command(fakeclitest.Build(t), args...)
		cmd.Env = append(os.Environ(), proctree.OwnerEnvKey+"="+strconv.Itoa(outerOwner))
		stdout, err := cmd.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, cmd.Start())
		pid := fakeclitest.ReadReady(t, stdout, readyTimeout, "cli")["cli"]
		fakeclitest.KillOnCleanup(t, pid)
		go func() {
			_, _ = io.Copy(io.Discard, stdout) //nolint:errcheck // drain only
			_ = cmd.Wait()                     //nolint:errcheck // reap only
		}()
		return pid
	}
	detached := start("-detach")
	marked := start()

	_, err := proctree.KillOrphans(outerOwner)
	require.NoError(t, err)
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		fakeclitest.RequireGone(t, 5*time.Second, marked) // the control: a marked process is killed
	}
	require.Never(t, func() bool { return !proctree.Alive(detached) }, 200*time.Millisecond, 20*time.Millisecond,
		"a detached process is not the outer owner's orphan")
}
