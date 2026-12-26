package handler_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/metrics"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt/roles"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/workflow"
)

// ===========================================================================
// Test Helpers
// ===========================================================================

func setupProcessRepos() (*repository.MemoryProcessRepository, *repository.MemoryQueueRepository) {
	return repository.NewMemoryProcessRepository(), repository.NewMemoryQueueRepository(1000)
}

// mockProcessSpawner is a test implementation of ProcessSpawner.
type mockProcessSpawner struct {
	spawnCalls []spawnCall
	spawnErr   error
}

type spawnCall struct {
	ID                    string
	Role                  repository.ProcessRole
	AgentType             roles.AgentType
	InitialPromptOverride string
}

func (m *mockProcessSpawner) SpawnProcess(ctx context.Context, id string, role repository.ProcessRole, opts handler.SpawnOptions) (*process.Process, error) {
	m.spawnCalls = append(m.spawnCalls, spawnCall{ID: id, Role: role, AgentType: opts.AgentType, InitialPromptOverride: opts.InitialPromptOverride})
	if m.spawnErr != nil {
		return nil, m.spawnErr
	}
	// Return a mock process - in real usage this would be a real process
	return nil, nil
}

// ===========================================================================
// SendToProcessHandler Tests
// ===========================================================================

func TestSendToProcessHandler_SendToCoordinatorWhileWorking_QueuesMessage(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	// Create coordinator in Working status
	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(coord)

	h := handler.NewSendToProcessHandler(processRepo, queueRepo)

	cmd := command.NewSendToProcessCommand(command.SourceUser, repository.CoordinatorID, "test message")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify message was queued
	queue := queueRepo.GetOrCreate(repository.CoordinatorID)
	assert.Equal(t, 1, queue.Size())

	// Verify result indicates queued
	sendResult := result.Data.(*handler.SendToProcessResult)
	assert.True(t, sendResult.Queued)
	assert.Equal(t, 1, sendResult.QueueSize)

	// Verify ProcessQueueChanged event was emitted
	require.Len(t, result.Events, 1)
	event := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.ProcessQueueChanged, event.Type)
	assert.Equal(t, repository.CoordinatorID, event.ProcessID)
	assert.Equal(t, events.RoleCoordinator, event.Role)
}

func TestSendToProcessHandler_SendToCoordinatorWhileReady_TriggersDelivery(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	// Create coordinator in Ready status
	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewSendToProcessHandler(processRepo, queueRepo)

	cmd := command.NewSendToProcessCommand(command.SourceUser, repository.CoordinatorID, "test message")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify result indicates not queued (will be delivered)
	sendResult := result.Data.(*handler.SendToProcessResult)
	assert.False(t, sendResult.Queued)

	// Verify follow-up command to deliver
	require.Len(t, result.FollowUp, 1)
	followUp := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	assert.Equal(t, repository.CoordinatorID, followUp.ProcessID)
}

func TestSendToProcessHandler_SendToWorkerWhileWorking_QueuesMessage(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	// Create worker in Working status
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewSendToProcessHandler(processRepo, queueRepo)

	cmd := command.NewSendToProcessCommand(command.SourceMCPTool, "worker-1", "task instructions")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify message was queued
	queue := queueRepo.GetOrCreate("worker-1")
	assert.Equal(t, 1, queue.Size())

	// Verify event has correct role
	event := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.RoleWorker, event.Role)
}

func TestSendToProcessHandler_SendToWorkerWhileReady_TriggersDelivery(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	// Create worker in Ready status
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	h := handler.NewSendToProcessHandler(processRepo, queueRepo)

	cmd := command.NewSendToProcessCommand(command.SourceMCPTool, "worker-1", "task instructions")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)
	require.Len(t, result.FollowUp, 1)

	followUp := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	assert.Equal(t, "worker-1", followUp.ProcessID)
}

func TestSendToProcessHandler_SendToUnknownProcess_ReturnsError(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	h := handler.NewSendToProcessHandler(processRepo, queueRepo)

	cmd := command.NewSendToProcessCommand(command.SourceUser, "unknown-process", "message")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrProcessNotFound)
}

func TestSendToProcessHandler_SendToRetiredProcess_ReturnsError(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	// Create retired worker
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusRetired,
	}
	processRepo.AddProcess(worker)

	h := handler.NewSendToProcessHandler(processRepo, queueRepo)

	cmd := command.NewSendToProcessCommand(command.SourceMCPTool, "worker-1", "message")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrProcessRetired)
}

// ===========================================================================
// DeliverProcessQueuedHandler Tests
// ===========================================================================

func TestDeliverProcessQueuedHandler_DeliverToCoordinator_DequeuesAndResumes(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()

	// Create coordinator in Ready status
	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	// Queue a message
	queue := queueRepo.GetOrCreate(repository.CoordinatorID)
	_ = queue.Enqueue("queued message", repository.SenderUser)

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry)

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, repository.CoordinatorID)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify queue was drained
	assert.True(t, queue.IsEmpty())

	// Verify status updated to Working
	updatedCoord, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, repository.StatusWorking, updatedCoord.Status)

	// Verify result
	deliverResult := result.Data.(*handler.DeliverProcessQueuedResult)
	assert.True(t, deliverResult.Delivered)
	assert.Equal(t, "queued message", deliverResult.Content)
}

func TestDeliverProcessQueuedHandler_DeliverToWorker_DequeuesAndResumes(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()

	// Create worker in Ready status
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
		TaskID: "task-123",
	}
	processRepo.AddProcess(worker)

	// Queue a message
	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("worker instructions", repository.SenderUser)

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry)

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify status updated
	updatedWorker, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusWorking, updatedWorker.Status)
}

func TestDeliverProcessQueuedHandler_UpdatesStatusToWorking(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("message", repository.SenderUser)

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry)

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusWorking, updated.Status)
}

func TestDeliverProcessQueuedHandler_EmitsProcessWorkingEvent(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("message", repository.SenderUser)

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry)

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Find ProcessWorking event
	var foundWorking bool
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessWorking {
			foundWorking = true
			assert.Equal(t, "worker-1", pe.ProcessID)
			assert.Equal(t, events.RoleWorker, pe.Role)
		}
	}
	assert.True(t, foundWorking, "ProcessWorking event not found")
}

func TestDeliverProcessQueuedHandler_EmitsProcessIncomingEvent(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("the message content", repository.SenderUser)

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry)

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Find ProcessIncoming event
	var foundIncoming bool
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessIncoming {
			foundIncoming = true
			assert.Equal(t, "the message content", pe.Message)
		}
	}
	assert.True(t, foundIncoming, "ProcessIncoming event not found")
}

func TestDeliverProcessQueuedHandler_EmptyQueue_ReturnsError(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	// Don't add any messages to queue

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry)

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrQueueEmpty)
}

func TestDeliverProcessQueuedHandler_CallsResetTurnWhenDeliveringMessage(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	// Set up some state that should be cleared by ResetTurn
	enforcer.MarkAsNewlySpawned("worker-1")
	enforcer.RecordToolCall("worker-1", "fabric_send")
	enforcer.IncrementRetry("worker-1")

	// Verify state exists before delivery
	assert.True(t, enforcer.IsNewlySpawned("worker-1"))

	// Queue a message
	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("message", repository.SenderUser)

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry,
		handler.WithDeliverTurnEnforcer(enforcer))

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify ResetTurn was called - all state should be cleared
	assert.False(t, enforcer.IsNewlySpawned("worker-1"),
		"newlySpawned flag should be cleared by ResetTurn")
	assert.True(t, enforcer.ShouldRetry("worker-1"),
		"retry count should be reset (ShouldRetry returns true when count is 0)")
}

func TestDeliverProcessQueuedHandler_WorksCorrectlyWhenEnforcerIsNil(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	// Queue a message
	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("message", repository.SenderUser)

	// Create handler WITHOUT enforcer (default behavior)
	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry)

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	result, err := h.Handle(context.Background(), cmd)

	// Should not panic and should complete successfully
	require.NoError(t, err)
	assert.True(t, result.Success)
}

func TestDeliverProcessQueuedHandler_ResetTurnClearsNewlySpawnedFlagAfterFirstTurn(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	// Simulate worker being newly spawned (first turn after spawn)
	enforcer.MarkAsNewlySpawned("worker-1")
	assert.True(t, enforcer.IsNewlySpawned("worker-1"))

	// Queue a message for the first turn
	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("first turn message", repository.SenderUser)

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry,
		handler.WithDeliverTurnEnforcer(enforcer))

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// After delivery, newlySpawned flag should be cleared
	assert.False(t, enforcer.IsNewlySpawned("worker-1"),
		"newlySpawned flag should be cleared after first turn delivery")
}

func TestDeliverProcessQueuedHandler_ToolCallsFromPreviousTurnAreCleared(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	// Simulate tool calls from previous turn
	enforcer.RecordToolCall("worker-1", "fabric_send")
	enforcer.RecordToolCall("worker-1", "fabric_join")

	// Before delivery, tool calls exist - CheckTurnCompletion returns empty (compliant)
	missingBefore := enforcer.CheckTurnCompletion("worker-1", repository.RoleWorker)
	assert.Empty(t, missingBefore, "should be compliant with tool calls recorded")

	// Queue a message to start new turn
	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("new turn message", repository.SenderUser)

	h := handler.NewDeliverProcessQueuedHandler(processRepo, queueRepo, registry,
		handler.WithDeliverTurnEnforcer(enforcer))

	cmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, "worker-1")
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// After delivery (new turn started), tool calls should be cleared
	// CheckTurnCompletion should now return missing tools since no tools called this turn
	missingAfter := enforcer.CheckTurnCompletion("worker-1", repository.RoleWorker)
	assert.NotEmpty(t, missingAfter,
		"tool calls from previous turn should be cleared, making new turn non-compliant")
}

// ===========================================================================
// ProcessTurnCompleteHandler Tests
// ===========================================================================

func TestProcessTurnCompleteHandler_CoordinatorUpdatesStatusToReady(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(coord)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, repository.StatusReady, updated.Status)
}

func TestProcessTurnCompleteHandler_WorkerUpdatesStatusToReady(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusReady, updated.Status)
}

func TestProcessTurnCompleteHandler_UpdatesLastActivityAt(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	before := time.Now().Add(-time.Hour)
	worker := &repository.Process{
		ID:             "worker-1",
		Role:           repository.RoleWorker,
		Status:         repository.StatusWorking,
		LastActivityAt: before,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	updated, _ := processRepo.Get("worker-1")
	assert.True(t, updated.LastActivityAt.After(before))
}

func TestProcessTurnCompleteHandler_UpdatesMetricsWhenProvided(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	m := &metrics.TokenMetrics{
		TokensUsed:   1000,
		OutputTokens: 500,
	}
	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, m, nil)
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	updated, _ := processRepo.Get("worker-1")
	assert.NotNil(t, updated.Metrics)
	assert.Equal(t, 1000, updated.Metrics.TokensUsed)
	assert.Equal(t, 500, updated.Metrics.OutputTokens)
}

func TestProcessTurnCompleteHandler_EmitsProcessReadyEvent(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	var foundReady bool
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessReady {
			foundReady = true
			assert.Equal(t, "worker-1", pe.ProcessID)
			assert.Equal(t, events.ProcessStatusReady, pe.Status)
		}
	}
	assert.True(t, foundReady)
}

// NOTE: ProcessTokenUsage is emitted by process.go when result events arrive,
// NOT by the handler. This avoids double-counting in session token tracking.
// See process.go publishTokenUsageEvent() for the single source of truth.

func TestProcessTurnCompleteHandler_ReturnsDeliverProcessQueuedCommandIfQueueNotEmpty(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	// Add message to queue
	queue := queueRepo.GetOrCreate("worker-1")
	_ = queue.Enqueue("pending message", repository.SenderUser)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	require.Len(t, result.FollowUp, 1)
	deliverCmd := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	assert.Equal(t, "worker-1", deliverCmd.ProcessID)
}

