// Package handler provides command handlers for the v2 orchestration architecture.
// This file contains handlers for state transition commands: ReportComplete and ReportVerdict.
// These are high-risk handlers that manage critical state machine transitions.
// These handlers use the unified ProcessRepository for process state management.
package handler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/tracing"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
	"github.com/zjrosen/perles/internal/sound"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// ===========================================================================
// Valid Phase Transitions (State Machine)
// ===========================================================================

// ValidTransitions defines the allowed state machine transitions.
// Map key is the "from" phase, value is a slice of valid "to" phases.
// setPhase (phase.go) checks every guarded phase write against this table.
//
// AddressingFeedback -> AddressingFeedback is the only self-edge, and it is explicit on
// purpose: a DENIED verdict already moves the implementer to AddressingFeedback, and the
// coordinator then calls assign_review_feedback, which moves it there again (D2, 5d3188a).
// There is no generic from == to rule, so any other repeated transition is still rejected.
var ValidTransitions = map[events.ProcessPhase][]events.ProcessPhase{
	events.ProcessPhaseIdle:               {events.ProcessPhaseImplementing, events.ProcessPhaseReviewing},
	events.ProcessPhaseImplementing:       {events.ProcessPhaseAwaitingReview, events.ProcessPhaseIdle}, // idle on cancel/error
	events.ProcessPhaseAwaitingReview:     {events.ProcessPhaseCommitting, events.ProcessPhaseAddressingFeedback, events.ProcessPhaseIdle},
	events.ProcessPhaseReviewing:          {events.ProcessPhaseIdle},
	events.ProcessPhaseAddressingFeedback: {events.ProcessPhaseAwaitingReview, events.ProcessPhaseAddressingFeedback, events.ProcessPhaseIdle},
	events.ProcessPhaseCommitting:         {events.ProcessPhaseIdle},
}

// IsValidTransition checks if transitioning from one phase to another is valid.
func IsValidTransition(from, to events.ProcessPhase) bool {
	validTos, ok := ValidTransitions[from]
	if !ok {
		return false
	}
	return slices.Contains(validTos, to)
}

// ===========================================================================
// ReportCompleteHandler
// ===========================================================================

// ReportCompleteHandler handles CmdReportComplete commands.
// It transitions a process from Implementing to AwaitingReview phase when they report
// their implementation is complete. This handler maintains the callback-before-event
// invariant by checking if the queue has pending messages and creating a DeliverQueued
// follow-up command before the Ready event is emitted.
type ReportCompleteHandler struct {
	processRepo repository.ProcessRepository
	taskRepo    repository.TaskRepository
	queueRepo   repository.QueueRepository
	bdExecutor  taskpkg.TaskExecutor
}

// ReportCompleteHandlerOption configures ReportCompleteHandler.
type ReportCompleteHandlerOption func(*ReportCompleteHandler)

// WithReportCompleteBDExecutor sets the BD executor for task comments.
// Note: bdExecutor is required and must not be nil.
func WithReportCompleteBDExecutor(executor taskpkg.TaskExecutor) ReportCompleteHandlerOption {
	return func(h *ReportCompleteHandler) {
		h.bdExecutor = executor
	}
}

// NewReportCompleteHandler creates a new ReportCompleteHandler.
// Panics if bdExecutor is not provided via WithReportCompleteBDExecutor option.
func NewReportCompleteHandler(
	processRepo repository.ProcessRepository,
	taskRepo repository.TaskRepository,
	queueRepo repository.QueueRepository,
	opts ...ReportCompleteHandlerOption,
) *ReportCompleteHandler {
	h := &ReportCompleteHandler{
		processRepo: processRepo,
		taskRepo:    taskRepo,
		queueRepo:   queueRepo,
	}
	for _, opt := range opts {
		opt(h)
	}
	if h.bdExecutor == nil {
		panic("bdExecutor is required for ReportCompleteHandler")
	}
	return h
}

