package gemini

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/internal/mcpfile"
)

// settingsFile is the settings file Gemini reads, in the work directory (workspace
// settings) and in the home directory (user settings).
const settingsFile = ".gemini/settings.json"

// mcpServerJSON is one server in Gemini's settings.json. Gemini reads "httpUrl" as
// streamable HTTP ("url" would be SSE).
type mcpServerJSON struct {
	HTTPURL string            `json:"httpUrl"` //nolint:tagliatelle // Gemini's settings.json uses camelCase
	Headers map[string]string `json:"headers,omitempty"`
}

// formatMCPServers renders servers as {"mcpServers":{"name":{"httpUrl":"..."}}}, which
// setupMCPConfig merges into .gemini/settings.json, or "" when there are none.
// Every worker shares that file, so each has its own entry (mcpfile.ServerName).
func formatMCPServers(servers []client.MCPServer) (string, error) {
	if len(servers) == 0 {
		return "", nil
	}
	byName := make(map[string]mcpServerJSON, len(servers))
	for _, s := range servers {
		name, err := mcpfile.ServerName(s)
		if err != nil {
			return "", fmt.Errorf("gemini: %w", err)
		}
		byName[name] = mcpServerJSON{HTTPURL: s.URL, Headers: s.Headers}
	}
	data, err := json.Marshal(struct {
		MCPServers map[string]mcpServerJSON `json:"mcpServers"` //nolint:tagliatelle // Gemini's settings.json uses camelCase
	}{byName})
	if err != nil {
		return "", fmt.Errorf("gemini: marshaling MCP config: %w", err)
	}
	return string(data), nil
}

// setupMCPConfig merges cfg.MCPConfig into .gemini/settings.json in the work directory
// (see mcpfile.Merge) and returns the servers the process may connect to. Without an
// MCPConfig it writes nothing and returns nil: no restriction.
func setupMCPConfig(cfg Config) ([]string, error) {
	if cfg.MCPConfig == "" {
		return nil, nil
	}
	if err := mcpfile.Merge(cfg.WorkDir, settingsFile, cfg.MCPConfig); err != nil {
		return nil, err
	}
	log.Debug(log.CatOrch, "Wrote MCP config to settings.json", "subsystem", "gemini", "workDir", cfg.WorkDir)
	return allowedMCPServers(cfg)
}

// mcpSettings is the part of a Gemini settings.json that decides which MCP servers load.
type mcpSettings struct {
	MCPServers map[string]json.RawMessage `json:"mcpServers"` //nolint:tagliatelle // Gemini's settings.json uses camelCase
	MCP        struct {
		Allowed  []string `json:"allowed"`
		Excluded []string `json:"excluded"`
	} `json:"mcp"`
}

// allowedMCPServers returns the servers for --allowed-mcp-server-names: the ones in
// cfg.MCPConfig and the user's own from the workspace and user settings. Gemini
// connects to every server in the shared settings.json, so without the flag a worker
// would also get the tools of the coordinator and of the other workers. The flag
// replaces Gemini's mcp.allowed and mcp.excluded settings, so they are applied here.
func allowedMCPServers(cfg Config) ([]string, error) {
	var own mcpSettings
	if err := json.Unmarshal([]byte(cfg.MCPConfig), &own); err != nil {
		return nil, fmt.Errorf("parsing MCP config: %w", err)
	}
	var user, allowed, excluded []string
	paths := []string{filepath.Join(cfg.WorkDir, filepath.FromSlash(settingsFile))}
	if home, err := geminiHome(); err == nil {
		paths = append(paths, filepath.Join(home, filepath.FromSlash(settingsFile)))
	}
	for _, path := range paths {
		var file mcpSettings
		data, err := os.ReadFile(path) //nolint:gosec // G304: Gemini's own settings files
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = json.Unmarshal(data, &file)
		}
		if err != nil {
			// Not fatal: Gemini accepts comments in its settings, perles doesn't.
			log.Warn(log.CatOrch, "can't read Gemini settings; their MCP servers won't be available to the agent",
				"subsystem", "gemini", "path", path, "error", err)
			continue
		}
		for name := range file.MCPServers {
			user = append(user, name)
		}
		allowed = append(allowed, file.MCP.Allowed...)
		excluded = append(excluded, file.MCP.Excluded...)
	}

	var names []string
	for name := range own.MCPServers {
		names = append(names, name)
	}
	for _, name := range user {
		if strings.HasPrefix(name, "perles-") || slices.Contains(excluded, name) ||
			(len(allowed) > 0 && !slices.Contains(allowed, name)) {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
