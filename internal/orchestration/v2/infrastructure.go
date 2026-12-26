// Package v2 provides the factory for creating v2 orchestration infrastructure.
// The factory encapsulates all v2 component setup including repositories, command
// processor, handlers, and lifecycle management.
package v2

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/fabric"
	fabricrepo "github.com/zjrosen/perles/internal/orchestration/fabric/repository"
	"github.com/zjrosen/perles/internal/orchestration/tracing"
	"github.com/zjrosen/perles/internal/orchestration/v2/adapter"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/integration"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/processor"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
	"github.com/zjrosen/perles/internal/sound"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// eventBusAdapter adapts pubsub.Broker to the processor.EventPublisher interface.
// This is needed because pubsub.EventType and processor.EventPublisher use different
// type signatures (pubsub uses a typed EventType string, processor uses plain string).
type eventBusAdapter struct {
	broker *pubsub.Broker[any]
}

// Publish implements processor.EventPublisher.
func (a *eventBusAdapter) Publish(eventType string, payload any) {
	a.broker.Publish(pubsub.EventType(eventType), payload)
}

// sessionDirProvider implements handler.SessionDirProvider.
// It wraps a static session directory path.
type sessionDirProvider struct {
	sessionDir string
}

// GetSessionDir returns the session directory path.
func (p *sessionDirProvider) GetSessionDir() string {
	return p.sessionDir
}

// InfrastructureConfig holds configuration for creating V2 infrastructure.
type InfrastructureConfig struct {
	// Port is the MCP server port for process communication.
	Port int
	// AgentProviders maps roles to their AI client providers.
	// Must contain at least RoleCoordinator. RoleWorker falls back to coordinator if not set.
	AgentProviders client.AgentProviders
	// WorkDir is the working directory for the orchestration session.
	WorkDir string
	// BeadsDir is the path to the beads database directory.
	// When set, spawned processes receive BEADS_DIR environment variable.
	BeadsDir string
	// SessionID is the session identifier for accountability summary generation.
	SessionID string
	// SessionDir is the directory where session files are stored.
	// For centralized storage: ~/.perles/sessions/{app}/{date}/{id}/
	SessionDir string
	// Tracer is the OpenTelemetry tracer for distributed tracing (optional).
	// When provided, TracingMiddleware will be registered in the command processor.
	Tracer trace.Tracer
	// SessionRefNotifier is called when a process's session reference is captured.
	// Used to persist session refs for crash-resilient session resumption.
	// Optional - if nil, session ref capture is skipped.
	SessionRefNotifier handler.SessionRefNotifier
	// SoundService provides audio feedback for orchestration events.
	// Optional - if nil, uses NoopSoundService (no audio).
	SoundService sound.SoundService
	// SessionMetadataProvider provides access to session metadata for workflow completion.
	// Optional - if nil, workflow completion status is not persisted to session metadata.
	SessionMetadataProvider handler.SessionMetadataProvider
	// WorkflowStateProvider provides workflow state for coordinator replacement.
	// Optional - if nil, auto-refresh uses standard replace prompt instead of workflow continuation.
	WorkflowStateProvider handler.WorkflowStateProvider
	// CommandPersistenceProvider returns the current CommandWriter for persisting commands.
	// Optional - if nil, commands are not persisted to commands.jsonl.
	CommandPersistenceProvider func() processor.CommandWriter
	// TaskExecutor provides write access to the task backend for syncing
	// orchestration state changes (task creation, status updates, etc.).
	// If nil, a beads executor is created from WorkDir/BeadsDir (legacy behavior).
	TaskExecutor taskpkg.TaskExecutor
	// UncommittedChangesChecker reports whether the worktree the workers share has
	// uncommitted changes. Stopping or replacing a worker runs it and, when it reports changes,
	// warns the coordinator without refusing (D13). Optional - if nil, no check is made.
	UncommittedChangesChecker handler.UncommittedChangesChecker
	// TurnTimeouts bounds every turn of every process (orchestration.turn_idle_timeout and
	// orchestration.turn_max_duration). The zero value disables both limits.
	TurnTimeouts process.TurnTimeouts
	// ProviderFactory builds the client for a process whose recorded client (D16) differs
	// from its role's configured one. Optional - if nil, such a process is resumed with its
	// recorded client and no extensions.
	ProviderFactory client.ProviderFactory
	// ProcessIdentityRecorder records each spawned process's client identity in the session
	// metadata, at spawn. Optional - if nil, identities are not recorded.
	ProcessIdentityRecorder handler.ProcessIdentityRecorder
}

