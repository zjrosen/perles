package handler_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/adapter"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// ===========================================================================
// Uncommitted-changes warning on stop and replace (D13): warn, don't refuse
// ===========================================================================

const uncommittedTestTaskID = "perles-abc1.3"

// The replace_worker tool result reads the warning through adapter.WarningProvider.
var _ adapter.WarningProvider = (*handler.ReplaceProcessResult)(nil)

// checkerReturning returns an UncommittedChangesChecker that reports the given result and
// counts its calls.
func checkerReturning(dirty bool, err error, calls *int) handler.UncommittedChangesChecker {
	return func() (bool, error) {
		*calls++
		return dirty, err
	}
}

// setupWorkerWithCoordinator adds a coordinator and worker-1, Implementing
// uncommittedTestTaskID (not in the live registry).
func setupWorkerWithCoordinator(t *testing.T) (*repository.MemoryProcessRepository, *repository.MemoryTaskRepository, *repository.MemoryQueueRepository) {
	t.Helper()
	processRepo, taskRepo, queueRepo := setupStopWorkerRepos()
	processRepo.AddProcess(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusWorking,
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(events.ProcessPhaseImplementing), TaskID: uncommittedTestTaskID,
	})
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: uncommittedTestTaskID, Implementer: "worker-1", Status: repository.TaskImplementing,
	}))
	return processRepo, taskRepo, queueRepo
}

// outputEvents returns the ProcessOutput events in a result.
func outputEvents(t *testing.T, result *command.CommandResult) []events.ProcessEvent {
	t.Helper()
	var out []events.ProcessEvent
	for _, e := range result.Events {
		pe, ok := e.(events.ProcessEvent)
		require.True(t, ok)
		if pe.Type == events.ProcessOutput {
			out = append(out, pe)
		}
	}
	return out
}

// requireWarningEvent asserts the result has exactly one ProcessOutput event on worker-1 with
// the warning.
func requireWarningEvent(t *testing.T, result *command.CommandResult, warning string) {
	t.Helper()
	outputs := outputEvents(t, result)
	require.Len(t, outputs, 1)
	require.Equal(t, "worker-1", outputs[0].ProcessID)
	require.Equal(t, events.RoleWorker, outputs[0].Role)
	require.Equal(t, uncommittedTestTaskID, outputs[0].TaskID)
	require.Equal(t, warning, outputs[0].Output)
}

// requireCoordinatorNotified asserts the result's only follow-up sends the warning to the coordinator.
func requireCoordinatorNotified(t *testing.T, result *command.CommandResult, warning string) {
	t.Helper()
	require.Len(t, result.FollowUp, 1)
	send, ok := result.FollowUp[0].(*command.SendToProcessCommand)
	require.True(t, ok, "follow-up is %T", result.FollowUp[0])
	require.Equal(t, repository.CoordinatorID, send.ProcessID)
	require.Equal(t, warning, send.Content)
	require.Equal(t, command.SourceInternal, send.Source())
}

func stopWorker(t *testing.T, check handler.UncommittedChangesChecker) (*command.CommandResult, *handler.StopWorkerResult, *repository.MemoryProcessRepository) {
	t.Helper()
	processRepo, taskRepo, queueRepo := setupWorkerWithCoordinator(t)
	h := handler.NewStopWorkerHandler(processRepo, taskRepo, queueRepo, process.NewProcessRegistry(),
		handler.WithStopUncommittedChangesChecker(check))

	result, err := h.Handle(context.Background(), command.NewStopProcessCommand(command.SourceMCPTool, "worker-1", false, ""))
	require.NoError(t, err)
	require.True(t, result.Success, "the stop must succeed whatever the check says")
	worker, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, repository.StatusStopped, worker.Status)
	return result, result.Data.(*handler.StopWorkerResult), processRepo
}

func replaceWorker(t *testing.T, source command.CommandSource, check handler.UncommittedChangesChecker) (*command.CommandResult, *handler.ReplaceProcessResult) {
	t.Helper()
	processRepo, taskRepo, _ := setupWorkerWithCoordinator(t)
	h := handler.NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(),
		handler.WithReplaceTaskRepository(taskRepo),
		handler.WithReplaceUncommittedChangesChecker(check))

	result, err := h.Handle(context.Background(), command.NewReplaceProcessCommand(source, "worker-1", ""))
	require.NoError(t, err)
	require.True(t, result.Success, "the replace must succeed whatever the check says")
	old, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, repository.StatusRetired, old.Status)
	replaceResult := result.Data.(*handler.ReplaceProcessResult)
	require.NotEqual(t, "worker-1", replaceResult.NewProcessID)
	return result, replaceResult
}

