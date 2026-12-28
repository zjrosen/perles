// Package handler provides command handlers for the v2 orchestration architecture.
// This file contains unified process handlers that work for both coordinator and worker
// roles, with role-specific branching only where necessary (spawn and replace operations).
package handler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/tracing"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt/roles"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/workflow"
	"github.com/zjrosen/perles/internal/sound"
)

// ===========================================================================
// Process Interface
// ===========================================================================

// Process represents a running AI process that can be controlled.
// This mirrors the essential methods from client.HeadlessProcess.
type Process interface {
	// SessionRef returns the session reference (session ID).
	SessionRef() string
	// IsRunning returns true if the process is actively running.
	IsRunning() bool
	// Cancel terminates the process.
	Cancel() error
	// Wait blocks until the process completes.
	Wait() error
}

// ===========================================================================
// ProcessSpawner Interface
// ===========================================================================

// ProcessSpawner is responsible for spawning AI processes.
// Implementations must be thread-safe.
type ProcessSpawner interface {
	// Spawn creates a new AI process for the given process ID.
	// Returns the process or an error if spawning fails.
	Spawn(ctx context.Context, processID string) (Process, error)
}

// ===========================================================================
// UnifiedProcessSpawner creates new AI processes for the unified architecture.
// Used by SpawnProcessHandler and ReplaceProcessHandler for role-aware spawning.
type UnifiedProcessSpawner interface {
	// SpawnProcess creates and starts a new AI process.
	// The opts parameter provides optional configuration like AgentType for worker specialization.
	// Returns the created process.Process instance.
	SpawnProcess(ctx context.Context, id string, role repository.ProcessRole, opts SpawnOptions) (*process.Process, error)
}

// ===========================================================================
// SendToProcessHandler
// ===========================================================================

// SendToProcessHandler handles CmdSendToProcess commands.
// It implements queue-or-deliver logic identically for both coordinator and workers:
// - If process is Working: queue message, emit ProcessQueueChanged
// - If process is Ready: queue message, return DeliverProcessQueuedCommand follow-up
type SendToProcessHandler struct {
	processRepo repository.ProcessRepository
	queueRepo   repository.QueueRepository
	tracer      trace.Tracer
}

// SendToProcessHandlerOption configures SendToProcessHandler.
type SendToProcessHandlerOption func(*SendToProcessHandler)

// WithSendToProcessTracer sets the tracer for span instrumentation.
// If tracer is nil, the handler keeps its default noop tracer.
func WithSendToProcessTracer(tracer trace.Tracer) SendToProcessHandlerOption {
	return func(h *SendToProcessHandler) {
		if tracer != nil {
			h.tracer = tracer
		}
	}
}

