package codex

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// formatMCPServers renders each server as one -c value:
// mcp_servers.NAME={url="URL"}, plus http_headers={"K"="V"} when it has headers.
//
// Codex splits a -c argument at its first '=', splits the key on '.' into a config path
// (no TOML key quoting), and parses the value as TOML (falling back to a plain string
// when that fails). So NAME must be a bare key that holds no '.', '=' or quote, and the
// URL and header keys and values are written as TOML basic strings (tomlString).
// It returns nil when there are no servers.
func formatMCPServers(servers []client.MCPServer) ([]string, error) {
	var values []string
	for _, s := range servers {
		if !isBareKey(s.Name) {
			return nil, fmt.Errorf("codex MCP server name %q: must be non-empty and contain only A-Z, a-z, 0-9, '_' or '-'", s.Name)
		}
		v := "mcp_servers." + s.Name + "={url=" + tomlString(s.URL)
		if len(s.Headers) > 0 {
			pairs := make([]string, 0, len(s.Headers))
			for _, k := range slices.Sorted(maps.Keys(s.Headers)) {
				pairs = append(pairs, tomlString(k)+"="+tomlString(s.Headers[k]))
			}
			v += ",http_headers={" + strings.Join(pairs, ",") + "}"
		}
		values = append(values, v+"}")
	}
	return values, nil
}

// isBareKey reports whether s is a non-empty TOML bare key (A-Za-z0-9_-).
func isBareKey(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// tomlString returns s as a quoted TOML basic string. It escapes '"', '\' and every
// control character (U+0000-U+001F, U+007F) as TOML requires; other characters,
// non-ASCII included, are written as-is. Invalid UTF-8 becomes U+FFFD, since a TOML
// document must be valid UTF-8.
func tomlString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r) // utf8.RuneError for invalid bytes writes U+FFFD
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
