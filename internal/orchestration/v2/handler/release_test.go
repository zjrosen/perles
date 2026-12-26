package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// ===========================================================================
// Release paths: replace (D8) and context-exceeded (D9)
// ===========================================================================

const releaseTestTaskID = "perles-abc1.2"

// setupImplementingWorker adds worker-1, Implementing releaseTestTaskID after a completed
// turn, with a matching TaskImplementing entry, plus a coordinator.
func setupImplementingWorker(t *testing.T) (*repository.MemoryProcessRepository, *repository.MemoryTaskRepository) {
	t.Helper()
	processRepo := repository.NewMemoryProcessRepository()
	taskRepo := repository.NewMemoryTaskRepository()
	processRepo.AddProcess(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady,
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(events.ProcessPhaseImplementing), TaskID: releaseTestTaskID, HasCompletedTurn: true,
	})
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: releaseTestTaskID, Implementer: "worker-1", Status: repository.TaskImplementing,
	}))
	return processRepo, taskRepo
}

// requireReleased asserts that the worker has no phase work or task and the entry is interrupted.
func requireReleased(t *testing.T, processRepo repository.ProcessRepository, taskRepo repository.TaskRepository,
	workerID string, status repository.ProcessStatus) {
	t.Helper()
	worker, err := processRepo.Get(workerID)
	require.NoError(t, err)
	require.Equal(t, status, worker.Status)
	require.NotNil(t, worker.Phase)
	require.Equal(t, events.ProcessPhaseIdle, *worker.Phase, "the released worker keeps no phase")
	require.Empty(t, worker.TaskID, "the released worker keeps no task")
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, repository.TaskInterrupted, task.Status)
}

// D8: replacing a worker retires it with no phase or task, releases its task as interrupted,
// and the same task can then be assigned to the replacement.
func TestReplaceWorker_ReleasesTaskAsInterrupted(t *testing.T) {
	processRepo, taskRepo := setupImplementingWorker(t)

	h := NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(), WithReplaceTaskRepository(taskRepo))
	result, err := h.Handle(context.Background(),
		command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-1", "stuck"))
	require.NoError(t, err)
	replaceResult := result.Data.(*ReplaceProcessResult)
	require.Equal(t, "worker-2", replaceResult.NewProcessID)

	requireReleased(t, processRepo, taskRepo, "worker-1", repository.StatusRetired)

	// The retired event still names the task the worker held.
	retired := result.Events[0].(events.ProcessEvent)
	require.Equal(t, events.ProcessStatusRetired, retired.Status)
	require.Equal(t, releaseTestTaskID, retired.TaskID)

	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
		Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusInProgress}, nil).Maybe()
	bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, mock.Anything).Return(nil).Maybe()
	assign := NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(bdExecutor),
		WithQueueRepository(repository.NewMemoryQueueRepository(0)))
	_, err = assign.Handle(context.Background(),
		command.NewAssignTaskCommand(command.SourceMCPTool, "worker-2", releaseTestTaskID, "Implement it", ""))
	require.NoError(t, err)

	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, "worker-2", task.Implementer)
	require.Equal(t, repository.TaskImplementing, task.Status)
	newWorker, err := processRepo.Get("worker-2")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseImplementing, *newWorker.Phase)
	require.Equal(t, releaseTestTaskID, newWorker.TaskID)
}

// failingSaveProcessRepo fails Save for one process once it reaches a given status.
type failingSaveProcessRepo struct {
	*repository.MemoryProcessRepository
	failID     string
	failStatus repository.ProcessStatus
	err        error
}

func (r *failingSaveProcessRepo) Save(p *repository.Process) error {
	if p.ID == r.failID && p.Status == r.failStatus {
		return r.err
	}
	return r.MemoryProcessRepository.Save(p)
}

// D8: the save of the replacement as Ready used to be `_ = h.processRepo.Save(newProc)`.
func TestReplaceWorker_ReturnsNewWorkerSaveError(t *testing.T) {
	memRepo, taskRepo := setupImplementingWorker(t)
	saveErr := errors.New("disk full")
	processRepo := &failingSaveProcessRepo{
		MemoryProcessRepository: memRepo, failID: "worker-2", failStatus: repository.StatusReady, err: saveErr,
	}

	h := NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(), WithReplaceTaskRepository(taskRepo))
	result, err := h.Handle(context.Background(),
		command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-1", "stuck"))
	require.ErrorIs(t, err, saveErr)
	require.Nil(t, result)
}

