package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// failOnceTaskRepo fails its first Save with saveErr, then behaves normally.
type failOnceTaskRepo struct {
	*repository.MemoryTaskRepository
	saveErr error
}

func (r *failOnceTaskRepo) Save(task *repository.TaskAssignment) error {
	if err := r.saveErr; err != nil {
		r.saveErr = nil
		return err
	}
	return r.MemoryTaskRepository.Save(task)
}

// failOnceProcessRepo fails its first Save with saveErr, then behaves normally.
type failOnceProcessRepo struct {
	*repository.MemoryProcessRepository
	saveErr error
}

func (r *failOnceProcessRepo) Save(proc *repository.Process) error {
	if err := r.saveErr; err != nil {
		r.saveErr = nil
		return err
	}
	return r.MemoryProcessRepository.Save(proc)
}

// A step of assign_task that fails after the task and worker were changed rolls the change
// back: the worker is Idle with no task, the task entry is as it was (or absent), bd's status
// is reset when bd had already marked the task in_progress, the rollback's event is returned,
// and the task can be assigned again, to the same worker or another (perles-cug).
func TestAssignTask_LaterFailureRollsBack(t *testing.T) {
	staleEntry := &repository.TaskAssignment{
		TaskID: releaseTestTaskID, Implementer: "worker-old", Status: repository.TaskInterrupted,
		StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), ThreadID: "thread-old",
	}
	for name, tc := range map[string]struct {
		taskSaveErr, procSaveErr, bdErr error
		queueFull                       bool
		wantErr                         string
		wantBDReset                     bool
	}{
		"task save fails":    {taskSaveErr: errors.New("disk full"), wantErr: "failed to save task assignment: disk full"},
		"process save fails": {procSaveErr: errors.New("disk full"), wantErr: "failed to save process: disk full"},
		"bd update fails":    {bdErr: errors.New("bd is down"), wantErr: "failed to update BD task status: bd is down"},
		"enqueue fails":      {queueFull: true, wantErr: "failed to queue task prompt: message queue is full", wantBDReset: true},
	} {
		for _, existing := range []*repository.TaskAssignment{nil, staleEntry} {
			for _, retryWorker := range []string{"worker-1", "worker-2"} {
				label := name + "/no entry/retry " + retryWorker
				if existing != nil {
					label = name + "/overwritten entry/retry " + retryWorker
				}
				t.Run(label, func(t *testing.T) {
					memProcs := repository.NewMemoryProcessRepository()
					for _, id := range []string{"worker-1", "worker-2"} {
						memProcs.AddProcess(&repository.Process{
							ID: id, Role: repository.RoleWorker, Status: repository.StatusReady,
							Phase: phasePtr(events.ProcessPhaseIdle), HasCompletedTurn: true,
						})
					}
					memTasks := repository.NewMemoryTaskRepository()
					if existing != nil {
						entry := *existing
						require.NoError(t, memTasks.Save(&entry))
					}
					processRepo := &failOnceProcessRepo{MemoryProcessRepository: memProcs, saveErr: tc.procSaveErr}
					taskRepo := &failOnceTaskRepo{MemoryTaskRepository: memTasks, saveErr: tc.taskSaveErr}

					bdExecutor := mocks.NewMockTaskExecutor(t)
					bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
						Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusOpen}, nil)
					if tc.taskSaveErr == nil && tc.procSaveErr == nil {
						bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, taskpkg.StatusInProgress).Return(tc.bdErr).Once()
					}
					if tc.wantBDReset {
						bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, taskpkg.StatusOpen).Return(nil).Once()
					}
					queueRepo := repository.NewMemoryQueueRepository(1)
					if tc.queueFull {
						require.NoError(t, queueRepo.GetOrCreate("worker-1").Enqueue("earlier", repository.SenderCoordinator))
					}
					h := NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(bdExecutor), WithQueueRepository(queueRepo))

					result, err := h.Handle(context.Background(),
						command.NewAssignTaskCommand(command.SourceMCPTool, "worker-1", releaseTestTaskID, "Implement it", "thread-new"))
					require.EqualError(t, err, tc.wantErr)

					// The worker is Idle with no task.
					worker, err := memProcs.Get("worker-1")
					require.NoError(t, err)
					require.Equal(t, events.ProcessPhaseIdle, *worker.Phase)
					require.Empty(t, worker.TaskID)
					require.Equal(t, repository.StatusReady, worker.Status)

					// The task entry is as it was before.
					got, err := memTasks.Get(releaseTestTaskID)
					if existing == nil {
						require.ErrorIs(t, err, repository.ErrTaskNotFound)
					} else {
						require.NoError(t, err)
						require.Equal(t, existing, got)
					}

					// The rollback's event says the worker is still idle.
					require.NotNil(t, result)
					require.False(t, result.FollowUpOnError, "no follow-up runs when nothing was released")
					require.Empty(t, result.FollowUp)
					require.Len(t, result.Events, 1)
					ev, ok := result.Events[0].(events.ProcessEvent)
					require.True(t, ok)
					require.Equal(t, events.ProcessStatusChange, ev.Type)
					require.Equal(t, "worker-1", ev.ProcessID)
					require.Equal(t, repository.StatusReady, ev.Status)
					require.Equal(t, events.ProcessPhaseIdle, *ev.Phase)
					require.Empty(t, ev.TaskID)

					// A retry succeeds.
					if tc.queueFull {
						_, ok := queueRepo.GetOrCreate("worker-1").Dequeue()
						require.True(t, ok)
					}
					bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, taskpkg.StatusInProgress).Return(nil).Once()
					result, err = h.Handle(context.Background(),
						command.NewAssignTaskCommand(command.SourceMCPTool, retryWorker, releaseTestTaskID, "Implement it", "thread-new"))
					require.NoError(t, err)
					require.True(t, result.Success)
					retried, err := memProcs.Get(retryWorker)
					require.NoError(t, err)
					require.Equal(t, events.ProcessPhaseImplementing, *retried.Phase)
					require.Equal(t, releaseTestTaskID, retried.TaskID)
					entry, err := memTasks.Get(releaseTestTaskID)
					require.NoError(t, err)
					require.Equal(t, retryWorker, entry.Implementer)
					require.Equal(t, repository.TaskImplementing, entry.Status)
				})
			}
		}
	}
}

