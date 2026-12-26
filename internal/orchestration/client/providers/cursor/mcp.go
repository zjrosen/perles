package cursor

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// workerPathPrefix starts the path of a worker endpoint (http://localhost:PORT/worker/ID).
const workerPathPrefix = "/worker/"

// mcpServerJSON is one server in .cursor/mcp.json. Cursor takes no "type" field.
type mcpServerJSON struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// formatMCPServers renders servers as {"mcpServers":{"name":{"url":"..."}}}, which
// writeMCPConfigFile merges into .cursor/mcp.json, or "" when there are none.
// Every worker shares that file, so the worker server is named perles-ID after the
// worker ID in its URL path instead of by its server name.
func formatMCPServers(servers []client.MCPServer) (string, error) {
	if len(servers) == 0 {
		return "", nil
	}
	byName := make(map[string]mcpServerJSON, len(servers))
	for _, s := range servers {
		name := s.Name
		if s.Name == client.WorkerServerName {
			workerID, err := workerIDFromURL(s.URL)
			if err != nil {
				return "", err
			}
			name = "perles-" + workerID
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

// workerIDFromURL returns the worker ID from a worker endpoint URL
// (scheme://host/worker/ID). Everything after /worker/ is the ID, byte for byte, as
// ServersForRole inserted it: URL parsing would unescape or split an ID holding %, ? or #.
func workerIDFromURL(rawURL string) (string, error) {
	_, rest, ok := strings.Cut(rawURL, "://")
	if ok {
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			if workerID, ok := strings.CutPrefix(rest[i:], workerPathPrefix); ok && workerID != "" {
				return workerID, nil
			}
		}
	}
	return "", fmt.Errorf("cursor: worker MCP server URL %q has no %sID path", rawURL, workerPathPrefix)
}
