// Package integration provides implementations that bridge v2 handlers
// to actual system components (worker sessions, BD CLI).
package integration

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// Compile-time check that ProcessSessionDeliverer implements MessageDeliverer.
var _ handler.MessageDeliverer = (*ProcessSessionDeliverer)(nil)

// DefaultDeliveryTimeout is the default timeout for message delivery.
// This prevents blocking the FIFO processor on slow session resume operations.
const DefaultDeliveryTimeout = 3 * time.Second

// SessionProvider provides access to process session information and MCP config generation.
// This abstracts the session-related functionality for both coordinator and workers.
type SessionProvider interface {
	// GetProcessSessionID returns the session ID for a process (coordinator or worker).
	// Returns an error if the process doesn't exist or has no session.
	GetProcessSessionID(processID string) (string, error)

	// GenerateProcessMCPConfig generates the MCP config JSON for a process.
	// For coordinator, generates coordinator MCP config.
	// For workers, generates worker MCP config with their ID.
	GenerateProcessMCPConfig(processID string) (string, error)

	// GetWorkDir returns the working directory for processes.
	GetWorkDir() string

	// GetProcessClientType returns the client the process's session belongs to (recorded at
	// spawn or restore), or "" when none was recorded and the role's configured client applies.
	GetProcessClientType(processID string) (client.ClientType, error)

	// IsFreshSession reports whether the process was restored without a resumable session,
	// so delivering to it starts a new session instead of resuming one.
	IsFreshSession(processID string) bool
}

// ProcessResumer abstracts process resume functionality for message delivery.
type ProcessResumer interface {
	// ResumeProcess resumes a process (coordinator or worker) by providing a new AI process.
	ResumeProcess(processID string, proc client.HeadlessProcess) error
}

// ProcessSessionDeliverer implements the MessageDeliverer interface
// by resuming process sessions with the message content.
// Works for coordinator, worker, and observer processes.
type ProcessSessionDeliverer struct {
	sessionProvider       SessionProvider
	coordinatorClient     client.HeadlessClient
	workerClient          client.HeadlessClient
	observerClient        client.HeadlessClient
	resumer               ProcessResumer
	timeout               time.Duration
	coordinatorExtensions map[string]any
	workerExtensions      map[string]any
	observerExtensions    map[string]any
	beadsDir              string

	// providerFactory builds the client for a process whose recorded client differs from
	// its role's configured one. providers caches what it built, by role and client type.
	providerFactory client.ProviderFactory
	providersMu     sync.Mutex
	providers       map[providerKey]client.AgentProvider
}

// providerKey identifies a cached AgentProvider.
type providerKey struct {
	role       client.AgentProviderRole
	clientType client.ClientType
}

// ProcessSessionDelivererOption configures ProcessSessionDeliverer.
type ProcessSessionDelivererOption func(*ProcessSessionDeliverer)

// WithDeliveryTimeout sets the timeout for message delivery.
func WithDeliveryTimeout(timeout time.Duration) ProcessSessionDelivererOption {
	return func(d *ProcessSessionDeliverer) {
		d.timeout = timeout
	}
}

// WithBeadsDir sets the beads database directory for spawned processes.
func WithBeadsDir(beadsDir string) ProcessSessionDelivererOption {
	return func(d *ProcessSessionDeliverer) {
		d.beadsDir = beadsDir
	}
}

// WithProviderFactory sets how the client for a process recorded with a client other than
// its role's configured one is built, with that client's configured extensions. Without it,
// such a process is resumed with its recorded client and no extensions.
func WithProviderFactory(factory client.ProviderFactory) ProcessSessionDelivererOption {
	return func(d *ProcessSessionDeliverer) {
		d.providerFactory = factory
	}
}

