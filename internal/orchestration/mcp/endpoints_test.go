package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
)

func TestServersForRole(t *testing.T) {
	tests := []struct {
		name      string
		role      events.ProcessRole
		processID string
		want      client.MCPServer
	}{
		{"coordinator", events.RoleCoordinator, "coordinator",
			client.MCPServer{Name: "perles-orchestrator", URL: "http://localhost:8765/mcp"}},
		{"coordinator ignores process ID", events.RoleCoordinator, "",
			client.MCPServer{Name: "perles-orchestrator", URL: "http://localhost:8765/mcp"}},
		{"worker", events.RoleWorker, "worker-3",
			client.MCPServer{Name: "perles-worker", URL: "http://localhost:8765/worker/worker-3"}},
		{"worker ID is inserted as-is", events.RoleWorker, `w "q"&/ü`,
			client.MCPServer{Name: "perles-worker", URL: `http://localhost:8765/worker/w "q"&/ü`}},
		{"observer", events.RoleObserver, "observer",
			client.MCPServer{Name: "perles-observer", URL: "http://localhost:8765/observer"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ServersForRole(tt.role, 8765, tt.processID)
			require.NoError(t, err)
			require.Equal(t, []client.MCPServer{tt.want}, got)
			require.Nil(t, got[0].Headers)
		})
	}
}

func TestServersForRole_Errors(t *testing.T) {
	tests := []struct {
		name      string
		role      events.ProcessRole
		port      int
		processID string
		wantErr   string
	}{
		{"port 0", events.RoleCoordinator, 0, "coordinator", "invalid MCP server port 0"},
		{"negative port", events.RoleObserver, -1, "observer", "invalid MCP server port -1"},
		{"unknown role", events.ProcessRole("bogus"), 8765, "x", `unknown process role "bogus"`},
		{"empty role", events.ProcessRole(""), 8765, "x", `unknown process role ""`},
		{"worker without process ID", events.RoleWorker, 8765, "", "worker MCP server needs a process ID"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ServersForRole(tt.role, tt.port, tt.processID)
			require.EqualError(t, err, tt.wantErr)
			require.Nil(t, got)
		})
	}
}