// failingSaveTaskRepo fails every Save.
type failingSaveTaskRepo struct {
	*repository.MemoryTaskRepository
	err error
}

func (r *failingSaveTaskRepo) Save(*repository.TaskAssignment) error { return r.err }

func TestReplaceWorker_ReturnsReleaseError(t *testing.T) {
	processRepo, memTaskRepo := setupImplementingWorker(t)
	saveErr := errors.New("task store down")
	taskRepo := &failingSaveTaskRepo{MemoryTaskRepository: memTaskRepo, err: saveErr}

	h := NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(), WithReplaceTaskRepository(taskRepo))
	_, err := h.Handle(context.Background(),
		command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-1", "stuck"))
	require.ErrorIs(t, err, saveErr)
}

// D9: a worker that runs out of context is Failed with no phase or task, and its task entry
// is released as interrupted. The coordinator's message still names the task.
func TestContextExceeded_ReleasesTask(t *testing.T) {
	processRepo, taskRepo := setupImplementingWorker(t)
	queueRepo := repository.NewMemoryQueueRepository(0)

	h := NewProcessTurnCompleteHandler(processRepo, queueRepo, WithTurnCompleteTaskRepository(taskRepo))
	result, err := h.Handle(context.Background(),
		command.NewProcessTurnCompleteCommand("worker-1", false, nil, &process.ContextExceededError{}))
	require.NoError(t, err)
	require.Equal(t, repository.StatusFailed, result.Data.(*ProcessTurnCompleteResult).NewStatus)

	requireReleased(t, processRepo, taskRepo, "worker-1", repository.StatusFailed)

	// The release is reported, so the session drops the task and phase from metadata.json.
	require.Len(t, result.Events, 1)
	ev := result.Events[0].(events.ProcessEvent)
	require.Equal(t, events.ProcessStatusChange, ev.Type)
	require.Equal(t, "worker-1", ev.ProcessID)
	require.Equal(t, events.ProcessStatusFailed, ev.Status)
	require.NotNil(t, ev.Phase)
	require.Equal(t, events.ProcessPhaseIdle, *ev.Phase)
	require.Empty(t, ev.TaskID, "the released task is not reported as held")

	entry, ok := queueRepo.GetOrCreate(repository.CoordinatorID).Dequeue()
	require.True(t, ok)
	require.Contains(t, entry.Content, releaseTestTaskID)
}

func TestContextExceeded_ReturnsReleaseError(t *testing.T) {
	processRepo, memTaskRepo := setupImplementingWorker(t)
	saveErr := errors.New("task store down")
	taskRepo := &failingSaveTaskRepo{MemoryTaskRepository: memTaskRepo, err: saveErr}

	h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		WithTurnCompleteTaskRepository(taskRepo))
	_, err := h.Handle(context.Background(),
		command.NewProcessTurnCompleteCommand("worker-1", false, nil, &process.ContextExceededError{}))
	require.ErrorIs(t, err, saveErr)
}

// D9 ordering: a context-exceeded error on the startup turn (no completed turn yet) takes
// the startup-failure branch, which emits ProcessError, and not the context-exceeded path,
// which would message the coordinator and play the out-of-context sound.
func TestProcessTurnCompleteHandler_StartupTurnContextExceeded_TakesStartupFailurePath(t *testing.T) {
	processRepo := repository.NewMemoryProcessRepository()
	queueRepo := repository.NewMemoryQueueRepository(0)
	processRepo.AddProcess(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady,
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusWorking, HasCompletedTurn: false,
	})
	sounds := &recordingSoundService{}

	h := NewProcessTurnCompleteHandler(processRepo, queueRepo,
		WithTurnCompleteTaskRepository(repository.NewMemoryTaskRepository()),
		WithProcessTurnSoundService(sounds))
	ctxErr := &process.ContextExceededError{}
	result, err := h.Handle(context.Background(),
		command.NewProcessTurnCompleteCommand("worker-1", false, nil, ctxErr))
	require.NoError(t, err)

	turnResult := result.Data.(*ProcessTurnCompleteResult)
	require.Equal(t, repository.StatusFailed, turnResult.NewStatus)
	require.False(t, turnResult.QueuedDelivery)
	require.Empty(t, result.FollowUp, "no delivery to the coordinator")
	require.True(t, queueRepo.GetOrCreate(repository.CoordinatorID).IsEmpty())
	require.Empty(t, sounds.useCases, "no out-of-context sound")

	require.Len(t, result.Events, 1)
	ev := result.Events[0].(events.ProcessEvent)
	require.Equal(t, events.ProcessError, ev.Type)
	require.Equal(t, events.ProcessStatusFailed, ev.Status)
	require.ErrorIs(t, ev.Error, ctxErr)

	worker, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, repository.StatusFailed, worker.Status)
	require.False(t, worker.HasCompletedTurn)
}