// D13: stopping a worker while the worktree has uncommitted changes succeeds, with the warning
// in the result, in a ProcessOutput event, and queued for the coordinator.
func TestStopWorkerHandler_UncommittedChanges_WarnsAndSucceeds(t *testing.T) {
	calls := 0
	result, stopResult, _ := stopWorker(t, checkerReturning(true, nil, &calls))

	require.Equal(t, 1, calls)
	require.Contains(t, stopResult.Warning, "worker-1 was stopped while the shared worktree has uncommitted changes")
	require.Contains(t, stopResult.Warning, uncommittedTestTaskID)
	requireWarningEvent(t, result, stopResult.Warning)
	requireCoordinatorNotified(t, result, stopResult.Warning)
}

// D13: replacing a worker while the worktree has uncommitted changes succeeds, with the
// warning in the result (the replace_worker tool result) and a ProcessOutput event. The
// coordinator called the tool, so nothing is queued for it.
func TestReplaceProcessHandler_UncommittedChanges_WarnsAndSucceeds(t *testing.T) {
	calls := 0
	result, replaceResult := replaceWorker(t, command.SourceMCPTool, checkerReturning(true, nil, &calls))

	require.Equal(t, 1, calls)
	require.Contains(t, replaceResult.Warning, "worker-1 was replaced while the shared worktree has uncommitted changes")
	require.Contains(t, replaceResult.Warning, uncommittedTestTaskID)
	require.Equal(t, replaceResult.Warning, replaceResult.GetWarning())
	requireWarningEvent(t, result, replaceResult.Warning)
	require.Empty(t, result.FollowUp, "the coordinator sees the warning in the tool result")

	// The retired event is the old worker's last one: a later event would bring it back in
	// the dashboard (perles-6zx).
	var oldWorkerEvents []events.ProcessEvent
	for _, e := range result.Events {
		if pe := e.(events.ProcessEvent); pe.ProcessID == "worker-1" {
			oldWorkerEvents = append(oldWorkerEvents, pe)
		}
	}
	require.Len(t, oldWorkerEvents, 2)
	require.Equal(t, events.ProcessOutput, oldWorkerEvents[0].Type)
	require.Equal(t, events.ProcessStatusChange, oldWorkerEvents[1].Type)
	require.Equal(t, events.ProcessStatusRetired, oldWorkerEvents[1].Status)
}

// D13: a replace the coordinator did not ask for (the dashboard's /replace) also queues the
// warning for the coordinator.
func TestReplaceProcessHandler_UncommittedChanges_UserReplaceNotifiesCoordinator(t *testing.T) {
	calls := 0
	result, replaceResult := replaceWorker(t, command.SourceUser, checkerReturning(true, nil, &calls))

	require.NotEmpty(t, replaceResult.Warning)
	requireWarningEvent(t, result, replaceResult.Warning)
	requireCoordinatorNotified(t, result, replaceResult.Warning)
}

func TestUncommittedChanges_Clean_NoWarning(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		calls := 0
		result, stopResult, _ := stopWorker(t, checkerReturning(false, nil, &calls))
		require.Equal(t, 1, calls)
		require.Empty(t, stopResult.Warning)
		require.Empty(t, outputEvents(t, result))
		require.Empty(t, result.FollowUp)
	})
	t.Run("replace", func(t *testing.T) {
		calls := 0
		result, replaceResult := replaceWorker(t, command.SourceUser, checkerReturning(false, nil, &calls))
		require.Equal(t, 1, calls)
		require.Empty(t, replaceResult.Warning)
		require.Empty(t, outputEvents(t, result))
		require.Empty(t, result.FollowUp)
	})
}

