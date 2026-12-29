package cursor

import (
	"encoding/json"
	"fmt"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/internal/mcpfile"
)

// mcpConfigFile is the file in the work directory cursor-agent reads its MCP servers from.
const mcpConfigFile = ".cursor/mcp.json"

// mcpServerJSON is one server in .cursor/mcp.json. Cursor takes no "type" field.
type mcpServerJSON struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// formatMCPServers renders servers as {"mcpServers":{"name":{"url":"..."}}}, which
// writeMCPConfigFile merges into .cursor/mcp.json, or "" when there are none.
// Every worker shares that file, so each has its own entry (mcpfile.ServerName).
func formatMCPServers(servers []client.MCPServer) (string, error) {
	if len(servers) == 0 {
		return "", nil
	}
	byName := make(map[string]mcpServerJSON, len(servers))
	for _, s := range servers {
		name, err := mcpfile.ServerName(s)
		if err != nil {
			return "", fmt.Errorf("cursor: %w", err)
		}
		byName[name] = mcpServerJSON{URL: s.URL, Headers: s.Headers}
	}
	data, err := json.Marshal(struct {
		MCPServers map[string]mcpServerJSON `json:"mcpServers"` //nolint:tagliatelle // Cursor's mcp.json uses camelCase
	}{byName})
	if err != nil {
		return "", fmt.Errorf("cursor: marshaling MCP config: %w", err)
	}
	return string(data), nil
}

// writeMCPConfigFile merges mcpConfigJSON into .cursor/mcp.json in workDir.
func writeMCPConfigFile(workDir, mcpConfigJSON string) error {
	return mcpfile.Merge(workDir, mcpConfigFile, mcpConfigJSON)
}