func TestProcessTurnCompleteHandler_SucceededFalseTransitionsToFailed(t *testing.T) {
	// Tests that mid-session failures (after first successful turn) transition to Failed
	// and emit ProcessError. This catches resume failures, context exceeded, etc.
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true, // Already had a successful turn - this is a mid-session failure
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	// succeeded=false (mid-session failure)
	testErr := fmt.Errorf("resume failed: session not found")
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, testErr)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)
	assert.True(t, result.Success)

	// Should transition to Failed
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)

	// Verify process is Failed in repo
	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusFailed, updated.Status)

	// Verify ProcessError event is emitted
	require.NotEmpty(t, result.Events)
	foundError := false
	for _, ev := range result.Events {
		if pe, ok := ev.(events.ProcessEvent); ok {
			if pe.Type == events.ProcessError {
				foundError = true
				assert.Equal(t, events.ProcessStatusReady, pe.Status)
				assert.NotNil(t, pe.Error)
			}
		}
	}
	assert.True(t, foundError, "ProcessError event should be emitted for mid-session failure")
}

func TestProcessTurnCompleteHandler_StartupFailure_TransitionsToFailed(t *testing.T) {
	// Tests that first turn failures (before any success) transition to Failed
	// and emit ProcessError instead of ProcessReady.
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: false, // First turn - never succeeded
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	// First turn failed with error
	testErr := fmt.Errorf("claude process failed: Error: Input must be provided")
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, testErr)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)
	assert.True(t, result.Success)

	// Should transition to Failed (not Ready)
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)

	// Verify process is Failed in repo
	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusFailed, updated.Status)
	assert.False(t, updated.HasCompletedTurn, "should remain false since never succeeded")

	// Verify ProcessError event is emitted (not ProcessReady)
	require.NotEmpty(t, result.Events)
	foundError := false
	foundReady := false
	for _, e := range result.Events {
		if pe, ok := e.(events.ProcessEvent); ok {
			if pe.Type == events.ProcessError {
				foundError = true
				assert.Equal(t, testErr, pe.Error)
			}
			if pe.Type == events.ProcessReady {
				foundReady = true
			}
		}
	}
	assert.True(t, foundError, "ProcessError event should be emitted")
	assert.False(t, foundReady, "ProcessReady event should NOT be emitted for startup failures")
}

func TestProcessTurnCompleteHandler_CoordinatorStartupFailure_TransitionsToFailed(t *testing.T) {
	// Tests coordinator-specific startup failure handling
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:               "coordinator",
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: false, // First turn
	}
	processRepo.AddProcess(coord)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	// Coordinator first turn failed
	testErr := fmt.Errorf("claude process failed: Error: stdin required")
	cmd := command.NewProcessTurnCompleteCommand("coordinator", false, nil, testErr)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)
	assert.True(t, result.Success)

	// Should transition to Failed
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)

	// Verify ProcessError is emitted with the actual error
	foundError := false
	for _, e := range result.Events {
		if pe, ok := e.(events.ProcessEvent); ok {
			if pe.Type == events.ProcessError {
				foundError = true
				assert.Equal(t, testErr, pe.Error)
				assert.Equal(t, events.ProcessStatusFailed, pe.Status)
			}
		}
	}
	assert.True(t, foundError, "ProcessError should be emitted for coordinator startup failure")
}

// ===========================================================================
// ProcessTurnCompleteHandler Context Exceeded Tests
// ===========================================================================

func TestProcessTurnCompleteHandler_WorkerContextExceeded_NotifiesCoordinator(t *testing.T) {
	// Tests that when a worker runs out of context, the handler:
	// 1. Transitions the worker to Failed status
	// 2. Sends a message to the coordinator to replace the worker
	// 3. Returns a DeliverProcessQueuedCommand to deliver the message
	processRepo, queueRepo := setupProcessRepos()

	// Create coordinator
	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	// Create worker with a task
	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		TaskID:           "task-123",
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	// Simulate context exceeded error
	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify worker transitioned to Failed
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)
	assert.True(t, turnResult.QueuedDelivery, "should queue delivery to coordinator")

	// Verify worker is Failed in repo
	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusFailed, updated.Status)

	// Verify message was enqueued to coordinator
	coordQueue := queueRepo.GetOrCreate(repository.CoordinatorID)
	require.False(t, coordQueue.IsEmpty(), "coordinator queue should have message")
	entry, _ := coordQueue.Dequeue()
	assert.Contains(t, entry.Content, "WORKER CONTEXT EXHAUSTED")
	assert.Contains(t, entry.Content, "worker-1")
	assert.Contains(t, entry.Content, "replace_worker")
	assert.Contains(t, entry.Content, "task-123") // Should mention the task

	// Verify follow-up command to deliver to coordinator
	require.Len(t, result.FollowUp, 1)
	deliverCmd, ok := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	require.True(t, ok)
	assert.Equal(t, repository.CoordinatorID, deliverCmd.ProcessID)
}

func TestProcessTurnCompleteHandler_WorkerContextExceeded_NoTask(t *testing.T) {
	// Tests context exceeded for worker without assigned task
	processRepo, queueRepo := setupProcessRepos()

	// Create coordinator
	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	// Create worker without a task
	worker := &repository.Process{
		ID:               "worker-2",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		TaskID:           "", // No task assigned
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand("worker-2", false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)

	// Verify message mentions no assigned task
	coordQueue := queueRepo.GetOrCreate(repository.CoordinatorID)
	require.False(t, coordQueue.IsEmpty())
	entry, _ := coordQueue.Dequeue()
	assert.Contains(t, entry.Content, "worker-2")
	assert.Contains(t, entry.Content, "no assigned task")

	// Should still have follow-up command
	require.Len(t, result.FollowUp, 1)
}

func TestProcessTurnCompleteHandler_CoordinatorContextExceeded_MarksStatusFailed(t *testing.T) {
	// Tests that coordinator context exhaustion marks status as Failed
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(coord)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	// Coordinator with context exceeded error
	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Should transition to Failed
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)

	// Verify coordinator is Failed in repo
	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, repository.StatusFailed, updated.Status)

	// Should NOT queue message to coordinator (can't message itself about context exhaustion)
	coordQueue := queueRepo.GetOrCreate(repository.CoordinatorID)
	assert.True(t, coordQueue.IsEmpty(), "coordinator queue should be empty")
}

func TestProcessTurnCompleteHandler_WorkerContextExceeded_TraceIDPropagated(t *testing.T) {
	// Tests that trace ID is propagated to follow-up command
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
		// Past the startup turn: a context-exceeded startup turn takes the startup-failure path.
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, contextErr)
	cmd.SetTraceID("trace-123")

	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Verify trace ID is propagated
	require.Len(t, result.FollowUp, 1)
	deliverCmd := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	assert.Equal(t, "trace-123", deliverCmd.TraceID())
}

func TestProcessTurnCompleteHandler_WorkerContextExceeded_PlaysSound(t *testing.T) {
	// Tests that sound is played when worker runs out of context
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		TaskID:           "task-123",
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	mockSound := &mockSoundService{}
	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnSoundService(mockSound))

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify sound was played
	require.Len(t, mockSound.playedSounds, 1, "sound should be played once")
	assert.Equal(t, "deny", mockSound.playedSounds[0].soundFile)
	assert.Equal(t, "worker_out_of_context", mockSound.playedSounds[0].useCase)
}

func TestProcessTurnCompleteHandler_NonContextExceededError_NoSound(t *testing.T) {
	// Tests that sound is NOT played for non-context-exceeded errors
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	mockSound := &mockSoundService{}
	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnSoundService(mockSound))

	// Use a generic error (not ContextExceededError)
	genericErr := fmt.Errorf("some other error")
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, genericErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify sound was NOT played
	assert.Len(t, mockSound.playedSounds, 0, "sound should not be played for non-context-exceeded errors")
}

func TestProcessTurnCompleteHandler_CoordinatorContextExceeded_PlaysSound(t *testing.T) {
	// Tests that sound IS played for coordinator context exhaustion
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(coord)

	mockSound := &mockSoundService{}
	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnSoundService(mockSound))

	// Context exceeded error for coordinator
	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify sound WAS played for coordinator context exhaustion
	require.Len(t, mockSound.playedSounds, 1, "sound should be played once")
	assert.Equal(t, "deny", mockSound.playedSounds[0].soundFile)
	assert.Equal(t, "coordinator_out_of_context", mockSound.playedSounds[0].useCase)
}

func TestProcessTurnCompleteHandler_CoordinatorContextExceeded_EmitsAutoRefreshEvent(t *testing.T) {
	// Tests that ProcessAutoRefreshRequired event is emitted
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(coord)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)

	// Verify ProcessAutoRefreshRequired event was emitted
	require.NotEmpty(t, result.Events)
	foundAutoRefresh := false
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessAutoRefreshRequired {
			foundAutoRefresh = true
			assert.Equal(t, repository.CoordinatorID, pe.ProcessID)
			assert.Equal(t, events.RoleCoordinator, pe.Role)
			assert.Equal(t, events.ProcessStatusFailed, pe.Status)
		}
	}
	assert.True(t, foundAutoRefresh, "ProcessAutoRefreshRequired event should be emitted")
}

func TestProcessTurnCompleteHandler_CoordinatorContextExceeded_ReturnsReplaceCommandAsFollowUp(t *testing.T) {
	// Tests that ReplaceProcessCommand is returned as follow-up command
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(coord)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify ReplaceProcessCommand is returned as follow-up command
	require.Len(t, result.FollowUp, 1, "should have one follow-up command")
	replaceCmd, ok := result.FollowUp[0].(*command.ReplaceProcessCommand)
	require.True(t, ok, "should be ReplaceProcessCommand")
	assert.Equal(t, repository.CoordinatorID, replaceCmd.ProcessID)
	assert.Equal(t, "context_exceeded_auto_refresh", replaceCmd.Reason)
}

func TestProcessTurnCompleteHandler_WorkerContextExceeded_StillWorks(t *testing.T) {
	// Regression test: Worker context exhaustion still works after adding coordinator handling
	processRepo, queueRepo := setupProcessRepos()

	// Create coordinator to receive the worker message
	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		TaskID:           "task-abc",
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify worker is Failed
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)
	assert.True(t, turnResult.QueuedDelivery, "should queue delivery to coordinator")

	// Verify message was queued to coordinator
	coordQueue := queueRepo.GetOrCreate(repository.CoordinatorID)
	require.False(t, coordQueue.IsEmpty())
	entry, _ := coordQueue.Dequeue()
	assert.Contains(t, entry.Content, "WORKER CONTEXT EXHAUSTED")
	assert.Contains(t, entry.Content, "task-abc")

	// Verify follow-up command
	require.Len(t, result.FollowUp, 1)
	deliverCmd := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	assert.Equal(t, repository.CoordinatorID, deliverCmd.ProcessID)
}

// ===========================================================================
// ProcessTurnCompleteHandler Observer Context Exhaustion Tests
// ===========================================================================

func TestProcessTurnCompleteHandler_ObserverContextExceeded_EmitsAutoRefreshEvent(t *testing.T) {
	// Tests that ProcessAutoRefreshRequired event is emitted for observer
	processRepo, queueRepo := setupProcessRepos()

	observer := &repository.Process{
		ID:               repository.ObserverID,
		Role:             repository.RoleObserver,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(observer)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand(repository.ObserverID, false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)

	// Verify ProcessAutoRefreshRequired event was emitted
	require.NotEmpty(t, result.Events)
	foundAutoRefresh := false
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessAutoRefreshRequired {
			foundAutoRefresh = true
			assert.Equal(t, repository.ObserverID, pe.ProcessID)
			assert.Equal(t, events.RoleObserver, pe.Role)
			assert.Equal(t, events.ProcessStatusFailed, pe.Status)
		}
	}
	assert.True(t, foundAutoRefresh, "ProcessAutoRefreshRequired event should be emitted")
}