// Validate checks that all required configuration is provided.
func (c *InfrastructureConfig) Validate() error {
	if c.Port == 0 {
		return fmt.Errorf("port is required")
	}
	if c.AgentProviders == nil {
		return fmt.Errorf("AgentProviders is required")
	}
	if _, ok := c.AgentProviders[client.RoleCoordinator]; !ok {
		return fmt.Errorf("AgentProviders must contain RoleCoordinator")
	}
	if c.WorkDir == "" {
		return fmt.Errorf("work directory is required")
	}
	return nil
}

// Infrastructure holds all v2 orchestration components.
type Infrastructure struct {
	// Core components
	Core CoreComponents

	// Repositories for state management
	Repositories RepositoryComponents

	// Internal components (not exposed externally)
	Internal InternalComponents

	// config holds the original configuration for lifecycle operations
	config InfrastructureConfig
}

// CoreComponents holds the core v2 infrastructure pieces.
type CoreComponents struct {
	// Processor is the FIFO command processor.
	Processor *processor.CommandProcessor
	// Adapter bridges MCP tool calls to v2 commands.
	Adapter *adapter.V2Adapter
	// EventBus provides pub/sub for v2 orchestration events.
	EventBus *pubsub.Broker[any]
	// CmdSubmitter submits commands to the processor (fire-and-forget).
	CmdSubmitter process.CommandSubmitter
	// FabricService provides the Fabric messaging layer for inter-agent communication.
	// Used by MCP servers to expose fabric_* tools to coordinator and workers.
	FabricService *fabric.Service
}

// RepositoryComponents holds all repository instances.
type RepositoryComponents struct {
	// ProcessRepo tracks process state (coordinator + workers).
	ProcessRepo repository.ProcessRepository
	// TaskRepo tracks task assignments.
	TaskRepo repository.TaskRepository
	// QueueRepo tracks per-worker message queues.
	QueueRepo repository.QueueRepository
}

// InternalComponents holds internal infrastructure not exposed externally.
type InternalComponents struct {
	// ProcessRegistry holds live Process instances for runtime operations.
	ProcessRegistry *process.ProcessRegistry
	// TurnEnforcer tracks MCP tool calls during worker turns for enforcement.
	TurnEnforcer handler.TurnCompletionEnforcer
}

