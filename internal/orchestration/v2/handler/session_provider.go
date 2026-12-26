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
// Supports coordinator, worker, and observer processes with different clients.
type ProcessRegistrySessionProvider struct {
	registry          *process.ProcessRegistry
	coordinatorClient client.HeadlessClient
	workerClient      client.HeadlessClient
	observerClient    client.HeadlessClient
	workDir           string
	port              int
}

// NewProcessRegistrySessionProvider creates a new ProcessRegistrySessionProvider.
//
// Parameters:
//   - registry: ProcessRegistry for looking up process sessions
//   - coordinatorClient: HeadlessClient for coordinator MCP config format
//   - workerClient: HeadlessClient for worker MCP config format
//   - observerClient: HeadlessClient for observer MCP config format (falls back to workerClient if nil)
//   - workDir: Working directory for processes
//   - port: MCP server port for process connections
func NewProcessRegistrySessionProvider(
	registry *process.ProcessRegistry,
	coordinatorClient client.HeadlessClient,
	workerClient client.HeadlessClient,
	observerClient client.HeadlessClient,
	workDir string,
	port int,
) *ProcessRegistrySessionProvider {
	// Fall back to worker client if observer client not provided
	if observerClient == nil {
		observerClient = workerClient
	}
	return &ProcessRegistrySessionProvider{
		registry:          registry,
		coordinatorClient: coordinatorClient,
		workerClient:      workerClient,
		observerClient:    observerClient,
		workDir:           workDir,
		port:              port,
	}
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

// GenerateProcessMCPConfig generates the appropriate MCP config JSON based on process role and client type.
// For coordinator, generates coordinator MCP config.
// For observer, generates observer MCP config.
// For workers, generates worker MCP config with their ID.
// The format follows the client recorded on the process when there is one (a resumed
// process keeps its spawn client), else the role's configured client.
func (p *ProcessRegistrySessionProvider) GenerateProcessMCPConfig(processID string) (string, error) {
	// Check if this is the coordinator
	if processID == repository.CoordinatorID {
		return coordinatorMCPConfig(p.processClientType(processID, p.coordinatorClient), p.port)
	}
	// Check if this is the observer
	if processID == repository.ObserverID {
		return observerMCPConfig(p.processClientType(processID, p.observerClient), p.port)
	}
	return workerMCPConfig(p.processClientType(processID, p.workerClient), p.port, processID)
}

// processClientType is the client type recorded on the process, else roleClient's type
// ("" when roleClient is nil too, which selects the plain HTTP format).
func (p *ProcessRegistrySessionProvider) processClientType(processID string, roleClient client.HeadlessClient) client.ClientType {
	if proc := p.registry.Get(processID); proc != nil {
		if ct := proc.ClientType(); ct != "" {
			return ct
		}
	}
	return client.TypeOf(roleClient)
}

// coordinatorMCPConfig generates the coordinator MCP config in clientType's format.
func coordinatorMCPConfig(clientType client.ClientType, port int) (string, error) {
	switch clientType {
	case client.ClientAmp:
		return mcp.GenerateCoordinatorConfigAmp(port)
	case client.ClientCodex:
		return mcp.GenerateCoordinatorConfigCodex(port), nil
	case client.ClientCursor:
		return mcp.GenerateCoordinatorConfigCursor(port)
	case client.ClientGemini:
		return mcp.GenerateCoordinatorConfigGemini(port)
	case client.ClientOpenCode:
		return mcp.GenerateCoordinatorConfigOpenCode(port)
	default:
		return mcp.GenerateCoordinatorConfigHTTP(port)
	}
}

// workerMCPConfig generates a worker's MCP config in clientType's format.
func workerMCPConfig(clientType client.ClientType, port int, workerID string) (string, error) {
	switch clientType {
	case client.ClientAmp:
		return mcp.GenerateWorkerConfigAmp(port, workerID)
	case client.ClientCodex:
		return mcp.GenerateWorkerConfigCodex(port, workerID), nil
	case client.ClientCursor:
		return mcp.GenerateWorkerConfigCursor(port, workerID)
	case client.ClientGemini:
		return mcp.GenerateWorkerConfigGemini(port, workerID)
	case client.ClientOpenCode:
		return mcp.GenerateWorkerConfigOpenCode(port, workerID)
	default:
		return mcp.GenerateWorkerConfigHTTP(port, workerID)
	}
}

// observerMCPConfig generates the observer MCP config in clientType's format.
func observerMCPConfig(clientType client.ClientType, port int) (string, error) {
	switch clientType {
	case client.ClientAmp:
		return mcp.GenerateObserverConfigAmp(port)
	case client.ClientCodex:
		return mcp.GenerateObserverConfigCodex(port), nil
	case client.ClientCursor:
		return mcp.GenerateObserverConfigCursor(port)
	case client.ClientGemini:
		return mcp.GenerateObserverConfigGemini(port)
	case client.ClientOpenCode:
		return mcp.GenerateObserverConfigOpenCode(port)
	default:
		return mcp.GenerateObserverConfigHTTP(port)
	}
}

// GetWorkDir returns the working directory for processes.
func (p *ProcessRegistrySessionProvider) GetWorkDir() string {
	return p.workDir
}
