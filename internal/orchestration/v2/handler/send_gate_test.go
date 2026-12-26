package handler_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/fabric"
	"github.com/zjrosen/perles/internal/orchestration/fabric/domain"
	fabricrepo "github.com/zjrosen/perles/internal/orchestration/fabric/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/processor"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// perles-9g9: a message sent to a process that cannot take a turn now is queued, and starts no
// turn. These tests pin which status and source combinations start one.

// recordingDeliverer records every message delivered to a process, i.e. every turn started.
type recordingDeliverer struct {
	mu        sync.Mutex
	delivered []string
}

func (d *recordingDeliverer) Deliver(_ context.Context, processID, content string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.delivered = append(d.delivered, processID+": "+content)
	return nil
}

func (d *recordingDeliverer) deliveries() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.delivered...)
}

func TestSendToProcessHandler_StartsTurnOnlyWhenTargetCanTakeOne(t *testing.T) {
	tests := []struct {
		status    repository.ProcessStatus
		source    command.CommandSource
		startTurn bool
	}{
		{repository.StatusReady, command.SourceInternal, true},
		{repository.StatusReady, command.SourceUser, true},
		{repository.StatusWorking, command.SourceInternal, false},
		{repository.StatusWorking, command.SourceUser, false},
		{repository.StatusPaused, command.SourceInternal, false},
		// Resuming the workflow is the user's action, so even the user's own message waits for it.
		{repository.StatusPaused, command.SourceUser, false},
		{repository.StatusStopped, command.SourceInternal, false},
		{repository.StatusStopped, command.SourceMCPTool, false},
		// A message the user sends restarts a stopped process, or retries a failed one.
		{repository.StatusStopped, command.SourceUser, true},
		{repository.StatusFailed, command.SourceInternal, false},
		{repository.StatusFailed, command.SourceMCPTool, false},
		{repository.StatusFailed, command.SourceUser, true},
		{repository.StatusPending, command.SourceInternal, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.status)+"/"+string(tt.source), func(t *testing.T) {
			processRepo, queueRepo := setupProcessRepos()
			processRepo.AddProcess(&repository.Process{
				ID:     repository.CoordinatorID,
				Role:   repository.RoleCoordinator,
				Status: tt.status,
			})
			h := handler.NewSendToProcessHandler(processRepo, queueRepo)

			result, err := h.Handle(context.Background(),
				command.NewSendToProcessCommand(tt.source, repository.CoordinatorID, "notice"))
			require.NoError(t, err)
			require.True(t, result.Success)

			// Every message is queued, whatever the status.
			assert.Equal(t, 1, queueRepo.GetOrCreate(repository.CoordinatorID).Size())
			sendResult := result.Data.(*handler.SendToProcessResult)

			if tt.startTurn {
				assert.False(t, sendResult.Queued)
				require.Len(t, result.FollowUp, 1)
				deliver, ok := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
				require.True(t, ok)
				assert.Equal(t, repository.CoordinatorID, deliver.ProcessID)
				assert.Empty(t, result.Events)
				return
			}

			assert.True(t, sendResult.Queued)
			assert.Equal(t, 1, sendResult.QueueSize)
			assert.Empty(t, result.FollowUp, "a send to a %s process must not start a turn", tt.status)
			require.Len(t, result.Events, 1)
			event := result.Events[0].(events.ProcessEvent)
			assert.Equal(t, events.ProcessQueueChanged, event.Type)
			assert.Equal(t, tt.status, event.Status)
			assert.Equal(t, 1, event.QueueCount)

			// The status is not touched.
			proc, err := processRepo.Get(repository.CoordinatorID)
			require.NoError(t, err)
			assert.Equal(t, tt.status, proc.Status)
		})
	}
}

