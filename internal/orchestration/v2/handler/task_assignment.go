// Package handler provides command handlers for the v2 orchestration architecture.
// This file contains handlers for task assignment commands: AssignTask, AssignReview, and ApproveCommit.
// These handlers use the unified ProcessRepository for process state management.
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

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/tracing"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// ===========================================================================
// AssignTaskHandler
// ===========================================================================

// AssignTaskHandler handles CmdAssignTask commands.
// It assigns a bd task to an idle process, updating both process and task state.
// After updating state, it queues a TaskAssignmentPrompt message to the worker.
type AssignTaskHandler struct {
	processRepo repository.ProcessRepository
	taskRepo    repository.TaskRepository
	queueRepo   repository.QueueRepository
	bdExecutor  taskpkg.TaskExecutor
	tracer      trace.Tracer
}

// AssignTaskHandlerOption configures AssignTaskHandler.
type AssignTaskHandlerOption func(*AssignTaskHandler)

// WithBDExecutor sets the BD executor for task status updates.
// Note: bdExecutor is required and must not be nil.
func WithBDExecutor(executor taskpkg.TaskExecutor) AssignTaskHandlerOption {
	return func(h *AssignTaskHandler) {
		h.bdExecutor = executor
	}
}

// WithQueueRepository sets the queue repository for message delivery.
func WithQueueRepository(queueRepo repository.QueueRepository) AssignTaskHandlerOption {
	return func(h *AssignTaskHandler) {
		h.queueRepo = queueRepo
	}
}

// WithAssignTaskTracer sets the tracer for span instrumentation.
// If tracer is nil, the handler keeps its default noop tracer.
func WithAssignTaskTracer(tracer trace.Tracer) AssignTaskHandlerOption {
	return func(h *AssignTaskHandler) {
		if tracer != nil {
			h.tracer = tracer
		}
	}
}

// NewAssignTaskHandler creates a new AssignTaskHandler.
// Panics if bdExecutor or queueRepo is not provided.
func NewAssignTaskHandler(
	processRepo repository.ProcessRepository,
	taskRepo repository.TaskRepository,
	opts ...AssignTaskHandlerOption,
) *AssignTaskHandler {
	h := &AssignTaskHandler{
		processRepo: processRepo,
		taskRepo:    taskRepo,
		tracer:      noop.NewTracerProvider().Tracer("noop"),
	}
	for _, opt := range opts {
		opt(h)
	}
	if h.bdExecutor == nil {
		panic("bdExecutor is required for AssignTaskHandler")
	}
	if h.queueRepo == nil {
		panic("queueRepo is required for AssignTaskHandler")
	}
	return h
}

// Handle processes an AssignTaskCommand.
// It validates the process state, creates a task assignment, and updates both repositories.
// Phase transition: Idle -> Implementing
// Status transition: Ready -> Working
func (h *AssignTaskHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	assignCmd := cmd.(*command.AssignTaskCommand)

	// Create child span for handler-specific tracing
	var span trace.Span
	ctx, span = h.tracer.Start(ctx, tracing.SpanPrefixHandler+"assign_task",
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	// Set handler-specific attributes
	span.SetAttributes(
		attribute.String(tracing.AttrTaskID, assignCmd.TaskID),
		attribute.String(tracing.AttrWorkerID, assignCmd.WorkerID),
	)

	// Execute with span error recording
	result, err := h.handleAssign(ctx, assignCmd, span)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetStatus(codes.Ok, "")
	}
	return result, err
}

