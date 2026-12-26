package cursor_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/charmbracelet/x/exp/golden"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/client/providers/cursor"
	"github.com/zjrosen/perles/internal/orchestration/mcp"
)

// These goldens pin the exact MCP config bytes a cursor process gets for each role:
// the bytes of {workDir}/.cursor/mcp.json (cursor-agent takes no MCP flag, only --approve-mcps).
// Every case builds its input with mcpInputFor and asserts only the final output, so a
// change to how the MCP config is produced must leave testdata/TestMCPGolden* unchanged.
// Regenerate with: go test ./internal/orchestration/client/providers/cursor/... -update

const (
	roleCoordinator = "coordinator"
	roleWorker      = "worker"
	roleObserver    = "observer"

	goldenPort     = 8467
	goldenWorkerID = "worker-7"
	// specialWorkerID holds characters that JSON escapes (", &, <, >), a space, a slash
	// and a non-ASCII letter.
	specialWorkerID = `worker-1 "q"&<x>/ü`
)

// mcpInputFor returns the client.Config a cursor process with role and processID gets
// from an MCP server on port. Only this helper knows how the MCP config is produced.
func mcpInputFor(t *testing.T, role string, port int, processID string) client.Config {
	t.Helper()
	var mcpConfig string
	switch role {
	case roleCoordinator:
		out, err := mcp.GenerateCoordinatorConfigCursor(port)
		require.NoError(t, err)
		mcpConfig = out
	case roleWorker:
		out, err := mcp.GenerateWorkerConfigCursor(port, processID)
		require.NoError(t, err)
		mcpConfig = out
	case roleObserver:
		out, err := mcp.GenerateObserverConfigCursor(port)
		require.NoError(t, err)
		mcpConfig = out
	default:
		t.Fatalf("unknown role %q", role)
	}
	return client.Config{
		WorkDir:   t.TempDir(),
		Prompt:    "golden prompt",
		MCPConfig: mcpConfig,
	}
}

// mcpOutput returns the bytes of {workDir}/.cursor/mcp.json (cursor-agent takes no MCP flag, only --approve-mcps).
func mcpOutput(t *testing.T, cfg client.Config) []byte {
	t.Helper()
	c := cursor.ConfigFromClient(cfg)
	// spawnProcess writes the file from these two fields before it starts cursor-agent.
	require.NoError(t, cursor.WriteMCPConfigFile(c.WorkDir, c.MCPConfig))
	require.Contains(t, cursor.BuildArgs(c), "--approve-mcps")
	data, err := os.ReadFile(filepath.Join(cfg.WorkDir, ".cursor", "mcp.json"))
	require.NoError(t, err)
	return data
}

func TestMCPGolden(t *testing.T) {
	cases := []struct {
		name      string
		role      string
		processID string
	}{
		{name: "coordinator", role: roleCoordinator, processID: "coordinator"},
		{name: "worker", role: roleWorker, processID: goldenWorkerID},
		{name: "observer", role: roleObserver, processID: "observer"},
		{name: "worker_special_id", role: roleWorker, processID: specialWorkerID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			golden.RequireEqual(t, mcpOutput(t, mcpInputFor(t, tc.role, goldenPort, tc.processID)))
		})
	}
}

// TestMCPGolden_MergePreservesUserSettings pins the merge into an existing .cursor/mcp.json.
// Today the merge keeps every user mcpServers entry, replaces a stale perles entry of the
// same name, and drops top-level keys other than mcpServers.
func TestMCPGolden_MergePreservesUserSettings(t *testing.T) {
	cfg := mcpInputFor(t, roleWorker, goldenPort, goldenWorkerID)
	dir := filepath.Join(cfg.WorkDir, ".cursor")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(userFile), 0o600))

	golden.RequireEqual(t, mcpOutput(t, cfg))
}

// userFile is a .cursor/mcp.json that already holds user settings.
const userFile = `{
  "mcpServers": {
    "user-server": {"command": "npx", "args": ["-y", "user-mcp"], "env": {"TOKEN": "x"}},
    "perles-worker-7": {"url": "http://localhost:1/stale"}
  },
  "userSetting": true
}`
