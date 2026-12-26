package client

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/internal/fakecli/fakeclitest"
	"github.com/zjrosen/perles/internal/orchestration/proctree"
)

// spawnFakeCLI starts fakecli through SpawnBuilder, the path every provider
// uses, and returns the process and the PIDs of its ready lines by role.
func spawnFakeCLI(t *testing.T, ctx context.Context, roles []string, args ...string) (*BaseProcess, map[string]int) {
	t.Helper()
	bp, err := NewSpawnBuilder(ctx).
		WithExecutable(fakeclitest.Build(t), args).
		WithParser(newMockParser()).
		WithProviderName("fakecli").
		Build()
	require.NoError(t, err)

	pids := make(map[string]int)
	deadline := time.After(10 * time.Second)
	for len(pids) < len(roles) {
		select {
		case ev, ok := <-bp.Events():
			require.True(t, ok, "fakecli output ended before ready lines for %v (got %v)", roles, pids)
			var line fakeclitest.ReadyLine
			if json.Unmarshal(ev.Raw, &line) == nil && line.Type == "ready" {
				pids[line.Role] = line.PID
			}
		case <-deadline:
			t.Fatalf("timed out waiting for fakecli ready lines for %v (got %v)", roles, pids)
		}
	}
	for _, pid := range pids {
		fakeclitest.KillOnCleanup(t, pid)
	}
	go func() {
		for range bp.Events() { //nolint:revive // drain so the parser never blocks
		}
	}()
	return bp, pids
}

func waitProcess(t *testing.T, bp *BaseProcess, timeout time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		require.NoError(t, bp.Wait())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatalf("process did not finish within %s", timeout)
	}
}

// D14 (kill half): cancelling a CLI that forked a child holding stdout ends
// the whole tree within the grace period plus 5s, and a CLI that exits on
// SIGTERM is not SIGKILLed.
func TestSpawn_Cancel_ForkedChildHoldingStdout_EndsWholeTree(t *testing.T) {
	bp, pids := spawnFakeCLI(t, context.Background(), []string{"cli", "child"}, "-fork")

	start := time.Now()
	require.NoError(t, bp.Cancel())
	waitProcess(t, bp, KillGracePeriod+5*time.Second)
	fakeclitest.RequireGone(t, KillGracePeriod+5*time.Second-time.Since(start), pids["cli"], pids["child"])

	require.Equal(t, StatusCancelled, bp.Status())
	if runtime.GOOS != "windows" {
		state := bp.Cmd().ProcessState
		require.True(t, state.Exited(), "cli exited on SIGTERM and must not be SIGKILLed: %v", state)
		require.Less(t, time.Since(start), KillGracePeriod, "no wait for the grace period")
	}
}

// D14 (kill half): a CLI and child that ignore SIGTERM are SIGKILLed after the
// grace period (the job is terminated at once on Windows).
func TestSpawn_Cancel_IgnoresSIGTERM_KilledAfterGrace(t *testing.T) {
	bp, pids := spawnFakeCLI(t, context.Background(), []string{"cli", "child"}, "-fork", "-ignore-term")

	start := time.Now()
	require.NoError(t, bp.Cancel())
	waitProcess(t, bp, KillGracePeriod+5*time.Second)
	fakeclitest.RequireGone(t, KillGracePeriod+5*time.Second-time.Since(start), pids["cli"], pids["child"])

	if runtime.GOOS != "windows" {
		require.GreaterOrEqual(t, time.Since(start), KillGracePeriod, "SIGKILL only after the grace period")
		require.False(t, bp.Cmd().ProcessState.Exited(), "cli should have been killed by SIGKILL")
	}
}

// The parent context's cancellation goes through the same tree kill.
func TestSpawn_ContextCancel_EndsWholeTree(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	bp, pids := spawnFakeCLI(t, ctx, []string{"cli", "child"}, "-fork")

	cancel()
	waitProcess(t, bp, KillGracePeriod+5*time.Second)
	fakeclitest.RequireGone(t, 5*time.Second, pids["cli"], pids["child"])
}

// A CLI that exits normally does not leave its forked child running.
func TestSpawn_NormalExit_KillsLeftoverChild(t *testing.T) {
	// The cli exits at once, so its stdout may close before the child's ready
	// line is read: take the PIDs from the pid log instead.
	pidLog := filepath.Join(t.TempDir(), "pids.log")
	bp, err := NewSpawnBuilder(context.Background()).
		WithExecutable(fakeclitest.Build(t), []string{"-fork", "-exit", "-pid-log", pidLog}).
		WithParser(newMockParser()).
		Build()
	require.NoError(t, err)
	pids := fakeclitest.ReadPIDLog(t, pidLog, 10*time.Second, "cli", "child")
	fakeclitest.KillOnCleanup(t, pids["child"])

	waitProcess(t, bp, 10*time.Second)
	require.Equal(t, StatusCompleted, bp.Status())
	fakeclitest.RequireGone(t, 5*time.Second, pids["child"])

	// Cancelling and killing an already-exited process are no-ops.
	require.NoError(t, bp.Cancel())
	require.NoError(t, proctree.KillPID(pids["cli"]))
}

// The spawned CLI carries the owner marker that an ownership reclaim uses.
func TestSpawn_SetsOwnerMarker(t *testing.T) {
	exe, args := echoCommand()
	bp, err := NewSpawnBuilder(context.Background()).
		WithExecutable(exe, args).
		WithParser(newMockParser()).
		WithEnv([]string{proctree.OwnerEnvKey + "=1"}).
		Build()
	require.NoError(t, err)
	waitProcess(t, bp, 10*time.Second)

	env := bp.Cmd().Env
	require.Equal(t, proctree.OwnerEnv(), env[len(env)-1], "the real owner wins over a provider value")
}