// handleAssign executes the assign task logic with optional span event recording.
func (h *AssignTaskHandler) handleAssign(_ context.Context, assignCmd *command.AssignTaskCommand, span trace.Span) (*command.CommandResult, error) {
	// Record worker lookup event
	if span != nil {
		span.AddEvent(tracing.EventWorkerLookup,
			trace.WithAttributes(attribute.String(tracing.AttrWorkerID, assignCmd.WorkerID)),
		)
	}

	// 1. Get process from repository
	proc, err := h.processRepo.Get(assignCmd.WorkerID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// 2. Validate process.Status == StatusReady
	if proc.Status != repository.StatusReady {
		return nil, types.ErrProcessNotReady
	}

	// 3. Validate process.Phase == PhaseIdle (nil or Idle)
	if err := requirePhase(proc, types.ErrProcessNotIdle, events.ProcessPhaseIdle); err != nil {
		return nil, err
	}

	// 4. Validate no existing task assigned to process
	if proc.TaskID != "" {
		return nil, types.ErrProcessAlreadyAssigned
	}

	issue, err := h.bdExecutor.ShowIssue(assignCmd.TaskID)
	if err != nil {
		return nil, fmt.Errorf("failed to get bd issue: %w. did you mean to use fabric_send", err)
	}
	if issue == nil {
		return nil, fmt.Errorf("bd issue not found: %s. did you mean to use fabric_send", proc.TaskID)
	}

	// Also check task repo for any task where this process is implementer
	existingTasks, err := h.taskRepo.GetByImplementer(assignCmd.WorkerID)
	if err != nil && !errors.Is(err, repository.ErrTaskNotFound) {
		return nil, fmt.Errorf("failed to check existing tasks: %w", err)
	}
	if len(existingTasks) > 0 {
		return nil, types.ErrProcessAlreadyAssigned
	}

	// Reject a task whose assignment is still active, so a second assign_task can't take it from
	// a live implementer (D20). A released (interrupted), finished or stale entry is overwritten
	// below. To reassign an active task, stop, replace or retire its implementer, or mark it failed.
	implementerID, err := activeImplementer(h.taskRepo, h.processRepo, assignCmd.TaskID)
	if err != nil {
		return nil, err
	}
	if implementerID != "" {
		return nil, fmt.Errorf("%w to %s", types.ErrTaskAlreadyAssigned, implementerID)
	}

	// Record task validated event
	if span != nil {
		span.AddEvent(tracing.EventTaskValidated,
			trace.WithAttributes(attribute.String(tracing.AttrTaskID, assignCmd.TaskID)),
		)
	}

	// The entry overwritten below may still name a reviewer, whose implementer was released by
	// a path that leaves the review (a generic failed turn, or a best-effort release that
	// failed). Release that review first, or the reviewer would be left Reviewing a task whose
	// new entry does not name it (perles-68x). This covers every path that frees a task while
	// its review is in progress.
	released, err := h.releaseOverwrittenReview(assignCmd.TaskID, assignCmd.WorkerID)
	if err != nil {
		return nil, err
	}
	// The entry as the release left it, which a failure below restores: the release stands
	// (its reviewer is already Idle), so the restored entry no longer names the reviewer.
	previousTask, err := h.taskRepo.Get(assignCmd.TaskID)
	if errors.Is(err, repository.ErrTaskNotFound) {
		previousTask = nil
	} else if err != nil {
		err = fmt.Errorf("failed to get task assignment: %w", err)
		return released.failureResult(assignCmd.WorkerID, err, nil), err
	}
	a := &assignment{
		h: h, taskID: assignCmd.TaskID, proc: proc, previousTask: previousTask,
		previousPhase: proc.Phase, previousTaskID: proc.TaskID, previousBDStatus: issue.Status,
	}
	// A failure below rolls back what this assignment saved, so the worker is assignable and
	// the task is not held by a worker that never got its prompt (perles-cug). The release
	// stands even then, so a failure still reports it: its events are published and the
	// coordinator is told the reassignment failed (perles-gp5).
	fail := func(err error) (*command.CommandResult, error) {
		rollbackEvent, err := a.rollback(err)
		return released.failureResult(assignCmd.WorkerID, err, rollbackEvent), err
	}

	// 5. Create TaskAssignment with Implementer = workerID
	task := &repository.TaskAssignment{
		TaskID:      assignCmd.TaskID,
		Implementer: assignCmd.WorkerID,
		Status:      repository.TaskImplementing,
		StartedAt:   time.Now(),
		ThreadID:    assignCmd.ThreadID,
	}

	// 6. Update process: Phase = PhaseImplementing, TaskID = taskID
	// NOTE: We do NOT set StatusWorking here - that happens in DeliverProcessQueuedHandler
	// when the message is actually delivered to the worker
	if err := setPhase(proc, events.ProcessPhaseImplementing); err != nil {
		return fail(err)
	}
	proc.TaskID = assignCmd.TaskID

	// 7. Save both to repositories
	if err := h.taskRepo.Save(task); err != nil {
		return fail(fmt.Errorf("failed to save task assignment: %w", err))
	}
	a.taskSaved = true

	if err := h.processRepo.Save(proc); err != nil {
		return fail(fmt.Errorf("failed to save process: %w", err))
	}
	a.processSaved = true

	// 8. Update bd task status to in_progress synchronously. A failed update is taken as not
	// applied, so the rollback only resets bd's status after a later failure.
	if err := h.bdExecutor.UpdateStatus(assignCmd.TaskID, taskpkg.StatusInProgress); err != nil {
		return fail(fmt.Errorf("failed to update BD task status: %w", err))
	}
	a.bdUpdated = true

	// Record task assigned event
	if span != nil {
		span.AddEvent(tracing.EventTaskAssigned,
			trace.WithAttributes(
				attribute.String(tracing.AttrTaskID, assignCmd.TaskID),
				attribute.String(tracing.AttrWorkerID, assignCmd.WorkerID),
			),
		)
	}

	// 9. Queue TaskAssignmentPrompt to the worker
	// The worker will receive instructions to work on the task (from coordinator)
	taskPrompt := prompt.TaskAssignmentPrompt(assignCmd.TaskID, assignCmd.TaskID, assignCmd.Summary, assignCmd.ThreadID)
	queue := h.queueRepo.GetOrCreate(assignCmd.WorkerID)
	if err := queue.Enqueue(taskPrompt, repository.SenderCoordinator); err != nil {
		return fail(fmt.Errorf("failed to queue task prompt: %w", err))
	}

	// 10. Create follow-up command to deliver the queued message
	// DeliverProcessQueuedHandler will set StatusWorking and actually deliver
	deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, assignCmd.WorkerID)

	// 11. Return with ProcessEvent and follow-up
	// Note: We emit the phase change event, but status change happens in delivery
	event := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
		WithTaskID(assignCmd.TaskID).
		WithStatus(proc.Status) // Still Ready at this point
	if proc.Phase != nil {
		event = event.WithPhase(*proc.Phase)
	}

	result := &AssignTaskResult{
		WorkerID: proc.ID,
		TaskID:   assignCmd.TaskID,
		Summary:  assignCmd.Summary,
	}

	followUp := []command.Command{deliverCmd}
	if released.notice != nil {
		followUp = append(followUp, released.notice)
	}
	return SuccessWithEventsAndFollowUp(result, append([]any{event}, released.events...), followUp), nil
}

