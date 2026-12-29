package gemini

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

// installFakeGemini puts fakecli at ~/.npm/bin/gemini (the first known path) in a temporary
// home with an API key, so no real Gemini CLI or credential is used.
func installFakeGemini(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(fakeclitest.Build(t))
	require.NoError(t, err)
	home := t.TempDir()
	binDir := filepath.Join(home, ".npm", "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o750))
	name := "gemini"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	require.NoError(t, os.WriteFile(filepath.Join(binDir, name), data, 0o755)) //nolint:gosec // test binary
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GEMINI_API_KEY", "test-key")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_CLI_HOME", "")
}

func cancelAndWait(t *testing.T, proc client.HeadlessProcess) {
	t.Helper()
	require.NoError(t, proc.Cancel())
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

func TestSpawn_StartsGemini(t *testing.T) {
	installFakeGemini(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	proc, err := NewClient().Spawn(ctx, client.Config{WorkDir: t.TempDir(), Prompt: "hi"})
	require.NoError(t, err)
	require.Positive(t, proc.PID())
	require.Empty(t, proc.SessionRef())
	cancelAndWait(t, proc)
}

func TestSpawn_ResumesSession(t *testing.T) {
	installFakeGemini(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	proc, err := NewClient().Spawn(ctx, client.Config{WorkDir: t.TempDir(), Prompt: "hi", SessionID: "s-1"})
	require.NoError(t, err)
	require.Equal(t, "s-1", proc.SessionRef())
	cancelAndWait(t, proc)
}

func TestSpawn_RequiresAuth(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_CLI_HOME", "")
	_, err := Spawn(context.Background(), Config{WorkDir: t.TempDir()})
	require.ErrorIs(t, err, ErrNoAuth)
}