func TestProcessTurnCompleteHandler_ObserverContextExceeded_ReturnsReplaceCommandAsFollowUp(t *testing.T) {
	// Tests that ReplaceProcessCommand is returned as follow-up command for observer
	processRepo, queueRepo := setupProcessRepos()

	observer := &repository.Process{
		ID:               repository.ObserverID,
		Role:             repository.RoleObserver,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(observer)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand(repository.ObserverID, false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify ReplaceProcessCommand is returned as follow-up command
	require.Len(t, result.FollowUp, 1, "should have one follow-up command")
	replaceCmd, ok := result.FollowUp[0].(*command.ReplaceProcessCommand)
	require.True(t, ok, "should be ReplaceProcessCommand")
	assert.Equal(t, repository.ObserverID, replaceCmd.ProcessID)
	assert.Equal(t, "context_exceeded_auto_refresh", replaceCmd.Reason)
}

func TestProcessTurnCompleteHandler_ObserverContextExceeded_PropagatesTraceID(t *testing.T) {
	// Tests that TraceID is propagated to ReplaceProcessCommand for observer
	processRepo, queueRepo := setupProcessRepos()

	observer := &repository.Process{
		ID:               repository.ObserverID,
		Role:             repository.RoleObserver,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(observer)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand(repository.ObserverID, false, nil, contextErr)
	cmd.SetTraceID("trace-observer-123")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)

	// Verify TraceID is propagated to replace command
	require.Len(t, result.FollowUp, 1)
	replaceCmd := result.FollowUp[0].(*command.ReplaceProcessCommand)
	assert.Equal(t, "trace-observer-123", replaceCmd.TraceID())
}

func TestProcessTurnCompleteHandler_ObserverContextExceeded_MarksStatusFailed(t *testing.T) {
	// Tests that observer is marked as StatusFailed on context exhaustion
	processRepo, queueRepo := setupProcessRepos()

	observer := &repository.Process{
		ID:               repository.ObserverID,
		Role:             repository.RoleObserver,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(observer)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	contextErr := &process.ContextExceededError{}
	cmd := command.NewProcessTurnCompleteCommand(repository.ObserverID, false, nil, contextErr)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify observer is marked as Failed
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)
	assert.False(t, turnResult.QueuedDelivery, "should not queue delivery for observer")
	assert.False(t, turnResult.WasNoOp, "should not be no-op")

	// Verify observer in repo is updated
	savedObserver, err := processRepo.Get(repository.ObserverID)
	require.NoError(t, err)
	assert.Equal(t, repository.StatusFailed, savedObserver.Status)
}

// ===========================================================================
// ProcessTurnCompleteHandler Turn Enforcement Tests
// ===========================================================================

func TestProcessTurnCompleteHandler_WorkerWithoutRequiredToolCall_GetsReminder(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	// NO tool calls recorded - worker didn't call fabric_send or report_implementation_complete

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify enforcement was triggered
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.True(t, turnResult.EnforcementTriggered, "enforcement should be triggered")
	assert.Equal(t, repository.StatusReady, turnResult.NewStatus, "should transition to Ready for delivery")
	assert.True(t, turnResult.QueuedDelivery, "should have queued delivery")

	// Verify follow-up DeliverProcessQueuedCommand to deliver the reminder
	require.Len(t, result.FollowUp, 1, "should have follow-up command")
	deliverCmd, ok := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	require.True(t, ok, "follow-up should be DeliverProcessQueuedCommand")
	assert.Equal(t, "worker-1", deliverCmd.ProcessID)

	// Verify reminder was enqueued
	queue := queueRepo.GetOrCreate("worker-1")
	require.False(t, queue.IsEmpty(), "queue should contain reminder")
	entry, _ := queue.Dequeue()
	assert.Contains(t, entry.Content, "SYSTEM REMINDER")
	assert.Contains(t, entry.Content, "fabric_send")
	assert.Equal(t, repository.SenderSystem, entry.Sender)

	// Verify ProcessReady event was NOT emitted (to avoid UI confusion)
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok {
			assert.NotEqual(t, events.ProcessReady, pe.Type, "ProcessReady should not be emitted during enforcement")
		}
	}
}

func TestProcessTurnCompleteHandler_WorkerWithRequiredToolCall_NoReminder(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	// Worker called fabric_send during turn
	enforcer.RecordToolCall("worker-1", "fabric_send")

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify enforcement was NOT triggered
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.False(t, turnResult.EnforcementTriggered, "enforcement should NOT be triggered")
	assert.Equal(t, repository.StatusReady, turnResult.NewStatus, "should transition to Ready")

	// Verify ProcessReady event was emitted
	var foundReady bool
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessReady {
			foundReady = true
		}
	}
	assert.True(t, foundReady, "ProcessReady event should be emitted")
}

func TestProcessTurnCompleteHandler_CoordinatorsNeverGetEnforcement(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(coord)

	// Coordinator didn't call any tools - should NOT trigger enforcement

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify enforcement was NOT triggered
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.False(t, turnResult.EnforcementTriggered, "coordinators should never get enforcement")
	assert.Equal(t, repository.StatusReady, turnResult.NewStatus)

	// Verify ProcessReady event was emitted
	var foundReady bool
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessReady {
			foundReady = true
		}
	}
	assert.True(t, foundReady, "ProcessReady should be emitted for coordinator")
}

func TestProcessTurnCompleteHandler_FailedTurns_SkipEnforcement(t *testing.T) {
	// Tests that mid-session failures skip enforcement and go to Failed.
	// Note: Startup failures (!HasCompletedTurn) go to Failed before enforcement runs.
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true, // Mid-session failure (already had successful turn)
	}
	processRepo.AddProcess(worker)

	// Worker didn't call any tools but turn FAILED (mid-session)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	// succeeded=false means the turn failed (crash, error, context exceeded)
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify enforcement was NOT triggered for failed turns (goes to Failed before enforcement)
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.False(t, turnResult.EnforcementTriggered, "failed turns should skip enforcement")
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)
}

func TestProcessTurnCompleteHandler_FailedTurn_DrainsQueue(t *testing.T) {
	// Regression test: when a turn fails after first successful turn, any messages
	// that accumulated in the queue while the process was Working must be drained
	// via a DeliverProcessQueuedCommand follow-up. Without this, queued messages
	// are orphaned and never delivered.
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	// Simulate messages that arrived while the process was Working
	queue := queueRepo.GetOrCreate("worker-1")
	require.NoError(t, queue.Enqueue("message-1", repository.SenderCoordinator))
	require.NoError(t, queue.Enqueue("message-2", repository.SenderSystem))
	assert.Equal(t, 2, queue.Size())

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	// Turn failed (mid-session)
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)
	assert.True(t, turnResult.QueuedDelivery, "failed turn with non-empty queue must create DeliverProcessQueued follow-up")

	// Verify a DeliverProcessQueuedCommand follow-up was created
	require.Len(t, result.FollowUp, 1)
	deliverCmd, ok := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	require.True(t, ok, "follow-up must be DeliverProcessQueuedCommand")
	assert.Equal(t, "worker-1", deliverCmd.ProcessID)

	// Queue should still have 2 messages (not drained yet, just scheduled for delivery)
	assert.Equal(t, 2, queue.Size())
}

func TestProcessTurnCompleteHandler_FailedTurn_EmptyQueue_NoFollowUp(t *testing.T) {
	// When a turn fails but the queue is empty, no follow-up should be created.
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusFailed, turnResult.NewStatus)
	assert.False(t, turnResult.QueuedDelivery, "empty queue should not trigger delivery")
	assert.Empty(t, result.FollowUp, "no follow-ups for empty queue")
}

func TestProcessTurnCompleteHandler_StartupTurns_SkipEnforcement(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	// Mark as newly spawned - first turn after spawn
	enforcer.MarkAsNewlySpawned("worker-1")

	// Worker didn't call required tools but this is startup turn

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify enforcement was NOT triggered for startup turns
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.False(t, turnResult.EnforcementTriggered, "startup turns should skip enforcement")
	assert.Equal(t, repository.StatusReady, turnResult.NewStatus)
}

func TestProcessTurnCompleteHandler_MaxRetriesThenOnMaxRetriesExceededCalled(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	// Track if OnMaxRetriesExceeded was called
	var maxRetriesExceededCalled bool
	var maxRetriesProcessID string
	var maxRetriesMissingTools []string

	enforcer := handler.NewTurnCompletionTrackerWithOptions(
		handler.WithLogger(func(format string, args ...any) {
			// This is called by OnMaxRetriesExceeded
			maxRetriesExceededCalled = true
			if len(args) >= 2 {
				maxRetriesProcessID, _ = args[0].(string)
				maxRetriesMissingTools, _ = args[1].([]string)
			}
		}),
	)

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	// First turn without tools - should get reminder (retry 1)
	cmd1 := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result1, err := h.Handle(context.Background(), cmd1)
	require.NoError(t, err)
	assert.True(t, result1.Data.(*handler.ProcessTurnCompleteResult).EnforcementTriggered)
	assert.False(t, maxRetriesExceededCalled, "should not exceed max retries yet")

	// Second turn without tools - should get reminder (retry 2)
	cmd2 := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result2, err := h.Handle(context.Background(), cmd2)
	require.NoError(t, err)
	assert.True(t, result2.Data.(*handler.ProcessTurnCompleteResult).EnforcementTriggered)
	assert.False(t, maxRetriesExceededCalled, "should not exceed max retries yet")

	// Third turn without tools - max retries exceeded, should complete normally
	cmd3 := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result3, err := h.Handle(context.Background(), cmd3)
	require.NoError(t, err)

	// Verify max retries exceeded was called and turn completed
	turnResult := result3.Data.(*handler.ProcessTurnCompleteResult)
	assert.False(t, turnResult.EnforcementTriggered, "should not trigger enforcement after max retries")
	assert.Equal(t, repository.StatusReady, turnResult.NewStatus, "should transition to Ready")
	assert.True(t, maxRetriesExceededCalled, "OnMaxRetriesExceeded should be called")
	assert.Equal(t, "worker-1", maxRetriesProcessID)
	assert.NotEmpty(t, maxRetriesMissingTools)
}

func TestProcessTurnCompleteHandler_AfterMaxRetries_TurnCompletesWithReadyEvent(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	// Exhaust retries (max is 2)
	for i := 0; i < 2; i++ {
		cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
		_, err := h.Handle(context.Background(), cmd)
		require.NoError(t, err)
	}

	// Third turn - should complete normally
	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Verify turn completed with Ready event
	var foundReady bool
	for _, evt := range result.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessReady {
			foundReady = true
		}
	}
	assert.True(t, foundReady, "ProcessReady event should be emitted after max retries")
}

func TestProcessTurnCompleteHandler_ReminderMessageIncludesMissingToolNames(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.Len(t, result.FollowUp, 1)

	// Verify follow-up is DeliverProcessQueuedCommand
	_, ok := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	require.True(t, ok, "follow-up should be DeliverProcessQueuedCommand")

	// Get the reminder from the queue and verify it includes all the required tool names
	queue := queueRepo.GetOrCreate("worker-1")
	entry, _ := queue.Dequeue()
	assert.Contains(t, entry.Content, "fabric_send")
	assert.Contains(t, entry.Content, "report_implementation_complete")
	assert.Contains(t, entry.Content, "report_review_verdict")
	assert.Contains(t, entry.Content, "fabric_join")
}

func TestProcessTurnCompleteHandler_WorksCorrectlyWhenEnforcerIsNil(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	// Create handler WITHOUT enforcer (default behavior)
	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	// Should not panic and should complete successfully
	require.NoError(t, err)
	assert.True(t, result.Success)

	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.Equal(t, repository.StatusReady, turnResult.NewStatus)
	assert.False(t, turnResult.EnforcementTriggered)
}

func TestProcessTurnCompleteHandler_EnforcementWithSignalReadyTool_NoReminder(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	// Worker called fabric_join (one of the required tools)
	enforcer.RecordToolCall("worker-1", "fabric_join")

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)

	// Verify no enforcement triggered - fabric_join satisfies requirement
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.False(t, turnResult.EnforcementTriggered)
	assert.Equal(t, repository.StatusReady, turnResult.NewStatus)
}