// Handle processes a ReportCompleteCommand.
// Phase transition: Implementing -> AwaitingReview
// Status transition: Working -> Ready (available for messaging)
// CRITICAL: Preserves callback-before-event invariant by checking queue before Ready event.
func (h *ReportCompleteHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	reportCmd := cmd.(*command.ReportCompleteCommand)

	// 1. Get process and validate phase == PhaseImplementing
	proc, err := h.processRepo.Get(reportCmd.WorkerID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// Check if process is retired
	if proc.Status == repository.StatusRetired {
		return nil, types.ErrProcessRetired
	}

	if err := requirePhase(proc, types.ErrProcessNotImplementing,
		events.ProcessPhaseImplementing, events.ProcessPhaseAddressingFeedback); err != nil {
		return nil, err
	}

	// 2. Get task assigned to process
	if proc.TaskID == "" {
		return nil, types.ErrNoTaskAssigned
	}

	task, err := h.taskRepo.Get(proc.TaskID)
	if err != nil {
		if errors.Is(err, repository.ErrTaskNotFound) {
			return nil, fmt.Errorf("task not found: %s", proc.TaskID)
		}
		return nil, fmt.Errorf("failed to get task: %w", err)
	}

	// Validate process is the implementer
	if task.Implementer != reportCmd.WorkerID {
		return nil, types.ErrProcessNotImplementer
	}

	// 3. Update process: Phase = PhaseAwaitingReview, Status = StatusReady
	if err := setPhase(proc, events.ProcessPhaseAwaitingReview); err != nil {
		return nil, err
	}
	proc.Status = repository.StatusReady

	// 4. Update task: Status = TaskInReview
	task.Status = repository.TaskInReview
	task.ReviewStartedAt = time.Now()

	// 5. Save to repositories
	if err := h.taskRepo.Save(task); err != nil {
		return nil, fmt.Errorf("failed to save task: %w", err)
	}

	if err := h.processRepo.Save(proc); err != nil {
		// Revert task changes on failure
		task.Status = repository.TaskImplementing
		task.ReviewStartedAt = time.Time{}
		_ = h.taskRepo.Save(task)
		return nil, fmt.Errorf("failed to save process: %w", err)
	}

	// 6. Check if queue has pending messages -> CmdDeliverProcessQueued follow-up
	// CRITICAL: This preserves the callback-before-event invariant
	var followUps []command.Command
	queue := h.queueRepo.GetOrCreate(reportCmd.WorkerID)
	if !queue.IsEmpty() {
		deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, reportCmd.WorkerID)
		if reportCmd.TraceID() != "" {
			deliverCmd.SetTraceID(reportCmd.TraceID())
		}
		followUps = append(followUps, deliverCmd)
	}

	// 7. Add comment to bd task synchronously (only if summary provided)
	if reportCmd.Summary != "" {
		comment := fmt.Sprintf("Implementation complete: %s", reportCmd.Summary)
		if err := h.bdExecutor.AddComment(task.TaskID, "coordinator", comment); err != nil {
			return nil, fmt.Errorf("failed to add BD comment: %w", err)
		}
	}

	// 8. Return with ProcessEvent
	event := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
		WithTaskID(task.TaskID).
		WithStatus(events.ProcessStatusReady)
	if proc.Phase != nil {
		event = event.WithPhase(*proc.Phase)
	}

	result := &ReportCompleteResult{
		WorkerID: proc.ID,
		TaskID:   task.TaskID,
		Summary:  reportCmd.Summary,
	}

	return SuccessWithEventsAndFollowUp(result, []any{event}, followUps), nil
}

// ReportCompleteResult contains the result of reporting implementation complete.
type ReportCompleteResult struct {
	WorkerID string
	TaskID   string
	Summary  string
}

// ===========================================================================
// ReportVerdictHandler
// ===========================================================================

// ReportVerdictHandler handles CmdReportVerdict commands.
// It processes a reviewer's approval or denial verdict and updates both
// reviewer and implementer states accordingly.
type ReportVerdictHandler struct {
	processRepo  repository.ProcessRepository
	taskRepo     repository.TaskRepository
	queueRepo    repository.QueueRepository
	bdExecutor   taskpkg.TaskExecutor
	tracer       trace.Tracer
	soundService sound.SoundService
}

// ReportVerdictHandlerOption configures ReportVerdictHandler.
type ReportVerdictHandlerOption func(*ReportVerdictHandler)

// WithReportVerdictBDExecutor sets the BD executor for task comments.
// Note: bdExecutor is required and must not be nil.
func WithReportVerdictBDExecutor(executor taskpkg.TaskExecutor) ReportVerdictHandlerOption {
	return func(h *ReportVerdictHandler) {
		h.bdExecutor = executor
	}
}

// WithReportVerdictTracer sets the tracer for span instrumentation.
// If tracer is nil, the handler keeps its default noop tracer.
func WithReportVerdictTracer(tracer trace.Tracer) ReportVerdictHandlerOption {
	return func(h *ReportVerdictHandler) {
		if tracer != nil {
			h.tracer = tracer
		}
	}
}