// overwrittenReview is the review releaseOverwrittenReview released: its events and the
// coordinator notice for a successful reassignment. Both are empty when nothing was released.
type overwrittenReview struct {
	events        []any
	notice        *command.SendToProcessCommand
	taskID        string
	reviewerID    string
	implementerID string
}

// releaseOverwrittenReview releases the review still named by taskID's existing entry, which
// assign_task is about to overwrite for newWorkerID (see releaseReview). There is nothing to
// release when the task has no entry or the entry names no reviewer.
func (h *AssignTaskHandler) releaseOverwrittenReview(taskID, newWorkerID string) (overwrittenReview, error) {
	existing, err := h.taskRepo.Get(taskID)
	if errors.Is(err, repository.ErrTaskNotFound) {
		return overwrittenReview{}, nil
	}
	if err != nil {
		return overwrittenReview{}, fmt.Errorf("failed to get task assignment: %w", err)
	}
	if existing.Reviewer == "" {
		return overwrittenReview{}, nil
	}
	// Read before releaseReview, which clears the entry's Reviewer.
	released := overwrittenReview{taskID: taskID, reviewerID: existing.Reviewer, implementerID: existing.Implementer}
	evs, notice, err := releaseReview(h.processRepo, h.taskRepo, taskID, existing.Implementer,
		"released and the task was reassigned to "+newWorkerID)
	if err != nil {
		return overwrittenReview{}, err
	}
	released.events = evs
	if send, ok := notice.(*command.SendToProcessCommand); ok {
		released.notice = send
	}
	return released, nil
}

