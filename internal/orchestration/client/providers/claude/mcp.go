package claude

import (
	"encoding/json"
	"fmt"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// mcpServerJSON is one server in Claude's --mcp-config JSON.
type mcpServerJSON struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// formatMCPServers renders servers as the --mcp-config value
// {"mcpServers":{"name":{"type":"http","url":"..."}}}, or "" when there are none.
func formatMCPServers(servers []client.MCPServer) (string, error) {
	if len(servers) == 0 {
		return "", nil
	}
	byName := make(map[string]mcpServerJSON, len(servers))
	for _, s := range servers {
		byName[s.Name] = mcpServerJSON{Type: "http", URL: s.URL, Headers: s.Headers}
	}
	data, err := json.Marshal(struct {
		MCPServers map[string]mcpServerJSON `json:"mcpServers"` //nolint:tagliatelle // Claude's MCP config uses camelCase
	}{byName})
	if err != nil {
		return "", fmt.Errorf("claude: marshaling MCP config: %w", err)
	}
	return string(data), nil
}
