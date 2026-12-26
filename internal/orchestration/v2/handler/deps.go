package handler

import (
	"fmt"

	"go.opentelemetry.io/otel/trace"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
	"github.com/zjrosen/perles/internal/sound"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// RoleClient is the AI client one role's processes are spawned and resumed with, and its
// provider-specific extensions.
type RoleClient struct {
	Client     client.HeadlessClient
	Extensions map[string]any
}

// RoleClients holds the client of each role. Worker and Observer may alias Coordinator.
type RoleClients struct {
	Coordinator, Worker, Observer RoleClient
}

// NewRoleClients resolves each role's client from providers (Worker falls back to
// Coordinator, Observer to Worker).
func NewRoleClients(providers client.AgentProviders) (RoleClients, error) {
	var c RoleClients
	for _, r := range []struct {
		name     string
		provider client.AgentProvider
		dst      *RoleClient
	}{
		{"coordinator", providers.Coordinator(), &c.Coordinator},
		{"worker", providers.Worker(), &c.Worker},
		{"observer", providers.Observer(), &c.Observer},
	} {
		aiClient, err := r.provider.Client()
		if err != nil {
			return RoleClients{}, fmt.Errorf("failed to get %s client: %w", r.name, err)
		}
		*r.dst = RoleClient{Client: aiClient, Extensions: r.provider.Extensions()}
	}
	return c, nil
}

// HandlerRegistrar is where handlers are registered (the command processor).
type HandlerRegistrar interface {
	RegisterHandler(cmdType command.CommandType, handler types.CommandHandler)
}

// HandlerDeps holds what the command handlers are built from. ProcessRepo, QueueRepo,
// Registry, Spawner and Deliverer are required, and RegisterOrchestrationHandlers also needs
// TaskRepo and Tasks; every other field is optional, and a nil one turns off what it backs.
type HandlerDeps struct {
	ProcessRepo repository.ProcessRepository
	TaskRepo    repository.TaskRepository
	QueueRepo   repository.QueueRepository
	Registry    *process.ProcessRegistry
	// Spawner spawns new processes; Deliverer resumes a process's session with a message.
	Spawner   UnifiedProcessSpawner
	Deliverer MessageDeliverer

	TurnEnforcer       TurnCompletionEnforcer
	Tracer             trace.Tracer
	Sounds             sound.SoundService
	SessionRefNotifier SessionRefNotifier

	// Orchestration-only dependencies (RegisterOrchestrationHandlers).
	Tasks                   taskpkg.TaskExecutor
	Fabric                  FabricUnsubscriber
	UncommittedChanges      UncommittedChangesChecker
	SessionMetadataProvider SessionMetadataProvider
	WorkflowStateProvider   WorkflowStateProvider
	SessionDirProvider      SessionDirProvider
}

// RegisterCoreHandlers registers the handlers a single conversation needs: spawn, send,
// deliver and turn complete.
func RegisterCoreHandlers(r HandlerRegistrar, d HandlerDeps) {
	r.RegisterHandler(command.CmdSpawnProcess,
		NewSpawnProcessHandler(d.ProcessRepo, d.Registry,
			WithUnifiedSpawner(d.Spawner),
			WithTurnEnforcer(d.TurnEnforcer),
			WithSpawnProcessTracer(d.Tracer)))
	r.RegisterHandler(command.CmdSendToProcess,
		NewSendToProcessHandler(d.ProcessRepo, d.QueueRepo,
			WithSendToProcessTracer(d.Tracer)))
	r.RegisterHandler(command.CmdDeliverProcessQueued,
		NewDeliverProcessQueuedHandler(d.ProcessRepo, d.QueueRepo, d.Registry,
			WithProcessDeliverer(d.Deliverer),
			WithDeliverTurnEnforcer(d.TurnEnforcer)))
	r.RegisterHandler(command.CmdProcessTurnComplete,
		NewProcessTurnCompleteHandler(d.ProcessRepo, d.QueueRepo,
			WithTurnCompleteTaskRepository(d.TaskRepo),
			WithProcessTurnEnforcer(d.TurnEnforcer),
			WithTurnCompleteProcessRegistry(d.Registry),
			WithSessionRefNotifier(d.SessionRefNotifier),
			WithProcessTurnSoundService(d.Sounds)))
}

// RegisterOrchestrationHandlers registers every handler RegisterCoreHandlers does not: task
// assignment and review, task status, process lifecycle, accountability, workflow completion
// and user notification.
func RegisterOrchestrationHandlers(r HandlerRegistrar, d HandlerDeps) {
	sounds := d.Sounds
	if sounds == nil {
		sounds = sound.NoopSoundService{}
	}

	// Task assignment
	r.RegisterHandler(command.CmdAssignTask,
		NewAssignTaskHandler(d.ProcessRepo, d.TaskRepo,
			WithBDExecutor(d.Tasks),
			WithQueueRepository(d.QueueRepo),
			WithAssignTaskTracer(d.Tracer)))
	r.RegisterHandler(command.CmdAssignReview,
		NewAssignReviewHandler(d.ProcessRepo, d.TaskRepo, d.QueueRepo))
	r.RegisterHandler(command.CmdApproveCommit,
		NewApproveCommitHandler(d.ProcessRepo, d.TaskRepo, d.QueueRepo))
	r.RegisterHandler(command.CmdAssignReviewFeedback,
		NewAssignReviewFeedbackHandler(d.ProcessRepo, d.TaskRepo, d.QueueRepo))

	// State transition
	r.RegisterHandler(command.CmdReportComplete,
		NewReportCompleteHandler(d.ProcessRepo, d.TaskRepo, d.QueueRepo,
			WithReportCompleteBDExecutor(d.Tasks)))
	r.RegisterHandler(command.CmdReportVerdict,
		NewReportVerdictHandler(d.ProcessRepo, d.TaskRepo, d.QueueRepo,
			WithReportVerdictBDExecutor(d.Tasks),
			WithReportVerdictTracer(d.Tracer),
			WithReportVerdictSoundService(sounds)))

	// Task status
	r.RegisterHandler(command.CmdMarkTaskComplete,
		NewMarkTaskCompleteHandler(d.Tasks, d.TaskRepo,
			WithMarkTaskCompleteProcessRepo(d.ProcessRepo)))
	r.RegisterHandler(command.CmdMarkTaskFailed,
		NewMarkTaskFailedHandler(d.Tasks, d.ProcessRepo, d.TaskRepo))

	// Process lifecycle
	r.RegisterHandler(command.CmdRetireProcess,
		NewRetireProcessHandler(d.ProcessRepo, d.Registry,
			WithRetireTaskRepository(d.TaskRepo),
			WithRetireTurnEnforcer(d.TurnEnforcer)))
	r.RegisterHandler(command.CmdStopProcess,
		NewStopWorkerHandler(d.ProcessRepo, d.TaskRepo, d.QueueRepo, d.Registry,
			WithFabricUnsubscriber(d.Fabric),
			WithStopUncommittedChangesChecker(d.UncommittedChanges)))
	r.RegisterHandler(command.CmdReplaceProcess,
		NewReplaceProcessHandler(d.ProcessRepo, d.Registry,
			WithReplaceTaskRepository(d.TaskRepo),
			WithReplaceSpawner(d.Spawner),
			WithWorkflowStateProvider(d.WorkflowStateProvider),
			WithSessionDirProvider(d.SessionDirProvider),
			WithReplaceUncommittedChangesChecker(d.UncommittedChanges)))
	r.RegisterHandler(command.CmdPauseProcess,
		NewPauseProcessHandler(d.ProcessRepo,
			WithPauseRegistry(d.Registry)))
	r.RegisterHandler(command.CmdResumeProcess,
		NewResumeProcessHandler(d.ProcessRepo, d.QueueRepo))

	// Accountability, workflow completion and user notification
	r.RegisterHandler(command.CmdGenerateAccountabilitySummary,
		NewGenerateAccountabilitySummaryHandler(d.ProcessRepo, d.QueueRepo))
	r.RegisterHandler(command.CmdSignalWorkflowComplete,
		NewSignalWorkflowCompleteHandler(
			WithSessionMetadataProvider(d.SessionMetadataProvider),
			WithWorkflowSoundService(sounds)))
	r.RegisterHandler(command.CmdNotifyUser,
		NewNotifyUserHandler(
			WithNotifyUserSoundService(sounds)))
}