// NewProcessSessionDeliverer creates a new ProcessSessionDeliverer.
//
// Parameters:
//   - sessionProvider: provides session IDs and MCP config for processes
//   - coordinatorClient: HeadlessClient for spawning/resuming coordinator sessions
//   - workerClient: HeadlessClient for spawning/resuming worker sessions
//   - observerClient: HeadlessClient for spawning/resuming observer sessions (falls back to workerClient if nil)
//   - resumer: ProcessResumer for resuming processes (typically ProcessRegistry)
//   - coordinatorExtensions: provider-specific configuration for coordinator
//   - workerExtensions: provider-specific configuration for workers
//   - observerExtensions: provider-specific configuration for observer (falls back to workerExtensions if nil)
//   - opts: optional configuration
func NewProcessSessionDeliverer(
	sessionProvider SessionProvider,
	coordinatorClient client.HeadlessClient,
	workerClient client.HeadlessClient,
	observerClient client.HeadlessClient,
	resumer ProcessResumer,
	coordinatorExtensions map[string]any,
	workerExtensions map[string]any,
	observerExtensions map[string]any,
	opts ...ProcessSessionDelivererOption,
) *ProcessSessionDeliverer {
	// Fall back to worker client/extensions if observer not provided
	if observerClient == nil {
		observerClient = workerClient
	}
	if observerExtensions == nil {
		observerExtensions = workerExtensions
	}

	// Defensive shallow copies to prevent accidental mutation races
	coordExtCopy := make(map[string]any, len(coordinatorExtensions))
	maps.Copy(coordExtCopy, coordinatorExtensions)
	workerExtCopy := make(map[string]any, len(workerExtensions))
	maps.Copy(workerExtCopy, workerExtensions)
	observerExtCopy := make(map[string]any, len(observerExtensions))
	maps.Copy(observerExtCopy, observerExtensions)

	d := &ProcessSessionDeliverer{
		sessionProvider:       sessionProvider,
		coordinatorClient:     coordinatorClient,
		workerClient:          workerClient,
		observerClient:        observerClient,
		resumer:               resumer,
		timeout:               DefaultDeliveryTimeout,
		coordinatorExtensions: coordExtCopy,
		workerExtensions:      workerExtCopy,
		observerExtensions:    observerExtCopy,
		providers:             make(map[providerKey]client.AgentProvider),
	}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// Deliver sends a message to a process (coordinator or worker) by resuming their session.
// Implements the MessageDeliverer interface from handler/messaging.go.
//
// The delivery process:
// 1. Get the process's session ID
// 2. Generate MCP config for the process (coordinator or worker specific)
// 3. Spawn/resume the session with the message as prompt
// 4. Resume the process to handle events
//
// Returns an error if:
// - The process doesn't exist or has no session
// - The session spawn/resume fails
// - The process resume fails
// - The context is cancelled or times out
func (d *ProcessSessionDeliverer) Deliver(ctx context.Context, processID, content string) error {
	// Use a timeout for the spawn operation itself, but NOT for the process lifetime.
	// The claude process needs to live beyond this function call.
	// We use context.Background() for the actual spawn to avoid killing the process
	// when the parent context is cancelled.
	spawnDeadline := time.Now().Add(d.timeout)

	// 1. Get process's session ID
	sessionID, err := d.sessionProvider.GetProcessSessionID(processID)
	if err != nil {
		return fmt.Errorf("failed to get session for process %s: %w", processID, err)
	}
	// A process restored with an unresumable session (D16) has no session ID by design:
	// deliver into a new session rather than resume one.
	freshSession := sessionID == "" && d.sessionProvider.IsFreshSession(processID)
	if sessionID == "" && !freshSession {
		return fmt.Errorf("process %s has no session ID (may still be starting)", processID)
	}

	// Check if we've exceeded timeout after session lookup
	if time.Now().After(spawnDeadline) {
		return fmt.Errorf("timeout exceeded before spawn for process %s", processID)
	}

	// 2. Generate MCP config for the process (handles coordinator vs worker internally)
	mcpConfig, err := d.sessionProvider.GenerateProcessMCPConfig(processID)
	if err != nil {
		return fmt.Errorf("failed to generate MCP config for process %s: %w", processID, err)
	}

	// Check if we've exceeded timeout after config generation
	if time.Now().After(spawnDeadline) {
		return fmt.Errorf("timeout exceeded before spawn for process %s", processID)
	}

	// Check if parent context is cancelled
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	// 3. Select the client: the one the process's session belongs to (D16), else the role's
	aiClient, extensions, err := d.clientForProcess(processID)
	if err != nil {
		return err
	}

	cfg := client.Config{
		WorkDir:         d.sessionProvider.GetWorkDir(),
		BeadsDir:        d.beadsDir,
		SessionID:       sessionID,
		Prompt:          content,
		MCPConfig:       mcpConfig,
		SkipPermissions: true,
		DisallowedTools: []string{"AskUserQuestion"},
		Extensions:      extensions,
	}
	if freshSession {
		systemPrompt, err := handler.FreshSessionSystemPrompt(processID)
		if err != nil {
			return fmt.Errorf("building fresh-session prompt for process %s: %w", processID, err)
		}
		cfg.SystemPrompt = systemPrompt
		cfg.Prompt = handler.FreshSessionNotice(aiClient.Type()) + content
	}

	// 4. Spawn/resume the session with the message as prompt
	// IMPORTANT: Use context.Background() here because the claude process lifetime
	// is managed by the Process struct, not by this function's context.
	// If we used the parent context, the process would be killed when Deliver() returns.
	proc, err := aiClient.Spawn(context.Background(), cfg)
	if err != nil {
		return fmt.Errorf("failed to resume session for process %s with client %s: %w", processID, aiClient.Type(), err)
	}

	// 5. Resume the process to handle events
	if err := d.resumer.ResumeProcess(processID, proc); err != nil {
		// Try to cancel the process we spawned
		_ = proc.Cancel()
		return fmt.Errorf("failed to resume process %s: %w", processID, err)
	}

	return nil
}

// clientForProcess returns the client and extensions to deliver to processID with. A
// process whose session belongs to a client other than its role's configured one (the
// config changed since it was spawned) keeps its recorded client: a session ref only means
// something to the client that created it, so the role's client is never substituted. A
// recorded client that cannot be built is an error.
func (d *ProcessSessionDeliverer) clientForProcess(processID string) (client.HeadlessClient, map[string]any, error) {
	role := client.RoleWorker
	roleClient, roleExtensions := d.workerClient, d.workerExtensions
	switch processID {
	case repository.CoordinatorID:
		role = client.RoleCoordinator
		roleClient, roleExtensions = d.coordinatorClient, d.coordinatorExtensions
	case repository.ObserverID:
		role = client.RoleObserver
		roleClient, roleExtensions = d.observerClient, d.observerExtensions
	}

	recorded, err := d.sessionProvider.GetProcessClientType(processID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get client for process %s: %w", processID, err)
	}
	if recorded == "" || (roleClient != nil && recorded == roleClient.Type()) {
		if roleClient == nil {
			return nil, nil, fmt.Errorf("no client configured for process %s", processID)
		}
		return roleClient, roleExtensions, nil
	}

	provider := d.recordedProvider(role, recorded)
	aiClient, err := provider.Client()
	if err != nil {
		return nil, nil, fmt.Errorf("process %s was spawned with client %s, which cannot be used to resume it: %w",
			processID, recorded, err)
	}
	log.Debug(log.CatOrch, "resuming process with its recorded client",
		"processId", processID, "recordedClient", recorded, "roleClient", client.TypeOf(roleClient))
	return aiClient, provider.Extensions(), nil
}

// recordedProvider returns the (cached) provider for role with clientType.
func (d *ProcessSessionDeliverer) recordedProvider(role client.AgentProviderRole, clientType client.ClientType) client.AgentProvider {
	d.providersMu.Lock()
	defer d.providersMu.Unlock()

	key := providerKey{role: role, clientType: clientType}
	if provider, ok := d.providers[key]; ok {
		return provider
	}
	var provider client.AgentProvider
	if d.providerFactory != nil {
		provider = d.providerFactory(role, clientType)
	} else {
		provider = client.NewAgentProvider(clientType, nil)
	}
	d.providers[key] = provider
	return provider
}
