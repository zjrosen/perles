package amp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func TestFormatMCPServers_EmptyMeansNoMCPFlag(t *testing.T) {
	cfg, err := configFromClient(client.Config{Prompt: "p"})
	require.NoError(t, err)
	require.Empty(t, cfg.MCPConfig)
	require.NotContains(t, buildArgs(cfg, false), "--mcp-config")
}

func TestFormatMCPServers_MultipleServersWithHeaders(t *testing.T) {
	got, err := formatMCPServers([]client.MCPServer{
		{Name: "b", URL: "http://localhost:1/b", Headers: map[string]string{"X-Token": "t"}},
		{Name: "a", URL: "http://localhost:1/a"},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"a":{"url":"http://localhost:1/a"},
		"b":{"url":"http://localhost:1/b","headers":{"X-Token":"t"}}}`, got)
}