func TestProcessTurnCompleteHandler_EnforcementWithReportReviewVerdict_NoReminder(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	// Worker called report_review_verdict (one of the required tools)
	enforcer.RecordToolCall("worker-1", "report_review_verdict")

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)

	// Verify no enforcement triggered
	turnResult := result.Data.(*handler.ProcessTurnCompleteResult)
	assert.False(t, turnResult.EnforcementTriggered)
	assert.Equal(t, repository.StatusReady, turnResult.NewStatus)
}

func TestProcessTurnCompleteHandler_EnforcementTransitionsToReadyForDelivery(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Verify process transitions to Ready so DeliverProcessQueuedCommand can deliver the reminder
	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusReady, updated.Status,
		"process should transition to Ready for reminder delivery")

	// Verify a DeliverProcessQueuedCommand follow-up is returned
	require.Len(t, result.FollowUp, 1)
	_, ok := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	assert.True(t, ok, "follow-up should be DeliverProcessQueuedCommand")
}

func TestProcessTurnCompleteHandler_EnforcementPreservesTraceID(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	enforcer := handler.NewTurnCompletionTracker()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnEnforcer(enforcer))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	cmd.SetTraceID("test-trace-123")

	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Verify the follow-up command has the trace ID
	require.Len(t, result.FollowUp, 1)
	deliverCmd := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	assert.Equal(t, "test-trace-123", deliverCmd.TraceID())
}

// ===========================================================================
// ProcessTurnCompleteHandler Session Ref Capture Tests
// ===========================================================================

// mockSessionRefNotifier is a test implementation of SessionRefNotifier.
type mockSessionRefNotifier struct {
	calls   []sessionRefCall
	callErr error
}

type sessionRefCall struct {
	ProcessID  string
	SessionRef string
	WorkDir    string
}

func (m *mockSessionRefNotifier) NotifySessionRef(processID, sessionRef, workDir string) error {
	m.calls = append(m.calls, sessionRefCall{processID, sessionRef, workDir})
	return m.callErr
}

func TestProcessTurnCompleteHandler_FirstSuccessfulTurn_CapturesSessionRef(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	notifier := &mockSessionRefNotifier{}

	// Create a coordinator in Working status, not yet completed first turn
	coord := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: false,
	}
	processRepo.AddProcess(coord)

	// Create a live process and set session ID via init event (normal flow)
	mockProc := newMockHeadlessProcess(12345)
	liveProcess := process.New(repository.CoordinatorID, repository.RoleCoordinator, mockProc, nil, nil)
	liveProcess.Start()
	mockProc.SendInitEvent("session-xyz-123")
	time.Sleep(10 * time.Millisecond) // Allow event to be processed
	registry.Register(liveProcess)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithTurnCompleteProcessRegistry(registry),
		handler.WithSessionRefNotifier(notifier))

	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify notifier was called with correct parameters
	require.Len(t, notifier.calls, 1)
	assert.Equal(t, repository.CoordinatorID, notifier.calls[0].ProcessID)
	assert.Equal(t, "session-xyz-123", notifier.calls[0].SessionRef)
	assert.Equal(t, "/test", notifier.calls[0].WorkDir) // From mockHeadlessProcess.WorkDir()

	// Verify repository entity has SessionID set
	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, "session-xyz-123", updated.SessionID)
}

func TestProcessTurnCompleteHandler_SecondTurn_DoesNotRecaptureSessionRef(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	notifier := &mockSessionRefNotifier{}

	// Create a worker that already completed first turn
	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true, // Already completed first turn
		SessionID:        "previous-session",
	}
	processRepo.AddProcess(worker)

	// Create a live process and set session ID via init event (simulating a new session after refresh)
	mockProc := newMockHeadlessProcess(12345)
	liveProcess := process.New("worker-1", repository.RoleWorker, mockProc, nil, nil)
	liveProcess.Start()
	mockProc.SendInitEvent("new-session")
	time.Sleep(10 * time.Millisecond) // Allow event to be processed
	registry.Register(liveProcess)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithTurnCompleteProcessRegistry(registry),
		handler.WithSessionRefNotifier(notifier))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify notifier was NOT called (second turn should not recapture)
	assert.Len(t, notifier.calls, 0)

	// Verify repository entity still has the original SessionID
	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, "previous-session", updated.SessionID)
}

func TestProcessTurnCompleteHandler_FailedFirstTurn_DoesNotCaptureSessionRef(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	notifier := &mockSessionRefNotifier{}

	// Create a worker that has not completed first turn
	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: false,
	}
	processRepo.AddProcess(worker)

	// Create a live process and set session ID via init event
	mockProc := newMockHeadlessProcess(12345)
	liveProcess := process.New("worker-1", repository.RoleWorker, mockProc, nil, nil)
	liveProcess.Start()
	mockProc.SendInitEvent("some-session")
	time.Sleep(10 * time.Millisecond) // Allow event to be processed
	registry.Register(liveProcess)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithTurnCompleteProcessRegistry(registry),
		handler.WithSessionRefNotifier(notifier))

	// Failed first turn - this should transition to Failed status (startup failure)
	cmd := command.NewProcessTurnCompleteCommand("worker-1", false, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify notifier was NOT called (failed turn should not capture)
	assert.Len(t, notifier.calls, 0)

	// Verify process transitioned to Failed
	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusFailed, updated.Status)
	assert.Empty(t, updated.SessionID)
}

func TestProcessTurnCompleteHandler_MissingRegistry_GracefullySkipsCapture(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	notifier := &mockSessionRefNotifier{}
	// No registry provided

	coord := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: false,
	}
	processRepo.AddProcess(coord)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		// Note: WithTurnCompleteProcessRegistry NOT called
		handler.WithSessionRefNotifier(notifier))

	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	// Should succeed without panic
	require.NoError(t, err)
	assert.True(t, result.Success)

	// Notifier should not be called (no registry to get process from)
	assert.Len(t, notifier.calls, 0)

	// Process should still transition to Ready
	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, repository.StatusReady, updated.Status)
}

func TestProcessTurnCompleteHandler_MissingNotifier_GracefullySkipsCapture(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	// No notifier provided

	coord := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: false,
	}
	processRepo.AddProcess(coord)

	// Create a live process and set session ID via init event
	mockProc := newMockHeadlessProcess(12345)
	liveProcess := process.New(repository.CoordinatorID, repository.RoleCoordinator, mockProc, nil, nil)
	liveProcess.Start()
	mockProc.SendInitEvent("session-abc")
	time.Sleep(10 * time.Millisecond) // Allow event to be processed
	registry.Register(liveProcess)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithTurnCompleteProcessRegistry(registry))
	// Note: WithSessionRefNotifier NOT called

	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	// Should succeed without panic
	require.NoError(t, err)
	assert.True(t, result.Success)

	// Repository entity should still have SessionID set (even if notifier not called)
	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, "session-abc", updated.SessionID)
}

func TestProcessTurnCompleteHandler_EmptySessionRef_DoesNotCallNotifier(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	notifier := &mockSessionRefNotifier{}

	coord := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusWorking,
		HasCompletedTurn: false,
	}
	processRepo.AddProcess(coord)

	// Create a live process WITHOUT setting a session ID (empty string)
	mockProc := newMockHeadlessProcess(12345)
	liveProcess := process.New(repository.CoordinatorID, repository.RoleCoordinator, mockProc, nil, nil)
	// Note: NOT calling SetSessionIDForTest - session ID remains empty
	registry.Register(liveProcess)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithTurnCompleteProcessRegistry(registry),
		handler.WithSessionRefNotifier(notifier))

	cmd := command.NewProcessTurnCompleteCommand(repository.CoordinatorID, true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Notifier should NOT be called (empty session ref)
	assert.Len(t, notifier.calls, 0)

	// Repository SessionID should remain empty
	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Empty(t, updated.SessionID)
}

func TestProcessTurnCompleteHandler_RepositorySessionID_SetOnFirstSuccessfulTurn(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()
	registry := process.NewProcessRegistry()
	// No notifier - just testing repository update

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: false,
	}
	processRepo.AddProcess(worker)

	// Create a live process and set session ID via init event
	mockProc := newMockHeadlessProcess(12345)
	liveProcess := process.New("worker-1", repository.RoleWorker, mockProc, nil, nil)
	liveProcess.Start()
	mockProc.SendInitEvent("repo-session-test")
	time.Sleep(10 * time.Millisecond) // Allow event to be processed
	registry.Register(liveProcess)

	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithTurnCompleteProcessRegistry(registry))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Verify repository Process.SessionID is set
	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, "repo-session-test", updated.SessionID)
	assert.True(t, updated.HasCompletedTurn)
}

func TestProcessTurnCompleteHandler_WithSoundService_AcceptsOption(t *testing.T) {
	// Verifies that WithProcessTurnSoundService option is accepted and doesn't cause panics
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	// Create handler with sound service option
	mockSound := &mockSoundService{}
	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnSoundService(mockSound))

	// Execute a normal turn completion
	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)
}

func TestProcessTurnCompleteHandler_WithNilSoundService_UsesDefault(t *testing.T) {
	// Verifies that nil sound service keeps the default NoopSoundService (no panic)
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(worker)

	// Create handler with nil sound service (should keep NoopSoundService default)
	h := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo,
		handler.WithProcessTurnSoundService(nil))

	cmd := command.NewProcessTurnCompleteCommand("worker-1", true, nil, nil)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)
}

// mockSoundService is a simple test implementation of SoundService
type mockSoundService struct {
	playedSounds []struct {
		soundFile string
		useCase   string
	}
}

func (m *mockSoundService) Play(soundFile, useCase string) {
	m.playedSounds = append(m.playedSounds, struct {
		soundFile string
		useCase   string
	}{soundFile, useCase})
}

// ===========================================================================
// RetireProcessHandler Tests
// ===========================================================================

func TestRetireProcessHandler_UpdatesStatusToRetired(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	h := handler.NewRetireProcessHandler(processRepo, registry)

	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "context full")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusRetired, updated.Status)
}

func TestRetireProcessHandler_SetsRetiredAtTimestamp(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	before := time.Now()
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	h := handler.NewRetireProcessHandler(processRepo, registry)

	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "")
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	updated, _ := processRepo.Get("worker-1")
	assert.False(t, updated.RetiredAt.IsZero())
	assert.True(t, updated.RetiredAt.After(before) || updated.RetiredAt.Equal(before))
}

func TestRetireProcessHandler_EmitsProcessStatusChangeEvent(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	h := handler.NewRetireProcessHandler(processRepo, registry)

	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "")
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	require.Len(t, result.Events, 1)
	event := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.ProcessStatusChange, event.Type)
	assert.Equal(t, "worker-1", event.ProcessID)
	assert.Equal(t, events.ProcessStatusRetired, event.Status)
}

func TestRetireProcessHandler_UnknownProcess_ReturnsError(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	h := handler.NewRetireProcessHandler(processRepo, registry)

	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "unknown", "")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrProcessNotFound)
}

func TestRetireProcessHandler_AlreadyRetired_ReturnsSuccessNoOp(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusRetired,
	}
	processRepo.AddProcess(worker)

	h := handler.NewRetireProcessHandler(processRepo, registry)

	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	retireResult := result.Data.(*handler.RetireProcessResult)
	assert.True(t, retireResult.WasNoOp)
}