// NewInfrastructure creates all v2 orchestration infrastructure components.
// This factory encapsulates the complex setup of repositories, processor, handlers,
// and adapter that was previously inline in initializer.go.
//
// The returned Infrastructure must be started with Start() before use and
// cleaned up with Drain() when shutting down.
func NewInfrastructure(cfg InfrastructureConfig) (*Infrastructure, error) {
	// Validate configuration
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid infrastructure config: %w", err)
	}

	clients, err := handler.NewRoleClients(cfg.AgentProviders)
	if err != nil {
		return nil, err
	}

	// Create repositories
	taskRepo := repository.NewMemoryTaskRepository()
	queueRepo := repository.NewMemoryQueueRepository(repository.DefaultQueueMaxSize)
	processRepo := repository.NewMemoryProcessRepository()

	// Create Fabric messaging layer repositories and service
	// Fabric provides graph-based messaging ("Slack for Agents") with channels, threads, and artifacts.
	fabricThreads := fabricrepo.NewMemoryThreadRepository()
	fabricDeps := fabricrepo.NewMemoryDependencyRepository()
	fabricSubs := fabricrepo.NewMemorySubscriptionRepository()
	fabricAcks := fabricrepo.NewMemoryAckRepository(fabricDeps, fabricThreads, fabricSubs)
	fabricParticipants := fabricrepo.NewMemoryParticipantRepository()
	// Wire participant repo to ack repo for @here inbox expansion
	fabricAcks.SetParticipantRepository(fabricParticipants)
	fabricService := fabric.NewService(fabricThreads, fabricDeps, fabricSubs, fabricAcks, fabricParticipants)

	// Create event bus for v2 command events (TUI subscribes via GetV2EventBus())
	eventBus := pubsub.NewBroker[any]()

	// Create middleware for command processing
	loggingMiddleware := processor.NewLoggingMiddleware(processor.LoggingMiddlewareConfig{})
	commandLogMiddleware := processor.NewCommandLogMiddleware(processor.CommandLogMiddlewareConfig{
		EventBus: &eventBusAdapter{broker: eventBus},
	})
	commandPersistenceMiddleware := processor.NewCommandPersistenceMiddleware(processor.CommandPersistenceMiddlewareConfig{
		WriterProvider: cfg.CommandPersistenceProvider,
	})
	timeoutMiddleware := processor.NewTimeoutMiddleware(processor.TimeoutMiddlewareConfig{
		WarningThreshold: 500 * time.Millisecond,
	})
	tracingMiddleware := tracing.NewTracingMiddleware(tracing.TracingMiddlewareConfig{
		Tracer: cfg.Tracer,
	})

	// Create command processor with event bus for TUI event propagation
	cmdProcessor := processor.NewCommandProcessor(
		processor.WithQueueCapacity(1000),
		processor.WithTaskRepository(taskRepo),
		processor.WithQueueRepository(queueRepo),
		processor.WithEventBus(eventBus),
		processor.WithMiddleware(tracingMiddleware, loggingMiddleware, commandLogMiddleware, commandPersistenceMiddleware, timeoutMiddleware),
	)

	// Create unified ProcessRegistry for coordinator and workers
	processRegistry := process.NewProcessRegistry()

	// Create turn completion enforcer for tracking worker tool calls
	turnEnforcer := handler.NewTurnCompletionTracker()

	cmdSubmitter := handler.NewProcessorSubmitterAdapter(cmdProcessor)
	deps := handler.HandlerDeps{
		ProcessRepo: processRepo,
		TaskRepo:    taskRepo,
		QueueRepo:   queueRepo,
		Registry:    processRegistry,
		Spawner: handler.NewUnifiedProcessSpawner(handler.UnifiedSpawnerConfig{
			CoordinatorClient:     clients.Coordinator.Client,
			WorkerClient:          clients.Worker.Client,
			ObserverClient:        clients.Observer.Client,
			CoordinatorExtensions: clients.Coordinator.Extensions,
			WorkerExtensions:      clients.Worker.Extensions,
			ObserverExtensions:    clients.Observer.Extensions,
			WorkDir:               cfg.WorkDir,
			Port:                  cfg.Port,
			Submitter:             cmdSubmitter,
			EventBus:              eventBus,
			BeadsDir:              cfg.BeadsDir,
			SessionDir:            cfg.SessionDir,
			TurnTimeouts:          cfg.TurnTimeouts,
			IdentityRecorder:      cfg.ProcessIdentityRecorder,
		}),
		Deliverer: newSessionDeliverer(
			handler.NewProcessRegistrySessionProvider(processRegistry, cfg.WorkDir, cfg.Port),
			clients, processRegistry,
			integration.WithBeadsDir(cfg.BeadsDir),
			integration.WithProviderFactory(cfg.ProviderFactory)),
		TurnEnforcer:            turnEnforcer,
		Tracer:                  cfg.Tracer,
		Sounds:                  cfg.SoundService,
		SessionRefNotifier:      cfg.SessionRefNotifier,
		Tasks:                   cfg.TaskExecutor,
		Fabric:                  fabricService,
		UncommittedChanges:      cfg.UncommittedChangesChecker,
		SessionMetadataProvider: cfg.SessionMetadataProvider,
		WorkflowStateProvider:   cfg.WorkflowStateProvider,
		SessionDirProvider:      &sessionDirProvider{sessionDir: cfg.SessionDir},
	}
	handler.RegisterCoreHandlers(cmdProcessor, deps)
	handler.RegisterOrchestrationHandlers(cmdProcessor, deps)

	// Create V2Adapter with repositories for read-only operations
	v2Adapter := adapter.NewV2Adapter(cmdProcessor,
		adapter.WithProcessRepository(processRepo),
		adapter.WithTaskRepository(taskRepo),
		adapter.WithQueueRepository(queueRepo),
		adapter.WithSessionID(cfg.SessionID, cfg.WorkDir, cfg.SessionDir),
	)

	// NOTE: CoordinatorNudger removed - FabricBroker handles @mention notifications

	return &Infrastructure{
		Core: CoreComponents{
			Processor:     cmdProcessor,
			Adapter:       v2Adapter,
			EventBus:      eventBus,
			CmdSubmitter:  cmdSubmitter,
			FabricService: fabricService,
		},
		Repositories: RepositoryComponents{
			ProcessRepo: processRepo,
			TaskRepo:    taskRepo,
			QueueRepo:   queueRepo,
		},
		Internal: InternalComponents{
			ProcessRegistry: processRegistry,
			TurnEnforcer:    turnEnforcer,
		},
		config: cfg,
	}, nil
}