// failureResult is the partial result assign_task returns with err, a failure after the
// release: rollbackEvent (the worker's event for assign_task's rollback, nil when the failure
// came before anything was changed), the release's events, and a coordinator notice saying
// the reassignment to newWorkerID failed, as a follow-up enqueued despite the error
// (FollowUpOnError). It is nil when there are no events and nothing was released.
func (r overwrittenReview) failureResult(newWorkerID string, err error, rollbackEvent any) *command.CommandResult {
	var evs []any
	if rollbackEvent != nil {
		evs = append(evs, rollbackEvent)
	}
	evs = append(evs, r.events...)
	if len(evs) == 0 && r.notice == nil {
		return nil
	}
	result := &command.CommandResult{Events: evs}
	if r.notice != nil {
		content := reviewCancelledNotice(r.taskID, r.reviewerID, r.implementerID,
			"released, and reassigning the task to "+newWorkerID+" failed: "+err.Error())
		result.FollowUp = []command.Command{
			command.NewSendToProcessCommand(command.SourceInternal, r.notice.ProcessID, content),
		}
		result.FollowUpOnError = true
	}
	return result
}

// assignment tracks what one assign_task has changed, so rollback can undo it when a later
// step fails (perles-cug). Without the rollback, the worker would stay Implementing with the
// TaskID and no prompt, and D20 would refuse the task to every other worker while it lives.
type assignment struct {
	h      *AssignTaskHandler
	taskID string
	proc   *repository.Process

	// State read before the change.
	previousTask     *repository.TaskAssignment // nil when the task had no entry
	previousPhase    *events.ProcessPhase
	previousTaskID   string
	previousBDStatus taskpkg.Status

	// The steps that took effect.
	taskSaved, processSaved, bdUpdated bool
}

// rollback undoes the steps that took effect, in reverse order: bd's status is reset to the
// one read before (bd marked the task in_progress, which would otherwise claim work nobody
// was given), the worker gets its phase and TaskID back, and the task entry is restored as it
// was, or deleted when there was none. The worker is restored before the entry because that
// alone frees the task for D20 (activeImplementer needs the implementer to hold the TaskID).
// The steps are best effort: each runs even if an earlier one failed, and their errors are
// appended to cause. It returns the worker's ProcessStatusChange event, which tells the UI
// the worker is still idle, and the error to report.
func (a *assignment) rollback(cause error) (any, error) {
	var errs []error
	if a.bdUpdated && a.previousBDStatus != "" && a.previousBDStatus != taskpkg.StatusInProgress {
		if err := a.h.bdExecutor.UpdateStatus(a.taskID, a.previousBDStatus); err != nil {
			errs = append(errs, fmt.Errorf("reset BD task status to %s: %w", a.previousBDStatus, err))
		}
	}
	restorePhase(a.proc, a.previousPhase, a.previousTaskID)
	if a.processSaved {
		if err := a.h.processRepo.Save(a.proc); err != nil {
			errs = append(errs, fmt.Errorf("restore process %s: %w", a.proc.ID, err))
		}
	}
	if a.taskSaved {
		var err error
		if a.previousTask != nil {
			err = a.h.taskRepo.Save(a.previousTask)
		} else {
			err = a.h.taskRepo.Delete(a.taskID)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("restore task assignment %s: %w", a.taskID, err))
		}
	}

	event := events.NewProcessEvent(events.ProcessStatusChange, a.proc.ID, a.proc.Role).
		WithTaskID(a.proc.TaskID).
		WithStatus(a.proc.Status)
	if a.proc.Phase != nil {
		event = event.WithPhase(*a.proc.Phase)
	}
	if len(errs) > 0 {
		return event, fmt.Errorf("%w (rollback failed: %w)", cause, errors.Join(errs...))
	}
	return event, cause
}

