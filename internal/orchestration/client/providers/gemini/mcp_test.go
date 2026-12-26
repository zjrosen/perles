package gemini

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func TestFormatMCPServers_EmptyMeansNoSettingsFile(t *testing.T) {
	dir := t.TempDir()
	cfg, err := configFromClient(client.Config{WorkDir: dir, Prompt: "p"})
	require.NoError(t, err)
	require.Empty(t, cfg.MCPConfig)
	require.NoError(t, setupMCPConfig(cfg))
	_, err = os.Stat(filepath.Join(dir, ".gemini"))
	require.True(t, os.IsNotExist(err), ".gemini must not be created without MCP servers")
}

func TestFormatMCPServers_MultipleServersWithHeaders(t *testing.T) {
	got, err := formatMCPServers([]client.MCPServer{
		{Name: "b", URL: "http://localhost:1/b", Headers: map[string]string{"X-Token": "t"}},
		{Name: "a", URL: "http://localhost:1/a"},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{"a":{"httpUrl":"http://localhost:1/a"},
		"b":{"httpUrl":"http://localhost:1/b","headers":{"X-Token":"t"}}}}`, got)
}
