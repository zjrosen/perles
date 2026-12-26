package codex

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func TestFormatMCPServers_EmptyMeansNoMCPFlag(t *testing.T) {
	cfg := configFromClient(client.Config{Prompt: "p", SessionID: "s"})
	require.Nil(t, cfg.MCPConfig)
	require.NotContains(t, buildArgs(cfg, false), "-c")
	require.NotContains(t, buildArgs(cfg, true), "-c")
}

func TestFormatMCPServers_OneFlagPerServerWithHeaders(t *testing.T) {
	cfg := configFromClient(client.Config{MCPServers: []client.MCPServer{
		{Name: "a", URL: "http://localhost:1/a"},
		{Name: "b", URL: "http://localhost:1/b", Headers: map[string]string{"Y": "2", "X": "1"}},
	}})
	require.Equal(t, []string{
		`mcp_servers.a={url="http://localhost:1/a"}`,
		`mcp_servers.b={url="http://localhost:1/b",http_headers={"X"="1","Y"="2"}}`,
	}, cfg.MCPConfig)
	require.Equal(t, []string{"exec", "--json", "-m", "gpt-6-sol", "-c", cfg.MCPConfig[0], "-c", cfg.MCPConfig[1]}, buildArgs(cfg, false))
}