func TestDeliverProcessQueuedHandler_PausedOrWorkingTargetKeepsQueue(t *testing.T) {
	for _, status := range []repository.ProcessStatus{repository.StatusPaused, repository.StatusWorking} {
		t.Run(string(status), func(t *testing.T) {
			processRepo, queueRepo := setupProcessRepos()
			processRepo.AddProcess(&repository.Process{
				ID:     repository.CoordinatorID,
				Role:   repository.RoleCoordinator,
				Status: status,
			})
			queue := queueRepo.GetOrCreate(repository.CoordinatorID)
			require.NoError(t, queue.Enqueue("first", repository.SenderSystem))
			require.NoError(t, queue.Enqueue("second", repository.SenderUser))

			deliverer := &recordingDeliverer{}
			h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, process.NewProcessRegistry(),
				handler.WithProcessDeliverer(deliverer))

			result, err := h.Handle(context.Background(),
				command.NewDeliverProcessQueuedCommand(command.SourceInternal, repository.CoordinatorID))
			require.NoError(t, err)
			require.True(t, result.Success)

			deliverResult := result.Data.(*handler.DeliverProcessQueuedResult)
			assert.False(t, deliverResult.Delivered)
			assert.Equal(t, 2, deliverResult.QueueSize)
			assert.Empty(t, deliverer.deliveries())

			proc, err := processRepo.Get(repository.CoordinatorID)
			require.NoError(t, err)
			assert.Equal(t, status, proc.Status)

			// The queue keeps its order: nothing was dequeued and put back.
			entry, ok := queue.Dequeue()
			require.True(t, ok)
			assert.Equal(t, "first", entry.Content)
			assert.Equal(t, repository.SenderSystem, entry.Sender)
		})
	}
}

// gateStack is a running processor with the handlers a pause, send and resume go through, and a
// deliverer that records every turn started.
type gateStack struct {
	processor   *processor.CommandProcessor
	processRepo *repository.MemoryProcessRepository
	queueRepo   *repository.MemoryQueueRepository
	deliverer   *recordingDeliverer
}

func newGateStack(t *testing.T, coordinatorStatus repository.ProcessStatus) *gateStack {
	t.Helper()
	processRepo, queueRepo := setupProcessRepos()
	processRepo.AddProcess(&repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: coordinatorStatus,
	})

	deliverer := &recordingDeliverer{}
	p := processor.NewCommandProcessor(processor.WithQueueRepository(queueRepo))
	handler.RegisterCoreHandlers(p, handler.HandlerDeps{
		ProcessRepo: processRepo,
		TaskRepo:    repository.NewMemoryTaskRepository(),
		QueueRepo:   queueRepo,
		Registry:    process.NewProcessRegistry(),
		Deliverer:   deliverer,
	})
	p.RegisterHandler(command.CmdPauseProcess, handler.NewPauseProcessHandler(processRepo))
	p.RegisterHandler(command.CmdResumeProcess, handler.NewResumeProcessHandler(processRepo, queueRepo))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go p.Run(ctx)
	require.NoError(t, p.WaitForReady(ctx))

	return &gateStack{processor: p, processRepo: processRepo, queueRepo: queueRepo, deliverer: deliverer}
}

// submit runs cmd and returns once it, and every follow-up it queued, has been handled: a
// follow-up is queued before its parent's result is returned, so the barrier command submitted
// after it is handled after it.
func (s *gateStack) submit(t *testing.T, cmd command.Command) *command.CommandResult {
	t.Helper()
	result, err := s.processor.SubmitAndWait(context.Background(), cmd)
	require.NoError(t, err)
	s.barrier(t)
	return result
}

func (s *gateStack) barrier(t *testing.T) {
	t.Helper()
	// Resuming an unknown process fails without side effects.
	_, err := s.processor.SubmitAndWait(context.Background(),
		command.NewResumeProcessCommand(command.SourceInternal, "barrier"))
	require.NoError(t, err)
}