func TestRetireProcessHandler_CallsCleanupProcessWhenRetiring(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	// Create enforcer and populate state
	enforcer := handler.NewTurnCompletionTracker()
	enforcer.RecordToolCall("worker-1", "some_tool")
	enforcer.MarkAsNewlySpawned("worker-1")
	enforcer.IncrementRetry("worker-1")

	// Verify state exists before retire
	assert.True(t, enforcer.IsNewlySpawned("worker-1"))
	assert.True(t, enforcer.ShouldRetry("worker-1")) // retry count is 1, still < 2

	h := handler.NewRetireProcessHandler(processRepo, registry,
		handler.WithRetireTurnEnforcer(enforcer))

	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "context full")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify CleanupProcess was called - all state should be removed
	assert.False(t, enforcer.IsNewlySpawned("worker-1"))
	// After cleanup, retry count should be 0, so ShouldRetry returns true (0 < 2)
	// We verify cleanup by checking the CheckTurnCompletion returns RequiredTools (no calls recorded)
	missingTools := enforcer.CheckTurnCompletion("worker-1", repository.RoleWorker)
	assert.Equal(t, handler.RequiredTools, missingTools)
}

func TestRetireProcessHandler_WorksWithNilEnforcer(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	// Create handler without enforcer (nil by default)
	h := handler.NewRetireProcessHandler(processRepo, registry)

	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "")
	result, err := h.Handle(context.Background(), cmd)

	// Should succeed without panic
	require.NoError(t, err)
	assert.True(t, result.Success)

	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusRetired, updated.Status)
}

func TestRetireProcessHandler_CleanupDoesNotAffectOtherProcesses(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker1 := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	worker2 := &repository.Process{
		ID:     "worker-2",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(worker1)
	processRepo.AddProcess(worker2)

	// Create enforcer and populate state for both workers
	enforcer := handler.NewTurnCompletionTracker()
	enforcer.RecordToolCall("worker-1", "fabric_send")
	enforcer.MarkAsNewlySpawned("worker-1")
	enforcer.RecordToolCall("worker-2", "fabric_join")
	enforcer.MarkAsNewlySpawned("worker-2")

	h := handler.NewRetireProcessHandler(processRepo, registry,
		handler.WithRetireTurnEnforcer(enforcer))

	// Retire worker-1 only
	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify worker-1 state is cleaned up
	assert.False(t, enforcer.IsNewlySpawned("worker-1"))
	missingTools1 := enforcer.CheckTurnCompletion("worker-1", repository.RoleWorker)
	assert.Equal(t, handler.RequiredTools, missingTools1) // No calls recorded

	// Verify worker-2 state is preserved
	assert.True(t, enforcer.IsNewlySpawned("worker-2"))
	missingTools2 := enforcer.CheckTurnCompletion("worker-2", repository.RoleWorker)
	assert.Empty(t, missingTools2) // fabric_join was recorded
}

func TestRetireProcessHandler_CleanupRemovesAllStateForProcess(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	// Create enforcer and populate ALL types of state
	enforcer := handler.NewTurnCompletionTracker()

	// Record tool calls
	enforcer.RecordToolCall("worker-1", "fabric_send")
	enforcer.RecordToolCall("worker-1", "fabric_join")

	// Mark as newly spawned
	enforcer.MarkAsNewlySpawned("worker-1")

	// Set retry count to 2 (max)
	enforcer.IncrementRetry("worker-1")
	enforcer.IncrementRetry("worker-1")

	// Verify state exists before retire
	assert.True(t, enforcer.IsNewlySpawned("worker-1"))
	assert.False(t, enforcer.ShouldRetry("worker-1")) // retry count is 2, at max
	missingBefore := enforcer.CheckTurnCompletion("worker-1", repository.RoleWorker)
	assert.Empty(t, missingBefore) // Tools were recorded

	h := handler.NewRetireProcessHandler(processRepo, registry,
		handler.WithRetireTurnEnforcer(enforcer))

	cmd := command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "")
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Verify ALL state is removed after cleanup
	// 1. newlySpawned flag should be cleared
	assert.False(t, enforcer.IsNewlySpawned("worker-1"))

	// 2. Tool calls should be cleared - CheckTurnCompletion returns RequiredTools
	missingAfter := enforcer.CheckTurnCompletion("worker-1", repository.RoleWorker)
	assert.Equal(t, handler.RequiredTools, missingAfter)

	// 3. Retry count should be cleared - ShouldRetry returns true (0 < 2)
	assert.True(t, enforcer.ShouldRetry("worker-1"))
}

// ===========================================================================
// SpawnProcessHandler Tests
// ===========================================================================

func TestSpawnProcessHandler_SpawnCoordinator_CreatesWithRoleCoordinator(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	h := handler.NewSpawnProcessHandler(processRepo, registry)

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleCoordinator)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	spawnResult := result.Data.(*handler.SpawnProcessResult)
	assert.Equal(t, repository.CoordinatorID, spawnResult.ProcessID)
	assert.Equal(t, repository.RoleCoordinator, spawnResult.Role)
}

func TestSpawnProcessHandler_SpawnCoordinator_UsesCoordinatorID(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	h := handler.NewSpawnProcessHandler(processRepo, registry)

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleCoordinator)
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	coord, err := processRepo.GetCoordinator()
	require.NoError(t, err)
	assert.Equal(t, repository.CoordinatorID, coord.ID)
}

func TestSpawnProcessHandler_SpawnCoordinator_FailsIfCoordinatorExists(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	// Pre-create coordinator
	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewSpawnProcessHandler(processRepo, registry)

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleCoordinator)
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrCoordinatorExists)
}

func TestSpawnProcessHandler_SpawnWorker_CreatesWithRoleWorker(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	h := handler.NewSpawnProcessHandler(processRepo, registry)

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	spawnResult := result.Data.(*handler.SpawnProcessResult)
	assert.Equal(t, repository.RoleWorker, spawnResult.Role)
}

func TestSpawnProcessHandler_SpawnWorker_GeneratesUniqueID(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	h := handler.NewSpawnProcessHandler(processRepo, registry)

	// Spawn first worker
	cmd1 := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker)
	result1, err := h.Handle(context.Background(), cmd1)
	require.NoError(t, err)
	id1 := result1.Data.(*handler.SpawnProcessResult).ProcessID

	// Spawn second worker
	cmd2 := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker)
	result2, err := h.Handle(context.Background(), cmd2)
	require.NoError(t, err)
	id2 := result2.Data.(*handler.SpawnProcessResult).ProcessID

	assert.NotEqual(t, id1, id2)
	assert.Contains(t, id1, "worker-")
	assert.Contains(t, id2, "worker-")
}

func TestSpawnProcessHandler_SavesProcessToRepository(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	h := handler.NewSpawnProcessHandler(processRepo, registry)

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker)
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	workers := processRepo.Workers()
	assert.Len(t, workers, 1)
}

func TestSpawnProcessHandler_EmitsProcessSpawnedEvent(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	h := handler.NewSpawnProcessHandler(processRepo, registry)

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	require.Len(t, result.Events, 1)
	event := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.ProcessSpawned, event.Type)
	assert.Equal(t, events.RoleWorker, event.Role)
}

func TestSpawnProcessHandler_CallsMarkAsNewlySpawned(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()
	enforcer := handler.NewTurnCompletionTracker()

	h := handler.NewSpawnProcessHandler(processRepo, registry, handler.WithTurnEnforcer(enforcer))

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Get the spawned process ID from result
	spawnResult := result.Data.(*handler.SpawnProcessResult)

	// Verify enforcer was notified
	assert.True(t, enforcer.IsNewlySpawned(spawnResult.ProcessID),
		"spawned process should be marked as newly spawned")
}

func TestSpawnProcessHandler_WorksCorrectlyWhenEnforcerIsNil(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	// Create handler WITHOUT enforcer (default behavior)
	h := handler.NewSpawnProcessHandler(processRepo, registry)

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker)
	result, err := h.Handle(context.Background(), cmd)

	// Should not panic and should complete successfully
	require.NoError(t, err)
	assert.True(t, result.Success)
}

func TestSpawnProcessHandler_MarkAsNewlySpawnedNotCalledIfProcessCreationFails(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()
	enforcer := handler.NewTurnCompletionTracker()

	// Create a mock spawner that returns an error
	failingSpawner := &mockProcessSpawner{spawnErr: assert.AnError}

	h := handler.NewSpawnProcessHandler(processRepo, registry,
		handler.WithTurnEnforcer(enforcer),
		handler.WithUnifiedSpawner(failingSpawner))

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleWorker)
	_, err := h.Handle(context.Background(), cmd)

	// Should fail
	require.Error(t, err)

	// Verify no process was marked as newly spawned
	// Check that no worker IDs are marked as newly spawned
	workers := processRepo.Workers()
	for _, w := range workers {
		assert.False(t, enforcer.IsNewlySpawned(w.ID),
			"no process should be marked as newly spawned when spawn fails")
	}
}

func TestSpawnProcessHandler_MarksCoordinatorAsNewlySpawned(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()
	enforcer := handler.NewTurnCompletionTracker()

	h := handler.NewSpawnProcessHandler(processRepo, registry, handler.WithTurnEnforcer(enforcer))

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleCoordinator)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify coordinator is also marked as newly spawned
	assert.True(t, enforcer.IsNewlySpawned(repository.CoordinatorID),
		"coordinator should be marked as newly spawned")
}

func TestSpawnProcessHandler_PassesAgentTypeToSpawner(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}

	// Pass nil registry to avoid registering the nil process returned by mock
	h := handler.NewSpawnProcessHandler(processRepo, nil, handler.WithUnifiedSpawner(spawner))

	// Create command with specific agent type
	cmd := command.NewSpawnProcessCommand(command.SourceMCPTool, repository.RoleWorker, command.WithAgentType(roles.AgentTypeImplementer))
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called with correct agent type
	require.Len(t, spawner.spawnCalls, 1)
	assert.Equal(t, roles.AgentTypeImplementer, spawner.spawnCalls[0].AgentType)
}

func TestSpawnProcessHandler_PassesDefaultAgentTypeToSpawner(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}

	// Pass nil registry to avoid registering the nil process returned by mock
	h := handler.NewSpawnProcessHandler(processRepo, nil, handler.WithUnifiedSpawner(spawner))

	// Create command without specifying agent type (defaults to generic)
	cmd := command.NewSpawnProcessCommand(command.SourceMCPTool, repository.RoleWorker)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called with generic agent type
	require.Len(t, spawner.spawnCalls, 1)
	assert.Equal(t, roles.AgentTypeGeneric, spawner.spawnCalls[0].AgentType)
}

func TestSpawnProcessHandler_PassesAllAgentTypesToSpawner(t *testing.T) {
	testCases := []struct {
		name      string
		agentType roles.AgentType
	}{
		{"generic", roles.AgentTypeGeneric},
		{"implementer", roles.AgentTypeImplementer},
		{"reviewer", roles.AgentTypeReviewer},
		{"researcher", roles.AgentTypeResearcher},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			processRepo, _ := setupProcessRepos()
			spawner := &mockProcessSpawner{}

			// Pass nil registry to avoid registering the nil process returned by mock
			h := handler.NewSpawnProcessHandler(processRepo, nil, handler.WithUnifiedSpawner(spawner))

			cmd := command.NewSpawnProcessCommand(command.SourceMCPTool, repository.RoleWorker, command.WithAgentType(tc.agentType))
			result, err := h.Handle(context.Background(), cmd)

			require.NoError(t, err)
			assert.True(t, result.Success)

			require.Len(t, spawner.spawnCalls, 1)
			assert.Equal(t, tc.agentType, spawner.spawnCalls[0].AgentType)
		})
	}
}

// ===========================================================================
// ReplaceProcessHandler Tests
// ===========================================================================

func TestReplaceProcessHandler_ReplaceCoordinator_CreatesHandoffPrompt(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, registry)

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, repository.CoordinatorID, "context window full")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	replaceResult := result.Data.(*handler.ReplaceProcessResult)
	assert.Equal(t, repository.CoordinatorID, replaceResult.OldProcessID)
	assert.Equal(t, repository.CoordinatorID, replaceResult.NewProcessID)
	assert.Equal(t, repository.RoleCoordinator, replaceResult.Role)
}