// A replacement worker is saved Ready while its first turn is still running, so it can be
// assigned a task before that turn completes. If that turn then exceeds context, it takes the
// startup-failure path, which must release the task too.
func TestStartupFailure_ReplacementWorkerReleasesTask(t *testing.T) {
	processRepo, taskRepo := setupImplementingWorker(t)
	ctx := context.Background()

	replace := NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(), WithReplaceTaskRepository(taskRepo))
	result, err := replace.Handle(ctx, command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-1", "stuck"))
	require.NoError(t, err)
	newID := result.Data.(*ReplaceProcessResult).NewProcessID
	replacement, err := processRepo.Get(newID)
	require.NoError(t, err)
	require.False(t, replacement.HasCompletedTurn, "the replacement's first turn is still running")

	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
		Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusInProgress}, nil).Maybe()
	bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, mock.Anything).Return(nil).Maybe()
	assign := NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(bdExecutor),
		WithQueueRepository(repository.NewMemoryQueueRepository(0)))
	_, err = assign.Handle(ctx,
		command.NewAssignTaskCommand(command.SourceMCPTool, newID, releaseTestTaskID, "Implement it", ""))
	require.NoError(t, err)

	turn := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		WithTurnCompleteTaskRepository(taskRepo))
	ctxErr := &process.ContextExceededError{}
	result, err = turn.Handle(ctx, command.NewProcessTurnCompleteCommand(newID, false, nil, ctxErr))
	require.NoError(t, err)

	// The existing startup-failure behavior is kept: Failed and one ProcessError event.
	require.Equal(t, repository.StatusFailed, result.Data.(*ProcessTurnCompleteResult).NewStatus)
	require.Len(t, result.Events, 1)
	ev := result.Events[0].(events.ProcessEvent)
	require.Equal(t, events.ProcessError, ev.Type)
	require.ErrorIs(t, ev.Error, ctxErr)

	requireReleased(t, processRepo, taskRepo, newID, repository.StatusFailed)
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, newID, task.Implementer)
}

func TestStartupFailure_ReturnsReleaseError(t *testing.T) {
	processRepo := repository.NewMemoryProcessRepository()
	processRepo.AddProcess(&repository.Process{
		ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(events.ProcessPhaseImplementing), TaskID: releaseTestTaskID,
	})
	memTaskRepo := repository.NewMemoryTaskRepository()
	require.NoError(t, memTaskRepo.Save(&repository.TaskAssignment{
		TaskID: releaseTestTaskID, Implementer: "worker-2", Status: repository.TaskImplementing,
	}))
	saveErr := errors.New("task store down")

	h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		WithTurnCompleteTaskRepository(&failingSaveTaskRepo{MemoryTaskRepository: memTaskRepo, err: saveErr}))
	_, err := h.Handle(context.Background(),
		command.NewProcessTurnCompleteCommand("worker-2", false, nil, errors.New("crashed")))
	require.ErrorIs(t, err, saveErr)
}

type recordingSoundService struct {
	useCases []string
}

func (s *recordingSoundService) Play(_, useCase string) {
	s.useCases = append(s.useCases, useCase)
}

// ===========================================================================
// Releasing a reviewer
// ===========================================================================

// setupReviewInProgress adds worker-1 AwaitingReview and worker-2 Reviewing the same task
// (both past their startup turn), with a TaskInReview entry, plus a coordinator.
func setupReviewInProgress(t *testing.T) (*repository.MemoryProcessRepository, *repository.MemoryTaskRepository) {
	t.Helper()
	processRepo := repository.NewMemoryProcessRepository()
	taskRepo := repository.NewMemoryTaskRepository()
	processRepo.AddProcess(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady,
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady,
		Phase: phasePtr(events.ProcessPhaseAwaitingReview), TaskID: releaseTestTaskID, HasCompletedTurn: true,
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(events.ProcessPhaseReviewing), TaskID: releaseTestTaskID, HasCompletedTurn: true,
	})
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: releaseTestTaskID, Implementer: "worker-1", Reviewer: "worker-2", Status: repository.TaskInReview,
	}))
	return processRepo, taskRepo
}

