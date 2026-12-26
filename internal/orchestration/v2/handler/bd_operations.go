// Package handler provides command handlers for the v2 orchestration architecture.
// This file contains handlers for BD task status commands: MarkTaskComplete and MarkTaskFailed.
// These handlers interact with the BD executor to update task status in the beads database.
package handler

import (
	"context"
	"errors"
	"fmt"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// ===========================================================================
// MarkTaskCompleteHandler
// ===========================================================================

// MarkTaskCompleteHandler handles CmdMarkTaskComplete commands.
// It marks a BD task as completed by updating its status to "closed" and adding a completion comment.
// It also deletes the in-memory task assignment and resets associated worker processes
// (implementer and reviewer) back to idle phase so they can accept new tasks.
type MarkTaskCompleteHandler struct {
	bdExecutor  taskpkg.TaskExecutor
	taskRepo    repository.TaskRepository
	processRepo repository.ProcessRepository
}

// MarkTaskCompleteHandlerOption configures MarkTaskCompleteHandler.
type MarkTaskCompleteHandlerOption func(*MarkTaskCompleteHandler)

// WithMarkTaskCompleteProcessRepo sets the process repository for worker state reset.
// When provided, the handler resets implementer/reviewer processes to idle after task completion.
func WithMarkTaskCompleteProcessRepo(processRepo repository.ProcessRepository) MarkTaskCompleteHandlerOption {
	return func(h *MarkTaskCompleteHandler) {
		h.processRepo = processRepo
	}
}

// NewMarkTaskCompleteHandler creates a new MarkTaskCompleteHandler.
// Panics if bdExecutor is nil.
// taskRepo can be nil for backward compatibility (graceful degradation).
// Use WithMarkTaskCompleteProcessRepo to enable worker state reset on task completion.
func NewMarkTaskCompleteHandler(bdExecutor taskpkg.TaskExecutor, taskRepo repository.TaskRepository, opts ...MarkTaskCompleteHandlerOption) *MarkTaskCompleteHandler {
	if bdExecutor == nil {
		panic("bdExecutor is required for MarkTaskCompleteHandler")
	}
	h := &MarkTaskCompleteHandler{
		bdExecutor: bdExecutor,
		taskRepo:   taskRepo,
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a MarkTaskCompleteCommand.
// It updates the BD task status to "closed", adds a completion comment,
// resets associated worker processes (implementer/reviewer) to idle, and
// deletes the in-memory task assignment.
func (h *MarkTaskCompleteHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	markCmd := cmd.(*command.MarkTaskCompleteCommand)

	// 1. Update task status to closed
	if err := h.bdExecutor.UpdateStatus(markCmd.TaskID, taskpkg.StatusClosed); err != nil {
		return nil, fmt.Errorf("failed to update BD task status: %w", err)
	}

	// 2. Add completion comment
	comment := "Task completed"
	if err := h.bdExecutor.AddComment(markCmd.TaskID, "coordinator", comment); err != nil {
		return nil, fmt.Errorf("failed to add BD comment: %w", err)
	}

	// 3. Reset associated worker processes to idle before deleting the task.
	// This prevents workers from getting stuck in stale phases (e.g., awaiting_review)
	// with a TaskID pointing to a deleted task, which would block future assign_task calls.
	// Queue draining is handled by ProcessTurnCompleteHandler when the worker's next turn completes.
	var resultEvents []any
	if h.taskRepo != nil && h.processRepo != nil {
		task, err := h.taskRepo.Get(markCmd.TaskID)
		if err == nil {
			// Reset implementer to idle
			if task.Implementer != "" {
				resultEvents = append(resultEvents, h.resetProcessToIdle(task.Implementer, markCmd.TaskID)...)
			}
			// Reset reviewer to idle (if one was assigned)
			if task.Reviewer != "" {
				resultEvents = append(resultEvents, h.resetProcessToIdle(task.Reviewer, markCmd.TaskID)...)
			}
		}
		// If task not found, nothing to reset - proceed gracefully
	}

	// 4. Remove task from in-memory tracking
	// This is best-effort - task may not exist in memory if workflow was restarted
	if h.taskRepo != nil {
		_ = h.taskRepo.Delete(markCmd.TaskID)
	}

	// 5. Return success result with any events from process resets
	result := &MarkTaskCompleteResult{
		TaskID: markCmd.TaskID,
	}

	if len(resultEvents) > 0 {
		return SuccessWithEvents(result, resultEvents...), nil
	}
	return SuccessResult(result), nil
}

// resetProcessToIdle resets a worker to idle for mark_task_complete. A save error is logged
// rather than returned: bd already closed the task, so failing the command would make the
// coordinator retry a close that has happened.
func (h *MarkTaskCompleteHandler) resetProcessToIdle(processID, completedTaskID string) []any {
	resultEvents, err := resetWorkerForTask(h.processRepo, processID, completedTaskID)
	if err != nil {
		log.Warn(log.CatOrch, "Failed to reset worker after task completion",
			"processID", processID, "taskID", completedTaskID, "error", err)
	}
	return resultEvents
}

// resetWorkerForTask frees a worker that held taskID: forceIdle, status Ready, and a
// ProcessStatusChange event so TUI/observers see the transition. It returns no event and no
// error when there is nothing to reset: the process is missing or terminal, has moved on to
// another task (a reviewer stays on the assignment after approving, but may take new work
// before the task is closed), or is already idle with no task. A Get error other than
// ErrProcessNotFound and a Save error are returned.
func resetWorkerForTask(processRepo repository.ProcessRepository, processID, taskID string) ([]any, error) {
	proc, err := processRepo.Get(processID)
	if errors.Is(err, repository.ErrProcessNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get process %s: %w", processID, err)
	}

	// Skip if process is in a terminal state
	if proc.Status == repository.StatusRetired || proc.Status == repository.StatusStopped || proc.Status == repository.StatusFailed {
		return nil, nil
	}

	// Skip if process has moved on to another task.
	if proc.TaskID != "" && proc.TaskID != taskID {
		return nil, nil
	}

	// Skip if process is already idle with no task. Its status is left alone: it may be
	// Working on a message unrelated to this task.
	if proc.Phase != nil && *proc.Phase == events.ProcessPhaseIdle && proc.TaskID == "" {
		return nil, nil
	}

	forceIdle(proc)
	proc.Status = repository.StatusReady

	if err := processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to save process %s: %w", processID, err)
	}

	event := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
		WithStatus(events.ProcessStatusReady).
		WithPhase(events.ProcessPhaseIdle)
	return []any{event}, nil
}

// MarkTaskCompleteResult contains the result of marking a task as complete.
type MarkTaskCompleteResult struct {
	TaskID string
}

// ===========================================================================
// MarkTaskFailedHandler
// ===========================================================================

// MarkTaskFailedHandler handles CmdMarkTaskFailed commands.
// It adds a failure comment to the BD task with the provided reason, resets the implementer
// and reviewer to idle, and deletes the in-memory task assignment, as mark_task_complete does
// (D18). A failed task is not terminal: the coordinator may assign it again, to any worker.
type MarkTaskFailedHandler struct {
	bdExecutor  taskpkg.TaskExecutor
	processRepo repository.ProcessRepository
	taskRepo    repository.TaskRepository
}

// NewMarkTaskFailedHandler creates a new MarkTaskFailedHandler.
// Panics if any argument is nil.
func NewMarkTaskFailedHandler(bdExecutor taskpkg.TaskExecutor, processRepo repository.ProcessRepository, taskRepo repository.TaskRepository) *MarkTaskFailedHandler {
	if bdExecutor == nil {
		panic("bdExecutor is required for MarkTaskFailedHandler")
	}
	if processRepo == nil {
		panic("processRepo is required for MarkTaskFailedHandler")
	}
	if taskRepo == nil {
		panic("taskRepo is required for MarkTaskFailedHandler")
	}
	return &MarkTaskFailedHandler{
		bdExecutor:  bdExecutor,
		processRepo: processRepo,
		taskRepo:    taskRepo,
	}
}

// Handle processes a MarkTaskFailedCommand.
// It adds a failure comment to the BD task, then releases both workers and deletes the task
// assignment. A task with no assignment entry (e.g. after a restart) only gets the comment.
// Repository errors are returned.
func (h *MarkTaskFailedHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	markCmd := cmd.(*command.MarkTaskFailedCommand)

	// 1. Add failure comment with reason
	comment := fmt.Sprintf("Task failed: %s", markCmd.Reason)
	if err := h.bdExecutor.AddComment(markCmd.TaskID, "coordinator", comment); err != nil {
		return nil, fmt.Errorf("failed to add BD comment: %w", err)
	}

	result := &MarkTaskFailedResult{
		TaskID: markCmd.TaskID,
		Reason: markCmd.Reason,
	}

	// 2. Release the implementer and the reviewer (only one still holding this task).
	task, err := h.taskRepo.Get(markCmd.TaskID)
	if errors.Is(err, repository.ErrTaskNotFound) {
		return SuccessResult(result), nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get task %s: %w", markCmd.TaskID, err)
	}
	var resultEvents []any
	for _, workerID := range []string{task.Implementer, task.Reviewer} {
		if workerID == "" {
			continue
		}
		workerEvents, err := resetWorkerForTask(h.processRepo, workerID, markCmd.TaskID)
		if err != nil {
			return nil, err
		}
		resultEvents = append(resultEvents, workerEvents...)
	}

	// 3. Delete the entry: a failed task has no terminal status and can be assigned again.
	if err := h.taskRepo.Delete(markCmd.TaskID); err != nil {
		return nil, fmt.Errorf("failed to delete task %s: %w", markCmd.TaskID, err)
	}

	if len(resultEvents) > 0 {
		return SuccessWithEvents(result, resultEvents...), nil
	}
	return SuccessResult(result), nil
}

// MarkTaskFailedResult contains the result of marking a task as failed.
type MarkTaskFailedResult struct {
	TaskID string
	Reason string
}
