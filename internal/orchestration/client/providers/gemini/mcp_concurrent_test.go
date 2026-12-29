package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/internal/atomicfile"
)

// Concurrent writers each add writesPerWriter servers of their own.
const (
	concurrentWriters = 8
	writesPerWriter   = 20
)

// Environment of a re-executed test binary that runs one writer.
const (
	writerDirEnv = "PERLES_GEMINI_MCP_WRITER_DIR"
	writerIDEnv  = "PERLES_GEMINI_MCP_WRITER_ID"
)

// concurrentUserFile is the user's .gemini/settings.json the writers merge into.
const concurrentUserFile = `{"userSetting": true, "mcpServers": {"user-server": {"command": "user"}}}`

// writeServers adds writer's servers to workDir/.gemini/settings.json one at a time.
func writeServers(workDir string, writer int) error {
	for j := range writesPerWriter {
		cfg := fmt.Sprintf(`{"mcpServers":{"perles-w%d-%d":{"url":"http://localhost:9000/worker/%d"}}}`, writer, j, writer)
		if _, err := setupMCPConfig(Config{WorkDir: workDir, MCPConfig: cfg}); err != nil {
			return err
		}
	}
	return nil
}

// writerDirs returns the work dir each writer uses: odd writers reach workDir
// through a symlink (except on Windows), which must map to the same lock.
func writerDirs(t *testing.T, workDir string) []string {
	t.Helper()
	linked := workDir
	if runtime.GOOS != "windows" {
		linked = filepath.Join(t.TempDir(), "linked-worktree")
		require.NoError(t, os.Symlink(workDir, linked))
	}
	dirs := make([]string, concurrentWriters)
	for i := range dirs {
		dirs[i] = workDir
		if i%2 == 1 {
			dirs[i] = linked
		}
	}
	return dirs
}

// requireAllServers checks that every writer's servers and the user's keys survived.
func requireAllServers(t *testing.T, workDir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(workDir, ".gemini", "settings.json"))
	require.NoError(t, err)
	var file struct {
		UserSetting bool                       `json:"userSetting"` //nolint:tagliatelle // Gemini's settings.json uses camelCase
		MCPServers  map[string]json.RawMessage `json:"mcpServers"`  //nolint:tagliatelle // Gemini's settings.json uses camelCase
	}
	require.NoError(t, json.Unmarshal(data, &file))
	assert.True(t, file.UserSetting)
	assert.Contains(t, file.MCPServers, "user-server")
	var missing []string
	for i := range concurrentWriters {
		for j := range writesPerWriter {
			if name := fmt.Sprintf("perles-w%d-%d", i, j); file.MCPServers[name] == nil {
				missing = append(missing, name)
			}
		}
	}
	assert.Empty(t, missing, "servers lost to a concurrent writer")
	assert.Len(t, file.MCPServers, concurrentWriters*writesPerWriter+1)
}

// TestHelperProcessMCPWriter is not a test: run by
// TestSetupMCPConfig_ConcurrentProcesses, it is one writer process.
func TestHelperProcessMCPWriter(t *testing.T) {
	workDir := os.Getenv(writerDirEnv)
	if workDir == "" {
		t.Skip("helper process for TestSetupMCPConfig_ConcurrentProcesses")
	}
	writer, err := strconv.Atoi(os.Getenv(writerIDEnv))
	require.NoError(t, err)
	require.NoError(t, writeServers(workDir, writer))
}

func TestSetupMCPConfig_ConcurrentGoroutines(t *testing.T) {
	workDir := t.TempDir()
	writeUserSettings(t, workDir)
	dirs := writerDirs(t, workDir)

	var wg sync.WaitGroup
	errs := make([]error, concurrentWriters)
	for i := range concurrentWriters {
		wg.Go(func() { errs[i] = writeServers(dirs[i], i) })
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	requireAllServers(t, workDir)
}

// Separate processes matter: on some platforms a lock is per process, so
// goroutines alone would not show that processes exclude each other.
func TestSetupMCPConfig_ConcurrentProcesses(t *testing.T) {
	workDir := t.TempDir()
	writeUserSettings(t, workDir)
	dirs := writerDirs(t, workDir)

	cmds := make([]*exec.Cmd, concurrentWriters)
	outputs := make([]*bytes.Buffer, concurrentWriters)
	for i := range concurrentWriters {
		cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestHelperProcessMCPWriter$") //nolint:gosec // re-runs this test binary
		cmd.Env = append(os.Environ(), writerDirEnv+"="+dirs[i], writerIDEnv+"="+strconv.Itoa(i))
		outputs[i] = &bytes.Buffer{}
		cmd.Stdout, cmd.Stderr = outputs[i], outputs[i]
		require.NoError(t, cmd.Start())
		cmds[i] = cmd
	}
	for i, cmd := range cmds {
		require.NoError(t, cmd.Wait(), "writer %d: %s", i, outputs[i].String())
	}
	requireAllServers(t, workDir)
}

// writeUserSettings writes concurrentUserFile as workDir/.gemini/settings.json.
func writeUserSettings(t *testing.T, workDir string) {
	t.Helper()
	dir := filepath.Join(workDir, ".gemini")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(concurrentUserFile), 0o644))
}

func TestSetupMCPConfig_ReplacesAtomicallyKeepingModeAndSymlink(t *testing.T) {
	const cfg = `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`

	t.Run("keeps the mode and leaves no temp files", func(t *testing.T) {
		workDir := t.TempDir()
		writeUserSettings(t, workDir)
		path := filepath.Join(workDir, ".gemini", "settings.json")
		require.NoError(t, os.Chmod(path, 0o640))

		_, err := setupMCPConfig(Config{WorkDir: workDir, MCPConfig: cfg})
		require.NoError(t, err)

		entries, err := os.ReadDir(filepath.Dir(path))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "settings.json", entries[0].Name())
		if runtime.GOOS != "windows" {
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o640), info.Mode().Perm())
		}
	})

	t.Run("writes through a symlinked settings.json", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		workDir := t.TempDir()
		target := filepath.Join(t.TempDir(), "shared-settings.json")
		require.NoError(t, os.WriteFile(target, []byte(`{"keep": 1}`), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".gemini"), 0o755))
		link := filepath.Join(workDir, ".gemini", "settings.json")
		require.NoError(t, os.Symlink(target, link))

		_, err := setupMCPConfig(Config{WorkDir: workDir, MCPConfig: cfg})
		require.NoError(t, err)

		info, err := os.Lstat(link)
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&os.ModeSymlink, "the symlink must be kept")
		data, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"keep": 1`)
		assert.Contains(t, string(data), "perles-orchestrator")
	})
}

// A gemini process starting during a write must never read a partly written
// settings.json; readers don't take the lock, so only the atomic replace
// protects them.
func TestSetupMCPConfig_ReadersNeverSeeAPartialFile(t *testing.T) {
	workDir := t.TempDir()
	writeUserSettings(t, workDir)
	path := filepath.Join(workDir, ".gemini", "settings.json")

	done := make(chan struct{})
	readErr := make(chan error, 1)
	go func() {
		defer close(readErr)
		for {
			select {
			case <-done:
				return
			default:
			}
			data, err := os.ReadFile(path)
			if atomicfile.IsSharingError(err) {
				continue // Windows: refused while the rename is in progress, not a partial read
			}
			if err != nil {
				readErr <- err
				return
			}
			if !json.Valid(data) {
				readErr <- fmt.Errorf("read a partial file: %q", data)
				return
			}
		}
	}()

	err := writeServers(workDir, 0)
	close(done)
	require.NoError(t, err)
	require.NoError(t, <-readErr)
}
