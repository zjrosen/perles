package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/session"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// ===========================================================================
// assign_task rejects an active assignment (D20)
// ===========================================================================

const activeTestTaskID = "perles-abc1.2"

// newActiveTestBD returns a bd executor that knows activeTestTaskID and accepts writes.
func newActiveTestBD(t *testing.T) *mocks.MockTaskExecutor {
	t.Helper()
	bd := mocks.NewMockTaskExecutor(t)
	bd.EXPECT().ShowIssue(mock.Anything).
		Return(&taskpkg.Issue{ID: activeTestTaskID, Status: taskpkg.StatusOpen}, nil).Maybe()
	bd.EXPECT().UpdateStatus(mock.Anything, mock.Anything).Return(nil).Maybe()
	bd.EXPECT().AddComment(mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	return bd
}

// assignActiveTestTask runs assign_task for activeTestTaskID on workerID.
func assignActiveTestTask(t *testing.T, processRepo repository.ProcessRepository, taskRepo repository.TaskRepository,
	workerID string) error {
	t.Helper()
	h := NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(newActiveTestBD(t)),
		WithQueueRepository(repository.NewMemoryQueueRepository(0)))
	_, err := h.Handle(context.Background(),
		command.NewAssignTaskCommand(command.SourceMCPTool, workerID, activeTestTaskID, "Implement it", ""))
	return err
}

// requireAssignedTo asserts that the entry and workerID both hold activeTestTaskID as a fresh
// implementation (the old entry was overwritten).
func requireAssignedTo(t *testing.T, processRepo repository.ProcessRepository, taskRepo repository.TaskRepository,
	workerID string) {
	t.Helper()
	task, err := taskRepo.Get(activeTestTaskID)
	require.NoError(t, err)
	require.Equal(t, workerID, task.Implementer)
	require.Empty(t, task.Reviewer)
	require.Equal(t, repository.TaskImplementing, task.Status)
	worker, err := processRepo.Get(workerID)
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseImplementing, *worker.Phase)
	require.Equal(t, activeTestTaskID, worker.TaskID)
}

// setupActiveAssignment adds a coordinator, worker-3 holding activeTestTaskID in implPhase
// with an entry in taskStatus, and an idle, ready worker-1 to assign it to.
func setupActiveAssignment(t *testing.T, implPhase events.ProcessPhase, taskStatus repository.TaskStatus) (
	*repository.MemoryProcessRepository, *repository.MemoryTaskRepository) {
	t.Helper()
	processRepo := repository.NewMemoryProcessRepository()
	taskRepo := repository.NewMemoryTaskRepository()
	processRepo.AddProcess(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady,
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-3", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(implPhase), TaskID: activeTestTaskID, HasCompletedTurn: true,
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady,
		Phase: phasePtr(events.ProcessPhaseIdle), HasCompletedTurn: true,
	})
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: activeTestTaskID, Implementer: "worker-3", Status: taskStatus,
	}))
	return processRepo, taskRepo
}

// D20: assign_task used to check only the worker, then overwrite the task's entry, taking the
// task from a live implementer. Every status the implementer can hold the task in is active.
func TestAssignTask_RejectsActiveAssignment(t *testing.T) {
	cases := []struct {
		name   string
		phase  events.ProcessPhase
		status repository.TaskStatus
	}{
		{"implementing", events.ProcessPhaseImplementing, repository.TaskImplementing},
		{"in review", events.ProcessPhaseAwaitingReview, repository.TaskInReview},
		{"approved", events.ProcessPhaseAwaitingReview, repository.TaskApproved},
		{"denied", events.ProcessPhaseAddressingFeedback, repository.TaskDenied},
		{"addressing feedback", events.ProcessPhaseAddressingFeedback, repository.TaskImplementing},
		{"committing", events.ProcessPhaseCommitting, repository.TaskCommitting},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			processRepo, taskRepo := setupActiveAssignment(t, tc.phase, tc.status)

			err := assignActiveTestTask(t, processRepo, taskRepo, "worker-1")
			require.ErrorIs(t, err, types.ErrTaskAlreadyAssigned)
			require.EqualError(t, err, "task is already assigned to worker-3")

			// Nothing changed: the entry, the implementer and the target worker are untouched.
			task, err := taskRepo.Get(activeTestTaskID)
			require.NoError(t, err)
			require.Equal(t, "worker-3", task.Implementer)
			require.Equal(t, tc.status, task.Status)
			implementer, err := processRepo.Get("worker-3")
			require.NoError(t, err)
			require.Equal(t, tc.phase, *implementer.Phase)
			require.Equal(t, activeTestTaskID, implementer.TaskID)
			target, err := processRepo.Get("worker-1")
			require.NoError(t, err)
			require.Equal(t, events.ProcessPhaseIdle, *target.Phase)
			require.Empty(t, target.TaskID)
		})
	}
}