// A rollback step that fails is reported with the original error, and the remaining steps
// still run.
func TestAssignTask_RollbackFailureIsReported(t *testing.T) {
	memProcs := repository.NewMemoryProcessRepository()
	memProcs.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady,
		Phase: phasePtr(events.ProcessPhaseIdle), HasCompletedTurn: true,
	})
	memTasks := repository.NewMemoryTaskRepository()
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
		Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusBlocked}, nil)
	bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, taskpkg.StatusInProgress).Return(nil).Once()
	bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, taskpkg.StatusBlocked).Return(errors.New("bd is down")).Once()
	queueRepo := repository.NewMemoryQueueRepository(1)
	require.NoError(t, queueRepo.GetOrCreate("worker-1").Enqueue("earlier", repository.SenderCoordinator))

	_, err := NewAssignTaskHandler(memProcs, memTasks, WithBDExecutor(bdExecutor), WithQueueRepository(queueRepo)).Handle(
		context.Background(),
		command.NewAssignTaskCommand(command.SourceMCPTool, "worker-1", releaseTestTaskID, "Implement it", ""))
	require.ErrorIs(t, err, repository.ErrQueueFull)
	require.EqualError(t, err, "failed to queue task prompt: message queue is full "+
		"(rollback failed: reset BD task status to blocked: bd is down)")

	worker, err := memProcs.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseIdle, *worker.Phase)
	require.Empty(t, worker.TaskID)
	_, err = memTasks.Get(releaseTestTaskID)
	require.ErrorIs(t, err, repository.ErrTaskNotFound)
}

// When bd already had the task in_progress (a reassignment), the rollback leaves bd alone.
func TestAssignTask_RollbackKeepsInProgressBDStatus(t *testing.T) {
	memProcs := repository.NewMemoryProcessRepository()
	memProcs.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady,
		Phase: phasePtr(events.ProcessPhaseIdle), HasCompletedTurn: true,
	})
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
		Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusInProgress}, nil)
	bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, taskpkg.StatusInProgress).Return(nil).Once()
	queueRepo := repository.NewMemoryQueueRepository(1)
	require.NoError(t, queueRepo.GetOrCreate("worker-1").Enqueue("earlier", repository.SenderCoordinator))

	_, err := NewAssignTaskHandler(memProcs, repository.NewMemoryTaskRepository(),
		WithBDExecutor(bdExecutor), WithQueueRepository(queueRepo)).Handle(
		context.Background(),
		command.NewAssignTaskCommand(command.SourceMCPTool, "worker-1", releaseTestTaskID, "Implement it", ""))
	require.EqualError(t, err, "failed to queue task prompt: message queue is full")
}