// NewSendToProcessHandler creates a new SendToProcessHandler.
func NewSendToProcessHandler(
	processRepo repository.ProcessRepository,
	queueRepo repository.QueueRepository,
	opts ...SendToProcessHandlerOption,
) *SendToProcessHandler {
	h := &SendToProcessHandler{
		processRepo: processRepo,
		queueRepo:   queueRepo,
		tracer:      noop.NewTracerProvider().Tracer("noop"),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a SendToProcessCommand.
// Same queue-or-deliver logic for both coordinator and workers.
func (h *SendToProcessHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	sendCmd := cmd.(*command.SendToProcessCommand)

	// Create child span for handler-specific tracing
	var span trace.Span
	ctx, span = h.tracer.Start(ctx, tracing.SpanPrefixHandler+"send_to_process",
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	// Set handler-specific attributes
	span.SetAttributes(
		attribute.String(tracing.AttrProcessID, sendCmd.ProcessID),
	)

	// Execute with span error recording
	result, err := h.handleWithSpan(ctx, sendCmd, span)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetStatus(codes.Ok, "")
	}
	return result, err
}

// handleWithSpan executes the SendToProcess logic with optional span event recording.
func (h *SendToProcessHandler) handleWithSpan(_ context.Context, sendCmd *command.SendToProcessCommand, span trace.Span) (*command.CommandResult, error) {
	// Get process from repository
	proc, err := h.processRepo.Get(sendCmd.ProcessID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// Check if process is retired
	if proc.Status == repository.StatusRetired {
		return nil, ErrProcessRetired
	}

	// Determine sender based on command source
	var sender repository.SenderType
	switch sendCmd.Source() {
	case command.SourceMCPTool:
		sender = repository.SenderCoordinator
	case command.SourceInternal:
		sender = repository.SenderSystem
	default:
		sender = repository.SenderUser
	}

	// Always enqueue the message first - queue is the single path for all messages
	queue := h.queueRepo.GetOrCreate(sendCmd.ProcessID)
	if err := queue.Enqueue(sendCmd.Content, sender); err != nil {
		return nil, fmt.Errorf("failed to enqueue message: %w", err)
	}

	// Record message queued event
	if span != nil {
		span.AddEvent(tracing.EventMessageQueued,
			trace.WithAttributes(
				attribute.String(tracing.AttrProcessID, proc.ID),
				attribute.Int("queue.size", queue.Size()),
			),
		)
	}

	// Build result
	result := &SendToProcessResult{
		ProcessID: proc.ID,
		QueueSize: queue.Size(),
	}

	// Only a target that can take a turn now gets a delivery follow-up; any other target keeps
	// the message queued, and the path that later readies it drains the queue.
	if !startsTurnOnSend(proc.Status, sendCmd.Source()) {
		if proc.Status != repository.StatusWorking {
			log.Debug(log.CatOrch, "Message queued without delivery: process cannot start a turn",
				"processID", proc.ID, "status", proc.Status, "source", sendCmd.Source(), "queueSize", queue.Size())
		}
		result.Queued = true
		event := events.NewProcessEvent(events.ProcessQueueChanged, proc.ID, proc.Role).
			WithStatus(proc.Status).
			WithQueueCount(queue.Size())
		return SuccessWithEvents(result, event), nil
	}

	// Process can start a turn - create follow-up to deliver from queue
	result.Queued = false // Will be delivered via follow-up
	deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, sendCmd.ProcessID)
	if sendCmd.TraceID() != "" {
		deliverCmd.SetTraceID(sendCmd.TraceID())
	}

	return SuccessWithFollowUp(result, deliverCmd), nil
}

// startsTurnOnSend reports whether a message sent to a process in status starts a turn now
// (perles-9g9). Every other message stays queued until something drains the queue:
//   - Ready: delivered now.
//   - Working: delivered when the turn ends (ProcessTurnComplete drains the queue).
//   - Paused: delivered after ResumeProcess, which sets Ready and drains the queue. This holds
//     for every sender, the user included: resuming the workflow is the user's action.
//   - Stopped, Failed: a message the user sends (SourceUser) still starts a turn, which is how a
//     user restarts a stopped process or retries after a mid-session failure. System messages
//     (fabric nudges, uncommitted-changes and released-review notices, health nudges) stay
//     queued: they are delivered after a ResumeProcess (Stopped), or with the first message
//     the user sends.
//   - Pending, Starting, Retiring: queued; the first or replacement turn's ProcessTurnComplete
//     drains the queue.
func startsTurnOnSend(status repository.ProcessStatus, source command.CommandSource) bool {
	switch status {
	case repository.StatusReady:
		return true
	case repository.StatusStopped, repository.StatusFailed:
		return source == command.SourceUser
	default:
		return false
	}
}

// SendToProcessResult contains the result of sending a message to a process.
type SendToProcessResult struct {
	ProcessID string
	Queued    bool // True if message was queued, false if will be delivered via follow-up
	QueueSize int
}

// ===========================================================================
// DeliverProcessQueuedHandler
// ===========================================================================

// DeliverProcessQueuedHandler handles CmdDeliverProcessQueued commands.
// It dequeues and delivers pending messages to a process.
// Same logic for both coordinator and workers.
type DeliverProcessQueuedHandler struct {
	processRepo repository.ProcessRepository
	queueRepo   repository.QueueRepository
	registry    *process.ProcessRegistry
	deliverer   MessageDeliverer
	enforcer    TurnCompletionEnforcer
}

// DeliverProcessQueuedHandlerOption configures DeliverProcessQueuedHandler.
type DeliverProcessQueuedHandlerOption func(*DeliverProcessQueuedHandler)

// WithProcessDeliverer sets the message deliverer for the handler.
func WithProcessDeliverer(deliverer MessageDeliverer) DeliverProcessQueuedHandlerOption {
	return func(h *DeliverProcessQueuedHandler) {
		h.deliverer = deliverer
	}
}

// WithDeliverTurnEnforcer sets the turn completion enforcer for the handler.
// The enforcer is notified when a message is delivered to reset turn tracking state.
func WithDeliverTurnEnforcer(enforcer TurnCompletionEnforcer) DeliverProcessQueuedHandlerOption {
	return func(h *DeliverProcessQueuedHandler) {
		h.enforcer = enforcer
	}
}

// NewDeliverProcessQueuedHandler creates a new DeliverProcessQueuedHandler.
func NewDeliverProcessQueuedHandler(
	processRepo repository.ProcessRepository,
	queueRepo repository.QueueRepository,
	registry *process.ProcessRegistry,
	opts ...DeliverProcessQueuedHandlerOption,
) *DeliverProcessQueuedHandler {
	h := &DeliverProcessQueuedHandler{
		processRepo: processRepo,
		queueRepo:   queueRepo,
		registry:    registry,
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a DeliverProcessQueuedCommand.
// Dequeues the next message and delivers it to the process.
// Same logic for coordinator and workers.
func (h *DeliverProcessQueuedHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	deliverCmd := cmd.(*command.DeliverProcessQueuedCommand)

	// Get process from repository
	proc, err := h.processRepo.Get(deliverCmd.ProcessID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// Check if process is retired
	if proc.Status == repository.StatusRetired {
		return nil, ErrProcessRetired
	}

	// Get process's queue
	queue := h.queueRepo.GetOrCreate(deliverCmd.ProcessID)
	if queue.IsEmpty() {
		return nil, ErrQueueEmpty
	}

	// A Working process gets its queue drained when its turn ends, and a Paused one when it is
	// resumed (perles-9g9): leave the queue untouched and start no turn. Stopped and Failed
	// targets are gated where the delivery is requested (startsTurnOnSend), because a user's
	// message and a failed turn's own drain still deliver to them.
	if proc.Status == repository.StatusWorking || proc.Status == repository.StatusPaused {
		result := &DeliverProcessQueuedResult{
			ProcessID:  proc.ID,
			Delivered:  false,
			QueueEmpty: false,
			QueueSize:  queue.Size(),
		}
		return SuccessResult(result), nil
	}

	// Dequeue next message
	entry, ok := queue.Dequeue()
	if !ok {
		return nil, ErrQueueEmpty
	}

	// Update process status to Working
	proc.Status = repository.StatusWorking
	if err := h.processRepo.Save(proc); err != nil {
		// Re-enqueue on failure (preserve sender)
		_ = queue.Enqueue(entry.Content, entry.Sender)
		return nil, fmt.Errorf("failed to update process status: %w", err)
	}

	// Attempt actual delivery if deliverer is configured
	if h.deliverer != nil {
		if err := h.deliverer.Deliver(ctx, proc.ID, entry.Content); err != nil {
			// Revert process status on delivery failure (preserve sender)
			proc.Status = repository.StatusReady
			_ = h.processRepo.Save(proc)
			_ = queue.Enqueue(entry.Content, entry.Sender)
			return nil, fmt.Errorf("failed to deliver message: %w", err)
		}
	}

	// Reset turn tracking for the new turn, UNLESS this is an enforcement reminder.
	// Enforcement reminders (SenderSystem) continue the same turn, so we preserve
	// the retry count and other state.
	// For normal messages (SenderUser, SenderCoordinator), we start a fresh turn.
	if h.enforcer != nil && entry.Sender != repository.SenderSystem {
		h.enforcer.ResetTurn(proc.ID)
	}

	// Build events
	var resultEvents []any

	// Emit ProcessWorking event
	workingEvent := events.NewProcessEvent(events.ProcessWorking, proc.ID, proc.Role).
		WithStatus(events.ProcessStatusWorking).
		WithTaskID(proc.TaskID)
	resultEvents = append(resultEvents, workingEvent)

	// Emit ProcessIncoming event with the message
	incomingEvent := events.NewProcessEvent(events.ProcessIncoming, proc.ID, proc.Role).
		WithMessage(entry.Content).
		WithSender(string(entry.Sender)).
		WithTaskID(proc.TaskID)
	resultEvents = append(resultEvents, incomingEvent)

	// Emit ProcessQueueChanged event so TUI updates the queue badge
	queueChangedEvent := events.NewProcessEvent(events.ProcessQueueChanged, proc.ID, proc.Role).
		WithStatus(proc.Status).
		WithQueueCount(queue.Size())
	resultEvents = append(resultEvents, queueChangedEvent)

	result := &DeliverProcessQueuedResult{
		ProcessID:  proc.ID,
		Delivered:  true,
		Content:    entry.Content,
		QueueEmpty: queue.IsEmpty(),
		QueueSize:  queue.Size(),
	}

	return SuccessWithEvents(result, resultEvents...), nil
}

// DeliverProcessQueuedResult contains the result of delivering queued messages.
type DeliverProcessQueuedResult struct {
	ProcessID  string
	Delivered  bool   // True if a message was delivered
	Content    string // The delivered message content (if Delivered is true)
	QueueEmpty bool   // True if queue is now empty
	QueueSize  int    // Remaining queue size after delivery
}

// ===========================================================================
// ProcessTurnCompleteHandler
// ===========================================================================

// ProcessTurnCompleteHandler handles CmdProcessTurnComplete commands.
// It processes turn completion, updates the repository, and triggers queue drain.
// Same logic for both coordinator and workers.
// For workers, it also enforces turn completion by checking if required tools were called.
// For coordinators, it detects context exhaustion and triggers automatic replacement.
type ProcessTurnCompleteHandler struct {
	processRepo     repository.ProcessRepository
	queueRepo       repository.QueueRepository
	taskRepo        repository.TaskRepository
	enforcer        TurnCompletionEnforcer
	registry        *process.ProcessRegistry
	sessionNotifier SessionRefNotifier
	soundService    sound.SoundService
}

// ProcessTurnCompleteHandlerOption configures ProcessTurnCompleteHandler.
type ProcessTurnCompleteHandlerOption func(*ProcessTurnCompleteHandler)

// WithProcessTurnEnforcer sets the turn completion enforcer for the handler.
// The enforcer checks if workers called required tools during their turn
// and sends reminders if not.
func WithProcessTurnEnforcer(enforcer TurnCompletionEnforcer) ProcessTurnCompleteHandlerOption {
	return func(h *ProcessTurnCompleteHandler) {
		h.enforcer = enforcer
	}
}

// WithTurnCompleteTaskRepository sets the task repository, so a worker that runs out of
// context releases its task as interrupted. Without it the task entry is left as is.
func WithTurnCompleteTaskRepository(taskRepo repository.TaskRepository) ProcessTurnCompleteHandlerOption {
	return func(h *ProcessTurnCompleteHandler) {
		h.taskRepo = taskRepo
	}
}

// WithTurnCompleteProcessRegistry sets the process registry for session ref lookup.
// The registry is used to get the live process to retrieve session ID and work dir
// after the first successful turn.
func WithTurnCompleteProcessRegistry(registry *process.ProcessRegistry) ProcessTurnCompleteHandlerOption {
	return func(h *ProcessTurnCompleteHandler) {
		h.registry = registry
	}
}

// WithSessionRefNotifier sets the session ref notifier for the handler.
// The notifier is called after a process's first successful turn to persist
// the session reference for crash-resilient session resumption.
func WithSessionRefNotifier(notifier SessionRefNotifier) ProcessTurnCompleteHandlerOption {
	return func(h *ProcessTurnCompleteHandler) {
		h.sessionNotifier = notifier
	}
}

// WithProcessTurnSoundService sets the sound service for audio feedback.
// If svc is nil, the handler keeps its default NoopSoundService.
func WithProcessTurnSoundService(svc sound.SoundService) ProcessTurnCompleteHandlerOption {
	return func(h *ProcessTurnCompleteHandler) {
		if svc != nil {
			h.soundService = svc
		}
	}
}

// NewProcessTurnCompleteHandler creates a new ProcessTurnCompleteHandler.
func NewProcessTurnCompleteHandler(
	processRepo repository.ProcessRepository,
	queueRepo repository.QueueRepository,
	opts ...ProcessTurnCompleteHandlerOption,
) *ProcessTurnCompleteHandler {
	h := &ProcessTurnCompleteHandler{
		processRepo:  processRepo,
		queueRepo:    queueRepo,
		soundService: sound.NoopSoundService{},
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a ProcessTurnCompleteCommand.
// Updates process status to Ready and triggers queue drain if needed.
// Same logic for coordinator and workers.
// For workers, enforces turn completion by checking if required tools were called.
func (h *ProcessTurnCompleteHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	turnCmd := cmd.(*command.ProcessTurnCompleteCommand)

	// Get process from repository
	proc, err := h.processRepo.Get(turnCmd.ProcessID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// Handle idempotency: if process is already Retired, just return success
	if proc.Status == repository.StatusRetired {
		return SuccessResult(&ProcessTurnCompleteResult{
			ProcessID: proc.ID,
			NewStatus: repository.StatusRetired,
			WasNoOp:   true,
		}), nil
	}

	// ===========================================================================
	// Context Exceeded Error Handling
	// ===========================================================================
	// Only after the worker's first successful turn. Before it, the worker has no session to
	// resume, so a context-exceeded startup turn is a startup failure and takes the
	// startup-failure branch below instead. A spawned worker holds no task then (it is
	// Working until its startup turn completes, and assign_task needs Ready), but a
	// replacement worker is saved Ready while its first turn runs and can be assigned early,
	// so the startup-failure branch releases any task the worker holds.
	if turnCmd.Error != nil && proc.Role == repository.RoleWorker && proc.HasCompletedTurn {
		if _, ok := errors.AsType[*process.ContextExceededError](turnCmd.Error); ok {
			coordinator, err := h.processRepo.GetCoordinator()
			if err != nil {
				return nil, fmt.Errorf("failed to get coordinator: %w", err)
			}

			// Enqueue the reminder directly to the queue
			queue := h.queueRepo.GetOrCreate(coordinator.ID)

			if err := queue.Enqueue(
				prompt.BuildWorkerOutOfContextPrompt(proc.ID, proc.TaskID),
				repository.SenderSystem,
			); err != nil {
				return nil, fmt.Errorf("failed to enqueue context exceeded message: %w", err)
			}

			// Transition the worker to Failed since it cannot respond, with no phase or task,
			// and release its task (D9; see releaseTask for implementer vs reviewer). The
			// prompt above already captured the task ID for the coordinator.
			oldTaskID := proc.TaskID
			forceIdle(proc)
			proc.Status = repository.StatusFailed
			proc.LastActivityAt = time.Now()

			// Play sound to alert user
			h.soundService.Play("deny", "worker_out_of_context")

			if err := h.processRepo.Save(proc); err != nil {
				return nil, fmt.Errorf("failed to save process: %w", err)
			}
			reviewEvents, reviewNotice, err := releaseReview(h.processRepo, h.taskRepo, oldTaskID, proc.ID, "out of context")
			if err != nil {
				return nil, err
			}
			if err := releaseTask(h.taskRepo, oldTaskID, proc.ID); err != nil {
				return nil, err
			}

			// Create DeliverProcessQueuedCommand to deliver the reminder
			deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, coordinator.ID)
			if turnCmd.TraceID() != "" {
				deliverCmd.SetTraceID(turnCmd.TraceID())
			}

			result := &ProcessTurnCompleteResult{
				ProcessID:      proc.ID,
				NewStatus:      repository.StatusFailed,
				QueuedDelivery: true,
				WasNoOp:        false,
			}

			// Report the release, so the session's metadata.json drops the released task and
			// its phase (otherwise a cold resume would report the worker as still on it).
			statusEvent := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
				WithStatus(events.ProcessStatusFailed)
			if proc.Phase != nil {
				statusEvent = statusEvent.WithPhase(*proc.Phase)
			}

			followUp := []command.Command{deliverCmd}
			if reviewNotice != nil {
				followUp = append(followUp, reviewNotice)
			}
			return SuccessWithEventsAndFollowUp(result, append([]any{statusEvent}, reviewEvents...), followUp), nil
		}
	}

	// ===========================================================================
	// Coordinator Context Exceeded Error Handling
	// ===========================================================================
	// When the coordinator's context window is exhausted, we automatically trigger
	// replacement. This enables truly uninterrupted orchestration sessions.
	if turnCmd.Error != nil && proc.Role == repository.RoleCoordinator {
		if _, ok := errors.AsType[*process.ContextExceededError](turnCmd.Error); ok {
			// Mark coordinator as Failed
			proc.Status = repository.StatusFailed
			proc.LastActivityAt = time.Now()

			if err := h.processRepo.Save(proc); err != nil {
				return nil, fmt.Errorf("failed to save coordinator: %w", err)
			}

			// Play sound to alert user
			h.soundService.Play("deny", "coordinator_out_of_context")

			// Emit ProcessAutoRefreshRequired event for TUI notification
			autoRefreshEvent := events.NewProcessEvent(events.ProcessAutoRefreshRequired, proc.ID, proc.Role).
				WithStatus(events.ProcessStatusFailed)

			// Create ReplaceProcessCommand to trigger automatic coordinator replacement
			replaceCmd := command.NewReplaceProcessCommand(
				command.SourceInternal,
				repository.CoordinatorID,
				"context_exceeded_auto_refresh",
			)
			if turnCmd.TraceID() != "" {
				replaceCmd.SetTraceID(turnCmd.TraceID())
			}

			result := &ProcessTurnCompleteResult{
				ProcessID:      proc.ID,
				NewStatus:      repository.StatusFailed,
				QueuedDelivery: false,
				WasNoOp:        false,
			}

			return SuccessWithEventsAndFollowUp(result, []any{autoRefreshEvent}, []command.Command{replaceCmd}), nil
		}
	}

	// ===========================================================================
	// Observer Context Exceeded Error Handling
	// ===========================================================================
	// When the observer's context window is exhausted, we automatically trigger
	// replacement. This enables uninterrupted monitoring sessions.
	if turnCmd.Error != nil && proc.Role == repository.RoleObserver {
		if _, ok := errors.AsType[*process.ContextExceededError](turnCmd.Error); ok {
			// Mark observer as Failed
			proc.Status = repository.StatusFailed
			proc.LastActivityAt = time.Now()

			if err := h.processRepo.Save(proc); err != nil {
				return nil, fmt.Errorf("failed to save observer: %w", err)
			}

			// Play sound to alert user
			h.soundService.Play("deny", "observer_out_of_context")

			// Emit ProcessAutoRefreshRequired event for TUI notification
			autoRefreshEvent := events.NewProcessEvent(events.ProcessAutoRefreshRequired, proc.ID, proc.Role).
				WithStatus(events.ProcessStatusFailed)

			// Create ReplaceProcessCommand to trigger automatic observer replacement
			replaceCmd := command.NewReplaceProcessCommand(
				command.SourceInternal,
				repository.ObserverID,
				"context_exceeded_auto_refresh",
			)
			if turnCmd.TraceID() != "" {
				replaceCmd.SetTraceID(turnCmd.TraceID())
			}

			result := &ProcessTurnCompleteResult{
				ProcessID:      proc.ID,
				NewStatus:      repository.StatusFailed,
				QueuedDelivery: false,
				WasNoOp:        false,
			}

			return SuccessWithEventsAndFollowUp(result, []any{autoRefreshEvent}, []command.Command{replaceCmd}), nil
		}
	}

	// ===========================================================================
	// Turn completion enforcement for workers
	// ===========================================================================
	// Check exemptions FIRST (workers only, coordinators are never enforced)
	if proc.Role == repository.RoleWorker && h.enforcer != nil {
		// Skip if turn failed (crash, error, context exceeded)
		if !turnCmd.Succeeded {
			// Skip enforcement - process had an error
		} else if h.enforcer.IsNewlySpawned(proc.ID) {
			// Skip enforcement - startup turn (workers call fabric_join on first turn)
		} else {
			// Check tool calls
			missingTools := h.enforcer.CheckTurnCompletion(proc.ID, proc.Role)
			if len(missingTools) > 0 {
				if h.enforcer.ShouldRetry(proc.ID) {
					// Increment retry counter
					h.enforcer.IncrementRetry(proc.ID)

					// Generate reminder message
					reminder := h.enforcer.GetReminderMessage(proc.ID, missingTools)

					// Enqueue the reminder directly to the queue
					queue := h.queueRepo.GetOrCreate(proc.ID)
					if err := queue.Enqueue(reminder, repository.SenderSystem); err != nil {
						return nil, fmt.Errorf("failed to enqueue enforcement reminder: %w", err)
					}

					// Transition to Ready so DeliverProcessQueuedCommand can deliver the reminder
					proc.Status = repository.StatusReady
					proc.LastActivityAt = time.Now()

					// Update metrics if provided
					if turnCmd.Metrics != nil {
						proc.Metrics = turnCmd.Metrics
					}

					if err := h.processRepo.Save(proc); err != nil {
						return nil, fmt.Errorf("failed to save process: %w", err)
					}

					// Create DeliverProcessQueuedCommand to deliver the reminder
					deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, proc.ID)
					if turnCmd.TraceID() != "" {
						deliverCmd.SetTraceID(turnCmd.TraceID())
					}

					result := &ProcessTurnCompleteResult{
						ProcessID:            proc.ID,
						NewStatus:            repository.StatusReady, // Ready, pending reminder delivery
						QueuedDelivery:       true,
						WasNoOp:              false,
						EnforcementTriggered: true,
					}

					return SuccessWithEventsAndFollowUp(result, nil, []command.Command{deliverCmd}), nil
				}
				// Max retries exceeded - log warning and allow turn to complete
				h.enforcer.OnMaxRetriesExceeded(proc.ID, missingTools)
			}
		}
	}
	// ===========================================================================
	// End of turn completion enforcement
	// ===========================================================================

	// ===========================================================================
	// Startup failure handling (coordinator and workers)
	// ===========================================================================
	// First turn failed before any success → terminal failure
	// This prevents continuing when a process never established a session.
	if !proc.HasCompletedTurn && !turnCmd.Succeeded {
		// A replacement worker can be assigned a task while its first turn is still running
		// (it is saved Ready right after spawning), so release that task as on the
		// context-exceeded path. A spawned worker, the coordinator and the observer hold none.
		oldTaskID := proc.TaskID
		if proc.Role == repository.RoleWorker && oldTaskID != "" {
			forceIdle(proc)
		}
		proc.Status = repository.StatusFailed
		proc.LastActivityAt = time.Now()
		// Keep HasCompletedTurn=false since we never succeeded

		if err := h.processRepo.Save(proc); err != nil {
			return nil, fmt.Errorf("failed to save process: %w", err)
		}
		var reviewEvents []any
		var followUp []command.Command
		if proc.Role == repository.RoleWorker {
			var reviewNotice command.Command
			reviewEvents, reviewNotice, err = releaseReview(h.processRepo, h.taskRepo, oldTaskID, proc.ID, "lost at startup")
			if err != nil {
				return nil, err
			}
			if reviewNotice != nil {
				followUp = append(followUp, reviewNotice)
			}
			if err := releaseTask(h.taskRepo, oldTaskID, proc.ID); err != nil {
				return nil, err
			}
		}

		// Build error event for consumers (Initializer, etc.)
		evErr := turnCmd.Error
		if evErr == nil {
			evErr = fmt.Errorf("process %s first turn failed; exited before establishing a session", proc.ID)
		}

		errorEvent := events.NewProcessEvent(events.ProcessError, proc.ID, proc.Role).
			WithStatus(events.ProcessStatusFailed).
			WithError(evErr)

		result := &ProcessTurnCompleteResult{
			ProcessID: proc.ID,
			NewStatus: repository.StatusFailed,
			WasNoOp:   false,
		}

		return SuccessWithEventsAndFollowUp(result, append([]any{errorEvent}, reviewEvents...), followUp), nil
	}
	// ===========================================================================
	// End of startup failure handling
	// ===========================================================================

	// Track if this is the first successful turn (before we modify HasCompletedTurn)
	wasFirstSuccessfulTurn := !proc.HasCompletedTurn && turnCmd.Succeeded

	// Mark successful turn completion
	if turnCmd.Succeeded && !proc.HasCompletedTurn {
		proc.HasCompletedTurn = true
	}

	// ===========================================================================
	// Session ref capture on first successful turn
	// ===========================================================================
	// Capture session ref for crash-resilient session resumption.
	// This happens after HasCompletedTurn is set, ensuring the session is established.
	if wasFirstSuccessfulTurn && h.registry != nil {
		liveProc := h.registry.Get(proc.ID)
		if liveProc != nil {
			sessionRef := liveProc.SessionID()
			workDir := liveProc.WorkDir()

			// Update repository entity with session ID
			if sessionRef != "" {
				proc.SessionID = sessionRef
			}

			// Notify session service if notifier is configured and session ref is available
			if sessionRef != "" && h.sessionNotifier != nil {
				if err := h.sessionNotifier.NotifySessionRef(proc.ID, sessionRef, workDir); err != nil {
					log.Warn(log.CatOrch, "Failed to notify session ref",
						"processID", proc.ID, "error", err)
				}
			}
		}
	}
	// ===========================================================================
	// End of session ref capture
	// ===========================================================================

	// ===========================================================================
	// Handle failed turns after first successful turn
	// ===========================================================================
	// When a turn fails after the process has already completed at least one turn,
	// we mark it as failed and emit an error. This catches resume failures, context
	// exceeded errors, and other runtime errors that occur after the initial spawn.
	if !turnCmd.Succeeded && proc.HasCompletedTurn {
		// A worker whose turn hit a turn limit (D14) was stopped mid-task: release its
		// task as on the context-exceeded path, so the coordinator can assign it again.
		// Other failures keep today's behavior.
		releaseTimedOut := proc.Role == repository.RoleWorker && process.IsTurnTimeout(turnCmd.Error)
		oldTaskID := proc.TaskID
		if releaseTimedOut {
			forceIdle(proc)
		}
		proc.Status = repository.StatusFailed
		proc.LastActivityAt = time.Now()

		if err := h.processRepo.Save(proc); err != nil {
			return nil, fmt.Errorf("failed to save process: %w", err)
		}
		var evs []any
		var followUps []command.Command
		if releaseTimedOut {
			reviewEvents, reviewNotice, err := releaseReview(h.processRepo, h.taskRepo, oldTaskID, proc.ID, "stopped by a turn limit")
			if err != nil {
				return nil, err
			}
			if reviewNotice != nil {
				followUps = append(followUps, reviewNotice)
			}
			if err := releaseTask(h.taskRepo, oldTaskID, proc.ID); err != nil {
				return nil, err
			}
			// Report the release, so the session's metadata.json records the worker idle
			// with no task.
			statusEvent := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
				WithStatus(events.ProcessStatusFailed)
			if proc.Phase != nil {
				statusEvent = statusEvent.WithPhase(*proc.Phase)
			}
			evs = append(evs, statusEvent)
			evs = append(evs, reviewEvents...)
		}

		// Build error event for consumers
		evErr := turnCmd.Error
		if evErr == nil {
			evErr = fmt.Errorf("process %s turn failed after initial success", proc.ID)
		}

		// We change the status to Ready since this is not the first turn failure
		// During the first turn if an error occurred there would be no session id
		// to continue the conversation from
		errorEvent := events.NewProcessEvent(events.ProcessError, proc.ID, proc.Role).
			WithStatus(events.ProcessStatusReady).
			WithError(evErr)

		// Check for queued messages that accumulated while the process was Working.
		// Without this, messages queued during the (now-failed) turn are orphaned:
		// the failed turn never drains the queue, and no DeliverProcessQueued follow-up
		// is created, so the messages sit in the queue indefinitely. When recovery
		// triggers a new send_to_process, it only delivers one new message per cycle
		// while the backlog never shrinks.
		queue := h.queueRepo.GetOrCreate(proc.ID)
		queuedDelivery := !queue.IsEmpty()
		if queuedDelivery {
			deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, proc.ID)
			if turnCmd.TraceID() != "" {
				deliverCmd.SetTraceID(turnCmd.TraceID())
			}
			followUps = append(followUps, deliverCmd)
		}

		result := &ProcessTurnCompleteResult{
			ProcessID:      proc.ID,
			NewStatus:      repository.StatusFailed,
			QueuedDelivery: queuedDelivery,
			WasNoOp:        false,
		}

		return SuccessWithEventsAndFollowUp(result, append(evs, errorEvent), followUps), nil
	}
	// ===========================================================================
	// End of failed turn handling
	// ===========================================================================

	// Update process state - same for coordinator and workers
	proc.Status = repository.StatusReady
	proc.LastActivityAt = time.Now()

	// Update metrics if provided
	if turnCmd.Metrics != nil {
		proc.Metrics = turnCmd.Metrics
	}

	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to save process: %w", err)
	}

	readyEvent := events.NewProcessEvent(events.ProcessReady, proc.ID, proc.Role).
		WithStatus(events.ProcessStatusReady).
		WithTaskID(proc.TaskID)

	// Check for queued messages - same logic for both roles
	var followUps []command.Command
	queue := h.queueRepo.GetOrCreate(proc.ID)
	if !queue.IsEmpty() {
		deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, proc.ID)
		if turnCmd.TraceID() != "" {
			deliverCmd.SetTraceID(turnCmd.TraceID())
		}
		followUps = append(followUps, deliverCmd)
	}

	result := &ProcessTurnCompleteResult{
		ProcessID:      proc.ID,
		NewStatus:      repository.StatusReady,
		QueuedDelivery: len(followUps) > 0,
		WasNoOp:        false,
	}

	return SuccessWithEventsAndFollowUp(result, []any{readyEvent}, followUps), nil
}

// ProcessTurnCompleteResult contains the result of handling turn completion.
type ProcessTurnCompleteResult struct {
	ProcessID            string
	NewStatus            repository.ProcessStatus
	QueuedDelivery       bool // true if DeliverProcessQueuedCommand was added to follow-ups
	WasNoOp              bool // true if process was already Retired (idempotent)
	EnforcementTriggered bool // true if a turn completion enforcement reminder was sent
}

// ===========================================================================
// RetireProcessHandler
// ===========================================================================

// RetireProcessHandler handles CmdRetireProcess commands.
// It gracefully retires a process. Same logic for coordinator and workers.
type RetireProcessHandler struct {
	processRepo repository.ProcessRepository
	taskRepo    repository.TaskRepository
	registry    *process.ProcessRegistry
	enforcer    TurnCompletionEnforcer
}

// RetireProcessHandlerOption configures RetireProcessHandler.
type RetireProcessHandlerOption func(*RetireProcessHandler)

// WithRetireTurnEnforcer sets the turn completion enforcer for the handler.
// The enforcer is notified when a process is retired to clean up tracking state.
func WithRetireTurnEnforcer(enforcer TurnCompletionEnforcer) RetireProcessHandlerOption {
	return func(h *RetireProcessHandler) {
		h.enforcer = enforcer
	}
}

// WithRetireTaskRepository sets the task repository, so retiring an implementer also releases
// the review of its task (perles-68x). Without it, retire leaves task state alone.
func WithRetireTaskRepository(taskRepo repository.TaskRepository) RetireProcessHandlerOption {
	return func(h *RetireProcessHandler) {
		h.taskRepo = taskRepo
	}
}

// NewRetireProcessHandler creates a new RetireProcessHandler.
func NewRetireProcessHandler(
	processRepo repository.ProcessRepository,
	registry *process.ProcessRegistry,
	opts ...RetireProcessHandlerOption,
) *RetireProcessHandler {
	h := &RetireProcessHandler{
		processRepo: processRepo,
		registry:    registry,
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a RetireProcessCommand.
// Updates status to Retired and stops the process in registry.
// Same logic for coordinator and workers.
func (h *RetireProcessHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	retireCmd := cmd.(*command.RetireProcessCommand)

	// Get process from repository
	proc, err := h.processRepo.Get(retireCmd.ProcessID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// Handle idempotency: if already retired, return success
	if proc.Status == repository.StatusRetired {
		return SuccessResult(&RetireProcessResult{
			ProcessID: proc.ID,
			WasNoOp:   true,
		}), nil
	}

	// Update process status
	proc.Status = repository.StatusRetired
	proc.RetiredAt = time.Now()

	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to save process: %w", err)
	}

	// Stop the live process in registry
	if h.registry != nil {
		liveProcess := h.registry.Get(retireCmd.ProcessID)
		if liveProcess != nil {
			liveProcess.SetRetired(true)
			liveProcess.Stop()
		}
	}

	// Clean up turn completion tracking state to prevent memory leaks
	if h.enforcer != nil {
		h.enforcer.CleanupProcess(retireCmd.ProcessID)
	}

	// A retired implementer can no longer receive a verdict, so its review is released, once
	// the retire itself is done. Best effort: the process is already retired and stopped, and
	// assign_task releases any review still left on the entry it overwrites. The implementer
	// keeps its TaskID (for the retired event); assign_task treats a Retired implementer as
	// released (D20).
	var reviewEvents []any
	var followUp []command.Command
	if proc.Role == repository.RoleWorker {
		var notify command.Command
		reviewEvents, notify, err = releaseReview(h.processRepo, h.taskRepo, proc.TaskID, proc.ID, "retired")
		if err != nil {
			log.Warn(log.CatOrch, "Failed to release the retired implementer's review",
				"processID", proc.ID, "taskID", proc.TaskID, "error", err)
		}
		if notify != nil {
			followUp = append(followUp, notify)
		}
	}

	// Emit ProcessStatusChange event
	event := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
		WithStatus(events.ProcessStatusRetired).
		WithTaskID(proc.TaskID)

	result := &RetireProcessResult{
		ProcessID: proc.ID,
		WasNoOp:   false,
	}

	return SuccessWithEventsAndFollowUp(result, append([]any{event}, reviewEvents...), followUp), nil
}

// RetireProcessResult contains the result of retiring a process.
type RetireProcessResult struct {
	ProcessID string
	WasNoOp   bool // true if process was already retired
}

// ===========================================================================
// SpawnProcessHandler
// ===========================================================================

// SpawnProcessHandler handles CmdSpawnProcess commands.
// This is one of the two handlers with role-specific branching:
// - Coordinator: uses CoordinatorID, coordinator system prompt/MCP config, enforces singleton
// - Worker: generates unique ID, worker system prompt/MCP config
type SpawnProcessHandler struct {
	processRepo repository.ProcessRepository
	registry    *process.ProcessRegistry
	spawner     UnifiedProcessSpawner
	enforcer    TurnCompletionEnforcer
	tracer      trace.Tracer
}

// SpawnProcessHandlerOption configures SpawnProcessHandler.
type SpawnProcessHandlerOption func(*SpawnProcessHandler)

// WithUnifiedSpawner sets the process spawner for unified architecture.
func WithUnifiedSpawner(spawner UnifiedProcessSpawner) SpawnProcessHandlerOption {
	return func(h *SpawnProcessHandler) {
		h.spawner = spawner
	}
}

// WithTurnEnforcer sets the turn completion enforcer for spawn tracking.
// The enforcer is notified when a process is spawned so the first turn is exempt from enforcement.
func WithTurnEnforcer(enforcer TurnCompletionEnforcer) SpawnProcessHandlerOption {
	return func(h *SpawnProcessHandler) {
		h.enforcer = enforcer
	}
}

// WithSpawnProcessTracer sets the tracer for span instrumentation.
// If tracer is nil, the handler keeps its default noop tracer.
func WithSpawnProcessTracer(tracer trace.Tracer) SpawnProcessHandlerOption {
	return func(h *SpawnProcessHandler) {
		if tracer != nil {
			h.tracer = tracer
		}
	}
}

// NewSpawnProcessHandler creates a new SpawnProcessHandler.
func NewSpawnProcessHandler(
	processRepo repository.ProcessRepository,
	registry *process.ProcessRegistry,
	opts ...SpawnProcessHandlerOption,
) *SpawnProcessHandler {
	h := &SpawnProcessHandler{
		processRepo: processRepo,
		registry:    registry,
		tracer:      noop.NewTracerProvider().Tracer("noop"),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a SpawnProcessCommand.
// Role-specific branching for ID generation, constraints, and configuration.
func (h *SpawnProcessHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	spawnCmd := cmd.(*command.SpawnProcessCommand)

	// Create child span for handler-specific tracing
	var span trace.Span
	ctx, span = h.tracer.Start(ctx, tracing.SpanPrefixHandler+"spawn_process",
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	// Set handler-specific attributes
	span.SetAttributes(
		attribute.String(tracing.AttrProcessRole, string(spawnCmd.Role)),
	)

	// Execute with span error recording
	result, err := h.handleSpawn(ctx, spawnCmd, span)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetStatus(codes.Ok, "")
	}
	return result, err
}

// handleSpawn executes the spawn process logic with optional span event recording.
func (h *SpawnProcessHandler) handleSpawn(ctx context.Context, spawnCmd *command.SpawnProcessCommand, span trace.Span) (*command.CommandResult, error) {
	var processID string

	switch spawnCmd.Role {
	case repository.RoleCoordinator:
		// Coordinator-specific logic
		processID = repository.CoordinatorID

		// Enforce singleton constraint
		if _, err := h.processRepo.GetCoordinator(); err == nil {
			return nil, ErrCoordinatorExists
		}
	case repository.RoleObserver:
		// Observer-specific logic
		processID = repository.ObserverID

		// Enforce singleton constraint (only one observer at a time)
		if _, err := h.processRepo.Get(repository.ObserverID); err == nil {
			return nil, ErrObserverExists
		}
	default:
		// Worker-specific logic
		processID = nextWorkerID(h.processRepo)
	}

	// Override with provided ProcessID if specified
	if spawnCmd.ProcessID != "" {
		processID = spawnCmd.ProcessID
	}

	// Update span with resolved process ID
	if span != nil {
		span.SetAttributes(attribute.String(tracing.AttrProcessID, processID))
	}

	// Create process entity
	proc := &repository.Process{
		ID:             processID,
		Role:           spawnCmd.Role,
		Status:         repository.StatusPending,
		CreatedAt:      time.Now(),
		LastActivityAt: time.Now(),
		AgentType:      spawnCmd.AgentType,
	}

	// Save to repository
	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to save process: %w", err)
	}

	// Spawn live process if spawner is configured
	var liveProcess *process.Process
	if h.spawner != nil {
		// Build spawn options from command
		opts := SpawnOptions{
			AgentType:      spawnCmd.AgentType,
			WorkflowConfig: spawnCmd.WorkflowConfig,
		}

		var err error
		liveProcess, err = h.spawner.SpawnProcess(ctx, processID, spawnCmd.Role, opts)
		if err != nil {
			// Rollback repository save - but for in-memory this isn't critical
			return nil, fmt.Errorf("failed to spawn process: %w", err)
		}

		// Register in registry
		if h.registry != nil {
			h.registry.Register(liveProcess)
		}
	}

	// Update status to Working if we spawned a live process (it's running its first turn).
	// Status transitions to Ready when the first turn completes via ProcessTurnCompleteHandler.
	// If no spawner (tests), set to Ready for backward compatibility.
	if liveProcess != nil {
		proc.Status = repository.StatusWorking
	} else {
		proc.Status = repository.StatusReady
	}
	_ = h.processRepo.Save(proc)

	// Mark process as newly spawned for turn completion enforcement exemption.
	// The first turn after spawn is exempt (workers call fabric_join).
	if h.enforcer != nil {
		h.enforcer.MarkAsNewlySpawned(processID)
	}

	// Emit ProcessSpawned event
	event := events.NewProcessEvent(events.ProcessSpawned, processID, spawnCmd.Role).
		WithStatus(proc.Status)

	result := &SpawnProcessResult{
		ProcessID: processID,
		Role:      spawnCmd.Role,
	}

	return SuccessWithEvents(result, event), nil
}

// nextWorkerID returns the next worker ID, worker-N with N one more than the highest worker
// number in processRepo. Workers() includes retired and failed workers, so an ID is never
// reused. Spawn and replace both use it (D12).
func nextWorkerID(processRepo repository.ProcessRepository) string {
	maxNum := 0
	for _, w := range processRepo.Workers() {
		var num int
		if _, err := fmt.Sscanf(w.ID, "worker-%d", &num); err == nil {
			if num > maxNum {
				maxNum = num
			}
		}
	}
	return fmt.Sprintf("worker-%d", maxNum+1)
}

// SpawnProcessResult contains the result of spawning a process.
type SpawnProcessResult struct {
	ProcessID string
	Role      repository.ProcessRole
}

// GetProcessID returns the process ID for interface compatibility.
func (r *SpawnProcessResult) GetProcessID() string {
	return r.ProcessID
}

// ===========================================================================
// ReplaceProcessHandler
// ===========================================================================

// WorkflowStateProvider provides access to workflow state for coordinator replacement.
// Implementations must be thread-safe.
type WorkflowStateProvider interface {
	// GetActiveWorkflowState returns the current workflow state, or nil if no workflow is active.
	GetActiveWorkflowState() (*workflow.WorkflowState, error)
}

// SessionDirProvider provides the session directory path.
// Implementations must be thread-safe.
type SessionDirProvider interface {
	// GetSessionDir returns the session directory path.
	GetSessionDir() string
}

// ReplaceProcessHandler handles CmdReplaceProcess commands.
// This is one of the two handlers with role-specific branching:
// - Coordinator: context window refresh with handoff prompt
// - Worker: simple retire and spawn replacement
type ReplaceProcessHandler struct {
	processRepo           repository.ProcessRepository
	taskRepo              repository.TaskRepository
	registry              *process.ProcessRegistry
	spawner               UnifiedProcessSpawner
	workflowStateProvider WorkflowStateProvider
	sessionDirProvider    SessionDirProvider
	uncommittedCheck      UncommittedChangesChecker
}

// ReplaceProcessHandlerOption configures ReplaceProcessHandler.
type ReplaceProcessHandlerOption func(*ReplaceProcessHandler)

// WithReplaceSpawner sets the process spawner for replacement.
func WithReplaceSpawner(spawner UnifiedProcessSpawner) ReplaceProcessHandlerOption {
	return func(h *ReplaceProcessHandler) {
		h.spawner = spawner
	}
}

// WithReplaceTaskRepository sets the task repository, so replacing a worker releases its task
// as interrupted. Without it the task entry is left as is.
func WithReplaceTaskRepository(taskRepo repository.TaskRepository) ReplaceProcessHandlerOption {
	return func(h *ReplaceProcessHandler) {
		h.taskRepo = taskRepo
	}
}

// WithWorkflowStateProvider sets the workflow state provider for coordinator replacement.
// When provided and the replacement reason is "context_exceeded_auto_refresh", the handler
// will check for an active workflow and use a continuation prompt instead of the standard
// replace prompt, enabling autonomous workflow resumption.
func WithWorkflowStateProvider(provider WorkflowStateProvider) ReplaceProcessHandlerOption {
	return func(h *ReplaceProcessHandler) {
		h.workflowStateProvider = provider
	}
}

// WithSessionDirProvider sets the session directory provider for the handler.
// This is required for Observer replacement to build the resume prompt.
func WithSessionDirProvider(p SessionDirProvider) ReplaceProcessHandlerOption {
	return func(h *ReplaceProcessHandler) {
		h.sessionDirProvider = p
	}
}

// WithReplaceUncommittedChangesChecker sets the check run after a worker is replaced. When it
// reports uncommitted changes (or fails), the replace still succeeds, with a warning in the
// result (and so in the replace_worker tool result) and a ProcessOutput event (D13). Nil means
// no check.
func WithReplaceUncommittedChangesChecker(check UncommittedChangesChecker) ReplaceProcessHandlerOption {
	return func(h *ReplaceProcessHandler) {
		h.uncommittedCheck = check
	}
}

// NewReplaceProcessHandler creates a new ReplaceProcessHandler.
func NewReplaceProcessHandler(
	processRepo repository.ProcessRepository,
	registry *process.ProcessRegistry,
	opts ...ReplaceProcessHandlerOption,
) *ReplaceProcessHandler {
	h := &ReplaceProcessHandler{
		processRepo: processRepo,
		registry:    registry,
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a ReplaceProcessCommand.
// Role-specific branching for coordinator handoff vs worker restart.
func (h *ReplaceProcessHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	replaceCmd := cmd.(*command.ReplaceProcessCommand)

	// Get process from repository
	proc, err := h.processRepo.Get(replaceCmd.ProcessID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	if proc.IsCoordinator() {
		return h.replaceCoordinator(ctx, proc)
	}
	if proc.IsObserver() {
		return h.replaceObserver(ctx, proc)
	}
	return h.replaceWorker(ctx, proc, replaceCmd.Source())
}

// replaceCoordinator handles coordinator replacement with context handoff.
// Unlike workers, coordinators receive a handoff prompt via BuildReplacePrompt() that provides
// context about the replacement (why it happened, what state to recover). This enables the new
// coordinator to understand its role in an ongoing session and recover orchestration state.
//
// For auto-refresh scenarios (reason="context_exceeded_auto_refresh") with an active workflow,
// the handler uses BuildWorkflowContinuationPrompt instead, which includes the workflow content
// and instructs the coordinator to resume autonomously without waiting for user input.
//
// This method uses spawn-before-retire ordering to prevent unrecoverable session state:
// 1. Mark old coordinator StatusRetiring (still active, rejecting new messages)
// 2. Build replacement prompt (workflow-aware if auto-refresh with active workflow)
// 3. Spawn new coordinator FIRST
// 4. If spawn fails: restore old to StatusReady, return error
// 5. Stop old coordinator process
// 6. Mark old coordinator StatusRetired
// 7. Update registry (unregister old, register new)
// 8. Save new coordinator as StatusReady
func (h *ReplaceProcessHandler) replaceCoordinator(ctx context.Context, proc *repository.Process) (*command.CommandResult, error) {
	// Step 1: Mark old coordinator as Retiring (not Retired yet)
	// This intermediate state signals that the coordinator should reject new messages
	// but is still active until replacement succeeds.
	proc.Status = repository.StatusRetiring
	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to mark coordinator as retiring: %w", err)
	}

	// Step 2: Build replacement prompt
	replacePrompt := h.buildReplacementPrompt()

	// Step 3: Spawn new coordinator FIRST (before stopping old)
	var newLiveProcess *process.Process
	if h.spawner != nil {
		opts := SpawnOptions{
			InitialPromptOverride: replacePrompt,
		}
		var err error
		newLiveProcess, err = h.spawner.SpawnProcess(ctx, repository.CoordinatorID, repository.RoleCoordinator, opts)
		if err != nil {
			// Step 4: Spawn failed - restore old coordinator to StatusReady
			// This is the key safety feature: old coordinator remains operational
			proc.Status = repository.StatusReady
			if saveErr := h.processRepo.Save(proc); saveErr != nil {
				log.Warn(log.CatOrch, "Failed to restore coordinator status after spawn failure",
					"processID", proc.ID, "saveError", saveErr, "spawnError", err)
			}
			return nil, fmt.Errorf("failed to spawn new coordinator: %w", err)
		}
	}

	// Step 5: Stop old coordinator process
	if h.registry != nil {
		oldProcess := h.registry.Get(proc.ID)
		if oldProcess != nil {
			oldProcess.Stop()
		}
	}

	// Step 6: Mark old coordinator as Retired
	proc.Status = repository.StatusRetired
	proc.RetiredAt = time.Now()
	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to retire old coordinator: %w", err)
	}

	// Step 7: Update registry (unregister old, register new)
	if h.registry != nil && newLiveProcess != nil {
		h.registry.Unregister(proc.ID)
		h.registry.Register(newLiveProcess)
	}

	// Step 8: Create and save new coordinator entity as Ready
	newProc := &repository.Process{
		ID:             repository.CoordinatorID,
		Role:           repository.RoleCoordinator,
		Status:         repository.StatusReady,
		CreatedAt:      time.Now(),
		LastActivityAt: time.Now(),
	}
	if err := h.processRepo.Save(newProc); err != nil {
		return nil, fmt.Errorf("failed to save new coordinator: %w", err)
	}

	// Emit events
	var resultEvents []any

	// Old coordinator retired
	retiredEvent := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, events.RoleCoordinator).
		WithStatus(events.ProcessStatusRetired)
	resultEvents = append(resultEvents, retiredEvent)

	// New coordinator spawned
	spawnedEvent := events.NewProcessEvent(events.ProcessSpawned, repository.CoordinatorID, events.RoleCoordinator).
		WithStatus(newProc.Status)
	resultEvents = append(resultEvents, spawnedEvent)

	result := &ReplaceProcessResult{
		OldProcessID: proc.ID,
		NewProcessID: repository.CoordinatorID,
		Role:         repository.RoleCoordinator,
	}

	return SuccessWithEvents(result, resultEvents...), nil
}

// replaceObserver handles Observer replacement following spawn-before-retire pattern.
// This ensures reliability: if spawn fails, the old observer is restored.
//
// Unlike coordinators which have workflow state to preserve, and workers which are stateless,
// the Observer has accumulated observation context in its notes file. The replacement Observer
// receives a resume prompt that instructs it to:
// - Read the existing notes file for context recovery
// - Check fabric inbox for messages since refresh
// - Re-subscribe to all channels (subscriptions don't persist)
// - Resume passive observation
//
// === SPAWN-BEFORE-RETIRE PATTERN ===
// Step 1: Mark old observer as Retiring (still in repo, prevents confusion)
// Step 2: Build ObserverResumePrompt with session directory
// Step 3: Spawn new observer with resume prompt
// Step 4: If spawn fails, restore old observer to StatusReady
// Step 5: Stop old observer headless process
// Step 6: Mark old observer as Retired
// Step 7: Update registry (unregister old, register new)
// Step 8: Save new observer as Ready
// Step 9: Emit ProcessSpawned event
func (h *ReplaceProcessHandler) replaceObserver(ctx context.Context, proc *repository.Process) (*command.CommandResult, error) {
	// Step 1: Mark old observer as Retiring (not Retired yet)
	// This intermediate state signals that the observer should reject new messages
	// but is still active until replacement succeeds.
	proc.Status = repository.StatusRetiring
	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to mark observer as retiring: %w", err)
	}

	// Step 2: Build ObserverResumePrompt with session directory
	// Get session directory for resume prompt
	sessionDir := ""
	if h.sessionDirProvider != nil {
		sessionDir = h.sessionDirProvider.GetSessionDir()
	}

	// Build resume prompt - ObserverResumePrompt handles the session directory in its output
	var resumePrompt string
	if sessionDir != "" {
		resumePrompt = roles.ObserverResumePrompt(sessionDir)
	} else {
		// Fallback: use generic prompt that instructs fabric_history recovery
		// The ObserverResumePrompt already handles this case via the fallback text in the prompt
		resumePrompt = roles.ObserverResumePrompt("")
	}

	// Step 3: Spawn new observer FIRST (before stopping old)
	var newLiveProcess *process.Process
	if h.spawner != nil {
		opts := SpawnOptions{
			InitialPromptOverride: resumePrompt,
		}
		var err error
		newLiveProcess, err = h.spawner.SpawnProcess(ctx, repository.ObserverID, repository.RoleObserver, opts)
		if err != nil {
			// Step 4: Spawn failed - restore old observer to StatusReady
			// This is the key safety feature: old observer remains operational
			proc.Status = repository.StatusReady
			if saveErr := h.processRepo.Save(proc); saveErr != nil {
				log.Warn(log.CatOrch, "Failed to restore observer status after spawn failure",
					"processID", proc.ID, "saveError", saveErr, "spawnError", err)
			}
			return nil, fmt.Errorf("failed to spawn new observer: %w", err)
		}
	}

	// Step 5: Stop old observer process
	if h.registry != nil {
		oldProcess := h.registry.Get(proc.ID)
		if oldProcess != nil {
			oldProcess.Stop()
		}
	}

	// Step 6: Mark old observer as Retired
	proc.Status = repository.StatusRetired
	proc.RetiredAt = time.Now()
	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to retire old observer: %w", err)
	}

	// Step 7: Update registry (unregister old, register new)
	if h.registry != nil && newLiveProcess != nil {
		h.registry.Unregister(proc.ID)
		h.registry.Register(newLiveProcess)
	}

	// Step 8: Create and save new observer entity as Ready
	newProc := &repository.Process{
		ID:             repository.ObserverID,
		Role:           repository.RoleObserver,
		Status:         repository.StatusReady,
		CreatedAt:      time.Now(),
		LastActivityAt: time.Now(),
	}
	if err := h.processRepo.Save(newProc); err != nil {
		return nil, fmt.Errorf("failed to save new observer: %w", err)
	}

	// Step 9: Emit events
	var resultEvents []any

	// Old observer retired
	retiredEvent := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, events.RoleObserver).
		WithStatus(events.ProcessStatusRetired)
	resultEvents = append(resultEvents, retiredEvent)

	// New observer spawned
	spawnedEvent := events.NewProcessEvent(events.ProcessSpawned, repository.ObserverID, events.RoleObserver).
		WithStatus(newProc.Status)
	resultEvents = append(resultEvents, spawnedEvent)

	result := &ReplaceProcessResult{
		OldProcessID: proc.ID,
		NewProcessID: repository.ObserverID,
		Role:         repository.RoleObserver,
	}

	return SuccessWithEvents(result, resultEvents...), nil
}

// replaceWorker handles worker replacement with simple retire and spawn.
// Workers do NOT receive a handoff prompt (unlike coordinators) because workers are stateless
// task executors. Each worker receives fresh task assignments from the coordinator, so there's
// no context to hand off - the coordinator maintains all orchestration state and will simply
// assign new work to the replacement worker.
func (h *ReplaceProcessHandler) replaceWorker(ctx context.Context, proc *repository.Process, source command.CommandSource) (*command.CommandResult, error) {
	newWorkerID := nextWorkerID(h.processRepo)

	// Stop the old worker
	if h.registry != nil {
		oldProcess := h.registry.Get(proc.ID)
		if oldProcess != nil {
			oldProcess.SetRetired(true)
			oldProcess.Stop()
		}
	}

	// Mark old as retired, with no phase or task, and release its task (D8): an implemented
	// task becomes interrupted so it can be assigned to the replacement, a review goes back
	// to awaiting a reviewer. The task ID is kept for the retired event.
	oldTaskID := proc.TaskID
	var implementedTaskID string
	if h.uncommittedCheck != nil {
		implementedTaskID = implementedTask(h.taskRepo, oldTaskID, proc.ID)
	}
	forceIdle(proc)
	proc.Status = repository.StatusRetired
	proc.RetiredAt = time.Now()
	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to retire old worker: %w", err)
	}
	reviewEvents, reviewNotice, err := releaseReview(h.processRepo, h.taskRepo, oldTaskID, proc.ID, "replaced")
	if err != nil {
		return nil, fmt.Errorf("failed to release old worker's review: %w", err)
	}
	if err := releaseTask(h.taskRepo, oldTaskID, proc.ID); err != nil {
		return nil, fmt.Errorf("failed to release old worker's task: %w", err)
	}

	// Create new worker entity
	newProc := &repository.Process{
		ID:             newWorkerID,
		Role:           repository.RoleWorker,
		Status:         repository.StatusPending,
		CreatedAt:      time.Now(),
		LastActivityAt: time.Now(),
	}

	if err := h.processRepo.Save(newProc); err != nil {
		return nil, fmt.Errorf("failed to save new worker: %w", err)
	}

	// Spawn new worker process
	if h.spawner != nil {
		// Replacement workers use generic agent type (agent type is not preserved across replacements)
		newLiveProcess, err := h.spawner.SpawnProcess(ctx, newWorkerID, repository.RoleWorker, SpawnOptions{})
		if err != nil {
			return nil, fmt.Errorf("failed to spawn new worker: %w", err)
		}

		if h.registry != nil {
			h.registry.Unregister(proc.ID)
			h.registry.Register(newLiveProcess)
		}
	}

	// Update status to Ready (spawner success or no spawner = ready for tests)
	newProc.Status = repository.StatusReady
	if err := h.processRepo.Save(newProc); err != nil {
		return nil, fmt.Errorf("failed to save new worker as ready: %w", err)
	}

	// Emit events
	var resultEvents []any

	// Warn, don't refuse (D13): the replaced worker may leave partial edits in the shared
	// worktree. The coordinator sees the warning in the replace_worker tool result; a replace
	// from elsewhere (the dashboard's /replace) also queues it for the coordinator. The warning
	// event is on the old worker, so it goes before the retired event: nothing may follow that.
	warning := uncommittedChangesWarning(h.uncommittedCheck, proc.ID, implementedTaskID, "replaced")
	warningEvent, notify := uncommittedChangesNotice(warning, proc, oldTaskID, h.processRepo, source != command.SourceMCPTool)
	if warningEvent != nil {
		resultEvents = append(resultEvents, warningEvent)
	}

	// Old worker retired
	retiredEvent := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, events.RoleWorker).
		WithStatus(events.ProcessStatusRetired).
		WithTaskID(oldTaskID)
	resultEvents = append(resultEvents, retiredEvent)

	// New worker spawned
	spawnedEvent := events.NewProcessEvent(events.ProcessSpawned, newWorkerID, events.RoleWorker).
		WithStatus(newProc.Status)
	resultEvents = append(resultEvents, spawnedEvent)

	resultEvents = append(resultEvents, reviewEvents...)
	var followUp []command.Command
	if reviewNotice != nil {
		followUp = append(followUp, reviewNotice)
	}
	if notify != nil {
		followUp = append(followUp, notify)
	}

	result := &ReplaceProcessResult{
		OldProcessID: proc.ID,
		NewProcessID: newWorkerID,
		Role:         repository.RoleWorker,
		Warning:      warning,
	}

	return SuccessWithEventsAndFollowUp(result, resultEvents, followUp), nil
}

// buildReplacementPrompt determines which prompt to use for coordinator replacement.
// For auto-refresh (reason="context_exceeded_auto_refresh") with an active workflow,
// it uses BuildWorkflowContinuationPrompt for autonomous resumption.
// Otherwise, it uses the standard BuildReplacePrompt that waits for user direction.
func (h *ReplaceProcessHandler) buildReplacementPrompt() string {
	// Check for auto-refresh with active workflow
	if h.workflowStateProvider != nil {
		workflowState, err := h.workflowStateProvider.GetActiveWorkflowState()
		if err != nil {
			log.Warn(log.CatOrch, "Failed to get workflow state for replacement prompt", "error", err)
		} else if workflowState != nil && workflowState.IsActive() {
			return prompt.BuildWorkflowContinuationPrompt(workflowState)
		}
	}

	// Default: use standard replace prompt that waits for user direction
	return prompt.BuildReplacePrompt()
}

// ReplaceProcessResult contains the result of replacing a process.
type ReplaceProcessResult struct {
	OldProcessID string
	NewProcessID string
	Role         repository.ProcessRole
	// Warning is the uncommitted-changes warning for a replaced worker (D13), "" when the
	// worktree is clean, there is no check, or the process is not a worker.
	Warning string
}

// GetWarning returns the uncommitted-changes warning, so the adapter can add it to the
// replace_worker tool result without importing this package.
func (r *ReplaceProcessResult) GetWarning() string {
	return r.Warning
}

// ===========================================================================
// PauseProcessHandler
// ===========================================================================

// PauseProcessHandler handles CmdPauseProcess commands.
// It transitions a process from Ready/Working → Paused.
// Also stops the live process in the registry to kill the AI subprocess.
// Same logic for both coordinator and workers.
type PauseProcessHandler struct {
	processRepo repository.ProcessRepository
	registry    *process.ProcessRegistry
}

// PauseProcessHandlerOption configures PauseProcessHandler.
type PauseProcessHandlerOption func(*PauseProcessHandler)

// WithPauseRegistry sets the process registry for stopping live processes.
func WithPauseRegistry(registry *process.ProcessRegistry) PauseProcessHandlerOption {
	return func(h *PauseProcessHandler) {
		h.registry = registry
	}
}

// NewPauseProcessHandler creates a new PauseProcessHandler.
func NewPauseProcessHandler(processRepo repository.ProcessRepository, opts ...PauseProcessHandlerOption) *PauseProcessHandler {
	h := &PauseProcessHandler{
		processRepo: processRepo,
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a PauseProcessCommand.
// Transitions Ready/Working → Paused with idempotent handling.
func (h *PauseProcessHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	pauseCmd := cmd.(*command.PauseProcessCommand)

	// Get process from repository
	proc, err := h.processRepo.Get(pauseCmd.ProcessID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// Handle idempotency: if already paused, return success
	if proc.Status == repository.StatusPaused {
		return SuccessResult(&PauseProcessResult{
			ProcessID: proc.ID,
			WasNoOp:   true,
		}), nil
	}

	// Check if process is in a terminal state
	if proc.Status.IsTerminal() {
		return nil, ErrProcessRetired
	}

	// Only Ready or Working can transition to Paused
	if proc.Status != repository.StatusReady && proc.Status != repository.StatusWorking {
		return nil, fmt.Errorf("cannot pause process in status %s: only ready or working processes can be paused", proc.Status)
	}

	// Update process status
	proc.Status = repository.StatusPaused
	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to save process: %w", err)
	}

	// Stop the live process in registry to kill the AI subprocess
	if h.registry != nil {
		liveProcess := h.registry.Get(pauseCmd.ProcessID)
		if liveProcess != nil {
			liveProcess.Stop()
		}
	}

	// Emit ProcessStatusChange event
	event := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
		WithStatus(events.ProcessStatusPaused).
		WithTaskID(proc.TaskID)

	result := &PauseProcessResult{
		ProcessID: proc.ID,
		WasNoOp:   false,
	}

	return SuccessWithEvents(result, event), nil
}

// PauseProcessResult contains the result of pausing a process.
type PauseProcessResult struct {
	ProcessID string
	WasNoOp   bool // true if process was already paused
}

// ===========================================================================
// ResumeProcessHandler
// ===========================================================================

// ResumeProcessHandler handles CmdResumeProcess commands.
// It transitions a process from Paused → Ready and triggers queue drain if needed.
// Same logic for both coordinator and workers.
type ResumeProcessHandler struct {
	processRepo repository.ProcessRepository
	queueRepo   repository.QueueRepository
}

// NewResumeProcessHandler creates a new ResumeProcessHandler.
func NewResumeProcessHandler(
	processRepo repository.ProcessRepository,
	queueRepo repository.QueueRepository,
) *ResumeProcessHandler {
	return &ResumeProcessHandler{
		processRepo: processRepo,
		queueRepo:   queueRepo,
	}
}

// Handle processes a ResumeProcessCommand.
// Transitions Paused → Ready with idempotent handling.
// Triggers queue drain if messages pending.
func (h *ResumeProcessHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	resumeCmd := cmd.(*command.ResumeProcessCommand)

	// Get process from repository
	proc, err := h.processRepo.Get(resumeCmd.ProcessID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// Handle idempotency: if already Ready or Working, return success
	if proc.Status == repository.StatusReady || proc.Status == repository.StatusWorking {
		return SuccessResult(&ResumeProcessResult{
			ProcessID: proc.ID,
			WasNoOp:   true,
		}), nil
	}

	// Check if process is in a terminal state
	if proc.Status.IsTerminal() {
		return nil, ErrProcessRetired
	}

	// Only Paused or Stopped can be resumed
	if proc.Status != repository.StatusPaused && proc.Status != repository.StatusStopped {
		return nil, fmt.Errorf("cannot resume process in status %s: only paused or stopped processes can be resumed", proc.Status)
	}

	// Update process status to Ready
	proc.Status = repository.StatusReady
	proc.LastActivityAt = time.Now()
	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to save process: %w", err)
	}

	// Emit ProcessStatusChange event
	event := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
		WithStatus(events.ProcessStatusReady).
		WithTaskID(proc.TaskID)

	// Check for queued messages - trigger drain if pending
	var followUps []command.Command
	queue := h.queueRepo.GetOrCreate(proc.ID)
	if !queue.IsEmpty() {
		deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, proc.ID)
		if resumeCmd.TraceID() != "" {
			deliverCmd.SetTraceID(resumeCmd.TraceID())
		}
		followUps = append(followUps, deliverCmd)
	}

	result := &ResumeProcessResult{
		ProcessID:      proc.ID,
		WasNoOp:        false,
		QueuedDelivery: len(followUps) > 0,
	}

	return SuccessWithEventsAndFollowUp(result, []any{event}, followUps), nil
}

// ResumeProcessResult contains the result of resuming a process.
type ResumeProcessResult struct {
	ProcessID      string
	WasNoOp        bool // true if process was already ready/working
	QueuedDelivery bool // true if DeliverProcessQueuedCommand was added to follow-ups
}
