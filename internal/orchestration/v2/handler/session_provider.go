package handler

import (
	"fmt"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/mcp"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// ProcessRegistrySessionProvider implements the SessionProvider interface
// using the process.ProcessRegistry to look up process session information.
// Supports coordinator, worker, and observer processes.
type ProcessRegistrySessionProvider struct {
	registry *process.ProcessRegistry
	workDir  string
	port     int
	noMCP    bool
}

// NewProcessRegistrySessionProvider creates a new ProcessRegistrySessionProvider.
//
// Parameters:
//   - registry: ProcessRegistry for looking up process sessions
//   - workDir: Working directory for processes
//   - port: MCP server port for process connections
func NewProcessRegistrySessionProvider(
	registry *process.ProcessRegistry,
	workDir string,
	port int,
) *ProcessRegistrySessionProvider {
	return &ProcessRegistrySessionProvider{
		registry: registry,
		workDir:  workDir,
		port:     port,
	}
}

// NewNoMCPSessionProvider creates a ProcessRegistrySessionProvider for processes that have no
// MCP server (the chat panel): ProcessMCPServers returns none.
func NewNoMCPSessionProvider(registry *process.ProcessRegistry, workDir string) *ProcessRegistrySessionProvider {
	return &ProcessRegistrySessionProvider{registry: registry, workDir: workDir, noMCP: true}
}

// GetProcessSessionID returns the session ID for a process (coordinator or worker) from the registry.
// Returns an error if the process doesn't exist in the registry.
func (p *ProcessRegistrySessionProvider) GetProcessSessionID(processID string) (string, error) {
	if processID == "" {
		return "", fmt.Errorf("process ID cannot be empty")
	}

	proc := p.registry.Get(processID)
	if proc == nil {
		return "", fmt.Errorf("process %s not found in registry", processID)
	}
	return proc.SessionID(), nil
}

// GetProcessClientType returns the client recorded on the process (the client its session
// belongs to), or "" when none was recorded and the role's configured client applies.
func (p *ProcessRegistrySessionProvider) GetProcessClientType(processID string) (client.ClientType, error) {
	proc := p.registry.Get(processID)
	if proc == nil {
		return "", fmt.Errorf("process %s not found in registry", processID)
	}
	return proc.ClientType(), nil
}

// IsFreshSession reports whether the process was restored without a resumable session, so
// its next delivery starts a new session.
func (p *ProcessRegistrySessionProvider) IsFreshSession(processID string) bool {
	proc := p.registry.Get(processID)
	return proc != nil && proc.FreshSession()
}

// ProcessMCPServers returns the MCP servers for a process: the coordinator's, the
// observer's, or a worker's with its ID. The provider that spawns the process renders them
// in its own format, so a resumed process gets the format of the client it is resumed with.
func (p *ProcessRegistrySessionProvider) ProcessMCPServers(processID string) ([]client.MCPServer, error) {
	if p.noMCP {
		return nil, nil
	}
	return mcp.ServersForRole(roleForProcessID(processID), p.port, processID)
}

// roleForProcessID maps a process ID to its role: the coordinator and observer have fixed
// IDs, and every other process is a worker.
func roleForProcessID(processID string) repository.ProcessRole {
	switch processID {
	case repository.CoordinatorID:
		return repository.RoleCoordinator
	case repository.ObserverID:
		return repository.RoleObserver
	default:
		return repository.RoleWorker
	}
}

// GetWorkDir returns the working directory for processes.
func (p *ProcessRegistrySessionProvider) GetWorkDir() string {
	return p.workDir
}