// activeImplementer returns the worker that actively holds taskID, or "" when the task may be
// assigned. An assignment is active when its entry is neither interrupted nor completed and its
// implementer exists, is not Retired, Failed or Stopped, and still holds this TaskID. Anything
// else is a missing, released or stale entry: stop clears the implementer, retire leaves a
// Retired one, and a worker that moved on holds another TaskID. Get errors other than
// not-found are returned.
func activeImplementer(taskRepo repository.TaskRepository, processRepo repository.ProcessRepository, taskID string) (string, error) {
	task, err := taskRepo.Get(taskID)
	if errors.Is(err, repository.ErrTaskNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to get task assignment: %w", err)
	}
	if task.Status == repository.TaskInterrupted || task.Status == repository.TaskCompleted || task.Implementer == "" {
		return "", nil
	}

	implementer, err := processRepo.Get(task.Implementer)
	if errors.Is(err, repository.ErrProcessNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to get implementer: %w", err)
	}
	switch implementer.Status {
	case repository.StatusRetired, repository.StatusFailed, repository.StatusStopped:
		return "", nil
	}
	if implementer.TaskID != taskID {
		return "", nil
	}
	return implementer.ID, nil
}

// activeReviewer returns the reviewer that actively holds task's review, or "" when a review
// may be assigned. A review is active when the entry names a reviewer that exists, is not
// Retired, Failed or Stopped, is Reviewing, and still holds this TaskID. Get errors other than
// not-found are returned.
func activeReviewer(processRepo repository.ProcessRepository, task *repository.TaskAssignment) (string, error) {
	if task.Reviewer == "" {
		return "", nil
	}
	reviewer, err := processRepo.Get(task.Reviewer)
	if errors.Is(err, repository.ErrProcessNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to get reviewer: %w", err)
	}
	if !holdsReview(reviewer, task.TaskID) {
		return "", nil
	}
	return reviewer.ID, nil
}

// AssignTaskResult contains the result of assigning a task to a worker.
type AssignTaskResult struct {
	WorkerID string
	TaskID   string
	Summary  string
}

// ===========================================================================
// AssignReviewHandler
// ===========================================================================

// AssignReviewHandler handles CmdAssignReview commands.
// It assigns a reviewer to an implemented task.
// After updating state, it queues a ReviewAssignmentPrompt message to the reviewer.
type AssignReviewHandler struct {
	processRepo repository.ProcessRepository
	taskRepo    repository.TaskRepository
	queueRepo   repository.QueueRepository
}

// NewAssignReviewHandler creates a new AssignReviewHandler.
// Panics if queueRepo is nil.
func NewAssignReviewHandler(
	processRepo repository.ProcessRepository,
	taskRepo repository.TaskRepository,
	queueRepo repository.QueueRepository,
) *AssignReviewHandler {
	if queueRepo == nil {
		panic("queueRepo is required for AssignReviewHandler")
	}
	return &AssignReviewHandler{
		processRepo: processRepo,
		taskRepo:    taskRepo,
		queueRepo:   queueRepo,
	}
}