// requireReviewReleased asserts that the released reviewer has no phase work or task, the
// entry still belongs to the implementer and awaits a reviewer, the implementer is untouched,
// and assign_task_review can give the review to newReviewerID.
func requireReviewReleased(t *testing.T, processRepo repository.ProcessRepository, taskRepo repository.TaskRepository,
	reviewerID string, reviewerStatus repository.ProcessStatus, newReviewerID string) {
	t.Helper()
	reviewer, err := processRepo.Get(reviewerID)
	require.NoError(t, err)
	require.Equal(t, reviewerStatus, reviewer.Status)
	require.Equal(t, events.ProcessPhaseIdle, *reviewer.Phase)
	require.Empty(t, reviewer.TaskID)

	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, repository.TaskInReview, task.Status, "a released review does not interrupt the task")
	require.Empty(t, task.Reviewer)
	require.Equal(t, "worker-1", task.Implementer)

	implementer, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseAwaitingReview, *implementer.Phase)
	require.Equal(t, releaseTestTaskID, implementer.TaskID)

	assignReview := NewAssignReviewHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0))
	_, err = assignReview.Handle(context.Background(), command.NewAssignReviewCommand(
		command.SourceMCPTool, newReviewerID, releaseTestTaskID, "worker-1", command.ReviewTypeComplex))
	require.NoError(t, err)
	task, err = taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, newReviewerID, task.Reviewer)
	require.Equal(t, repository.TaskInReview, task.Status)
	newReviewer, err := processRepo.Get(newReviewerID)
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseReviewing, *newReviewer.Phase)
	require.Equal(t, releaseTestTaskID, newReviewer.TaskID)
}

func TestReplaceWorker_ReviewerReleasesOnlyTheReview(t *testing.T) {
	processRepo, taskRepo := setupReviewInProgress(t)

	h := NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(), WithReplaceTaskRepository(taskRepo))
	result, err := h.Handle(context.Background(),
		command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-2", "stuck"))
	require.NoError(t, err)
	newID := result.Data.(*ReplaceProcessResult).NewProcessID
	require.Equal(t, "worker-3", newID)

	requireReviewReleased(t, processRepo, taskRepo, "worker-2", repository.StatusRetired, newID)
}

func TestContextExceeded_ReviewerReleasesOnlyTheReview(t *testing.T) {
	processRepo, taskRepo := setupReviewInProgress(t)
	processRepo.AddProcess(&repository.Process{
		ID: "worker-3", Role: repository.RoleWorker, Status: repository.StatusReady, HasCompletedTurn: true,
	})

	h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		WithTurnCompleteTaskRepository(taskRepo))
	_, err := h.Handle(context.Background(),
		command.NewProcessTurnCompleteCommand("worker-2", false, nil, &process.ContextExceededError{}))
	require.NoError(t, err)

	requireReviewReleased(t, processRepo, taskRepo, "worker-2", repository.StatusFailed, "worker-3")
}

// ===========================================================================
// releaseTask
// ===========================================================================

func TestReleaseTask_NothingToReleaseIsNoOp(t *testing.T) {
	taskRepo := &spyTaskRepo{MemoryTaskRepository: repository.NewMemoryTaskRepository()}

	require.NotPanics(t, func() {
		require.NoError(t, releaseTask(taskRepo, "perles-missing", "worker-1"), "missing task")
		require.NoError(t, releaseTask(taskRepo, "", "worker-1"), "empty task ID")
		require.NoError(t, releaseTask(nil, releaseTestTaskID, "worker-1"), "nil repository")
	})
	require.Zero(t, taskRepo.saves)
	require.Empty(t, taskRepo.All(), "no entry is created")
}

// failingGetTaskRepo fails Get with an error other than ErrTaskNotFound.
type failingGetTaskRepo struct {
	*repository.MemoryTaskRepository
	err error
}

func (r *failingGetTaskRepo) Get(string) (*repository.TaskAssignment, error) { return nil, r.err }

