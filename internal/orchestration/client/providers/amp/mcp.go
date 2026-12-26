package amp

import (
	"encoding/json"
	"fmt"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// mcpServerJSON is one server in Amp's --mcp-config JSON.
type mcpServerJSON struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// formatMCPServers renders servers as the --mcp-config value, a bare map without the
// mcpServers wrapper: {"name":{"url":"..."}}, or "" when there are none.
func formatMCPServers(servers []client.MCPServer) (string, error) {
	if len(servers) == 0 {
		return "", nil
	}
	byName := make(map[string]mcpServerJSON, len(servers))
	for _, s := range servers {
		byName[s.Name] = mcpServerJSON{URL: s.URL, Headers: s.Headers}
	}
	data, err := json.Marshal(byName)
	if err != nil {
		return "", fmt.Errorf("amp: marshaling MCP config: %w", err)
	}
	return string(data), nil
}
