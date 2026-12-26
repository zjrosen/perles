// Package handler provides command handlers for the v2 orchestration architecture.
// This file implements StopWorkerHandler for terminating worker processes.
package handler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// GracefulStopTimeout is the maximum time to wait for graceful termination
// before escalating to forceful termination. It is a little longer than the
// CLI's own SIGTERM-to-SIGKILL grace period, so a cancelled CLI normally ends
// on its own before the force stop starts.
const GracefulStopTimeout = client.KillGracePeriod + 2*time.Second

// FabricUnsubscriber defines the interface for unsubscribing agents from channels.
// This is used to clean up Observer subscriptions when stopped.
type FabricUnsubscriber interface {
	// UnsubscribeAll removes all subscriptions for the given agent.
	UnsubscribeAll(agentID string) error
}

// StopWorkerHandler handles CmdStopProcess commands.
// It implements tiered termination: graceful (Cancel + timeout) then forceful.
// Follows the RetireProcessHandler pattern for lifecycle management.
type StopWorkerHandler struct {
	processRepo        repository.ProcessRepository
	taskRepo           repository.TaskRepository
	queueRepo          repository.QueueRepository
	registry           *process.ProcessRegistry
	fabricUnsubscriber FabricUnsubscriber
	uncommittedCheck   UncommittedChangesChecker
}

// StopWorkerHandlerOption configures StopWorkerHandler.
type StopWorkerHandlerOption func(*StopWorkerHandler)

// WithFabricUnsubscriber sets the fabric unsubscriber for observer cleanup.
// When set, the handler will unsubscribe observers from all channels when stopped.
func WithFabricUnsubscriber(unsubscriber FabricUnsubscriber) StopWorkerHandlerOption {
	return func(h *StopWorkerHandler) {
		h.fabricUnsubscriber = unsubscriber
	}
}

// WithStopUncommittedChangesChecker sets the check run after a worker is stopped. When it
// reports uncommitted changes (or fails), the stop still succeeds, with a warning in the
// result, a ProcessOutput event and a message queued for the coordinator (D13). Nil means no
// check.
func WithStopUncommittedChangesChecker(check UncommittedChangesChecker) StopWorkerHandlerOption {
	return func(h *StopWorkerHandler) {
		h.uncommittedCheck = check
	}
}