func TestReleaseTask_ReturnsGetError(t *testing.T) {
	getErr := errors.New("store down")
	err := releaseTask(&failingGetTaskRepo{MemoryTaskRepository: repository.NewMemoryTaskRepository(), err: getErr},
		releaseTestTaskID, "worker-1")
	require.ErrorIs(t, err, getErr)
}

func TestReleaseTask_ByRole(t *testing.T) {
	tests := []struct {
		name         string
		workerID     string
		wantStatus   repository.TaskStatus
		wantReviewer string
		wantSaves    int
	}{
		{"implementer interrupts the task", "worker-1", repository.TaskInterrupted, "worker-2", 1},
		{"reviewer releases only the review", "worker-2", repository.TaskInReview, "", 1},
		{"neither role changes nothing", "worker-3", repository.TaskInReview, "worker-2", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			taskRepo := &spyTaskRepo{MemoryTaskRepository: repository.NewMemoryTaskRepository()}
			require.NoError(t, taskRepo.MemoryTaskRepository.Save(&repository.TaskAssignment{
				TaskID: releaseTestTaskID, Implementer: "worker-1", Reviewer: "worker-2", Status: repository.TaskInReview,
			}))

			require.NoError(t, releaseTask(taskRepo, releaseTestTaskID, tc.workerID))

			task, err := taskRepo.Get(releaseTestTaskID)
			require.NoError(t, err)
			require.Equal(t, tc.wantStatus, task.Status)
			require.Equal(t, "worker-1", task.Implementer, "the implementer is never cleared")
			require.Equal(t, tc.wantReviewer, task.Reviewer)
			require.Equal(t, tc.wantSaves, taskRepo.saves)
		})
	}
}

// ===========================================================================
// nextWorkerID (D12)
// ===========================================================================

// Spawn and replace share one worker-ID helper: IDs from interleaved calls never collide and
// keep the worker-N sequence, also after a worker is retired (by replace or by retire).
func TestNextWorkerID_InterleavedSpawnAndReplace(t *testing.T) {
	processRepo := repository.NewMemoryProcessRepository()
	registry := process.NewProcessRegistry()
	spawn := NewSpawnProcessHandler(processRepo, registry)
	replace := NewReplaceProcessHandler(processRepo, registry)
	retire := NewRetireProcessHandler(processRepo, registry)
	ctx := context.Background()

	doSpawn := func() string {
		t.Helper()
		result, err := spawn.Handle(ctx, command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker))
		require.NoError(t, err)
		return result.Data.(*SpawnProcessResult).ProcessID
	}
	doReplace := func(id string) string {
		t.Helper()
		result, err := replace.Handle(ctx, command.NewReplaceProcessCommand(command.SourceMCPTool, id, ""))
		require.NoError(t, err)
		return result.Data.(*ReplaceProcessResult).NewProcessID
	}

	var got []string
	got = append(got, doSpawn())             // worker-1
	got = append(got, doSpawn())             // worker-2
	got = append(got, doReplace("worker-1")) // worker-3, worker-1 retired
	got = append(got, doSpawn())             // worker-4
	_, err := retire.Handle(ctx, command.NewRetireProcessCommand(command.SourceMCPTool, "worker-4", "done"))
	require.NoError(t, err)
	got = append(got, doSpawn())             // worker-5: the retired worker-4 is not reused
	got = append(got, doReplace("worker-5")) // worker-6
	got = append(got, doReplace("worker-6")) // worker-7

	require.Equal(t, []string{"worker-1", "worker-2", "worker-3", "worker-4", "worker-5", "worker-6", "worker-7"}, got)
	require.Len(t, processRepo.Workers(), 7, "every ID is a distinct worker")
}

func TestNextWorkerID_IgnoresNonNumericIDs(t *testing.T) {
	processRepo := repository.NewMemoryProcessRepository()
	require.Equal(t, "worker-1", nextWorkerID(processRepo))

	processRepo.AddProcess(&repository.Process{ID: "custom-worker", Role: repository.RoleWorker})
	processRepo.AddProcess(&repository.Process{ID: "worker-9", Role: repository.RoleWorker, Status: repository.StatusFailed})
	processRepo.AddProcess(&repository.Process{ID: repository.CoordinatorID, Role: repository.RoleCoordinator})
	require.Equal(t, "worker-10", nextWorkerID(processRepo))
}