// The task guard runs after the worker checks, so a busy worker still gets its own error.
func TestAssignTask_WorkerChecksPrecedeActiveAssignment(t *testing.T) {
	processRepo, taskRepo := setupActiveAssignment(t, events.ProcessPhaseImplementing, repository.TaskImplementing)
	worker, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	worker.Status = repository.StatusWorking
	require.NoError(t, processRepo.Save(worker))

	err = assignActiveTestTask(t, processRepo, taskRepo, "worker-1")
	require.ErrorIs(t, err, types.ErrProcessNotReady)
}

// failingGetProcessRepo fails Get for one process.
type failingGetProcessRepo struct {
	*repository.MemoryProcessRepository
	failID string
	err    error
}

func (r *failingGetProcessRepo) Get(id string) (*repository.Process, error) {
	if id == r.failID {
		return nil, r.err
	}
	return r.MemoryProcessRepository.Get(id)
}

func TestAssignTask_ActiveAssignmentLookupErrors(t *testing.T) {
	lookupErr := errors.New("store down")

	t.Run("task", func(t *testing.T) {
		processRepo, memTaskRepo := setupActiveAssignment(t, events.ProcessPhaseImplementing, repository.TaskImplementing)
		err := assignActiveTestTask(t, processRepo, &failingGetTaskRepo{MemoryTaskRepository: memTaskRepo, err: lookupErr}, "worker-1")
		require.ErrorIs(t, err, lookupErr)
	})
	t.Run("implementer", func(t *testing.T) {
		memProcessRepo, taskRepo := setupActiveAssignment(t, events.ProcessPhaseImplementing, repository.TaskImplementing)
		processRepo := &failingGetProcessRepo{MemoryProcessRepository: memProcessRepo, failID: "worker-3", err: lookupErr}
		err := assignActiveTestTask(t, processRepo, taskRepo, "worker-1")
		require.ErrorIs(t, err, lookupErr)
	})
}

// D20: every release path frees the task, so assign_task can give it to another worker. Each
// subtest first checks that the assignment is active (so the release is what makes the
// difference), then releases it and assigns the task to worker-1.
func TestAssignTask_AllowsAfterRelease(t *testing.T) {
	ctx := context.Background()
	release := map[string]func(t *testing.T, processRepo *repository.MemoryProcessRepository,
		taskRepo *repository.MemoryTaskRepository) (repository.ProcessRepository, repository.TaskRepository){
		"replace": func(t *testing.T, processRepo *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) (repository.ProcessRepository, repository.TaskRepository) {
			h := NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(), WithReplaceTaskRepository(taskRepo))
			_, err := h.Handle(ctx, command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-3", "stuck"))
			require.NoError(t, err)
			return processRepo, taskRepo
		},
		"context-exceeded": func(t *testing.T, processRepo *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) (repository.ProcessRepository, repository.TaskRepository) {
			h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
				WithTurnCompleteTaskRepository(taskRepo))
			_, err := h.Handle(ctx, command.NewProcessTurnCompleteCommand("worker-3", false, nil, &process.ContextExceededError{}))
			require.NoError(t, err)
			return processRepo, taskRepo
		},
		"mark failed": func(t *testing.T, processRepo *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) (repository.ProcessRepository, repository.TaskRepository) {
			h := NewMarkTaskFailedHandler(newActiveTestBD(t), processRepo, taskRepo)
			_, err := h.Handle(ctx, command.NewMarkTaskFailedCommand(command.SourceMCPTool, activeTestTaskID, "blocked"))
			require.NoError(t, err)
			return processRepo, taskRepo
		},
		"stop": func(t *testing.T, processRepo *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) (repository.ProcessRepository, repository.TaskRepository) {
			h := NewStopWorkerHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0), nil)
			_, err := h.Handle(ctx, command.NewStopProcessCommand(command.SourceMCPTool, "worker-3", false, "stuck"))
			require.NoError(t, err)
			return processRepo, taskRepo
		},
		"retire": func(t *testing.T, processRepo *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) (repository.ProcessRepository, repository.TaskRepository) {
			h := NewRetireProcessHandler(processRepo, nil)
			_, err := h.Handle(ctx, command.NewRetireProcessCommand(command.SourceMCPTool, "worker-3", "done"))
			require.NoError(t, err)
			return processRepo, taskRepo
		},
		// D10 after a cold resume: workers come back Idle with no task. The task entry is kept
		// here, although a real restart loses it, so the guard sees the stale entry and has to
		// tell it apart from an active one.
		"restore": func(t *testing.T, processRepo *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) (repository.ProcessRepository, repository.TaskRepository) {
			restored := repository.NewMemoryProcessRepository()
			_, err := session.RestoreProcessRepository(restored, resumableSessionOf(t, processRepo))
			require.NoError(t, err)
			worker, err := restored.Get("worker-3")
			require.NoError(t, err)
			require.Equal(t, events.ProcessPhaseIdle, *worker.Phase)
			require.Empty(t, worker.TaskID)
			return restored, taskRepo
		},
	}

	for name, releaseFn := range release {
		t.Run(name, func(t *testing.T) {
			processRepo, taskRepo := setupActiveAssignment(t, events.ProcessPhaseImplementing, repository.TaskImplementing)
			require.ErrorIs(t, assignActiveTestTask(t, processRepo, taskRepo, "worker-1"), types.ErrTaskAlreadyAssigned)

			afterProcessRepo, afterTaskRepo := releaseFn(t, processRepo, taskRepo)

			require.NoError(t, assignActiveTestTask(t, afterProcessRepo, afterTaskRepo, "worker-1"))
			requireAssignedTo(t, afterProcessRepo, afterTaskRepo, "worker-1")
		})
	}

	// D10 as it really happens: the restart loses the TaskRepo, and the restored implementer
	// can take its own task again.
	t.Run("restore, same worker", func(t *testing.T) {
		processRepo, _ := setupActiveAssignment(t, events.ProcessPhaseImplementing, repository.TaskImplementing)
		restored := repository.NewMemoryProcessRepository()
		_, err := session.RestoreProcessRepository(restored, resumableSessionOf(t, processRepo))
		require.NoError(t, err)
		taskRepo := repository.NewMemoryTaskRepository()

		require.NoError(t, assignActiveTestTask(t, restored, taskRepo, "worker-3"))
		requireAssignedTo(t, restored, taskRepo, "worker-3")
	})
}

