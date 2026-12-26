package opencode

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func TestFormatMCPServers_EmptyMeansNoConfigEnv(t *testing.T) {
	cfg, err := configFromClient(client.Config{Prompt: "p"})
	require.NoError(t, err)
	require.Empty(t, cfg.MCPConfig)
	for _, kv := range buildEnv(cfg) {
		require.False(t, strings.HasPrefix(kv, "OPENCODE_CONFIG_CONTENT="), kv)
	}
}

func TestFormatMCPServers_MultipleServersWithHeaders(t *testing.T) {
	got, err := formatMCPServers([]client.MCPServer{
		{Name: "b", URL: "http://localhost:1/b", Headers: map[string]string{"X-Token": "t"}},
		{Name: "a", URL: "http://localhost:1/a"},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"mcp":{"a":{"type":"remote","url":"http://localhost:1/a"},
		"b":{"type":"remote","url":"http://localhost:1/b","headers":{"X-Token":"t"}}},
		"permission":{"*":{"*":"allow"}}}`, got)
}
