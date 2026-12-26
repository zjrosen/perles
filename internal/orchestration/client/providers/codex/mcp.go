package codex

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// formatMCPServers renders each server as one -c value in TOML syntax:
// mcp_servers.NAME={url="URL"}, plus http_headers={"K"="V"} when it has headers.
// Values are inserted unescaped (perles-5td). It returns nil when there are no servers.
func formatMCPServers(servers []client.MCPServer) []string {
	var values []string
	for _, s := range servers {
		v := fmt.Sprintf(`mcp_servers.%s={url="%s"`, s.Name, s.URL)
		if len(s.Headers) > 0 {
			pairs := make([]string, 0, len(s.Headers))
			for _, k := range slices.Sorted(maps.Keys(s.Headers)) {
				pairs = append(pairs, fmt.Sprintf(`"%s"="%s"`, k, s.Headers[k]))
			}
			v += `,http_headers={` + strings.Join(pairs, ",") + `}`
		}
		values = append(values, v+"}")
	}
	return values
}
