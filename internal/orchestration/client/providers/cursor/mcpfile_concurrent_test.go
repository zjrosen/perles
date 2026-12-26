package cursor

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
)

// Concurrent writers each add writesPerWriter servers of their own.
const (
	concurrentWriters = 8
	writesPerWriter   = 20
)

// Environment of a re-executed test binary that runs one writer.
const (
	writerDirEnv = "PERLES_CURSOR_MCP_WRITER_DIR"
	writerIDEnv  = "PERLES_CURSOR_MCP_WRITER_ID"
)

// concurrentUserFile is the user's .cursor/mcp.json the writers merge into.
const concurrentUserFile = `{"userSetting": true, "mcpServers": {"user-server": {"command": "user"}}}`

// writeServers adds writer's servers to workDir/.cursor/mcp.json one at a time.
func writeServers(workDir string, writer int) error {
	for j := range writesPerWriter {
		cfg := fmt.Sprintf(`{"mcpServers":{"perles-w%d-%d":{"url":"http://localhost:9000/worker/%d"}}}`, writer, j, writer)
		if err := writeMCPConfigFile(workDir, cfg); err != nil {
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
	data, err := os.ReadFile(filepath.Join(workDir, ".cursor", "mcp.json"))
	require.NoError(t, err)
	var file struct {
		UserSetting bool                       `json:"userSetting"` //nolint:tagliatelle // Cursor's mcp.json uses camelCase
		MCPServers  map[string]json.RawMessage `json:"mcpServers"`  //nolint:tagliatelle // Cursor's mcp.json uses camelCase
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
// TestWriteMCPConfigFile_ConcurrentProcesses, it is one writer process.
func TestHelperProcessMCPWriter(t *testing.T) {
	workDir := os.Getenv(writerDirEnv)
	if workDir == "" {
		t.Skip("helper process for TestWriteMCPConfigFile_ConcurrentProcesses")
	}
	writer, err := strconv.Atoi(os.Getenv(writerIDEnv))
	require.NoError(t, err)
	require.NoError(t, writeServers(workDir, writer))
}

func TestWriteMCPConfigFile_ConcurrentGoroutines(t *testing.T) {
	workDir := t.TempDir()
	writeUserFile(t, workDir, concurrentUserFile)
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
func TestWriteMCPConfigFile_ConcurrentProcesses(t *testing.T) {
	workDir := t.TempDir()
	writeUserFile(t, workDir, concurrentUserFile)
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
