package session

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
	orchmock "github.com/zjrosen/perles/internal/orchestration/mock"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
)

type recordingSubmitter struct {
	mu   sync.Mutex
	cmds []command.Command
}

func (s *recordingSubmitter) Submit(cmd command.Command) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cmds = append(s.cmds, cmd)
}

func (s *recordingSubmitter) first() *command.ProcessTurnCompleteCommand {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cmds) == 0 {
		return nil
	}
	cmd, _ := s.cmds[0].(*command.ProcessTurnCompleteCommand)
	return cmd
}

// Wiring: RestoreProcessRegistry applies its options to every restored process, so a
// worker restored on a cold resume times out a silent resumed turn.
func TestRestoreProcessRegistry_AppliesTurnTimeouts(t *testing.T) {
	registry := process.NewProcessRegistry()
	sub := &recordingSubmitter{}
	sess := &ResumableSession{
		Metadata: &Metadata{SessionID: "s", CoordinatorSessionRef: "coord-ref"},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", HeadlessSessionRef: "worker-1-ref"},
		},
	}
	require.NoError(t, RestoreProcessRegistry(registry, sess, sub, pubsub.NewBroker[any](),
		process.WithTurnTimeouts(process.TurnTimeouts{Idle: 100 * time.Millisecond})))

	worker := registry.Get("worker-1")
	require.NotNil(t, worker)
	worker.Resume(orchmock.NewProcess()) // silent until cancelled
	t.Cleanup(worker.Stop)

	require.Eventually(t, func() bool { return sub.first() != nil }, 5*time.Second, 5*time.Millisecond)
	cmd := sub.first()
	require.False(t, cmd.Succeeded)
	require.ErrorIs(t, cmd.Error, process.ErrTurnIdleTimeout)
	require.Equal(t, "worker-1-ref", worker.SessionID(), "the restored session is kept for the next resume")
}

// D14/D20: the events the handler reports for a timed-out implementer leave the session's
// metadata with the worker idle and holding no task.
func TestHandleProcessEvent_TimedOutWorkerRecordedIdleWithoutTask(t *testing.T) {
	sess, sessionDir := newWorkerSession(t)
	sess.handleProcessEvent(statusChange(events.ProcessPhaseImplementing, "perles-abc.1"))
	implementing := events.ProcessPhaseImplementing

	processRepo := repository.NewMemoryProcessRepository()
	taskRepo := repository.NewMemoryTaskRepository()
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: &implementing, TaskID: "perles-abc.1", HasCompletedTurn: true,
	})
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: "perles-abc.1", Implementer: "worker-1", Status: repository.TaskImplementing,
	}))
	h := handler.NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		handler.WithTurnCompleteTaskRepository(taskRepo))
	result, err := h.Handle(context.Background(), command.NewProcessTurnCompleteCommand("worker-1", false, nil,
		fmt.Errorf("%w for 15m0s (orchestration.turn_idle_timeout)", process.ErrTurnIdleTimeout)))
	require.NoError(t, err)

	for _, ev := range result.Events {
		sess.handleProcessEvent(ev.(events.ProcessEvent))
	}
	require.Equal(t, "idle", sess.workers[0].FinalPhase)
	require.Empty(t, sess.workers[0].TaskID)

	require.NoError(t, sess.Close(StatusCompleted))
	meta, err := Load(sessionDir)
	require.NoError(t, err)
	require.Equal(t, "idle", meta.Workers[0].FinalPhase)
	require.Empty(t, meta.Workers[0].TaskID)
}