func TestUncommittedChanges_NilChecker_NoWarning(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		result, stopResult, _ := stopWorker(t, nil)
		require.Empty(t, stopResult.Warning)
		require.Empty(t, outputEvents(t, result))
		require.Empty(t, result.FollowUp)
	})
	t.Run("replace", func(t *testing.T) {
		result, replaceResult := replaceWorker(t, command.SourceUser, nil)
		require.Empty(t, replaceResult.Warning)
		require.Empty(t, outputEvents(t, result))
		require.Empty(t, result.FollowUp)
	})
}

// A failing check never fails the stop or replace; the result says the check failed.
func TestUncommittedChanges_CheckError_StillSucceeds(t *testing.T) {
	checkErr := errors.New("git status exploded")
	t.Run("stop", func(t *testing.T) {
		calls := 0
		result, stopResult, _ := stopWorker(t, checkerReturning(false, checkErr, &calls))
		require.Equal(t, 1, calls)
		require.Contains(t, stopResult.Warning, "could not be checked (git status exploded)")
		require.Contains(t, stopResult.Warning, "before reassigning task "+uncommittedTestTaskID)
		requireWarningEvent(t, result, stopResult.Warning)
		requireCoordinatorNotified(t, result, stopResult.Warning)
	})
	t.Run("replace", func(t *testing.T) {
		calls := 0
		result, replaceResult := replaceWorker(t, command.SourceMCPTool, checkerReturning(true, checkErr, &calls))
		require.Equal(t, 1, calls)
		require.Contains(t, replaceResult.Warning, "could not be checked (git status exploded)")
		require.Contains(t, replaceResult.Warning, "before reassigning task "+uncommittedTestTaskID)
		requireWarningEvent(t, result, replaceResult.Warning)
	})
}

// Only workers are checked: stopping the coordinator or observer runs no check.
func TestStopWorkerHandler_UncommittedChanges_NonWorkerNotChecked(t *testing.T) {
	processRepo, taskRepo, queueRepo := setupStopWorkerRepos()
	processRepo.AddProcess(&repository.Process{
		ID: repository.ObserverID, Role: repository.RoleObserver, Status: repository.StatusReady,
	})
	calls := 0
	h := handler.NewStopWorkerHandler(processRepo, taskRepo, queueRepo, process.NewProcessRegistry(),
		handler.WithStopUncommittedChangesChecker(checkerReturning(true, nil, &calls)))

	result, err := h.Handle(context.Background(), command.NewStopProcessCommand(command.SourceUser, repository.ObserverID, false, ""))
	require.NoError(t, err)
	require.Zero(t, calls)
	require.Empty(t, result.Data.(*handler.StopWorkerResult).Warning)
	require.Empty(t, result.FollowUp)
}

// With no coordinator to notify, the warning is still in the result and event.
func TestStopWorkerHandler_UncommittedChanges_NoCoordinator(t *testing.T) {
	processRepo, taskRepo, queueRepo := setupStopWorkerRepos()
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady,
	})
	calls := 0
	h := handler.NewStopWorkerHandler(processRepo, taskRepo, queueRepo, process.NewProcessRegistry(),
		handler.WithStopUncommittedChangesChecker(checkerReturning(true, nil, &calls)))

	result, err := h.Handle(context.Background(), command.NewStopProcessCommand(command.SourceUser, "worker-1", false, ""))
	require.NoError(t, err)
	stopResult := result.Data.(*handler.StopWorkerResult)
	require.Equal(t, "Note: worker-1 was stopped; the shared worktree has uncommitted changes.", stopResult.Warning,
		"a worker with no task gets the neutral line")
	require.Len(t, outputEvents(t, result), 1)
	require.Empty(t, result.FollowUp)
}

// setupReviewerWithCoordinator adds a coordinator and worker-2 Reviewing uncommittedTestTaskID,
// which worker-1 implemented.
func setupReviewerWithCoordinator(t *testing.T) (*repository.MemoryProcessRepository, *repository.MemoryTaskRepository, *repository.MemoryQueueRepository) {
	t.Helper()
	processRepo, taskRepo, queueRepo := setupStopWorkerRepos()
	processRepo.AddProcess(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusWorking,
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(events.ProcessPhaseReviewing), TaskID: uncommittedTestTaskID,
	})
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: uncommittedTestTaskID, Implementer: "worker-1", Reviewer: "worker-2", Status: repository.TaskInReview,
	}))
	return processRepo, taskRepo, queueRepo
}