// resumableSessionOf snapshots the workers in processRepo into a ResumableSession, the way
// metadata.json records them (final_phase and task_id), for session.RestoreProcessRepository.
func resumableSessionOf(t *testing.T, processRepo repository.ProcessRepository) *session.ResumableSession {
	t.Helper()
	rs := &session.ResumableSession{Metadata: &session.Metadata{}}
	for _, proc := range processRepo.List() {
		if proc.Role != repository.RoleWorker {
			continue
		}
		w := session.WorkerMetadata{ID: proc.ID, TaskID: proc.TaskID, RetiredAt: proc.RetiredAt}
		if proc.Phase != nil {
			w.FinalPhase = string(*proc.Phase)
		}
		if proc.Status == repository.StatusRetired {
			rs.RetiredWorkers = append(rs.RetiredWorkers, w)
		} else {
			rs.ActiveWorkers = append(rs.ActiveWorkers, w)
		}
	}
	return rs
}

// An entry whose implementer no longer holds the task is stale, and assign_task overwrites it
// as before D20.
func TestAssignTask_OverwritesStaleEntry(t *testing.T) {
	cases := map[string]func(t *testing.T, processRepo *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository){
		"implementer gone": func(t *testing.T, _ *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) {
			task, err := taskRepo.Get(activeTestTaskID)
			require.NoError(t, err)
			task.Implementer = "worker-9" // never existed in this repository
		},
		"implementer holds another task": func(t *testing.T, processRepo *repository.MemoryProcessRepository, _ *repository.MemoryTaskRepository) {
			worker, err := processRepo.Get("worker-3")
			require.NoError(t, err)
			worker.TaskID = "perles-other.1"
			require.NoError(t, processRepo.Save(worker))
		},
		"implementer idle": func(t *testing.T, processRepo *repository.MemoryProcessRepository, _ *repository.MemoryTaskRepository) {
			worker, err := processRepo.Get("worker-3")
			require.NoError(t, err)
			worker.Phase = phasePtr(events.ProcessPhaseIdle)
			worker.TaskID = ""
			require.NoError(t, processRepo.Save(worker))
		},
		"implementer failed": func(t *testing.T, processRepo *repository.MemoryProcessRepository, _ *repository.MemoryTaskRepository) {
			worker, err := processRepo.Get("worker-3")
			require.NoError(t, err)
			worker.Status = repository.StatusFailed
			require.NoError(t, processRepo.Save(worker))
		},
		"no implementer": func(t *testing.T, _ *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) {
			task, err := taskRepo.Get(activeTestTaskID)
			require.NoError(t, err)
			task.Implementer = ""
		},
		"interrupted": func(t *testing.T, _ *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) {
			task, err := taskRepo.Get(activeTestTaskID)
			require.NoError(t, err)
			task.Status = repository.TaskInterrupted
		},
		"completed": func(t *testing.T, _ *repository.MemoryProcessRepository, taskRepo *repository.MemoryTaskRepository) {
			task, err := taskRepo.Get(activeTestTaskID)
			require.NoError(t, err)
			task.Status = repository.TaskCompleted
		},
	}
	for name, makeStale := range cases {
		t.Run(name, func(t *testing.T) {
			processRepo, taskRepo := setupActiveAssignment(t, events.ProcessPhaseImplementing, repository.TaskImplementing)
			makeStale(t, processRepo, taskRepo)

			require.NoError(t, assignActiveTestTask(t, processRepo, taskRepo, "worker-1"))
			requireAssignedTo(t, processRepo, taskRepo, "worker-1")
		})
	}
}
