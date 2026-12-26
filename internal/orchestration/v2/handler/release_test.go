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

type recordingSoundService struct {
	useCases []string
}

func (s *recordingSoundService) Play(_, useCase string) {
	s.useCases = append(s.useCases, useCase)
}

// ===========================================================================
// releaseTask
// ===========================================================================

func TestReleaseTask_NothingToReleaseIsNoOp(t *testing.T) {
	taskRepo := &spyTaskRepo{MemoryTaskRepository: repository.NewMemoryTaskRepository()}

	require.NotPanics(t, func() {
		require.NoError(t, releaseTask(taskRepo, "perles-missing"), "missing task")
		require.NoError(t, releaseTask(taskRepo, ""), "empty task ID")
		require.NoError(t, releaseTask(nil, releaseTestTaskID), "nil repository")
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
		releaseTestTaskID)
	require.ErrorIs(t, err, getErr)
}

func TestReleaseTask_MarksInterruptedAndKeepsAssignment(t *testing.T) {
	taskRepo := repository.NewMemoryTaskRepository()
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: releaseTestTaskID, Implementer: "worker-1", Reviewer: "worker-2", Status: repository.TaskInReview,
	}))

	require.NoError(t, releaseTask(taskRepo, releaseTestTaskID))

	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, repository.TaskInterrupted, task.Status)
	require.Equal(t, "worker-1", task.Implementer)
	require.Equal(t, "worker-2", task.Reviewer)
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