func TestReplaceProcessHandler_ReplaceWorker_RetiresAndSpawnsNew(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	h := handler.NewReplaceProcessHandler(processRepo, registry)

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-1", "context full")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	replaceResult := result.Data.(*handler.ReplaceProcessResult)
	assert.Equal(t, "worker-1", replaceResult.OldProcessID)
	assert.NotEqual(t, "worker-1", replaceResult.NewProcessID) // New ID
	assert.Equal(t, repository.RoleWorker, replaceResult.Role)

	// Old worker should be retired
	oldWorker, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusRetired, oldWorker.Status)
}

func TestReplaceProcessHandler_UnknownProcess_ReturnsError(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	h := handler.NewReplaceProcessHandler(processRepo, registry)

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, "unknown", "")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrProcessNotFound)
}

func TestReplaceProcessHandler_EmitsRetiredAndSpawnedEvents(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(worker)

	h := handler.NewReplaceProcessHandler(processRepo, registry)

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-1", "")
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Should have 2 events: retired and spawned
	require.Len(t, result.Events, 2)

	// First event: status change to retired
	retiredEvent := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.ProcessStatusChange, retiredEvent.Type)
	assert.Equal(t, events.ProcessStatusRetired, retiredEvent.Status)

	// Second event: new process spawned
	spawnedEvent := result.Events[1].(events.ProcessEvent)
	assert.Equal(t, events.ProcessSpawned, spawnedEvent.Type)
}

func TestReplaceProcessHandler_ReplaceCoordinator_PassesReplacePrompt(t *testing.T) {
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	// Pass nil registry to avoid registering the nil process returned by mock
	h := handler.NewReplaceProcessHandler(processRepo, nil, handler.WithReplaceSpawner(spawner))

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, repository.CoordinatorID, "context window full")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called with the replace prompt
	require.Len(t, spawner.spawnCalls, 1)
	call := spawner.spawnCalls[0]
	assert.Equal(t, repository.CoordinatorID, call.ID)
	assert.Equal(t, repository.RoleCoordinator, call.Role)

	// Verify replace prompt was passed through
	expectedPrompt := prompt.BuildReplacePrompt()
	assert.Equal(t, expectedPrompt, call.InitialPromptOverride)
	assert.Contains(t, call.InitialPromptOverride, "[CONTEXT REFRESH - NEW SESSION]")
}

func TestReplaceProcessHandler_SpawnBeforeRetire_SuccessfulReplacement(t *testing.T) {
	// Test: Successful replacement - new spawns, old retires
	// This test verifies the spawn-before-retire ordering works correctly
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()
	spawner := &mockProcessSpawner{}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, registry, handler.WithReplaceSpawner(spawner))

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, repository.CoordinatorID, "context_exceeded_auto_refresh")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called
	require.Len(t, spawner.spawnCalls, 1)
	assert.Equal(t, repository.CoordinatorID, spawner.spawnCalls[0].ID)

	// Verify old coordinator is retired
	oldCoord, _ := processRepo.Get(repository.CoordinatorID)
	// Note: The new coordinator overwrites the old one with same ID
	// Verify by checking the status is Ready (new coordinator) not Retired (old)
	assert.Equal(t, repository.StatusReady, oldCoord.Status)

	// Verify events emitted
	require.Len(t, result.Events, 2)
	retiredEvent := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.ProcessStatusChange, retiredEvent.Type)
	assert.Equal(t, events.ProcessStatusRetired, retiredEvent.Status)

	spawnedEvent := result.Events[1].(events.ProcessEvent)
	assert.Equal(t, events.ProcessSpawned, spawnedEvent.Type)
}

func TestReplaceProcessHandler_SpawnBeforeRetire_SpawnFailure_RestoresOldCoordinator(t *testing.T) {
	// Test: Spawn failure - old coordinator restored to StatusReady
	// This is the critical safety test: spawn fails, old coordinator recovers
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()
	spawner := &mockProcessSpawner{
		spawnErr: errors.New("spawn failed"),
	}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, registry, handler.WithReplaceSpawner(spawner))

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, repository.CoordinatorID, "context_exceeded")
	result, err := h.Handle(context.Background(), cmd)

	// Should return error
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to spawn new coordinator")

	// Critical: Old coordinator should be restored to StatusReady
	restoredCoord, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, repository.StatusReady, restoredCoord.Status)
}

func TestReplaceProcessHandler_SpawnBeforeRetire_StatusRetiringSetBeforeSpawn(t *testing.T) {
	// Test: StatusRetiring set before spawn attempt
	// We verify this by using a spawner that captures the coordinator status when called
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	var statusDuringSpawn repository.ProcessStatus

	// Custom spawner that captures status during spawn
	customSpawner := &statusCapturingSpawner{
		processRepo:    processRepo,
		processID:      repository.CoordinatorID,
		capturedStatus: &statusDuringSpawn,
	}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, registry, handler.WithReplaceSpawner(customSpawner))

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, repository.CoordinatorID, "test")
	_, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)

	// Verify StatusRetiring was set when spawn was called
	assert.Equal(t, repository.StatusRetiring, statusDuringSpawn)
}

func TestReplaceProcessHandler_SpawnBeforeRetire_RegistryUpdatedOnSuccess(t *testing.T) {
	// Test: Registry updated correctly on success
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	// Create a mock live process to register (use NewDormant so Stop() doesn't block)
	mockLiveProcess := process.NewDormant(repository.CoordinatorID, repository.RoleCoordinator, "", nil, nil)
	registry.Register(mockLiveProcess)

	// Spawner that returns a new process (use NewDormant for same reason)
	spawner := &mockProcessSpawnerWithProcess{
		returnProcess: process.NewDormant(repository.CoordinatorID, repository.RoleCoordinator, "", nil, nil),
	}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, registry, handler.WithReplaceSpawner(spawner))

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, repository.CoordinatorID, "test")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify registry has the new process (should be the one from spawner)
	registeredProcess := registry.Get(repository.CoordinatorID)
	assert.NotNil(t, registeredProcess)
	assert.Same(t, spawner.returnProcess, registeredProcess)
}

func TestReplaceProcessHandler_SpawnBeforeRetire_NoRegistryChangeOnSpawnFailure(t *testing.T) {
	// Test: No registry change on spawn failure
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	// Create and register original live process (use NewDormant so Stop() doesn't block)
	originalLiveProcess := process.NewDormant(repository.CoordinatorID, repository.RoleCoordinator, "", nil, nil)
	registry.Register(originalLiveProcess)

	// Spawner that fails
	spawner := &mockProcessSpawner{
		spawnErr: errors.New("spawn failed"),
	}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, registry, handler.WithReplaceSpawner(spawner))

	cmd := command.NewReplaceProcessCommand(command.SourceMCPTool, repository.CoordinatorID, "test")
	_, err := h.Handle(context.Background(), cmd)

	// Should fail
	require.Error(t, err)

	// Registry should still have the original process
	registeredProcess := registry.Get(repository.CoordinatorID)
	assert.NotNil(t, registeredProcess)
	assert.Same(t, originalLiveProcess, registeredProcess)
}

// ===========================================================================
// ReplaceProcessHandler Workflow-Aware Prompt Tests
// ===========================================================================

// mockWorkflowStateProvider provides configurable workflow state for testing.
type mockWorkflowStateProvider struct {
	workflowState *workflow.WorkflowState
	err           error
}

func (m *mockWorkflowStateProvider) GetActiveWorkflowState() (*workflow.WorkflowState, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.workflowState, nil
}

func TestReplaceProcessHandler_AutoRefreshWithActiveWorkflow_UsesContinuationPrompt(t *testing.T) {
	// Test: auto_refresh with active workflow uses continuation prompt
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}

	activeWorkflow := &workflow.WorkflowState{
		WorkflowID:      "test-workflow",
		WorkflowName:    "Test Workflow",
		WorkflowContent: "# Test workflow content",
	}
	workflowProvider := &mockWorkflowStateProvider{workflowState: activeWorkflow}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		handler.WithWorkflowStateProvider(workflowProvider),
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.CoordinatorID, "context_exceeded_auto_refresh")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called with continuation prompt
	require.Len(t, spawner.spawnCalls, 1)
	call := spawner.spawnCalls[0]
	assert.Contains(t, call.InitialPromptOverride, "[CONTEXT REFRESH - WORKFLOW CONTINUATION]")
	assert.Contains(t, call.InitialPromptOverride, "Test Workflow")
	assert.Contains(t, call.InitialPromptOverride, "# Test workflow content")
	assert.Contains(t, call.InitialPromptOverride, "Do NOT wait for user input")
}

func TestReplaceProcessHandler_AutoRefreshWithoutWorkflow_UsesStandardPrompt(t *testing.T) {
	// Test: auto_refresh without workflow uses standard prompt
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}

	// No active workflow
	workflowProvider := &mockWorkflowStateProvider{workflowState: nil}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		handler.WithWorkflowStateProvider(workflowProvider),
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.CoordinatorID, "context_exceeded_auto_refresh")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called with standard prompt
	require.Len(t, spawner.spawnCalls, 1)
	call := spawner.spawnCalls[0]
	expectedPrompt := prompt.BuildReplacePrompt()
	assert.Equal(t, expectedPrompt, call.InitialPromptOverride)
	assert.Contains(t, call.InitialPromptOverride, "[CONTEXT REFRESH - NEW SESSION]")
}

func TestReplaceProcessHandler_NilWorkflowProvider_UsesStandardPrompt(t *testing.T) {
	// Test: nil session/provider falls back to standard prompt
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	// No workflow provider configured
	h := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		// Note: No WithWorkflowStateProvider call
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.CoordinatorID, "context_exceeded_auto_refresh")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called with standard prompt
	require.Len(t, spawner.spawnCalls, 1)
	call := spawner.spawnCalls[0]
	expectedPrompt := prompt.BuildReplacePrompt()
	assert.Equal(t, expectedPrompt, call.InitialPromptOverride)
}

func TestReplaceProcessHandler_WorkflowProviderError_UsesStandardPrompt(t *testing.T) {
	// Test: workflow provider error falls back to standard prompt
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}

	workflowProvider := &mockWorkflowStateProvider{err: errors.New("failed to read workflow state")}

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		handler.WithWorkflowStateProvider(workflowProvider),
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.CoordinatorID, "context_exceeded_auto_refresh")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called with standard prompt (graceful fallback)
	require.Len(t, spawner.spawnCalls, 1)
	call := spawner.spawnCalls[0]
	expectedPrompt := prompt.BuildReplacePrompt()
	assert.Equal(t, expectedPrompt, call.InitialPromptOverride)
}

// ===========================================================================
// SessionDirProvider Option Tests
// ===========================================================================

// mockSessionDirProvider is a mock implementation of SessionDirProvider for testing.
type mockSessionDirProvider struct {
	sessionDir string
}

func (m *mockSessionDirProvider) GetSessionDir() string {
	return m.sessionDir
}

func TestWithSessionDirProvider_SetsProvider(t *testing.T) {
	// Test: verify option sets the provider on handler
	processRepo, _ := setupProcessRepos()

	provider := &mockSessionDirProvider{sessionDir: "/test/session/dir"}

	h := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithSessionDirProvider(provider),
	)

	// The handler should have the provider set.
	// We can verify this indirectly since the field is unexported,
	// but since the option pattern is simple and there's no side-effect
	// we can only test that it doesn't panic and the handler is usable.
	assert.NotNil(t, h)
}

func TestWithSessionDirProvider_Nil_NoError(t *testing.T) {
	// Test: verify nil provider doesn't cause panic
	processRepo, _ := setupProcessRepos()

	// Passing nil should not panic
	h := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithSessionDirProvider(nil),
	)

	// Handler should be created successfully
	assert.NotNil(t, h)

	// Handler should still be usable for non-observer operations
	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	spawner := &mockProcessSpawner{}
	h = handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		handler.WithSessionDirProvider(nil),
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.CoordinatorID, "user_requested")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)
}

// statusCapturingSpawner captures the process status during spawn for testing
type statusCapturingSpawner struct {
	processRepo    *repository.MemoryProcessRepository
	processID      string
	capturedStatus *repository.ProcessStatus
}