// Only the implementer's warning calls the changes its partial edits; a reviewer or a worker
// with no task gets the neutral line, for stop and for replace, and the coordinator still
// sees it.
func TestUncommittedChanges_NonImplementer_NeutralWarning(t *testing.T) {
	const neutralStop = "Note: worker-2 was stopped; the shared worktree has uncommitted changes."
	const neutralReplace = "Note: worker-2 was replaced; the shared worktree has uncommitted changes."

	t.Run("stop reviewer", func(t *testing.T) {
		processRepo, taskRepo, queueRepo := setupReviewerWithCoordinator(t)
		calls := 0
		h := handler.NewStopWorkerHandler(processRepo, taskRepo, queueRepo, process.NewProcessRegistry(),
			handler.WithStopUncommittedChangesChecker(checkerReturning(true, nil, &calls)))

		result, err := h.Handle(context.Background(), command.NewStopProcessCommand(command.SourceMCPTool, "worker-2", false, ""))
		require.NoError(t, err)
		require.Equal(t, 1, calls)
		require.Equal(t, neutralStop, result.Data.(*handler.StopWorkerResult).Warning)
		requireCoordinatorNotified(t, result, neutralStop)
	})

	t.Run("replace reviewer", func(t *testing.T) {
		processRepo, taskRepo, _ := setupReviewerWithCoordinator(t)
		calls := 0
		h := handler.NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(),
			handler.WithReplaceTaskRepository(taskRepo),
			handler.WithReplaceUncommittedChangesChecker(checkerReturning(true, nil, &calls)))

		result, err := h.Handle(context.Background(), command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-2", ""))
		require.NoError(t, err)
		require.Equal(t, 1, calls)
		require.Equal(t, neutralReplace, result.Data.(*handler.ReplaceProcessResult).Warning)
		require.Len(t, outputEvents(t, result), 1)
	})

	t.Run("replace worker with no task", func(t *testing.T) {
		processRepo, taskRepo, _ := setupStopWorkerRepos()
		processRepo.AddProcess(&repository.Process{
			ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusReady,
		})
		calls := 0
		h := handler.NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(),
			handler.WithReplaceTaskRepository(taskRepo),
			handler.WithReplaceUncommittedChangesChecker(checkerReturning(true, nil, &calls)))

		result, err := h.Handle(context.Background(), command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-2", ""))
		require.NoError(t, err)
		require.Equal(t, 1, calls)
		require.Equal(t, neutralReplace, result.Data.(*handler.ReplaceProcessResult).Warning)
	})

	t.Run("check error for a reviewer", func(t *testing.T) {
		processRepo, taskRepo, queueRepo := setupReviewerWithCoordinator(t)
		calls := 0
		h := handler.NewStopWorkerHandler(processRepo, taskRepo, queueRepo, process.NewProcessRegistry(),
			handler.WithStopUncommittedChangesChecker(checkerReturning(false, errors.New("boom"), &calls)))

		result, err := h.Handle(context.Background(), command.NewStopProcessCommand(command.SourceMCPTool, "worker-2", false, ""))
		require.NoError(t, err)
		require.Equal(t, 1, calls)
		require.Equal(t, "Warning: worker-2 was stopped, but uncommitted changes in the shared worktree could not be checked (boom).",
			result.Data.(*handler.StopWorkerResult).Warning)
	})
}

// A task entry whose implementer is another worker (a stale TaskID) gets the neutral line.
func TestStopWorkerHandler_UncommittedChanges_StaleTaskID_Neutral(t *testing.T) {
	processRepo, taskRepo, queueRepo := setupWorkerWithCoordinator(t)
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: uncommittedTestTaskID, Implementer: "worker-9", Status: repository.TaskImplementing,
	}))
	calls := 0
	h := handler.NewStopWorkerHandler(processRepo, taskRepo, queueRepo, process.NewProcessRegistry(),
		handler.WithStopUncommittedChangesChecker(checkerReturning(true, nil, &calls)))

	result, err := h.Handle(context.Background(), command.NewStopProcessCommand(command.SourceUser, "worker-1", false, ""))
	require.NoError(t, err)
	require.Equal(t, "Note: worker-1 was stopped; the shared worktree has uncommitted changes.",
		result.Data.(*handler.StopWorkerResult).Warning)
}