// WithReportVerdictSoundService sets the sound service for audio feedback.
// If svc is nil, the handler keeps its default NoopSoundService.
func WithReportVerdictSoundService(svc sound.SoundService) ReportVerdictHandlerOption {
	return func(h *ReportVerdictHandler) {
		if svc != nil {
			h.soundService = svc
		}
	}
}

// NewReportVerdictHandler creates a new ReportVerdictHandler.
// Panics if bdExecutor is not provided via WithReportVerdictBDExecutor option.
func NewReportVerdictHandler(
	processRepo repository.ProcessRepository,
	taskRepo repository.TaskRepository,
	queueRepo repository.QueueRepository,
	opts ...ReportVerdictHandlerOption,
) *ReportVerdictHandler {
	h := &ReportVerdictHandler{
		processRepo:  processRepo,
		taskRepo:     taskRepo,
		queueRepo:    queueRepo,
		tracer:       noop.NewTracerProvider().Tracer("noop"),
		soundService: sound.NoopSoundService{},
	}
	for _, opt := range opts {
		opt(h)
	}
	if h.bdExecutor == nil {
		panic("bdExecutor is required for ReportVerdictHandler")
	}
	return h
}

// Handle processes a ReportVerdictCommand.
// If APPROVED: task -> Approved, reviewer -> Idle/Ready
// If DENIED: task -> Denied, reviewer -> Idle/Ready, implementer -> AddressingFeedback
// CRITICAL: Preserves callback-before-event invariant for both reviewer and implementer.
func (h *ReportVerdictHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	verdictCmd := cmd.(*command.ReportVerdictCommand)

	// Create child span for handler-specific tracing
	var span trace.Span
	ctx, span = h.tracer.Start(ctx, tracing.SpanPrefixHandler+"report_verdict",
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	// Set handler-specific attributes
	span.SetAttributes(
		attribute.String(tracing.AttrVerdict, string(verdictCmd.Verdict)),
		attribute.String(tracing.AttrReviewerID, verdictCmd.WorkerID),
	)

	// Execute with span error recording
	result, err := h.handleVerdict(ctx, verdictCmd, span)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetStatus(codes.Ok, "")
	}
	return result, err
}

