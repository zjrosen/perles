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
// (and the temporary setPhaseUnguarded). It checks ValidTransitions first and, on a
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

// setPhaseUnguarded writes phase to unconditionally, logging a warning when the move is not
// a ValidTransitions edge. It exists only for the DENIED verdict's implementer write, which
// has never been guarded (a review assigned early or after a stop can deny an implementer
// that is Implementing or Idle, D19). Keeping today's unconditional write keeps this change a
// pure refactor; A2b adds the missing guard and replaces this with setPhase.
func setPhaseUnguarded(proc *repository.Process, to events.ProcessPhase) {
	if from := currentPhase(proc); !IsValidTransition(from, to) {
		log.Warn(log.CatOrch, "Phase transition violates ValidTransitions",
			"processID", proc.ID, "from", from, "to", to, "taskID", proc.TaskID)
	}
	writePhase(proc, to)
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