func (s *gateStack) status(t *testing.T) repository.ProcessStatus {
	t.Helper()
	proc, err := s.processRepo.Get(repository.CoordinatorID)
	require.NoError(t, err)
	return proc.Status
}

func TestPauseSendResume_DeliversQueuedMessageExactlyOnce(t *testing.T) {
	s := newGateStack(t, repository.StatusReady)

	result := s.submit(t, command.NewPauseProcessCommand(command.SourceInternal, repository.CoordinatorID, "workflow paused"))
	require.True(t, result.Success)
	require.Equal(t, repository.StatusPaused, s.status(t))

	const notice = "worker-1 was stopped with uncommitted changes"
	result = s.submit(t, command.NewSendToProcessCommand(command.SourceInternal, repository.CoordinatorID, notice))
	require.True(t, result.Success)

	assert.Empty(t, s.deliverer.deliveries(), "a paused coordinator must not start a turn")
	assert.Equal(t, repository.StatusPaused, s.status(t))
	assert.Equal(t, 1, s.queueRepo.GetOrCreate(repository.CoordinatorID).Size())

	result = s.submit(t, command.NewResumeProcessCommand(command.SourceInternal, repository.CoordinatorID))
	require.True(t, result.Success)

	assert.Equal(t, []string{repository.CoordinatorID + ": " + notice}, s.deliverer.deliveries())
	assert.Equal(t, repository.StatusWorking, s.status(t))
	assert.True(t, s.queueRepo.GetOrCreate(repository.CoordinatorID).IsEmpty())

	// The turn ends with nothing left to deliver: no second delivery.
	result = s.submit(t, command.NewProcessTurnCompleteCommand(repository.CoordinatorID, true, nil, nil))
	require.True(t, result.Success)
	assert.Len(t, s.deliverer.deliveries(), 1)
	assert.Equal(t, repository.StatusReady, s.status(t))
}

// commandSubmitter adapts the processor to the fabric broker's fire-and-forget submitter.
type commandSubmitter struct {
	t *testing.T
	p *processor.CommandProcessor
}

func (s commandSubmitter) Submit(cmd command.Command) {
	assert.NoError(s.t, s.p.Submit(cmd))
}

func TestFabricNudge_PausedCoordinator_StartsNoTurn(t *testing.T) {
	s := newGateStack(t, repository.StatusPaused)

	subs := fabricrepo.NewMemorySubscriptionRepository()
	broker := fabric.NewBroker(fabric.BrokerConfig{
		Debounce:      time.Millisecond,
		CmdSubmitter:  commandSubmitter{t: t, p: s.processor},
		Subscriptions: subs,
	})
	broker.Start()
	defer broker.Stop()

	// A worker reports in a thread that @mentions the coordinator.
	broker.HandleEvent(fabric.Event{
		Type:      fabric.EventMessagePosted,
		ChannelID: "channel-general",
		Thread: &domain.Thread{
			ID:        "msg-1",
			Type:      domain.ThreadMessage,
			CreatedBy: "worker-1",
			Mentions:  []string{repository.CoordinatorID},
		},
		Mentions: []string{repository.CoordinatorID},
	})

	queue := s.queueRepo.GetOrCreate(repository.CoordinatorID)
	require.Eventually(t, func() bool { return queue.Size() == 1 }, 5*time.Second, time.Millisecond,
		"the broker's nudge should reach the coordinator's queue")
	s.barrier(t)

	assert.Empty(t, s.deliverer.deliveries(), "a fabric nudge must not start a paused coordinator's turn")
	assert.Equal(t, repository.StatusPaused, s.status(t))

	// The nudge is delivered once the workflow resumes.
	result := s.submit(t, command.NewResumeProcessCommand(command.SourceInternal, repository.CoordinatorID))
	require.True(t, result.Success)
	deliveries := s.deliverer.deliveries()
	require.Len(t, deliveries, 1)
	assert.Contains(t, deliveries[0], "worker-1 sent a message")
}