// Start begins the command processor loop and waits for it to be ready.
// This must be called before submitting any commands.
func (i *Infrastructure) Start(ctx context.Context) error {
	// Start processor loop in background
	go i.Core.Processor.Run(ctx)

	// Wait for processor to be ready
	if err := i.Core.Processor.WaitForReady(ctx); err != nil {
		return fmt.Errorf("waiting for command processor: %w", err)
	}

	// Initialize Fabric session with fixed channels (system, tasks, planning, general)
	// The coordinator will be the creator of the channel structure.
	// Use lowercase CoordinatorID to match process IDs for subscription matching.
	if i.Core.FabricService != nil {
		_, observerEnabled := i.config.AgentProviders[client.RoleObserver]
		if !observerEnabled {
			// A restored session may still hold observer subscriptions. Drop them, since
			// nudges to an observer that is not running would only fail.
			if err := i.Core.FabricService.UnsubscribeAll(repository.ObserverID); err != nil {
				return fmt.Errorf("removing observer subscriptions: %w", err)
			}
		}

		if err := i.Core.FabricService.InitSession(repository.CoordinatorID); err != nil {
			return fmt.Errorf("initializing fabric session: %w", err)
		}

		if observerEnabled {
			if err := i.Core.FabricService.SubscribeObserver(); err != nil {
				return fmt.Errorf("subscribing observer: %w", err)
			}
		}
	}

	// NOTE: CoordinatorNudger.Start() removed - FabricBroker.Start() is called by Supervisor

	return nil
}

// Drain gracefully shuts down the command processor, processing all remaining
// commands in the queue before stopping.
func (i *Infrastructure) Drain() {
	if i.Core.Processor != nil {
		i.Core.Processor.Drain()
	}
}

// Shutdown stops all processes and drains the command processor.
// This is the recommended way to cleanly shut down the infrastructure.
// NOTE: FabricBroker.Stop() is called by Supervisor before this.
func (i *Infrastructure) Shutdown() {
	// Stop all processes (coordinator and workers)
	if i.Internal.ProcessRegistry != nil {
		i.Internal.ProcessRegistry.StopAll()
	}
	// Then drain processor to complete in-flight commands
	i.Drain()
}

// newSessionDeliverer returns the deliverer that resumes a process's session with its role's
// client to deliver a message.
func newSessionDeliverer(
	sessions integration.SessionProvider,
	clients handler.RoleClients,
	registry *process.ProcessRegistry,
	opts ...integration.ProcessSessionDelivererOption,
) *integration.ProcessSessionDeliverer {
	return integration.NewProcessSessionDeliverer(sessions,
		clients.Coordinator.Client, clients.Worker.Client, clients.Observer.Client, registry,
		clients.Coordinator.Extensions, clients.Worker.Extensions, clients.Observer.Extensions,
		opts...)
}
