package handler

// This file holds the only code in the handler package that writes a worker's phase.
//
// The phase state machine has three separate parts, and each handler uses them in this order:
//
//   - Guards (requirePhase) decide whether a command may run at all. Each guard stays at its
//     original position in its handler and returns that handler's own sentinel error
//     (ErrProcessNotIdle, ErrProcessNotImplementing, ErrProcessNotAwaitingReview) unchanged.
//     Guards keep their own sentinels because the error text is agent-facing: the MCP tools
//     return it to the AI, and v2/prompt/worker.go quotes "process is not in implementing
//     phase". Wrapping or replacing them would change what agents see, and moving them would
//     change error precedence (some handlers call bd before later checks).
//   - Writers (setPhase, forceIdle) are the only code that assigns Process.Phase, and they
//     clear Process.TaskID whenever the target is Idle, so no handler clears TaskID by hand.
//     restorePhase is their undo: it puts back a phase and TaskID read before a setPhase whose
//     command then failed.
//   - The invariant is ValidTransitions: setPhase checks it before mutating anything and
//     returns a wrapped ErrInvalidPhaseTransition on a violation. Guarded call sites call
//     setPhase before any repository mutation or Save, so a violation leaves state untouched.
//
// A nil phase is a worker that has never been assigned (and the coordinator and observer,
// which have no phase). Guards and setPhase both treat nil as Idle; forceIdle leaves it nil.
//
// Event construction stays in the handlers: they emit different statuses alongside the
// phase (Ready after a report, Working kept for a denied implementer), so these helpers only
// validate and write.

import (
	"errors"
	"fmt"
	"slices"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
)

// currentPhase returns proc's phase, treating nil (never assigned) as Idle.
func currentPhase(proc *repository.Process) events.ProcessPhase {
	if proc.Phase == nil {
		return events.ProcessPhaseIdle
	}
	return *proc.Phase
}

// requirePhase is a guard. It returns nil when proc's phase (nil counts as Idle) is one of
// allowed, and otherwise returns the caller's own sentinel unchanged, so the message and the
// errors.Is target are exactly what the handler returned before. A guard that does not list
// Idle therefore rejects a nil phase.
func requirePhase(proc *repository.Process, sentinel error, allowed ...events.ProcessPhase) error {
	if slices.Contains(allowed, currentPhase(proc)) {
		return nil
	}
	return sentinel
}

// setPhase moves proc to phase to. It is the only writer of Process.Phase besides forceIdle
// (and restorePhase, which undoes it).
// It checks ValidTransitions first and, on a
// violation, returns a wrapped ErrInvalidPhaseTransition without touching proc. When the
// target is Idle it also clears TaskID. A nil phase counts as Idle, and there is no generic
// from == to short-circuit: the only self-edge is the explicit one in ValidTransitions.
func setPhase(proc *repository.Process, to events.ProcessPhase) error {
	from := currentPhase(proc)
	if !IsValidTransition(from, to) {
		return fmt.Errorf("%w: %s -> %s for process %s", types.ErrInvalidPhaseTransition, from, to, proc.ID)
	}
	writePhase(proc, to)
	return nil
}

// forceIdle resets proc to Idle with no task, regardless of ValidTransitions. It is for
// stop, mark-complete and the release paths (with releaseTask), where the worker must end up assignable
// whatever phase it was in. A nil phase stays nil, so the coordinator and observer, which
// have no phase, never gain one; nil already counts as Idle everywhere.
func forceIdle(proc *repository.Process) {
	proc.TaskID = ""
	if proc.Phase != nil {
		writePhase(proc, events.ProcessPhaseIdle)
	}
}

// restorePhase puts back the phase and TaskID proc had before a setPhase whose command then
// failed, so the command leaves no trace (assign_task's rollback, perles-cug). It bypasses
// ValidTransitions on purpose: it is not a transition but the undo of one, and phase and
// TaskID are written exactly as read before the change (a nil phase stays nil).
func restorePhase(proc *repository.Process, phase *events.ProcessPhase, taskID string) {
	if phase != nil {
		p := *phase
		phase = &p
	}
	proc.Phase = phase
	proc.TaskID = taskID
}

// writePhase assigns the phase and clears TaskID when the target is Idle.
func writePhase(proc *repository.Process, to events.ProcessPhase) {
	proc.Phase = &to
	if to == events.ProcessPhaseIdle {
		proc.TaskID = ""
	}
}

// releaseTask releases the hold workerID has on taskID, because the worker can no longer
// work on it (it was replaced, or ran out of context). Release paths call it together with
// forceIdle on that worker, passing the TaskID read before forceIdle cleared it.
//
// What is released depends on the worker's role in the assignment:
//   - Implementer: the entry becomes TaskInterrupted, so the task can be assigned again.
//   - Reviewer: only the review is released. Reviewer is cleared and the entry stays (or goes
//     back to) TaskInReview, so assign_task_review can give it to a new reviewer. The
//     implementer, still AwaitingReview with its TaskID, keeps the task (the same shape as
//     stop_process.go).
//   - Neither (a stale TaskID): nothing changes.
//
// It is a no-op when there is nothing to release: an empty taskID, a nil taskRepo (handlers
// built without one) or a task with no entry. Any other Get or Save error is returned.
func releaseTask(taskRepo repository.TaskRepository, taskID, workerID string) error {
	if taskID == "" || taskRepo == nil {
		return nil
	}
	task, err := taskRepo.Get(taskID)
	if errors.Is(err, repository.ErrTaskNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to get task %s: %w", taskID, err)
	}
	switch workerID {
	case task.Implementer:
		task.Status = repository.TaskInterrupted
	case task.Reviewer:
		task.Reviewer = ""
		task.Status = repository.TaskInReview
	default:
		return nil
	}
	if err := taskRepo.Save(task); err != nil {
		return fmt.Errorf("failed to release task %s: %w", taskID, err)
	}
	return nil
}