// Handle processes an AssignReviewCommand.
// It validates the reviewer state and updates the task with the reviewer assignment.
// Phase transition for reviewer: Idle -> Reviewing
// Phase transition for implementer: Implementing -> AwaitingReview (already happened)
func (h *AssignReviewHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	reviewCmd := cmd.(*command.AssignReviewCommand)

	// 1. Validate reviewer != implementer
	if reviewCmd.ReviewerID == reviewCmd.ImplementerID {
		return nil, types.ErrReviewerIsImplementer
	}

	// 2. Validate reviewer is Ready/Idle
	reviewer, err := h.processRepo.Get(reviewCmd.ReviewerID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get reviewer: %w", err)
	}

	if reviewer.Status != repository.StatusReady {
		return nil, types.ErrProcessNotReady
	}

	if err := requirePhase(reviewer, types.ErrProcessNotIdle, events.ProcessPhaseIdle); err != nil {
		return nil, err
	}

	// 3. Get existing TaskAssignment
	task, err := h.taskRepo.Get(reviewCmd.TaskID)
	if err != nil {
		if errors.Is(err, repository.ErrTaskNotFound) {
			return nil, fmt.Errorf("task not found: %s", reviewCmd.TaskID)
		}
		return nil, fmt.Errorf("failed to get task: %w", err)
	}

	// Validate task's implementer matches
	if task.Implementer != reviewCmd.ImplementerID {
		return nil, types.ErrProcessNotImplementer
	}

	// The implementer must be AwaitingReview: a review assigned before it reports, or after it
	// was stopped, would later let a DENIED verdict move it out of Implementing or Idle (D19).
	implementer, err := h.processRepo.Get(reviewCmd.ImplementerID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get implementer: %w", err)
	}
	if err := requirePhase(implementer, types.ErrProcessNotAwaitingReview, events.ProcessPhaseAwaitingReview); err != nil {
		return nil, err
	}

	// A review still held by a live reviewer is not taken from it: the first reviewer would be
	// left Reviewing a task whose entry no longer names it (perles-68x). A stopped, replaced
	// or retired reviewer, or one that moved on, has released it.
	reviewerID, err := activeReviewer(h.processRepo, task)
	if err != nil {
		return nil, err
	}
	if reviewerID != "" {
		return nil, fmt.Errorf("%w by %s", types.ErrTaskAlreadyInReview, reviewerID)
	}

	// 4. Update reviewer: Phase = PhaseReviewing, TaskID. Validated before the task is
	// mutated, since the task repository hands out its stored pointer.
	// NOTE: We do NOT set StatusWorking here - that happens in DeliverProcessQueuedHandler
	if err := setPhase(reviewer, events.ProcessPhaseReviewing); err != nil {
		return nil, err
	}
	reviewer.TaskID = reviewCmd.TaskID

	// 5. Update task with Reviewer = reviewerID
	task.Reviewer = reviewCmd.ReviewerID
	task.Status = repository.TaskInReview
	task.ReviewStartedAt = time.Now()

	// 6. Save to repositories
	if err := h.taskRepo.Save(task); err != nil {
		return nil, fmt.Errorf("failed to save task: %w", err)
	}

	if err := h.processRepo.Save(reviewer); err != nil {
		// Revert task changes on failure
		task.Reviewer = ""
		task.Status = repository.TaskImplementing
		task.ReviewStartedAt = time.Time{}
		_ = h.taskRepo.Save(task)
		return nil, fmt.Errorf("failed to save reviewer: %w", err)
	}

	// 7. Queue the appropriate review prompt based on review type
	// Note: Summary is not stored in TaskAssignment yet, so we use a placeholder
	var reviewPrompt string
	if reviewCmd.ReviewType == command.ReviewTypeSimple {
		reviewPrompt = prompt.ReviewAssignmentPromptSimple(reviewCmd.TaskID, reviewCmd.ImplementerID)
	} else {
		reviewPrompt = prompt.ReviewAssignmentPrompt(reviewCmd.TaskID, reviewCmd.ImplementerID)
	}
	queue := h.queueRepo.GetOrCreate(reviewCmd.ReviewerID)
	if err := queue.Enqueue(reviewPrompt, repository.SenderCoordinator); err != nil {
		return nil, fmt.Errorf("failed to queue review prompt: %w", err)
	}

	// 8. Create follow-up command to deliver the queued message
	// DeliverProcessQueuedHandler will set StatusWorking and actually deliver
	deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, reviewCmd.ReviewerID)

	// 9. Return with ProcessEvent and follow-up
	event := events.NewProcessEvent(events.ProcessStatusChange, reviewer.ID, reviewer.Role).
		WithTaskID(reviewCmd.TaskID).
		WithStatus(reviewer.Status) // Still Ready at this point
	if reviewer.Phase != nil {
		event = event.WithPhase(*reviewer.Phase)
	}

	result := &AssignReviewResult{
		ReviewerID:    reviewer.ID,
		TaskID:        reviewCmd.TaskID,
		ImplementerID: reviewCmd.ImplementerID,
	}

	return SuccessWithEventsAndFollowUp(result, []any{event}, []command.Command{deliverCmd}), nil
}

// AssignReviewResult contains the result of assigning a reviewer to a task.
type AssignReviewResult struct {
	ReviewerID    string
	TaskID        string
	ImplementerID string
}

// ===========================================================================
// ApproveCommitHandler
// ===========================================================================

// ApproveCommitHandler handles CmdApproveCommit commands.
// It transitions the implementer to the committing phase after approval.
// After updating state, it queues a CommitApprovalPrompt message to the implementer.
type ApproveCommitHandler struct {
	processRepo repository.ProcessRepository
	taskRepo    repository.TaskRepository
	queueRepo   repository.QueueRepository
}

