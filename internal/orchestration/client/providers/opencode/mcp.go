package opencode

import (
	"encoding/json"
	"fmt"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// mcpServerJSON is one remote server in OpenCode's config.
type mcpServerJSON struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// mcpConfigJSON is the OPENCODE_CONFIG_CONTENT document: the MCP servers plus a
// permission override that auto-approves everything, so a headless run never blocks on
// an interactive prompt.
type mcpConfigJSON struct {
	MCP        map[string]mcpServerJSON     `json:"mcp"`
	Permission map[string]map[string]string `json:"permission"`
}

// formatMCPServers renders servers as the OPENCODE_CONFIG_CONTENT value
// {"mcp":{"name":{"type":"remote","url":"..."}},"permission":{"*":{"*":"allow"}}},
// or "" when there are none.
func formatMCPServers(servers []client.MCPServer) (string, error) {
	if len(servers) == 0 {
		return "", nil
	}
	cfg := mcpConfigJSON{
		MCP:        make(map[string]mcpServerJSON, len(servers)),
		Permission: map[string]map[string]string{"*": {"*": "allow"}},
	}
	for _, s := range servers {
		cfg.MCP[s.Name] = mcpServerJSON{Type: "remote", URL: s.URL, Headers: s.Headers}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("opencode: marshaling MCP config: %w", err)
	}
	return string(data), nil
}
