package filelock_test

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/internal/filelock"
)

// holderEnv names the lock file a re-executed test binary holds until stdin closes.
const holderEnv = "PERLES_FILELOCK_TEST_HOLD"

// TestHelperProcessHoldLock is not a test: run by holdInChild, it takes the lock,
// prints "locked" and keeps the lock until its stdin closes.
func TestHelperProcessHoldLock(t *testing.T) {
	path := os.Getenv(holderEnv)
	if path == "" {
		t.Skip("helper process for TestWith_TimesOutWhileAnotherProcessHolds")
	}
	err := filelock.With(path, 5*time.Second, func() error {
		if _, err := os.Stdout.WriteString("locked\n"); err != nil {
			return err
		}
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n') // returns once the parent closes stdin
		return nil
	})
	require.NoError(t, err)
}

// holdInChild starts a child process that holds the lock on path and returns
// once it holds it. Cleanup releases the lock and waits for the child.
func holdInChild(t *testing.T, path string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestHelperProcessHoldLock$") //nolint:gosec // re-runs this test binary
	cmd.Env = append(os.Environ(), holderEnv+"="+path)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "locked\n", line)
}

func TestWith_RunsFnAndLeavesLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.lock")
	ran := false
	require.NoError(t, filelock.With(path, time.Second, func() error {
		ran = true
		return nil
	}))
	assert.True(t, ran)
	_, err := os.Stat(path)
	require.NoError(t, err, "the lock file is left in place")
}

func TestWith_TimesOutWhileAnotherHandleHolds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.lock")
	locked := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- filelock.With(path, time.Second, func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked

	start := time.Now()
	ran := false
	err := filelock.With(path, 150*time.Millisecond, func() error {
		ran = true
		return nil
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timed out after 150ms waiting for lock file "+path)
	assert.False(t, ran, "fn does not run without the lock")
	assert.GreaterOrEqual(t, time.Since(start), 150*time.Millisecond)

	close(release)
	require.NoError(t, <-done)
	require.NoError(t, filelock.With(path, time.Second, func() error { return nil }), "the lock is free once the holder returns")
}

func TestWith_TimesOutWhileAnotherProcessHolds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.lock")
	holdInChild(t, path)

	err := filelock.With(path, 100*time.Millisecond, func() error {
		t.Error("fn ran while another process held the lock")
		return nil
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "waiting for lock file "+path)
}

func TestWith_WaitsForTheHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.lock")
	locked := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- filelock.With(path, time.Second, func() error {
			close(locked)
			time.Sleep(100 * time.Millisecond)
			return nil
		})
	}()
	<-locked
	require.NoError(t, filelock.With(path, 5*time.Second, func() error { return nil }))
	require.NoError(t, <-done)
}

func TestWith_ReleasesOnErrorAndPanic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.lock")
	errFn := errors.New("fn failed")

	err := filelock.With(path, time.Second, func() error { return errFn })
	require.ErrorIs(t, err, errFn)
	require.NoError(t, filelock.With(path, 100*time.Millisecond, func() error { return nil }), "released after an error")

	require.PanicsWithValue(t, "boom", func() {
		_ = filelock.With(path, time.Second, func() error { panic("boom") })
	})
	require.NoError(t, filelock.With(path, 100*time.Millisecond, func() error { return nil }), "released after a panic")
}

func TestWith_MissingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "file.lock")
	err := filelock.With(path, time.Second, func() error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "opening lock file "+path)
}

func TestPathFor_SameFileSameLock(t *testing.T) {
	workDir := t.TempDir()
	dir := filepath.Join(workDir, ".cursor")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	target := filepath.Join(dir, "mcp.json")

	missing, err := filelock.PathFor(target)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(target, []byte("{}"), 0o600))
	existing, err := filelock.PathFor(target)
	require.NoError(t, err)
	assert.Equal(t, missing, existing, "creating the file does not change its lock")

	unclean, err := filelock.PathFor(filepath.Join(dir, "..", ".cursor", ".", "mcp.json"))
	require.NoError(t, err)
	assert.Equal(t, existing, unclean)

	t.Chdir(workDir)
	relative, err := filelock.PathFor(filepath.Join(".cursor", "mcp.json"))
	require.NoError(t, err)
	assert.Equal(t, existing, relative)

	other, err := filelock.PathFor(filepath.Join(dir, "other.json"))
	require.NoError(t, err)
	assert.NotEqual(t, existing, other, "another file gets another lock")
}

func TestPathFor_OutsideTheTargetDirectory(t *testing.T) {
	workDir := t.TempDir()
	lockPath, err := filelock.PathFor(filepath.Join(workDir, "mcp.json"))
	require.NoError(t, err)

	assert.Equal(t, "locks", filepath.Base(filepath.Dir(lockPath)))
	assert.Equal(t, ".lock", filepath.Ext(lockPath))
	assert.NotContains(t, lockPath, workDir)
	require.NoError(t, filelock.With(lockPath, time.Second, func() error { return nil }))
	entries, err := os.ReadDir(workDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing is written beside the target")
}

func TestPathFor_ThroughSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	realWorkDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(realWorkDir, ".cursor"), 0o750))
	linkedWorkDir := filepath.Join(t.TempDir(), "worktree")
	require.NoError(t, os.Symlink(realWorkDir, linkedWorkDir))

	viaReal, err := filelock.PathFor(filepath.Join(realWorkDir, ".cursor", "mcp.json"))
	require.NoError(t, err)
	viaLink, err := filelock.PathFor(filepath.Join(linkedWorkDir, ".cursor", "mcp.json"))
	require.NoError(t, err)
	assert.Equal(t, viaReal, viaLink, "a symlinked work dir maps to the same lock before the file exists")

	target := filepath.Join(realWorkDir, ".cursor", "mcp.json")
	require.NoError(t, os.WriteFile(target, []byte("{}"), 0o600))
	viaLink, err = filelock.PathFor(filepath.Join(linkedWorkDir, ".cursor", "mcp.json"))
	require.NoError(t, err)
	assert.Equal(t, viaReal, viaLink, "and after it exists")

	// A symlinked file shares the lock of the file it points to, which is the
	// file the atomic write replaces.
	fileLink := filepath.Join(t.TempDir(), "mcp.json")
	require.NoError(t, os.Symlink(target, fileLink))
	viaFileLink, err := filelock.PathFor(fileLink)
	require.NoError(t, err)
	assert.Equal(t, viaReal, viaFileLink)
}

func TestPathFor_FallsBackToTempDir(t *testing.T) {
	// Each of these makes os.UserCacheDir fail on its platform.
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	t.Setenv("LocalAppData", "")
	_, err := os.UserCacheDir()
	require.Error(t, err)

	lockPath, err := filelock.PathFor(filepath.Join(t.TempDir(), "mcp.json"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(os.TempDir(), "perles", "locks"), filepath.Dir(lockPath))
}