// releaseReview ends the review of taskID when its implementer, implementerID, is released
// (stopped, retired, replaced, out of context, timed out or failed at startup) or its entry is
// about to be overwritten by assign_task, because the reviewer can no longer complete it: a
// verdict needs an AwaitingReview implementer, and an entry assign_task writes for a new
// implementer would not name the reviewer, so a second review could be assigned (perles-68x).
// Release paths call it before releaseTask, while the entry still names implementerID.
//
// The entry's Reviewer is cleared, and the reviewer, if it still holds the review (holdsReview:
// live, Reviewing, on this task), goes back to Idle with no task (its status is left alone: a
// reviewer mid-turn stays Working until the turn ends). The coordinator is told with a queued message, as the D13 uncommitted-changes notice
// is, since the release happens in a command it did not issue for the reviewer. action
// completes "its implementer worker-1 was ..." ("stopped", "retired", ...).
//
// It returns the reviewer's ProcessStatusChange event and the coordinator notice (nil when
// nothing was released, or there is no coordinator). It is a no-op for an empty taskID, a nil
// taskRepo, a task with no entry, an entry that names another implementer or no reviewer.
// Both lookups run before anything is changed, so a Get error leaves state untouched; Get and
// Save errors are returned.
func releaseReview(processRepo repository.ProcessRepository, taskRepo repository.TaskRepository,
	taskID, implementerID, action string) ([]any, command.Command, error) {
	if taskID == "" || taskRepo == nil {
		return nil, nil, nil
	}
	task, err := taskRepo.Get(taskID)
	if errors.Is(err, repository.ErrTaskNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get task %s: %w", taskID, err)
	}
	if task.Implementer != implementerID || task.Reviewer == "" {
		return nil, nil, nil
	}
	reviewerID := task.Reviewer

	// A missing reviewer, one that is no longer live (Retired, Failed or Stopped), or one that
	// already left the task holds nothing: only the stale Reviewer is cleared, with no event
	// or notice.
	reviewer, err := processRepo.Get(reviewerID)
	if errors.Is(err, repository.ErrProcessNotFound) {
		reviewer = nil
	} else if err != nil {
		return nil, nil, fmt.Errorf("failed to get reviewer %s: %w", reviewerID, err)
	}
	if reviewer == nil || !holdsReview(reviewer, taskID) {
		task.Reviewer = ""
		if err := taskRepo.Save(task); err != nil {
			return nil, nil, fmt.Errorf("failed to release review of task %s: %w", taskID, err)
		}
		return nil, nil, nil
	}

	// The reviewer is saved before the entry, so if its save fails the entry still names it
	// and a later release (assign_task's backstop) can find it again.
	forceIdle(reviewer)
	if err := processRepo.Save(reviewer); err != nil {
		return nil, nil, fmt.Errorf("failed to save reviewer %s: %w", reviewerID, err)
	}
	task.Reviewer = ""
	if err := taskRepo.Save(task); err != nil {
		return nil, nil, fmt.Errorf("failed to release review of task %s: %w", taskID, err)
	}
	event := events.NewProcessEvent(events.ProcessStatusChange, reviewer.ID, reviewer.Role).
		WithStatus(reviewer.Status).
		WithTaskID(taskID)
	if reviewer.Phase != nil {
		event = event.WithPhase(*reviewer.Phase)
	}

	coordinator, err := processRepo.GetCoordinator()
	if err != nil {
		log.Debug(log.CatOrch, "No coordinator to notify of a released review",
			"taskID", taskID, "reviewerID", reviewerID, "error", err)
		return []any{event}, nil, nil
	}
	notice := reviewCancelledNotice(taskID, reviewerID, implementerID, action)
	return []any{event}, command.NewSendToProcessCommand(command.SourceInternal, coordinator.ID, notice), nil
}

// reviewCancelledNotice is the coordinator notice for a review of taskID by reviewerID that
// was released because its implementer "was <action>".
func reviewCancelledNotice(taskID, reviewerID, implementerID, action string) string {
	// An entry whose implementer was already cleared (a stop whose best-effort release failed)
	// has no ID to name.
	implementer := "its implementer " + implementerID
	if implementerID == "" {
		implementer = "the task's implementer"
	}
	return fmt.Sprintf("Review of task %s by %s was cancelled because %s was %s. "+
		"%s is idle again and its verdict for %s will be rejected. Request a new review once the task's implementer reports again.",
		taskID, reviewerID, implementer, action, reviewerID, taskID)
}

// holdsReview reports whether reviewer is actively reviewing taskID: it is live (not Retired,
// Failed or Stopped), Reviewing, and still holds the task. A reviewer the entry names that fails
// this has already let go of the review.
func holdsReview(reviewer *repository.Process, taskID string) bool {
	switch reviewer.Status {
	case repository.StatusRetired, repository.StatusFailed, repository.StatusStopped:
		return false
	}
	return reviewer.TaskID == taskID && currentPhase(reviewer) == events.ProcessPhaseReviewing
}