// NewStopWorkerHandler creates a new StopWorkerHandler.
func NewStopWorkerHandler(
	processRepo repository.ProcessRepository,
	taskRepo repository.TaskRepository,
	queueRepo repository.QueueRepository,
	registry *process.ProcessRegistry,
	opts ...StopWorkerHandlerOption,
) *StopWorkerHandler {
	h := &StopWorkerHandler{
		processRepo: processRepo,
		taskRepo:    taskRepo,
		queueRepo:   queueRepo,
		registry:    registry,
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Handle processes a StopProcessCommand.
// It implements tiered termination with phase-aware warnings.
func (h *StopWorkerHandler) Handle(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
	stopCmd := cmd.(*command.StopProcessCommand)

	// Get process from repository
	proc, err := h.processRepo.Get(stopCmd.ProcessID)
	if err != nil {
		if errors.Is(err, repository.ErrProcessNotFound) {
			return nil, ErrProcessNotFound
		}
		return nil, fmt.Errorf("failed to get process: %w", err)
	}

	// Handle idempotency: if already stopped or retired, return success
	if proc.Status == repository.StatusStopped || proc.Status == repository.StatusRetired {
		return SuccessResult(&StopWorkerResult{
			ProcessID: proc.ID,
			WasNoOp:   true,
		}), nil
	}

	// Phase-aware warning: if worker is in Committing phase and force is not set,
	// return a warning without terminating
	if proc.Phase != nil && *proc.Phase == events.ProcessPhaseCommitting && !stopCmd.Force {
		return SuccessWithEvents(&StopWorkerResult{
			ProcessID:    proc.ID,
			PhaseWarning: true,
			WasNoOp:      true,
		}, events.NewProcessEvent(events.ProcessOutput, proc.ID, proc.Role).
			WithOutput("Warning: Worker is in Committing phase. Use --force to terminate during commit, or wait for commit to complete.").
			WithTaskID(proc.TaskID)), nil
	}

	// Get live process from registry
	var liveProcess *process.Process
	if h.registry != nil {
		liveProcess = h.registry.Get(stopCmd.ProcessID)
	}

	// If process not in registry, just update repository
	if liveProcess == nil {
		return h.updateRepositoryAndCleanup(proc)
	}

	// Attempt graceful or forceful stop based on Force flag
	if stopCmd.Force {
		return h.forceStop(proc, liveProcess)
	}
	return h.gracefulStop(ctx, proc, liveProcess)
}

// gracefulStop attempts to stop the worker gracefully with a timeout.
// If the process doesn't respond within GracefulStopTimeout, it escalates to force stop.
func (h *StopWorkerHandler) gracefulStop(ctx context.Context, proc *repository.Process, liveProcess *process.Process) (*command.CommandResult, error) {
	// Try graceful cancellation
	_ = liveProcess.Cancel()

	// Wait with timeout
	timeoutCtx, cancel := context.WithTimeout(ctx, GracefulStopTimeout)
	defer cancel()

	done := make(chan struct{})
	go func() {
		_ = liveProcess.Wait()
		close(done)
	}()

	select {
	case <-done:
		// Graceful shutdown succeeded
		return h.finishStop(proc, liveProcess, true)
	case <-timeoutCtx.Done():
		// Timeout - escalate to forceful
		return h.forceStop(proc, liveProcess)
	}
}

// forceStop immediately terminates the worker and its whole process tree.
// On Unix, this sends SIGKILL to the process group. On Windows, this
// terminates the process's job object. Only a CLI tree that is still attached
// is killed: once the CLI has been waited for (an idle worker), its PID may
// belong to an unrelated process and is left alone.
func (h *StopWorkerHandler) forceStop(proc *repository.Process, liveProcess *process.Process) (*command.CommandResult, error) {
	pid := liveProcess.PID()
	if pid > 0 {
		if err := killProcess(pid); err != nil {
			// Best effort: the stop still completes and retires the process.
			log.Warn(log.CatOrch, "Failed to kill process tree",
				"processID", proc.ID, "pid", pid, "error", err)
		}
	}

	return h.finishStop(proc, liveProcess, false)
}

// finishStop completes the stop operation by updating state and emitting events.
func (h *StopWorkerHandler) finishStop(proc *repository.Process, liveProcess *process.Process, graceful bool) (*command.CommandResult, error) {
	// Stop the event loop (SetRetired + Stop follows RetireProcessHandler pattern)
	liveProcess.SetRetired(true)
	liveProcess.Stop()

	// Update repository and cleanup task
	return h.updateRepositoryAndCleanupWithResult(proc, graceful)
}

// updateRepositoryAndCleanup updates the repository to retired status and cleans up task state.
// Used when process is not in live registry.
func (h *StopWorkerHandler) updateRepositoryAndCleanup(proc *repository.Process) (*command.CommandResult, error) {
	return h.updateRepositoryAndCleanupWithResult(proc, true)
}

// updateRepositoryAndCleanupWithResult updates repository and task state, then returns result.
func (h *StopWorkerHandler) updateRepositoryAndCleanupWithResult(proc *repository.Process, graceful bool) (*command.CommandResult, error) {
	// Before the task is cleaned up below: only an implementer's stop leaves "its partial edits"
	var implementedTaskID string
	if proc.Role == repository.RoleWorker && h.uncommittedCheck != nil {
		implementedTaskID = implementedTask(h.taskRepo, proc.TaskID, proc.ID)
	}

	// Unsubscribe observer from all channels to prevent orphaned subscriptions
	if proc.Role == repository.RoleObserver && h.fabricUnsubscriber != nil {
		if err := h.fabricUnsubscriber.UnsubscribeAll(proc.ID); err != nil {
			// Log but don't fail - best effort cleanup
			log.Warn(log.CatOrch, "Failed to unsubscribe observer from channels",
				"processID", proc.ID, "error", err)
		}
	}

	// A stopped implementer can no longer receive a verdict, so its review is released first,
	// while the entry still names it (perles-68x). Best effort, so a repository error can't
	// stop the stop halfway: assign_task releases any review still left on the entry it
	// overwrites.
	var reviewEvents []any
	var followUp []command.Command
	if proc.Role == repository.RoleWorker {
		var notify command.Command
		var err error
		reviewEvents, notify, err = releaseReview(h.processRepo, h.taskRepo, proc.TaskID, proc.ID, "stopped")
		if err != nil {
			log.Warn(log.CatOrch, "Failed to release the stopped implementer's review",
				"processID", proc.ID, "taskID", proc.TaskID, "error", err)
		}
		if notify != nil {
			followUp = append(followUp, notify)
		}
	}

	// Clean up task assignment if worker had a task
	if proc.TaskID != "" && h.taskRepo != nil {
		task, err := h.taskRepo.Get(proc.TaskID)
		if err == nil && task != nil {
			// Reset task status based on current state
			// If the task was being implemented by this worker, reset to implementing
			// If it was being reviewed, the implementer keeps their status
			if task.Implementer == proc.ID {
				// Clear implementer since the worker is being stopped
				task.Implementer = ""
				task.Status = repository.TaskImplementing
				_ = h.taskRepo.Save(task)
			} else if task.Reviewer == proc.ID {
				// Clear reviewer since the worker is being stopped
				task.Reviewer = ""
				// Keep task in review status, waiting for new reviewer
				_ = h.taskRepo.Save(task)
			}
		}
	}

	// Drain any queued messages for this worker
	var drainedCount int
	if h.queueRepo != nil {
		queue := h.queueRepo.GetOrCreate(proc.ID)
		drainedEntries := queue.Drain()
		drainedCount = len(drainedEntries)
	}

	// Clear the task and reset the worker's phase along with it, so it can be assigned work
	// after a resume (a nil phase, as on the coordinator and observer, stays nil)
	oldTaskID := proc.TaskID
	forceIdle(proc)

	// Update process status to stopped (can be resumed later)
	proc.Status = repository.StatusStopped

	if err := h.processRepo.Save(proc); err != nil {
		return nil, fmt.Errorf("failed to save process: %w", err)
	}

	// Emit ProcessStatusChange event
	statusEvent := events.NewProcessEvent(events.ProcessStatusChange, proc.ID, proc.Role).
		WithStatus(events.ProcessStatusStopped).
		WithTaskID(oldTaskID) // Include old task ID for reference
	if proc.Phase != nil {
		statusEvent = statusEvent.WithPhase(*proc.Phase)
	}
	resultEvents := []any{statusEvent}
	resultEvents = append(resultEvents, reviewEvents...)

	// Warn, don't refuse (D13): a stopped worker may leave partial edits in the shared worktree.
	// stop_worker returns before the stop runs, so the coordinator gets the warning as a queued
	// message rather than in the tool result.
	var warning string
	if proc.Role == repository.RoleWorker {
		warning = uncommittedChangesWarning(h.uncommittedCheck, proc.ID, implementedTaskID, "stopped")
		event, notify := uncommittedChangesNotice(warning, proc, oldTaskID, h.processRepo, true)
		if event != nil {
			resultEvents = append(resultEvents, event)
		}
		if notify != nil {
			followUp = append(followUp, notify)
		}
	}

	// If we drained messages, emit ProcessQueueChanged so TUI updates the queue badge
	if drainedCount > 0 {
		queueEvent := events.NewProcessEvent(events.ProcessQueueChanged, proc.ID, proc.Role).
			WithStatus(events.ProcessStatusStopped).
			WithQueueCount(0) // Queue is now empty
		resultEvents = append(resultEvents, queueEvent)
	}

	result := &StopWorkerResult{
		ProcessID:    proc.ID,
		Graceful:     graceful,
		DrainedCount: drainedCount,
		WasNoOp:      false,
		Warning:      warning,
	}

	return SuccessWithEventsAndFollowUp(result, resultEvents, followUp), nil
}

// StopWorkerResult contains the result of stopping a worker process.
type StopWorkerResult struct {
	ProcessID    string
	Graceful     bool // true if stopped gracefully, false if force-killed
	PhaseWarning bool // true if returned due to Committing phase warning
	DrainedCount int  // number of queued messages that were drained
	WasNoOp      bool // true if process was already retired
	// Warning is the uncommitted-changes warning (D13), "" when the worktree is clean or
	// there is no check.
	Warning string
}
