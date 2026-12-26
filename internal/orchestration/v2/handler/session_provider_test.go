package handler

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

func TestProcessRegistrySessionProvider_New(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, "/work/dir", 8765)

	require.NotNil(t, provider)
}

func TestProcessRegistrySessionProvider_GetProcessSessionID(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, "/work/dir", 8765)

	// Create a mock headless process and wrap it in a Process
	mockProc := newMockHeadlessProcess("session-ref")
	proc := process.New("worker-1", repository.RoleWorker, mockProc, nil, nil)
	registry.Register(proc)

	// Simulate receiving init event that would set session ID
	// Since Process.sessionID is private, we'll test the GetProcessSessionID behavior
	// When no session ID is set, it returns an empty string
	sessionID, err := provider.GetProcessSessionID("worker-1")
	require.NoError(t, err)
	require.Empty(t, sessionID) // SessionID not set yet
}

func TestProcessRegistrySessionProvider_GetProcessSessionID_NotFound(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, "/work/dir", 8765)

	sessionID, err := provider.GetProcessSessionID("nonexistent")
	require.Error(t, err)
	require.Contains(t, err.Error(), "process nonexistent not found")
	require.Empty(t, sessionID)
}

func TestProcessRegistrySessionProvider_GetProcessSessionID_EmptyID(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, "/work/dir", 8765)

	sessionID, err := provider.GetProcessSessionID("")
	require.Error(t, err)
	require.Contains(t, err.Error(), "process ID cannot be empty")
	require.Empty(t, sessionID)
}

func TestProcessRegistrySessionProvider_ProcessMCPServers(t *testing.T) {
	provider := NewProcessRegistrySessionProvider(process.NewProcessRegistry(), "/work/dir", 9999)

	tests := []struct {
		processID string
		want      client.MCPServer
	}{
		{repository.CoordinatorID, client.MCPServer{Name: "perles-orchestrator", URL: "http://localhost:9999/mcp"}},
		{repository.ObserverID, client.MCPServer{Name: "perles-observer", URL: "http://localhost:9999/observer"}},
		{"worker-2", client.MCPServer{Name: "perles-worker", URL: "http://localhost:9999/worker/worker-2"}},
	}
	for _, tt := range tests {
		t.Run(tt.processID, func(t *testing.T) {
			servers, err := provider.ProcessMCPServers(tt.processID)
			require.NoError(t, err)
			require.Equal(t, []client.MCPServer{tt.want}, servers)
		})
	}
}

func TestProcessRegistrySessionProvider_ProcessMCPServers_InvalidPort(t *testing.T) {
	provider := NewProcessRegistrySessionProvider(process.NewProcessRegistry(), "/work/dir", 0)

	servers, err := provider.ProcessMCPServers("worker-1")
	require.ErrorContains(t, err, "invalid MCP server port 0")
	require.Nil(t, servers)
}

func TestProcessRegistrySessionProvider_GetWorkDir(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, "/my/work/dir", 8765)

	require.Equal(t, "/my/work/dir", provider.GetWorkDir())
}

func TestProcessRegistrySessionProvider_GetWorkDir_Empty(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, "", 8765)

	require.Equal(t, "", provider.GetWorkDir())
}

// Verify ProcessRegistrySessionProvider implements SessionProvider interface
// by checking it has all the required methods via a local interface definition.
func TestProcessRegistrySessionProvider_ImplementsSessionProvider(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, "/work", 8765)

	// Define a local interface matching the integration.SessionProvider
	type SessionProvider interface {
		GetProcessSessionID(processID string) (string, error)
		ProcessMCPServers(processID string) ([]client.MCPServer, error)
		GetWorkDir() string
	}

	var _ SessionProvider = provider

	// If the above compiles, the interface is implemented
}

func TestProcessRegistrySessionProvider_SessionCorrectlyWrapsProcess(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, "/project", 8765)

	// Create and register a process
	mockProc := newMockHeadlessProcess("session-ref")
	proc := process.New("worker-session-test", repository.RoleWorker, mockProc, nil, nil)
	registry.Register(proc)

	// The process is in the registry, so GetProcessSessionID should work
	sessionID, err := provider.GetProcessSessionID("worker-session-test")
	require.NoError(t, err)
	// Session ID is empty initially (would be set by init event)
	require.Empty(t, sessionID)

	// MCP servers should work regardless of session ID
	servers, err := provider.ProcessMCPServers("worker-session-test")
	require.NoError(t, err)
	require.Equal(t, []client.MCPServer{{Name: "perles-worker", URL: "http://localhost:8765/worker/worker-session-test"}}, servers)

	// Work dir should be consistent
	require.Equal(t, "/project", provider.GetWorkDir())
}

func TestNoMCPSessionProvider_ProcessMCPServers(t *testing.T) {
	registry := process.NewProcessRegistry()
	registry.Register(process.New("chat-panel", repository.RoleWorker, newMockHeadlessProcess("s"), nil, nil))
	provider := NewNoMCPSessionProvider(registry, "/work/dir")

	for _, id := range []string{repository.CoordinatorID, repository.ObserverID, "chat-panel"} {
		servers, err := provider.ProcessMCPServers(id)
		require.NoError(t, err, id)
		require.Nil(t, servers, id)
	}
	require.Equal(t, "/work/dir", provider.GetWorkDir())
	_, err := provider.GetProcessSessionID("chat-panel")
	require.NoError(t, err)
}
