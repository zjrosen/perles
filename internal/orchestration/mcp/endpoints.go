package mcp

import (
	"errors"
	"fmt"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
)

// ServersForRole returns the MCP servers a process with role and processID connects to on
// the perles HTTP MCP server listening on localhost:port. Each provider renders them in its
// own format. It fails for a port <= 0, an unknown role, or a worker without a process ID.
func ServersForRole(role events.ProcessRole, port int, processID string) ([]client.MCPServer, error) {
	if port <= 0 {
		return nil, fmt.Errorf("invalid MCP server port %d", port)
	}
	base := fmt.Sprintf("http://localhost:%d", port)
	switch role {
	case events.RoleCoordinator:
		return []client.MCPServer{{Name: client.CoordinatorServerName, URL: base + "/mcp"}}, nil
	case events.RoleWorker:
		if processID == "" {
			return nil, errors.New("worker MCP server needs a process ID")
		}
		return []client.MCPServer{{Name: client.WorkerServerName, URL: base + "/worker/" + processID}}, nil
	case events.RoleObserver:
		return []client.MCPServer{{Name: client.ObserverServerName, URL: base + "/observer"}}, nil
	default:
		return nil, fmt.Errorf("unknown process role %q", role)
	}
}
