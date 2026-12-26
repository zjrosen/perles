package handler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/processor"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// recordingHandler records the commands routed to it.
type recordingHandler struct {
	mu   sync.Mutex
	cmds []command.Command
}

func (h *recordingHandler) Handle(_ context.Context, cmd command.Command) (*command.CommandResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cmds = append(h.cmds, cmd)
	return SuccessResult(nil), nil
}

func (h *recordingHandler) recorded() []command.Command {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]command.Command(nil), h.cmds...)
}

// When assign_task's backstop releases a review and a later step fails, the release still
// stands, so the reviewer's event is published and the coordinator's notice is sent; the
// task prompt's delivery, which belongs to the failed assignment, is not (perles-gp5).
func TestAssignTask_LaterFailureStillReportsReleasedReview(t *testing.T) {
	for name, tc := range map[string]struct {
		bdErr     error
		queueSize int
		wantErr   string
	}{
		"bd update fails": {bdErr: errors.New("bd is down"), wantErr: "failed to update BD task status: bd is down"},
		"enqueue fails":   {queueSize: 1, wantErr: "failed to queue task prompt: message queue is full"},
	} {
		t.Run(name, func(t *testing.T) {
			processRepo, taskRepo := setupReviewInProgress(t)
			// worker-1's generic failed turn left it Failed, so its entry (still naming the
			// reviewer) is overwritten and the backstop releases the review.
			implementer, err := processRepo.Get("worker-1")
			require.NoError(t, err)
			implementer.Status = repository.StatusFailed
			require.NoError(t, processRepo.Save(implementer))
			processRepo.AddProcess(&repository.Process{
				ID: "worker-8", Role: repository.RoleWorker, Status: repository.StatusReady, HasCompletedTurn: true,
			})

			bdExecutor := mocks.NewMockTaskExecutor(t)
			bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
				Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusOpen}, nil)
			bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, mock.Anything).Return(tc.bdErr)
			queueRepo := repository.NewMemoryQueueRepository(tc.queueSize)
			if tc.queueSize > 0 {
				require.NoError(t, queueRepo.GetOrCreate("worker-8").Enqueue("earlier", repository.SenderCoordinator))
			}

			eventBus := pubsub.NewBroker[any]()
			defer eventBus.Close()
			p := processor.NewCommandProcessor(processor.WithEventBus(eventBus))
			p.RegisterHandler(command.CmdAssignTask, NewAssignTaskHandler(processRepo, taskRepo,
				WithBDExecutor(bdExecutor), WithQueueRepository(queueRepo)))
			sends, deliveries := &recordingHandler{}, &recordingHandler{}
			p.RegisterHandler(command.CmdSendToProcess, sends)
			p.RegisterHandler(command.CmdDeliverProcessQueued, deliveries)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go p.Run(ctx)
			require.NoError(t, p.WaitForReady(ctx))
			published := eventBus.Subscribe(ctx)

			result, err := p.SubmitAndWait(context.Background(),
				command.NewAssignTaskCommand(command.SourceMCPTool, "worker-8", releaseTestTaskID, "Implement it", ""))
			require.NoError(t, err)
			require.False(t, result.Success)
			require.EqualError(t, result.Error, tc.wantErr)

			// The review was released.
			reviewer, err := processRepo.Get("worker-2")
			require.NoError(t, err)
			require.Equal(t, events.ProcessPhaseIdle, *reviewer.Phase)
			require.Empty(t, reviewer.TaskID)

			// Its event is published.
			var reviewerEvent *events.ProcessEvent
			for reviewerEvent == nil {
				select {
				case ev := <-published:
					if pe, ok := ev.Payload.(events.ProcessEvent); ok && pe.ProcessID == "worker-2" {
						reviewerEvent = &pe
					}
				case <-time.After(time.Second):
					require.FailNow(t, "the released reviewer's event was not published")
				}
			}
			require.Equal(t, events.ProcessStatusChange, reviewerEvent.Type)
			require.Equal(t, events.ProcessPhaseIdle, *reviewerEvent.Phase)

			// A barrier submitted now runs after any follow-up the failed assign_task queued.
			_, err = p.SubmitAndWait(context.Background(),
				command.NewDeliverProcessQueuedCommand(command.SourceInternal, "barrier"))
			require.NoError(t, err)

			// The coordinator is told, and the failed assignment's prompt is not delivered.
			var notices []*command.SendToProcessCommand
			for _, cmd := range sends.recorded() {
				send := cmd.(*command.SendToProcessCommand)
				require.Equal(t, repository.CoordinatorID, send.ProcessID)
				notices = append(notices, send)
			}
			require.Len(t, notices, 1, "the coordinator is not told the review was cancelled")
			require.Contains(t, notices[0].Content, "Review of task "+releaseTestTaskID+" by worker-2 was cancelled")
			// It says the reassignment failed, not that the task was reassigned, and names no tool.
			require.Contains(t, notices[0].Content, "because its implementer worker-1 was released, and "+
				"reassigning the task to worker-8 failed: "+tc.wantErr+". worker-2 is idle again")
			require.NotContains(t, notices[0].Content, "was reassigned")
			require.NotRegexp(t, `[a-z]+_[a-z_]+`, notices[0].Content, "the notice names a tool")
			deliveries.mu.Lock()
			defer deliveries.mu.Unlock()
			require.Len(t, deliveries.cmds, 1, "only the barrier is delivered")
			require.Equal(t, "barrier", deliveries.cmds[0].(*command.DeliverProcessQueuedCommand).ProcessID)
		})
	}
}

// With no review to release, a failed assign_task returns only its rollback's event for the
// worker, with no follow-up (perles-cug).
func TestAssignTask_LaterFailureWithNothingReleased(t *testing.T) {
	processRepo := repository.NewMemoryProcessRepository()
	processRepo.AddProcess(&repository.Process{
		ID: "worker-8", Role: repository.RoleWorker, Status: repository.StatusReady, HasCompletedTurn: true,
	})
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
		Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusOpen}, nil)
	bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, mock.Anything).Return(errors.New("bd is down"))

	result, err := NewAssignTaskHandler(processRepo, repository.NewMemoryTaskRepository(),
		WithBDExecutor(bdExecutor), WithQueueRepository(repository.NewMemoryQueueRepository(0))).Handle(
		context.Background(),
		command.NewAssignTaskCommand(command.SourceMCPTool, "worker-8", releaseTestTaskID, "Implement it", ""))
	require.EqualError(t, err, "failed to update BD task status: bd is down")
	require.NotNil(t, result)
	require.False(t, result.FollowUpOnError)
	require.Empty(t, result.FollowUp)
	require.Len(t, result.Events, 1)
	ev := result.Events[0].(events.ProcessEvent)
	require.Equal(t, "worker-8", ev.ProcessID)
	require.Nil(t, ev.Phase, "a never-assigned worker's nil phase is restored")
	require.Empty(t, ev.TaskID)
}
