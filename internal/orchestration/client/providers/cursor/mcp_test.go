package cursor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func TestFormatMCPServers_EmptyMeansNoMCPFile(t *testing.T) {
	dir := t.TempDir()
	cfg, err := configFromClient(client.Config{WorkDir: dir, Prompt: "p"})
	require.NoError(t, err)
	require.Empty(t, cfg.MCPConfig)
	require.NotContains(t, buildArgs(cfg), "--approve-mcps")
	require.NoError(t, writeMCPConfigFile(cfg.WorkDir, cfg.MCPConfig))
	_, err = os.Stat(filepath.Join(dir, ".cursor"))
	require.True(t, os.IsNotExist(err), ".cursor must not be created without MCP servers")
}

func TestFormatMCPServers_WorkerNamedByIDAndHeaders(t *testing.T) {
	got, err := formatMCPServers([]client.MCPServer{
		{Name: "perles-worker", URL: "http://localhost:1/worker/worker-2"},
		{Name: "perles-orchestrator", URL: "http://localhost:1/mcp", Headers: map[string]string{"X-Token": "t"}},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{"perles-worker-2":{"url":"http://localhost:1/worker/worker-2"},
		"perles-orchestrator":{"url":"http://localhost:1/mcp","headers":{"X-Token":"t"}}}}`, got)
}

func TestFormatMCPServers_WorkerIDTakenVerbatim(t *testing.T) {
	got, err := formatMCPServers([]client.MCPServer{
		{Name: client.WorkerServerName, URL: "http://localhost:1/worker/w 1%20?x#y/z"},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{"perles-w 1%20?x#y/z":{"url":"http://localhost:1/worker/w 1%20?x#y/z"}}}`, got)
}

func TestFormatMCPServers_OnlyTheWorkerServerIsRenamed(t *testing.T) {
	got, err := formatMCPServers([]client.MCPServer{{Name: "other", URL: "http://localhost:1/worker/x"}})
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{"other":{"url":"http://localhost:1/worker/x"}}}`, got)
}

func TestFormatMCPServers_WorkerURLWithoutWorkerPath(t *testing.T) {
	for _, u := range []string{"http://localhost:1/mcp", "http://localhost:1/worker/", "no-scheme/worker/x"} {
		_, err := formatMCPServers([]client.MCPServer{{Name: client.WorkerServerName, URL: u}})
		require.ErrorContains(t, err, "has no /worker/ID path", u)
	}
}