// NewApproveCommitHandler creates a new ApproveCommitHandler.
// Panics if queueRepo is nil.
func NewApproveCommitHandler(
	processRepo repository.ProcessRepository,
	taskRepo repository.TaskRepository,
	queueRepo repository.QueueRepository,
) *ApproveCommitHandler {
	if queueRepo == nil {
		panic("queueRepo is required for ApproveCommitHandler")
	}
	return &ApproveCommitHandler{
		processRepo: processRepo,
		taskRepo:    taskRepo,
		queueRepo:   queueRepo,
	}
}

// Handle processes an ApproveCommitCommand.
// It validates the task was approved and transitions the implementer to committing.
// Phase transition for implementer: AwaitingReview -> Committing
func (h *ApproveCommitHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	approveCmd := cmd.(*command.ApproveCommitCommand)

	// 1. Get task and validate it was approved
	task, err := h.taskRepo.Get(approveCmd.TaskID)
	if err != nil {
		if errors.Is(err, repository.ErrTaskNotFound) {
			return nil, fmt.Errorf("task not found: %s", approveCmd.TaskID)
		}
		return nil, fmt.Errorf("failed to get task: %w", err)
	}

	if task.Status != repository.TaskApproved {
		return nil, types.ErrTaskNotApproved
	}

	// Validate task's implementer matches
	if task.Implementer != approveCmd.ImplementerID {
		return nil, types.ErrProcessNotImplementer
	}

	// 2. Get implementer and validate in AwaitingReview phase
	implementer, err := h.processRepo.Get(approveCmd.ImplementerID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get implementer: %w", err)
	}

	if err := requirePhase(implementer, types.ErrProcessNotAwaitingReview, events.ProcessPhaseAwaitingReview); err != nil {
		return nil, err
	}

	// 3. Update implementer: Phase = PhaseCommitting
	if err := setPhase(implementer, events.ProcessPhaseCommitting); err != nil {
		return nil, err
	}

	// 4. Update task: Status = TaskCommitting
	task.Status = repository.TaskCommitting

	// 5. Save to repositories
	if err := h.taskRepo.Save(task); err != nil {
		return nil, fmt.Errorf("failed to save task: %w", err)
	}

	if err := h.processRepo.Save(implementer); err != nil {
		// Revert task changes on failure
		task.Status = repository.TaskApproved
		_ = h.taskRepo.Save(task)
		return nil, fmt.Errorf("failed to save implementer: %w", err)
	}

	// 6. Queue CommitApprovalPrompt to the implementer (from coordinator)
	commitPrompt := prompt.CommitApprovalPrompt(approveCmd.TaskID, approveCmd.CommitMessage, approveCmd.Instructions)
	queue := h.queueRepo.GetOrCreate(approveCmd.ImplementerID)
	if err := queue.Enqueue(commitPrompt, repository.SenderCoordinator); err != nil {
		return nil, fmt.Errorf("failed to queue commit prompt: %w", err)
	}

	// 7. Create follow-up command to deliver the queued message
	deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, approveCmd.ImplementerID)

	// 8. Return with ProcessEvent and follow-up
	event := events.NewProcessEvent(events.ProcessStatusChange, implementer.ID, implementer.Role).
		WithTaskID(approveCmd.TaskID).
		WithStatus(implementer.Status)
	if implementer.Phase != nil {
		event = event.WithPhase(*implementer.Phase)
	}

	result := &ApproveCommitResult{
		ImplementerID: implementer.ID,
		TaskID:        approveCmd.TaskID,
	}

	return SuccessWithEventsAndFollowUp(result, []any{event}, []command.Command{deliverCmd}), nil
}

// ApproveCommitResult contains the result of approving a commit.
type ApproveCommitResult struct {
	ImplementerID string
	TaskID        string
}

// ===========================================================================
// AssignReviewFeedbackHandler
// ===========================================================================

// AssignReviewFeedbackHandler handles CmdAssignReviewFeedback commands.
// It transitions the implementer to the AddressingFeedback phase after a denial.
// After updating state, it queues a ReviewFeedbackPrompt message to the implementer.
type AssignReviewFeedbackHandler struct {
	processRepo repository.ProcessRepository
	taskRepo    repository.TaskRepository
	queueRepo   repository.QueueRepository
}

