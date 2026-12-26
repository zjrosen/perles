package gemini

import (
	"encoding/json"
	"fmt"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// mcpServerJSON is one server in Gemini's settings.json. Gemini reads "httpUrl" as
// streamable HTTP ("url" would be SSE).
type mcpServerJSON struct {
	HTTPURL string            `json:"httpUrl"` //nolint:tagliatelle // Gemini's settings.json uses camelCase
	Headers map[string]string `json:"headers,omitempty"`
}

// formatMCPServers renders servers as {"mcpServers":{"name":{"httpUrl":"..."}}}, which
// setupMCPConfig merges into .gemini/settings.json, or "" when there are none.
func formatMCPServers(servers []client.MCPServer) (string, error) {
	if len(servers) == 0 {
		return "", nil
	}
	byName := make(map[string]mcpServerJSON, len(servers))
	for _, s := range servers {
		byName[s.Name] = mcpServerJSON{HTTPURL: s.URL, Headers: s.Headers}
	}
	data, err := json.Marshal(struct {
		MCPServers map[string]mcpServerJSON `json:"mcpServers"` //nolint:tagliatelle // Gemini's settings.json uses camelCase
	}{byName})
	if err != nil {
		return "", fmt.Errorf("gemini: marshaling MCP config: %w", err)
	}
	return string(data), nil
}