func (s *statusCapturingSpawner) SpawnProcess(ctx context.Context, id string, role repository.ProcessRole, opts handler.SpawnOptions) (*process.Process, error) {
	// Capture the status at the time of spawn
	proc, err := s.processRepo.Get(s.processID)
	if err == nil {
		*s.capturedStatus = proc.Status
	}
	return nil, nil
}

// mockProcessSpawnerWithProcess returns a specific process instance
type mockProcessSpawnerWithProcess struct {
	returnProcess *process.Process
}

func (m *mockProcessSpawnerWithProcess) SpawnProcess(ctx context.Context, id string, role repository.ProcessRole, opts handler.SpawnOptions) (*process.Process, error) {
	return m.returnProcess, nil
}

// ===========================================================================
// ReplaceProcessHandler Observer Tests
// ===========================================================================

func TestReplaceObserver_SpawnBeforeRetirePattern(t *testing.T) {
	// Test: verify spawn happens before old observer is stopped
	// We verify this by using a spawner that captures the observer status when called
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()

	var statusDuringSpawn repository.ProcessStatus

	// Custom spawner that captures status during spawn
	customSpawner := &statusCapturingSpawner{
		processRepo:    processRepo,
		processID:      repository.ObserverID,
		capturedStatus: &statusDuringSpawn,
	}

	obs := &repository.Process{
		ID:     repository.ObserverID,
		Role:   repository.RoleObserver,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(obs)

	h := handler.NewReplaceProcessHandler(processRepo, registry,
		handler.WithReplaceSpawner(customSpawner),
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.ObserverID, "context_exceeded_auto_refresh")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify StatusRetiring was set when spawn was called (spawn-before-retire pattern)
	assert.Equal(t, repository.StatusRetiring, statusDuringSpawn)

	// Verify new observer is Ready
	newObs, _ := processRepo.Get(repository.ObserverID)
	assert.Equal(t, repository.StatusReady, newObs.Status)

	// Verify events emitted
	require.Len(t, result.Events, 2)
	retiredEvent := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.ProcessStatusChange, retiredEvent.Type)
	assert.Equal(t, events.ProcessStatusRetired, retiredEvent.Status)
	assert.Equal(t, events.RoleObserver, retiredEvent.Role)

	spawnedEvent := result.Events[1].(events.ProcessEvent)
	assert.Equal(t, events.ProcessSpawned, spawnedEvent.Type)
	assert.Equal(t, events.RoleObserver, spawnedEvent.Role)
}

func TestReplaceObserver_RestoresOldOnSpawnFailure(t *testing.T) {
	// Test: verify old observer is restored to Ready if spawn fails
	// This is the critical safety test: spawn fails, old observer recovers
	processRepo, _ := setupProcessRepos()
	registry := process.NewProcessRegistry()
	spawner := &mockProcessSpawner{
		spawnErr: errors.New("spawn failed"),
	}

	obs := &repository.Process{
		ID:     repository.ObserverID,
		Role:   repository.RoleObserver,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(obs)

	h := handler.NewReplaceProcessHandler(processRepo, registry,
		handler.WithReplaceSpawner(spawner),
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.ObserverID, "context_exceeded")
	result, err := h.Handle(context.Background(), cmd)

	// Should return error
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to spawn new observer")

	// Critical: Old observer should be restored to StatusReady
	restoredObs, _ := processRepo.Get(repository.ObserverID)
	assert.Equal(t, repository.StatusReady, restoredObs.Status)
}

func TestReplaceObserver_UsesResumePrompt(t *testing.T) {
	// Test: verify resume prompt is passed to spawner with session directory
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}
	sessionDirProvider := &mockSessionDirProvider{sessionDir: "/test/sessions/workflow-123"}

	obs := &repository.Process{
		ID:     repository.ObserverID,
		Role:   repository.RoleObserver,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(obs)

	h := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		handler.WithSessionDirProvider(sessionDirProvider),
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.ObserverID, "context_exceeded_auto_refresh")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called with observer role
	require.Len(t, spawner.spawnCalls, 1)
	assert.Equal(t, repository.ObserverID, spawner.spawnCalls[0].ID)
	assert.Equal(t, repository.RoleObserver, spawner.spawnCalls[0].Role)

	// Verify the resume prompt was passed and contains the session directory
	assert.NotEmpty(t, spawner.spawnCalls[0].InitialPromptOverride)
	assert.Contains(t, spawner.spawnCalls[0].InitialPromptOverride, "/test/sessions/workflow-123")
	assert.Contains(t, spawner.spawnCalls[0].InitialPromptOverride, "OBSERVER CONTEXT REFRESH")
}

func TestReplaceObserver_FallbackPrompt_WhenNoSessionDir(t *testing.T) {
	// Test: verify fallback when sessionDirProvider is nil or returns empty
	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}

	obs := &repository.Process{
		ID:     repository.ObserverID,
		Role:   repository.RoleObserver,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(obs)

	// Test with nil sessionDirProvider
	h := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		// No session dir provider
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.ObserverID, "context_exceeded_auto_refresh")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify spawner was called
	require.Len(t, spawner.spawnCalls, 1)

	// Verify the resume prompt was still passed (fallback prompt)
	assert.NotEmpty(t, spawner.spawnCalls[0].InitialPromptOverride)
	// The prompt should still contain the recovery instructions
	assert.Contains(t, spawner.spawnCalls[0].InitialPromptOverride, "OBSERVER CONTEXT REFRESH")
	assert.Contains(t, spawner.spawnCalls[0].InitialPromptOverride, "fabric_history")
}

// ===========================================================================
// Observer Replacement Integration Tests
// ===========================================================================
// These tests verify end-to-end Observer replacement flow from context exhaustion
// detection through new observer spawning with resume prompt.

func TestObserverReplacement_EndToEnd(t *testing.T) {
	// Integration test: Full flow from context exhaustion to new observer
	// This tests the complete chain:
	// 1. ProcessTurnCompleteHandler detects context exhaustion
	// 2. Creates ReplaceProcessCommand as follow-up
	// 3. ReplaceProcessHandler spawns new observer with resume prompt
	// 4. Old observer marked Retired, new observer Ready

	// Setup repositories
	processRepo, queueRepo := setupProcessRepos()
	spawner := &mockProcessSpawner{}
	sessionDirProvider := &mockSessionDirProvider{sessionDir: "/test/sessions/workflow-e2e"}

	// Create observer in Working status (about to complete turn with error)
	observer := &repository.Process{
		ID:               repository.ObserverID,
		Role:             repository.RoleObserver,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(observer)

	// Step 1: Process turn complete with context exhaustion
	turnCompleteHandler := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)
	contextErr := &process.ContextExceededError{}
	turnCmd := command.NewProcessTurnCompleteCommand(repository.ObserverID, false, nil, contextErr)

	turnResult, err := turnCompleteHandler.Handle(context.Background(), turnCmd)
	require.NoError(t, err)
	require.True(t, turnResult.Success)

	// Verify turn complete handler created a ReplaceProcessCommand
	require.Len(t, turnResult.FollowUp, 1, "should have ReplaceProcessCommand as follow-up")
	replaceCmd, ok := turnResult.FollowUp[0].(*command.ReplaceProcessCommand)
	require.True(t, ok, "follow-up should be ReplaceProcessCommand")
	assert.Equal(t, repository.ObserverID, replaceCmd.ProcessID)
	assert.Equal(t, "context_exceeded_auto_refresh", replaceCmd.Reason)

	// Verify observer is now Failed (intermediate state)
	failedObs, err := processRepo.Get(repository.ObserverID)
	require.NoError(t, err)
	assert.Equal(t, repository.StatusFailed, failedObs.Status)

	// Step 2: Execute the ReplaceProcessCommand
	replaceHandler := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		handler.WithSessionDirProvider(sessionDirProvider),
	)

	replaceResult, err := replaceHandler.Handle(context.Background(), replaceCmd)
	require.NoError(t, err)
	require.True(t, replaceResult.Success)

	// Verify new observer was spawned with correct parameters
	require.Len(t, spawner.spawnCalls, 1)
	assert.Equal(t, repository.ObserverID, spawner.spawnCalls[0].ID)
	assert.Equal(t, repository.RoleObserver, spawner.spawnCalls[0].Role)

	// Verify resume prompt was passed (not idle prompt)
	assert.Contains(t, spawner.spawnCalls[0].InitialPromptOverride, "OBSERVER CONTEXT REFRESH")
	assert.Contains(t, spawner.spawnCalls[0].InitialPromptOverride, "/test/sessions/workflow-e2e")

	// Verify result data
	resultData := replaceResult.Data.(*handler.ReplaceProcessResult)
	assert.Equal(t, repository.ObserverID, resultData.OldProcessID)
	assert.Equal(t, repository.ObserverID, resultData.NewProcessID)
	assert.Equal(t, repository.RoleObserver, resultData.Role)

	// Verify new observer is Ready
	newObs, err := processRepo.Get(repository.ObserverID)
	require.NoError(t, err)
	assert.Equal(t, repository.StatusReady, newObs.Status)
}

func TestObserverReplacement_EventSequence(t *testing.T) {
	// Integration test: Verify events are emitted in correct order
	// Expected sequence:
	// 1. ProcessAutoRefreshRequired (from turn complete - for TUI notification)
	// 2. ProcessStatusChange (old observer → Retired)
	// 3. ProcessSpawned (new observer)

	// Setup repositories
	processRepo, queueRepo := setupProcessRepos()
	spawner := &mockProcessSpawner{}
	sessionDirProvider := &mockSessionDirProvider{sessionDir: "/test/sessions/events"}

	observer := &repository.Process{
		ID:               repository.ObserverID,
		Role:             repository.RoleObserver,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	}
	processRepo.AddProcess(observer)

	// Phase 1: Turn complete - should emit ProcessAutoRefreshRequired
	turnCompleteHandler := handler.NewProcessTurnCompleteHandler(processRepo, queueRepo)
	contextErr := &process.ContextExceededError{}
	turnCmd := command.NewProcessTurnCompleteCommand(repository.ObserverID, false, nil, contextErr)

	turnResult, err := turnCompleteHandler.Handle(context.Background(), turnCmd)
	require.NoError(t, err)

	// Verify ProcessAutoRefreshRequired was emitted
	require.NotEmpty(t, turnResult.Events)
	var foundAutoRefresh bool
	for _, evt := range turnResult.Events {
		if pe, ok := evt.(events.ProcessEvent); ok && pe.Type == events.ProcessAutoRefreshRequired {
			foundAutoRefresh = true
			assert.Equal(t, repository.ObserverID, pe.ProcessID)
			assert.Equal(t, events.RoleObserver, pe.Role)
			assert.Equal(t, events.ProcessStatusFailed, pe.Status)
		}
	}
	assert.True(t, foundAutoRefresh, "ProcessAutoRefreshRequired event should be emitted")

	// Phase 2: Execute replace command - should emit status change and spawned events
	replaceCmd := turnResult.FollowUp[0].(*command.ReplaceProcessCommand)
	replaceHandler := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		handler.WithSessionDirProvider(sessionDirProvider),
	)

	replaceResult, err := replaceHandler.Handle(context.Background(), replaceCmd)
	require.NoError(t, err)

	// Verify replace handler emitted 2 events in correct order
	require.Len(t, replaceResult.Events, 2, "should have 2 events from replace handler")

	// Event 1: ProcessStatusChange (old observer retired)
	retiredEvent, ok := replaceResult.Events[0].(events.ProcessEvent)
	require.True(t, ok, "first event should be ProcessEvent")
	assert.Equal(t, events.ProcessStatusChange, retiredEvent.Type)
	assert.Equal(t, events.ProcessStatusRetired, retiredEvent.Status)
	assert.Equal(t, events.RoleObserver, retiredEvent.Role)

	// Event 2: ProcessSpawned (new observer)
	spawnedEvent, ok := replaceResult.Events[1].(events.ProcessEvent)
	require.True(t, ok, "second event should be ProcessEvent")
	assert.Equal(t, events.ProcessSpawned, spawnedEvent.Type)
	assert.Equal(t, repository.ObserverID, spawnedEvent.ProcessID)
	assert.Equal(t, events.RoleObserver, spawnedEvent.Role)
}