// handleVerdict executes the report verdict logic with optional span event recording.
func (h *ReportVerdictHandler) handleVerdict(_ context.Context, verdictCmd *command.ReportVerdictCommand, span trace.Span) (*command.CommandResult, error) {
	if !verdictCmd.Verdict.IsValid() {
		return nil, types.ErrInvalidVerdict
	}

	reviewer, err := h.processRepo.Get(verdictCmd.WorkerID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get reviewer: %w", err)
	}

	if reviewer.TaskID == "" {
		return nil, types.ErrNoTaskAssigned
	}

	task, err := h.taskRepo.Get(reviewer.TaskID)
	if err != nil {
		if errors.Is(err, repository.ErrTaskNotFound) {
			return nil, fmt.Errorf("task not found: %s", reviewer.TaskID)
		}
		return nil, fmt.Errorf("failed to get task: %w", err)
	}

	// Validate reviewer is the task's reviewer
	if task.Reviewer != verdictCmd.WorkerID {
		return nil, fmt.Errorf("worker is not the reviewer for this task")
	}

	// Get implementer for potential state update
	implementer, err := h.processRepo.Get(task.Implementer)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, fmt.Errorf("implementer not found: %s", task.Implementer)
		}
		return nil, fmt.Errorf("failed to get implementer: %w", err)
	}

	// Update span with additional attributes now that we have the task info
	if span != nil {
		span.SetAttributes(
			attribute.String(tracing.AttrTaskID, task.TaskID),
			attribute.String(tracing.AttrImplementerID, task.Implementer),
		)
	}

	// Build events and follow-ups
	var resultEvents []any
	var followUps []command.Command

	// 4. Handle verdict
	// Validate both processes before mutating either of them or the task (the repositories
	// hand out their stored pointers) and before any Save. A DENIED verdict moves the
	// implementer to AddressingFeedback, which it may only enter from AwaitingReview or
	// AddressingFeedback: an Idle (e.g. stopped) or Implementing implementer is left alone (D19).
	if verdictCmd.Verdict == command.VerdictDenied {
		if err := requirePhase(implementer, types.ErrProcessNotAwaitingReview,
			events.ProcessPhaseAwaitingReview, events.ProcessPhaseAddressingFeedback); err != nil {
			return nil, fmt.Errorf("implementer %s: %w", implementer.ID, err)
		}
	}
	// The reviewer goes Idle on either verdict.
	if err := setPhase(reviewer, events.ProcessPhaseIdle); err != nil {
		return nil, err
	}
	reviewer.Status = repository.StatusReady
	if verdictCmd.Verdict == command.VerdictApproved {
		// APPROVED: task -> Approved, reviewer -> Idle/Ready
		task.Status = repository.TaskApproved
		h.soundService.Play("approve", "review_verdict_approve")
	} else {
		// DENIED: task -> Denied, reviewer -> Idle/Ready, implementer -> AddressingFeedback
		task.Status = repository.TaskDenied
		h.soundService.Play("deny", "review_verdict_deny")
		task.Reviewer = "" // Clear reviewer so a new one can be assigned for re-review

		// Update implementer to AddressingFeedback. Its phase was checked above, and both
		// allowed phases have this edge, so setPhase only fails if the table changes.
		if err := setPhase(implementer, events.ProcessPhaseAddressingFeedback); err != nil {
			return nil, err
		}
		// Implementer stays Working status since they need to address feedback

		// Save implementer
		if err := h.processRepo.Save(implementer); err != nil {
			return nil, fmt.Errorf("failed to save implementer: %w", err)
		}

		// Emit implementer status change event
		implEvent := events.NewProcessEvent(events.ProcessStatusChange, implementer.ID, implementer.Role).
			WithTaskID(task.TaskID).
			WithStatus(implementer.Status)
		if implementer.Phase != nil {
			implEvent = implEvent.WithPhase(*implementer.Phase)
		}
		resultEvents = append(resultEvents, implEvent)
	}

	// 5. Save task and reviewer
	if err := h.taskRepo.Save(task); err != nil {
		return nil, fmt.Errorf("failed to save task: %w", err)
	}

	if err := h.processRepo.Save(reviewer); err != nil {
		// Revert task changes on failure
		if verdictCmd.Verdict == command.VerdictApproved {
			task.Status = repository.TaskInReview
		} else {
			task.Status = repository.TaskInReview
		}
		_ = h.taskRepo.Save(task)
		return nil, fmt.Errorf("failed to save reviewer: %w", err)
	}

	// 6. Check queues for processes -> CmdDeliverProcessQueued follow-ups
	// CRITICAL: Preserves callback-before-event invariant
	reviewerQueue := h.queueRepo.GetOrCreate(reviewer.ID)
	if !reviewerQueue.IsEmpty() {
		deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, reviewer.ID)
		if verdictCmd.TraceID() != "" {
			deliverCmd.SetTraceID(verdictCmd.TraceID())
		}
		followUps = append(followUps, deliverCmd)
	}

	// Emit reviewer status change event
	reviewerEvent := events.NewProcessEvent(events.ProcessStatusChange, reviewer.ID, reviewer.Role).
		WithTaskID(task.TaskID).
		WithStatus(events.ProcessStatusReady)
	if reviewer.Phase != nil {
		reviewerEvent = reviewerEvent.WithPhase(*reviewer.Phase)
	}
	resultEvents = append(resultEvents, reviewerEvent)

	// 7. Add comment to bd task synchronously
	var comment string
	if verdictCmd.Verdict == command.VerdictApproved {
		comment = fmt.Sprintf("Review APPROVED by %s", verdictCmd.WorkerID)
	} else {
		comment = fmt.Sprintf("Review DENIED by %s: %s", verdictCmd.WorkerID, verdictCmd.Comments)
	}
	if err := h.bdExecutor.AddComment(task.TaskID, "coordinator", comment); err != nil {
		return nil, fmt.Errorf("failed to add BD comment: %w", err)
	}

	result := &ReportVerdictResult{
		ReviewerID:    reviewer.ID,
		TaskID:        task.TaskID,
		Verdict:       verdictCmd.Verdict,
		ImplementerID: task.Implementer,
	}

	return SuccessWithEventsAndFollowUp(result, resultEvents, followUps), nil
}

// ReportVerdictResult contains the result of reporting a review verdict.
type ReportVerdictResult struct {
	ReviewerID    string
	TaskID        string
	Verdict       command.Verdict
	ImplementerID string
}
