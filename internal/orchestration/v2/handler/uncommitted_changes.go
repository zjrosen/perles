package handler

import (
	"errors"
	"fmt"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// UncommittedChangesChecker reports whether the workflow's working tree has uncommitted
// changes. It is bound at wiring time to the directory the workers share (the workflow's
// worktree, else its WorkDir), so handlers need no git or controlplane dependency. A nil
// checker means no check is made.
type UncommittedChangesChecker func() (bool, error)

// implementedTask returns taskID when workerID is the implementer on its TaskRepo entry, else
// "" (a reviewer, no task, no entry, or no repository). Call it before the task is released.
func implementedTask(taskRepo repository.TaskRepository, taskID, workerID string) string {
	if taskID == "" || taskRepo == nil {
		return ""
	}
	task, err := taskRepo.Get(taskID)
	if err != nil {
		if !errors.Is(err, repository.ErrTaskNotFound) {
			log.Warn(log.CatOrch, "Failed to get task for uncommitted-changes warning",
				"processID", workerID, "taskID", taskID, "error", err)
		}
		return ""
	}
	if task.Implementer != workerID {
		return ""
	}
	return taskID
}

// uncommittedChangesWarning runs check after a worker was stopped or replaced (action is
// "stopped" or "replaced") and returns the warning for the coordinator, or "" when the
// checker is nil or the working tree is clean. implementedTaskID is the task the worker was
// implementing (see implementedTask): only then are the changes called its partial edits,
// otherwise (a reviewer, or no task) the warning is neutral. The check never fails the
// operation (D13: warn, don't refuse): an error is logged and reported as "could not be checked".
func uncommittedChangesWarning(check UncommittedChangesChecker, processID, implementedTaskID, action string) string {
	if check == nil {
		return ""
	}

	hasUncommitted, err := check()
	if err != nil {
		log.Warn(log.CatOrch, "Failed to check uncommitted changes", "processID", processID,
			"action", action, "error", err)
	}
	switch {
	case err != nil && implementedTaskID != "":
		return fmt.Sprintf("Warning: %s was %s, but uncommitted changes in the shared worktree could not be checked (%v). Check git status before reassigning task %s.",
			processID, action, err, implementedTaskID)
	case err != nil:
		return fmt.Sprintf("Warning: %s was %s, but uncommitted changes in the shared worktree could not be checked (%v).",
			processID, action, err)
	case hasUncommitted && implementedTaskID != "":
		return fmt.Sprintf("Warning: %s was %s while the shared worktree has uncommitted changes, which may be its partial edits. Check git status before reassigning task %s.",
			processID, action, implementedTaskID)
	case hasUncommitted:
		return fmt.Sprintf("Note: %s was %s; the shared worktree has uncommitted changes.", processID, action)
	default:
		return ""
	}
}

// uncommittedChangesNotice returns the event and the coordinator message that carry an
// uncommitted-changes warning: a ProcessOutput event on the worker (TUI and session log) and,
// when notifyCoordinator is set and the workflow has a coordinator, a SendToProcess command that
// queues the warning for it. It returns nils for an empty warning.
func uncommittedChangesNotice(warning string, proc *repository.Process, taskID string,
	processRepo repository.ProcessRepository, notifyCoordinator bool) (any, command.Command) {
	if warning == "" {
		return nil, nil
	}
	event := events.NewProcessEvent(events.ProcessOutput, proc.ID, proc.Role).
		WithOutput(warning).
		WithTaskID(taskID)
	if !notifyCoordinator {
		return event, nil
	}
	coordinator, err := processRepo.GetCoordinator()
	if err != nil {
		log.Debug(log.CatOrch, "No coordinator to notify of uncommitted changes", "processID", proc.ID, "error", err)
		return event, nil
	}
	return event, command.NewSendToProcessCommand(command.SourceInternal, coordinator.ID, warning)
}