func TestObserverReplacement_NotesFilePreserved(t *testing.T) {
	// Integration test: Verify resume prompt instructs NOT to recreate notes file
	// The Observer's accumulated context is in notes file - it must NOT be recreated.
	// Resume prompt should:
	// - Reference the existing notes file path
	// - Instruct reading (not creating) the notes file
	// - NOT contain "Create your session notes file"

	processRepo, _ := setupProcessRepos()
	spawner := &mockProcessSpawner{}
	sessionDir := "/test/sessions/workflow-notes"
	sessionDirProvider := &mockSessionDirProvider{sessionDir: sessionDir}

	observer := &repository.Process{
		ID:     repository.ObserverID,
		Role:   repository.RoleObserver,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(observer)

	replaceHandler := handler.NewReplaceProcessHandler(processRepo, nil,
		handler.WithReplaceSpawner(spawner),
		handler.WithSessionDirProvider(sessionDirProvider),
	)

	cmd := command.NewReplaceProcessCommand(command.SourceInternal, repository.ObserverID, "context_exceeded_auto_refresh")
	result, err := replaceHandler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Len(t, spawner.spawnCalls, 1)

	resumePrompt := spawner.spawnCalls[0].InitialPromptOverride

	// Verify notes file path is included in resume prompt
	expectedNotesPath := sessionDir + "/observer/observer_notes.md"
	assert.Contains(t, resumePrompt, expectedNotesPath,
		"resume prompt should contain the full notes file path")

	// Verify prompt instructs reading the existing notes file
	assert.Contains(t, resumePrompt, "Read your observer notes",
		"resume prompt should instruct reading notes")

	// Verify prompt does NOT instruct creating a new notes file
	assert.NotContains(t, resumePrompt, "Create your session notes file",
		"resume prompt should NOT instruct creating notes file")

	// Verify prompt does NOT instruct re-attaching (one-time on startup)
	assert.NotContains(t, resumePrompt, "Attach the notes file",
		"resume prompt should NOT instruct re-attaching notes file")

	// Verify prompt contains DO NOT instructions for file preservation
	assert.Contains(t, resumePrompt, "Do NOT",
		"resume prompt should have explicit DO NOT instructions")
	assert.Contains(t, resumePrompt, "Create a new notes file",
		"resume prompt should explicitly say don't create new notes file")
}

// ===========================================================================
// PauseProcessHandler Tests
// ===========================================================================

func TestPauseProcessHandler_PauseFromReady_TransitionsToPaused(t *testing.T) {
	processRepo, _ := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewPauseProcessHandler(processRepo)

	cmd := command.NewPauseProcessCommand(command.SourceUser, repository.CoordinatorID, "user requested pause")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify status updated to Paused
	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, repository.StatusPaused, updated.Status)

	// Verify result
	pauseResult := result.Data.(*handler.PauseProcessResult)
	assert.Equal(t, repository.CoordinatorID, pauseResult.ProcessID)
	assert.False(t, pauseResult.WasNoOp)
}

func TestPauseProcessHandler_PauseFromWorking_TransitionsToPaused(t *testing.T) {
	processRepo, _ := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(coord)

	h := handler.NewPauseProcessHandler(processRepo)

	cmd := command.NewPauseProcessCommand(command.SourceUser, repository.CoordinatorID, "")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, repository.StatusPaused, updated.Status)
}

func TestPauseProcessHandler_PauseWorkerFromReady_TransitionsToPaused(t *testing.T) {
	processRepo, _ := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
		TaskID: "task-123",
	}
	processRepo.AddProcess(worker)

	h := handler.NewPauseProcessHandler(processRepo)

	cmd := command.NewPauseProcessCommand(command.SourceUser, "worker-1", "")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusPaused, updated.Status)
}

func TestPauseProcessHandler_AlreadyPaused_ReturnsSuccessNoOp(t *testing.T) {
	processRepo, _ := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusPaused,
	}
	processRepo.AddProcess(coord)

	h := handler.NewPauseProcessHandler(processRepo)

	cmd := command.NewPauseProcessCommand(command.SourceUser, repository.CoordinatorID, "")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	pauseResult := result.Data.(*handler.PauseProcessResult)
	assert.True(t, pauseResult.WasNoOp)
}

func TestPauseProcessHandler_EmitsProcessStatusChangeEvent(t *testing.T) {
	processRepo, _ := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewPauseProcessHandler(processRepo)

	cmd := command.NewPauseProcessCommand(command.SourceUser, repository.CoordinatorID, "")
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	require.Len(t, result.Events, 1)
	event := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.ProcessStatusChange, event.Type)
	assert.Equal(t, repository.CoordinatorID, event.ProcessID)
	assert.Equal(t, events.ProcessStatusPaused, event.Status)
	assert.Equal(t, events.RoleCoordinator, event.Role)
}

func TestPauseProcessHandler_UnknownProcess_ReturnsError(t *testing.T) {
	processRepo, _ := setupProcessRepos()

	h := handler.NewPauseProcessHandler(processRepo)

	cmd := command.NewPauseProcessCommand(command.SourceUser, "unknown", "")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrProcessNotFound)
}

func TestPauseProcessHandler_RetiredProcess_ReturnsError(t *testing.T) {
	processRepo, _ := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusRetired,
	}
	processRepo.AddProcess(worker)

	h := handler.NewPauseProcessHandler(processRepo)

	cmd := command.NewPauseProcessCommand(command.SourceUser, "worker-1", "")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrProcessRetired)
}

// ===========================================================================
// ResumeProcessHandler Tests
// ===========================================================================

func TestResumeProcessHandler_ResumeFromPaused_TransitionsToReady(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusPaused,
	}
	processRepo.AddProcess(coord)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, repository.CoordinatorID)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	// Verify status updated to Ready
	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.Equal(t, repository.StatusReady, updated.Status)

	// Verify result
	resumeResult := result.Data.(*handler.ResumeProcessResult)
	assert.Equal(t, repository.CoordinatorID, resumeResult.ProcessID)
	assert.False(t, resumeResult.WasNoOp)
}

func TestResumeProcessHandler_ResumeWorker_TransitionsToReady(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusPaused,
		TaskID: "task-123",
	}
	processRepo.AddProcess(worker)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, "worker-1")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusReady, updated.Status)
}

func TestResumeProcessHandler_ResumeFromStopped_TransitionsToReady(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusStopped,
		TaskID: "task-123",
	}
	processRepo.AddProcess(worker)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, "worker-1")
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	updated, _ := processRepo.Get("worker-1")
	assert.Equal(t, repository.StatusReady, updated.Status)

	resumeResult := result.Data.(*handler.ResumeProcessResult)
	assert.False(t, resumeResult.WasNoOp)
}

func TestResumeProcessHandler_AlreadyReady_ReturnsSuccessNoOp(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusReady,
	}
	processRepo.AddProcess(coord)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, repository.CoordinatorID)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	resumeResult := result.Data.(*handler.ResumeProcessResult)
	assert.True(t, resumeResult.WasNoOp)
}

func TestResumeProcessHandler_AlreadyWorking_ReturnsSuccessNoOp(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusWorking,
	}
	processRepo.AddProcess(coord)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, repository.CoordinatorID)
	result, err := h.Handle(context.Background(), cmd)

	require.NoError(t, err)
	assert.True(t, result.Success)

	resumeResult := result.Data.(*handler.ResumeProcessResult)
	assert.True(t, resumeResult.WasNoOp)
}

func TestResumeProcessHandler_EmitsProcessStatusChangeEvent(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusPaused,
	}
	processRepo.AddProcess(coord)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, repository.CoordinatorID)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	require.Len(t, result.Events, 1)
	event := result.Events[0].(events.ProcessEvent)
	assert.Equal(t, events.ProcessStatusChange, event.Type)
	assert.Equal(t, repository.CoordinatorID, event.ProcessID)
	assert.Equal(t, events.ProcessStatusReady, event.Status)
	assert.Equal(t, events.RoleCoordinator, event.Role)
}

func TestResumeProcessHandler_TriggersQueueDrainWhenMessagesPending(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusPaused,
	}
	processRepo.AddProcess(coord)

	// Queue a message while paused
	queue := queueRepo.GetOrCreate(repository.CoordinatorID)
	_ = queue.Enqueue("pending message", repository.SenderUser)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, repository.CoordinatorID)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// Verify follow-up command to deliver queued messages
	require.Len(t, result.FollowUp, 1)
	deliverCmd := result.FollowUp[0].(*command.DeliverProcessQueuedCommand)
	assert.Equal(t, repository.CoordinatorID, deliverCmd.ProcessID)

	// Verify result indicates queued delivery
	resumeResult := result.Data.(*handler.ResumeProcessResult)
	assert.True(t, resumeResult.QueuedDelivery)
}

func TestResumeProcessHandler_NoQueueDrainWhenQueueEmpty(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	coord := &repository.Process{
		ID:     repository.CoordinatorID,
		Role:   repository.RoleCoordinator,
		Status: repository.StatusPaused,
	}
	processRepo.AddProcess(coord)

	// No messages in queue

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, repository.CoordinatorID)
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	// No follow-up commands
	assert.Empty(t, result.FollowUp)

	resumeResult := result.Data.(*handler.ResumeProcessResult)
	assert.False(t, resumeResult.QueuedDelivery)
}

func TestResumeProcessHandler_UnknownProcess_ReturnsError(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, "unknown")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrProcessNotFound)
}

func TestResumeProcessHandler_RetiredProcess_ReturnsError(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusRetired,
	}
	processRepo.AddProcess(worker)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, "worker-1")
	result, err := h.Handle(context.Background(), cmd)

	assert.Nil(t, result)
	assert.ErrorIs(t, err, handler.ErrProcessRetired)
}

func TestResumeProcessHandler_UpdatesLastActivityAt(t *testing.T) {
	processRepo, queueRepo := setupProcessRepos()

	before := time.Now().Add(-time.Hour)
	coord := &repository.Process{
		ID:             repository.CoordinatorID,
		Role:           repository.RoleCoordinator,
		Status:         repository.StatusPaused,
		LastActivityAt: before,
	}
	processRepo.AddProcess(coord)

	h := handler.NewResumeProcessHandler(processRepo, queueRepo)

	cmd := command.NewResumeProcessCommand(command.SourceUser, repository.CoordinatorID)
	_, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)

	updated, _ := processRepo.Get(repository.CoordinatorID)
	assert.True(t, updated.LastActivityAt.After(before))
}

// ===========================================================================
// BuildReplacePrompt Tests (v2 version)
// ===========================================================================

func TestBuildReplacePrompt_ContainsHandoffInstructions(t *testing.T) {
	p := prompt.BuildReplacePrompt()

	// Should mention reading the handoff message
	assert.Contains(t, p, "READ THE HANDOFF FIRST")
	assert.Contains(t, p, "handoff message")
	assert.Contains(t, p, "previous coordinator")
	assert.Contains(t, p, "fabric_inbox")
}

func TestBuildReplacePrompt_WaitsForUser(t *testing.T) {
	p := prompt.BuildReplacePrompt()

	// Should instruct waiting for user direction
	assert.Contains(t, p, "Wait for the user to provide direction")
	assert.Contains(t, p, "Do NOT assign tasks")
	assert.Contains(t, p, "Do NOT")
	assert.Contains(t, p, "until the user tells you what to do")
}

func TestBuildReplacePrompt_NoImmediateActions(t *testing.T) {
	p := prompt.BuildReplacePrompt()

	// Should NOT contain the old "IMMEDIATE ACTIONS REQUIRED" section
	assert.NotContains(t, p, "IMMEDIATE ACTIONS REQUIRED")

	// Should still be a valid prompt with header
	assert.Contains(t, p, "[CONTEXT REFRESH - NEW SESSION]")
	assert.Contains(t, p, "WHAT TO DO NOW")
}
