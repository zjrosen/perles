package amp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/internal/fakecli/fakeclitest"
)

func TestMain(m *testing.M) { os.Exit(fakeclitest.Run(m)) }

// installFakeAmp puts fakecli on PATH as the only "amp".
func installFakeAmp(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(fakeclitest.Build(t))
	require.NoError(t, err)
	dir := t.TempDir()
	name := "amp"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o755)) //nolint:gosec // test binary
	t.Setenv("PATH", dir)
}

func waitExit(t *testing.T, proc client.HeadlessProcess) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_ = proc.Wait() // the exit status is fakecli's, not under test
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("process did not exit")
	}
}

func TestSpawn_StartsAmpFromPath(t *testing.T) {
	installFakeAmp(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	proc, err := NewClient().Spawn(ctx, client.Config{WorkDir: t.TempDir(), Prompt: "hi"})
	require.NoError(t, err)
	require.Positive(t, proc.PID())
	require.Empty(t, proc.SessionRef(), "a new thread has no ID until Amp reports one")
	waitExit(t, proc)
}

func TestSpawn_ResumesThread(t *testing.T) {
	installFakeAmp(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	proc, err := NewClient().Spawn(ctx, client.Config{WorkDir: t.TempDir(), Prompt: "hi", SessionID: "T-123"})
	require.NoError(t, err)
	ampProc, ok := proc.(*Process)
	require.True(t, ok)
	require.Equal(t, "T-123", ampProc.ThreadID())
	require.NoError(t, proc.Cancel())
	waitExit(t, proc)
}

func TestSpawn_AmpNotOnPath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := Spawn(context.Background(), Config{WorkDir: t.TempDir()})
	require.ErrorContains(t, err, "amp")
}