// NewAssignReviewFeedbackHandler creates a new AssignReviewFeedbackHandler.
// Panics if queueRepo is nil.
func NewAssignReviewFeedbackHandler(
	processRepo repository.ProcessRepository,
	taskRepo repository.TaskRepository,
	queueRepo repository.QueueRepository,
) *AssignReviewFeedbackHandler {
	if queueRepo == nil {
		panic("queueRepo is required for AssignReviewFeedbackHandler")
	}
	return &AssignReviewFeedbackHandler{
		processRepo: processRepo,
		taskRepo:    taskRepo,
		queueRepo:   queueRepo,
	}
}

// Handle processes an AssignReviewFeedbackCommand.
// It validates the task was denied and transitions the implementer to addressing feedback.
// Phase transition for implementer: AwaitingReview -> AddressingFeedback. A DENIED verdict
// normally makes that transition already (see ReportVerdictHandler), so an implementer that
// is already in AddressingFeedback is accepted too.
func (h *AssignReviewFeedbackHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	feedbackCmd := cmd.(*command.AssignReviewFeedbackCommand)

	// 1. Get task and validate it was denied
	task, err := h.taskRepo.Get(feedbackCmd.TaskID)
	if err != nil {
		if errors.Is(err, repository.ErrTaskNotFound) {
			return nil, fmt.Errorf("task not found: %s", feedbackCmd.TaskID)
		}
		return nil, fmt.Errorf("failed to get task: %w", err)
	}

	if task.Status != repository.TaskDenied {
		return nil, fmt.Errorf("task must be in denied status to send feedback")
	}

	// Validate task's implementer matches
	if task.Implementer != feedbackCmd.ImplementerID {
		return nil, types.ErrProcessNotImplementer
	}

	// 2. Get implementer and validate in AwaitingReview or AddressingFeedback phase
	implementer, err := h.processRepo.Get(feedbackCmd.ImplementerID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get implementer: %w", err)
	}

	if err := requirePhase(implementer, types.ErrProcessNotAwaitingReview,
		events.ProcessPhaseAwaitingReview, events.ProcessPhaseAddressingFeedback); err != nil {
		return nil, err
	}

	// 3. Update implementer: Phase = PhaseAddressingFeedback (from AddressingFeedback after a
	// DENIED verdict, the explicit self-edge in ValidTransitions, D2)
	if err := setPhase(implementer, events.ProcessPhaseAddressingFeedback); err != nil {
		return nil, err
	}

	// 4. Update task: Status = TaskImplementing (back to implementing to address feedback)
	task.Status = repository.TaskImplementing

	// 5. Save to repositories
	if err := h.taskRepo.Save(task); err != nil {
		return nil, fmt.Errorf("failed to save task: %w", err)
	}

	if err := h.processRepo.Save(implementer); err != nil {
		// Revert task changes on failure
		task.Status = repository.TaskDenied
		_ = h.taskRepo.Save(task)
		return nil, fmt.Errorf("failed to save implementer: %w", err)
	}

	// 6. Queue ReviewFeedbackPrompt to the implementer (from coordinator)
	feedbackPrompt := prompt.ReviewFeedbackPrompt(feedbackCmd.TaskID, feedbackCmd.Feedback)
	queue := h.queueRepo.GetOrCreate(feedbackCmd.ImplementerID)
	if err := queue.Enqueue(feedbackPrompt, repository.SenderCoordinator); err != nil {
		return nil, fmt.Errorf("failed to queue feedback prompt: %w", err)
	}

	// 7. Create follow-up command to deliver the queued message
	deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, feedbackCmd.ImplementerID)

	// 8. Return with ProcessEvent and follow-up
	event := events.NewProcessEvent(events.ProcessStatusChange, implementer.ID, implementer.Role).
		WithTaskID(feedbackCmd.TaskID).
		WithStatus(implementer.Status)
	if implementer.Phase != nil {
		event = event.WithPhase(*implementer.Phase)
	}

	result := &AssignReviewFeedbackResult{
		ImplementerID: implementer.ID,
		TaskID:        feedbackCmd.TaskID,
	}

	return SuccessWithEventsAndFollowUp(result, []any{event}, []command.Command{deliverCmd}), nil
}

// AssignReviewFeedbackResult contains the result of assigning review feedback.
type AssignReviewFeedbackResult struct {
	ImplementerID string
	TaskID        string
}
