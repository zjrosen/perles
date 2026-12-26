package process

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/metrics"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
)

// mockProcess implements client.HeadlessProcess for testing.
type mockProcess struct {
	sessionRef string
	status     client.ProcessStatus
	events     chan client.OutputEvent
	errors     chan error
	cancelled  bool
	waited     bool
	workDir    string
}

func newMockHeadlessProcess() *mockProcess {
	return &mockProcess{
		sessionRef: "test-session-123",
		status:     client.StatusRunning,
		events:     make(chan client.OutputEvent, 10),
		errors:     make(chan error, 10),
		workDir:    "/test/dir",
	}
}

func (m *mockProcess) Events() <-chan client.OutputEvent { return m.events }
func (m *mockProcess) Errors() <-chan error              { return m.errors }
func (m *mockProcess) SessionRef() string                { return m.sessionRef }
func (m *mockProcess) Status() client.ProcessStatus      { return m.status }
func (m *mockProcess) IsRunning() bool                   { return m.status == client.StatusRunning }
func (m *mockProcess) WorkDir() string                   { return m.workDir }
func (m *mockProcess) PID() int                          { return 12345 }
func (m *mockProcess) Cancel() error {
	m.cancelled = true
	m.status = client.StatusCancelled
	return nil
}
func (m *mockProcess) Wait() error {
	m.waited = true
	return nil
}

// Complete simulates process completion by closing both channels.
// This matches the real claude.Process behavior where waitForCompletion
// closes the errors channel after the process exits.
func (m *mockProcess) Complete() {
	close(m.events)
	close(m.errors)
}

// mockCommandSubmitter implements CommandSubmitter for testing.
type mockCommandSubmitter struct {
	submitted []command.Command
	mu        sync.Mutex
}

func (m *mockCommandSubmitter) Submit(cmd command.Command) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.submitted = append(m.submitted, cmd)
}

func (m *mockCommandSubmitter) getSubmitted() []command.Command {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.submitted
}

// ===========================================================================
// Constructor Tests
// ===========================================================================

func TestNew_CreatesProcessWithCorrectIDAndRole(t *testing.T) {
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()

	// Test coordinator role
	coordProc := New(repository.CoordinatorID, repository.RoleCoordinator, proc, submitter, eventBus)
	assert.Equal(t, repository.CoordinatorID, coordProc.ID)
	assert.Equal(t, repository.RoleCoordinator, coordProc.Role)

	// Test worker role
	workerProc := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	assert.Equal(t, "worker-1", workerProc.ID)
	assert.Equal(t, repository.RoleWorker, workerProc.Role)
}

func TestNew_InitializesOutputBuffer(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	assert.NotNil(t, p.Output())
	assert.Equal(t, DefaultOutputBufferCapacity, p.Output().Capacity())
}

func TestNew_CreatesCancelableContext(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	assert.NotNil(t, p.ctx)
	assert.NotNil(t, p.cancel)

	// Verify context is not already cancelled
	select {
	case <-p.ctx.Done():
		require.FailNow(t, "context should not be done yet")
	default:
		// OK
	}
}

func TestNew_InitializesEmptyMetrics(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	m := p.Metrics()
	assert.NotNil(t, m)
	assert.Equal(t, 0, m.TokensUsed)
	assert.Equal(t, 0, m.OutputTokens)
}

// ===========================================================================
// Dormant Process Tests
// ===========================================================================

func TestNewDormant_CreatesProcessWithSessionID(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()

	p := NewDormant("coordinator", repository.RoleCoordinator, "saved-session-123", submitter, eventBus)

	assert.Equal(t, "coordinator", p.ID)
	assert.Equal(t, repository.RoleCoordinator, p.Role)
	assert.Equal(t, "saved-session-123", p.SessionID())
}

func TestNewDormant_HasNoLiveProcess(t *testing.T) {
	p := NewDormant("worker-1", repository.RoleWorker, "session-abc", nil, nil)

	// proc should be nil (no live subprocess)
	assert.Nil(t, p.proc)
}

func TestNewDormant_EventDoneIsPreClosed(t *testing.T) {
	p := NewDormant("worker-1", repository.RoleWorker, "session-abc", nil, nil)

	// eventDone should be already closed so Resume() doesn't block
	select {
	case <-p.eventDone:
		// Good - channel is closed
	default:
		require.FailNow(t, "eventDone should be pre-closed for dormant process")
	}
}

func TestNewDormant_CanBeResumed(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()

	// Create dormant process
	p := NewDormant("worker-1", repository.RoleWorker, "saved-session-123", submitter, eventBus)

	// Create a new mock process to attach
	newProc := newMockHeadlessProcess()

	// Resume should not block (eventDone is pre-closed)
	done := make(chan struct{})
	go func() {
		p.Resume(newProc)
		close(done)
	}()

	select {
	case <-done:
		// Good - Resume completed
	case <-time.After(time.Second):
		require.FailNow(t, "Resume should not block for dormant process")
	}

	// Verify the process is now attached
	assert.Equal(t, newProc, p.proc)

	// Clean up - complete the new process
	newProc.Complete()

	// Wait for event loop to finish
	select {
	case <-p.eventDone:
		// Good
	case <-time.After(time.Second):
		require.FailNow(t, "event loop should complete after process completion")
	}
}

func TestNewDormant_PreservesSessionIDAfterResume(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()

	// Create dormant process with session ID
	p := NewDormant("coordinator", repository.RoleCoordinator, "original-session-123", submitter, eventBus)

	// Verify session ID is set
	assert.Equal(t, "original-session-123", p.SessionID())

	// Resume with new process
	newProc := newMockHeadlessProcess()
	p.Resume(newProc)

	// Session ID should still be the original (until init event updates it)
	assert.Equal(t, "original-session-123", p.SessionID())

	// Clean up
	newProc.Complete()
	<-p.eventDone
}

// ===========================================================================
// Event Loop Tests
// ===========================================================================

func TestStart_BeginsProcessingEvents(t *testing.T) {
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// Give the goroutine a moment to start
	time.Sleep(10 * time.Millisecond)

	// Close events to complete the event loop
	proc.Complete()

	// Wait for completion
	select {
	case <-p.eventDone:
		// Success
	case <-time.After(time.Second):
		require.FailNow(t, "event loop did not complete")
	}
}

func TestEventLoop_HandlesOutputEvents(t *testing.T) {
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// Send an assistant output event
	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		Message: &client.MessageContent{
			Content: []client.ContentBlock{
				{Type: "text", Text: "Hello from AI"},
			},
		},
	}

	// Give it time to process
	time.Sleep(20 * time.Millisecond)

	// Output should be in the buffer
	lines := p.Output().Lines()
	require.Contains(t, lines, "Hello from AI")

	// Clean up
	proc.Complete()
	<-p.eventDone
}

func TestEventLoop_HandlesAssistantToolUseBlocks(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		Message: &client.MessageContent{
			Role: "assistant",
			Content: []client.ContentBlock{
				{Type: "text", Text: "Let me read that file."},
				{
					Type:  "tool_use",
					ID:    "toolu_123",
					Name:  "Read",
					Input: []byte(`{"file_path":"main.go"}`),
				},
			},
		},
	}

	time.Sleep(20 * time.Millisecond)

	lines := p.Output().Lines()
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], "Let me read that file.")
	assert.Contains(t, lines[1], "Read")

	proc.Complete()
	<-p.eventDone
}

func TestEventLoop_ExitsOnContextCancel(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	// Give goroutine time to start
	time.Sleep(10 * time.Millisecond)

	// Cancel context
	p.cancel()

	// Should exit
	select {
	case <-p.eventDone:
		// Success
	case <-time.After(time.Second):
		require.FailNow(t, "event loop did not exit on context cancel")
	}
}

func TestEventLoop_CallsHandleProcessCompleteOnChannelClose(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusCompleted
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, nil)
	p.Start()

	// Close events to trigger completion
	proc.Complete()
	<-p.eventDone

	// Process should have been waited on
	require.True(t, proc.waited)
}

func TestHandleOutputEvent_BuffersOutputLines(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	// Send multiple output events
	for i := 0; i < 5; i++ {
		proc.events <- client.OutputEvent{
			Type: client.EventAssistant,
			Message: &client.MessageContent{
				Content: []client.ContentBlock{
					{Type: "text", Text: "Line"},
				},
			},
		}
	}

	time.Sleep(50 * time.Millisecond)

	lines := p.Output().Lines()
	assert.Len(t, lines, 5)

	proc.Complete()
	<-p.eventDone
}

func TestHandleProcessComplete_SubmitsProcessTurnCompleteCommand(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusCompleted
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, nil)
	p.Start()

	proc.Complete()
	<-p.eventDone

	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)

	cmd, ok := submitted[0].(*command.ProcessTurnCompleteCommand)
	require.True(t, ok)
	assert.Equal(t, "worker-1", cmd.ProcessID)
}

func TestHandleProcessComplete_SetsSucceededTrueForStatusCompleted(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusCompleted
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, nil)
	p.Start()

	proc.Complete()
	<-p.eventDone

	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)

	cmd := submitted[0].(*command.ProcessTurnCompleteCommand)
	assert.True(t, cmd.Succeeded)
}

func TestHandleProcessComplete_SetsSucceededFalseForInFlightError(t *testing.T) {
	// This tests the scenario where the process exits cleanly (StatusCompleted)
	// but an in-flight API error occurred (e.g., "tool_use ids must be unique").
	// The turn should be marked as failed.
	proc := newMockHeadlessProcess()
	proc.status = client.StatusCompleted // Process exited cleanly
	eventBus := pubsub.NewBroker[any]()
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// Simulate an in-flight error (e.g., API returned is_error:true)
	p.handleInFlightError(errors.New("API Error: 400 tool_use ids must be unique"))

	proc.Complete()
	<-p.eventDone

	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)

	cmd := submitted[0].(*command.ProcessTurnCompleteCommand)
	assert.False(t, cmd.Succeeded, "Turn should fail when there's an in-flight error")
	assert.Contains(t, cmd.Error.Error(), "tool_use ids must be unique")
}

func TestHandleProcessComplete_SetsSucceededFalseForOtherStatuses(t *testing.T) {
	testCases := []client.ProcessStatus{
		client.StatusFailed,
		client.StatusCancelled,
		client.StatusRunning,
	}

	for _, status := range testCases {
		t.Run(status.String(), func(t *testing.T) {
			proc := newMockHeadlessProcess()
			proc.status = status
			submitter := &mockCommandSubmitter{}

			p := New("worker-1", repository.RoleWorker, proc, submitter, nil)
			p.Start()

			proc.Complete()
			<-p.eventDone

			submitted := submitter.getSubmitted()
			require.Len(t, submitted, 1)

			cmd := submitted[0].(*command.ProcessTurnCompleteCommand)
			assert.False(t, cmd.Succeeded)
		})
	}
}

func TestHandleError_DoesNotCrash(t *testing.T) {
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send an error (buffered channel, no goroutine needed)
	proc.errors <- &testError{msg: "test error"}

	time.Sleep(20 * time.Millisecond)

	// Should not have crashed
	proc.Complete()
	<-p.eventDone
}

func TestHandleProcessComplete_RestoresPreviousSessionIDOnFailure(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusFailed
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, nil)
	// Set a known good session ID (simulating a previous successful turn)
	p.setSessionID("valid-session-123")
	p.Start()

	// Simulate init event with a new (invalid) session ID
	// This happens when Claude can't find the session and creates a new one before failing
	proc.events <- client.OutputEvent{
		Type:      client.EventSystem,
		SubType:   "init",
		SessionID: "invalid-new-session-456",
	}
	time.Sleep(20 * time.Millisecond)

	// During event processing, the new session ID is set
	assert.Equal(t, "invalid-new-session-456", p.SessionID())

	// Now close events to trigger handleProcessComplete
	proc.Complete()
	<-p.eventDone

	// After process failure, the previous valid session ID should be restored
	assert.Equal(t, "valid-session-123", p.SessionID())
}

func TestHandleProcessComplete_ClearsSessionIDOnFailureWithNoPrevious(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusFailed
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, nil)
	// No previous session ID - this is a fresh worker
	p.Start()

	// Simulate init event with a new session ID that will be invalid
	proc.events <- client.OutputEvent{
		Type:      client.EventSystem,
		SubType:   "init",
		SessionID: "invalid-session-from-failed-start",
	}
	time.Sleep(20 * time.Millisecond)

	// During event processing, the new session ID is set
	assert.Equal(t, "invalid-session-from-failed-start", p.SessionID())

	// Now close events to trigger handleProcessComplete
	proc.Complete()
	<-p.eventDone

	// After process failure with no previous session, the session ID should be cleared
	assert.Empty(t, p.SessionID())
}

func TestHandleProcessComplete_KeepsSessionIDOnSuccess(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusCompleted
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, nil)
	p.Start()

	// Simulate init event with a valid session ID
	proc.events <- client.OutputEvent{
		Type:      client.EventSystem,
		SubType:   "init",
		SessionID: "valid-session-from-success",
	}
	time.Sleep(20 * time.Millisecond)

	proc.Complete()
	<-p.eventDone

	// On success, the session ID should be kept
	assert.Equal(t, "valid-session-from-success", p.SessionID())
}

// ===========================================================================
// State Access Tests
// ===========================================================================

func TestSessionID_ReturnsStoredSessionID(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	assert.Empty(t, p.SessionID())

	p.setSessionID("session-abc")
	assert.Equal(t, "session-abc", p.SessionID())
}

func TestSessionID_IsThreadSafe(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			p.setSessionID("session-" + string(rune(n)))
		}(i)
		go func() {
			defer wg.Done()
			_ = p.SessionID()
		}()
	}
	wg.Wait()
	// Test passes if no race detected
}

func TestMetrics_ReturnsTokenMetrics(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	m := p.Metrics()
	require.NotNil(t, m)

	// Update metrics
	p.setMetrics(&metrics.TokenMetrics{TokensUsed: 100, OutputTokens: 50})

	updated := p.Metrics()
	assert.Equal(t, 100, updated.TokensUsed)
	assert.Equal(t, 50, updated.OutputTokens)
}

func TestMetrics_IsThreadSafe(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			p.setMetrics(&metrics.TokenMetrics{TokensUsed: n})
		}(i)
		go func() {
			defer wg.Done()
			_ = p.Metrics()
		}()
	}
	wg.Wait()
}

func TestIsRunning_ReturnsTrueWhenProcessRunning(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusRunning

	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	assert.True(t, p.IsRunning())
}

func TestIsRunning_ReturnsFalseWhenProcessStopped(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusCompleted

	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	assert.False(t, p.IsRunning())
}

func TestIsRunning_ReturnsFalseWhenProcessNil(t *testing.T) {
	p := &Process{}
	assert.False(t, p.IsRunning())
}

func TestWorkDir_DelegatesToUnderlyingProcess(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.workDir = "/custom/dir"

	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	assert.Equal(t, "/custom/dir", p.WorkDir())
}

func TestWorkDir_ReturnsEmptyForNilProcess(t *testing.T) {
	p := &Process{}
	assert.Empty(t, p.WorkDir())
}

// ===========================================================================
// Stop Tests
// ===========================================================================

func TestStop_CancelsContext(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	// Start goroutine to close events after Stop cancels context
	go func() {
		<-p.ctx.Done()
		proc.Complete()
	}()

	p.Stop()

	// Context should be cancelled
	select {
	case <-p.ctx.Done():
		// Success
	default:
		require.FailNow(t, "context was not cancelled")
	}
}

func TestStop_IsIdempotent(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	go func() {
		<-p.ctx.Done()
		proc.Complete()
	}()

	// Call Stop multiple times - should not panic
	p.Stop()
	// Second call would block forever if eventDone was closed improperly
	// But since eventDone is already closed, this should be fast
}

func TestStop_WaitsForEventLoopToExit(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	done := make(chan struct{})
	go func() {
		// Delay closing events to verify Stop actually waits
		time.Sleep(50 * time.Millisecond)
		proc.Complete()
	}()

	go func() {
		p.Stop()
		close(done)
	}()

	select {
	case <-done:
		// Stop completed
	case <-time.After(2 * time.Second):
		require.FailNow(t, "Stop did not complete")
	}
}

func TestStop_CancelsUnderlyingProcess(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	p.Stop()

	assert.True(t, proc.cancelled, "Stop should cancel the underlying process")
}

// ===========================================================================
// Resume Tests
// ===========================================================================

func TestResume_SendsMessageToUnderlyingProcess(t *testing.T) {
	proc1 := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc1, nil, nil)
	p.Start()

	// Complete first event loop
	proc1.Complete()
	<-p.eventDone

	// Resume with new process
	proc2 := newMockHeadlessProcess()
	p.Resume(proc2)

	// Verify new process is active
	assert.Equal(t, client.StatusRunning, p.Status())

	proc2.Complete()
	<-p.eventDone
}

func TestResume_UpdatesSessionID(t *testing.T) {
	proc1 := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc1, nil, nil)
	p.Start()

	// Send init event with first session ID
	proc1.events <- client.OutputEvent{
		Type:      client.EventSystem,
		SubType:   "init",
		SessionID: "session-1",
	}
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, "session-1", p.SessionID())

	proc1.Complete()
	<-p.eventDone

	// Resume with new process
	proc2 := newMockHeadlessProcess()
	p.Resume(proc2)

	// Send init event with new session ID
	proc2.events <- client.OutputEvent{
		Type:      client.EventSystem,
		SubType:   "init",
		SessionID: "session-2",
	}
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, "session-2", p.SessionID())

	proc2.Complete()
	<-p.eventDone
}

func TestResume_WorksForCoordinatorRole(t *testing.T) {
	proc1 := newMockHeadlessProcess()
	p := New(repository.CoordinatorID, repository.RoleCoordinator, proc1, nil, nil)
	p.Start()

	proc1.Complete()
	<-p.eventDone

	proc2 := newMockHeadlessProcess()
	p.Resume(proc2)

	// Should work the same as worker
	assert.Equal(t, repository.RoleCoordinator, p.Role)
	assert.Equal(t, client.StatusRunning, p.Status())

	proc2.Complete()
	<-p.eventDone
}

func TestResume_WorksForWorkerRole(t *testing.T) {
	proc1 := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc1, nil, nil)
	p.Start()

	proc1.Complete()
	<-p.eventDone

	proc2 := newMockHeadlessProcess()
	p.Resume(proc2)

	assert.Equal(t, repository.RoleWorker, p.Role)
	assert.Equal(t, client.StatusRunning, p.Status())

	proc2.Complete()
	<-p.eventDone
}

// ===========================================================================
// Additional Method Tests
// ===========================================================================

func TestGetTaskID_ReturnsTaskID(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	assert.Empty(t, p.GetTaskID())

	p.SetTaskID("task-123")
	assert.Equal(t, "task-123", p.GetTaskID())
}

func TestSetRetired_MarksProcessAsRetired(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	assert.False(t, p.IsRetired())

	p.SetRetired(true)
	assert.True(t, p.IsRetired())

	p.SetRetired(false)
	assert.False(t, p.IsRetired())
}

func TestCancel_StopsUnderlyingProcess(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	err := p.Cancel()
	assert.NoError(t, err)
	assert.True(t, proc.cancelled)
}

func TestCancel_ReturnsNilForNilProcess(t *testing.T) {
	p := &Process{}
	err := p.Cancel()
	assert.NoError(t, err)
}

func TestWait_BlocksUntilProcessCompletes(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	err := p.Wait()
	assert.NoError(t, err)
	assert.True(t, proc.waited)
}

func TestWait_ReturnsNilForNilProcess(t *testing.T) {
	p := &Process{}
	err := p.Wait()
	assert.NoError(t, err)
}

func TestEvents_ReturnsUnderlyingEventsChannel(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	ch := p.Events()
	assert.NotNil(t, ch)
}

func TestEvents_ReturnsClosedChannelForNilProcess(t *testing.T) {
	p := &Process{}
	ch := p.Events()

	select {
	case _, ok := <-ch:
		assert.False(t, ok) // Channel should be closed
	default:
		require.FailNow(t, "expected closed channel")
	}
}

func TestErrors_ReturnsUnderlyingErrorsChannel(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	ch := p.Errors()
	assert.NotNil(t, ch)
}

func TestErrors_ReturnsClosedChannelForNilProcess(t *testing.T) {
	p := &Process{}
	ch := p.Errors()

	select {
	case _, ok := <-ch:
		assert.False(t, ok) // Channel should be closed
	default:
		require.FailNow(t, "expected closed channel")
	}
}

func TestStatus_ReturnsUnderlyingStatus(t *testing.T) {
	proc := newMockHeadlessProcess()
	proc.status = client.StatusCompleted

	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	assert.Equal(t, client.StatusCompleted, p.Status())
}

func TestStatus_ReturnsPendingForNilProcess(t *testing.T) {
	p := &Process{}
	assert.Equal(t, client.StatusPending, p.Status())
}

// ===========================================================================
// Event Publishing Tests
// ===========================================================================

func TestPublishOutputEvent_PublishesProcessEvent(t *testing.T) {
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send output event
	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		Message: &client.MessageContent{
			Content: []client.ContentBlock{
				{Type: "text", Text: "Test output"},
			},
		},
	}

	// Should receive event on bus
	select {
	case evt := <-sub:
		require.NotNil(t, evt.Payload)
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive event on bus")
	}

	proc.Complete()
	<-p.eventDone
}

func TestPublishOutputEvent_PropagatesDeltaFlag(t *testing.T) {
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send streaming delta event
	proc.events <- client.OutputEvent{
		Type:  client.EventAssistant,
		Delta: true,
		Message: &client.MessageContent{
			Content: []client.ContentBlock{
				{Type: "text", Text: "Streaming chunk"},
			},
		},
	}

	// Should receive event with Delta=true
	select {
	case evt := <-sub:
		pe, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		assert.Equal(t, events.ProcessOutput, pe.Type)
		assert.True(t, pe.Delta, "Delta flag should be propagated to ProcessEvent")
		assert.Contains(t, pe.Output, "Streaming chunk")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive event on bus")
	}

	proc.Complete()
	<-p.eventDone
}

func TestPublishOutputEvent_DeltaFalseByDefault(t *testing.T) {
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send non-delta event (default)
	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		// Delta not set (defaults to false)
		Message: &client.MessageContent{
			Content: []client.ContentBlock{
				{Type: "text", Text: "Complete message"},
			},
		},
	}

	// Should receive event with Delta=false
	select {
	case evt := <-sub:
		pe, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		assert.False(t, pe.Delta, "Delta should be false when not set on input event")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive event on bus")
	}

	proc.Complete()
	<-p.eventDone
}

func TestHandleError_StoresErrorForCommand(t *testing.T) {
	// Tests that errors from the errors channel are stored (not published immediately).
	// These errors are passed to ProcessTurnCompleteCommand for the handler to emit.
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// Send error through errors channel (buffered channel, no goroutine needed)
	testErr := &testError{msg: "exit status 1"}
	proc.errors <- testErr

	// Wait for error to be processed
	time.Sleep(50 * time.Millisecond)
	proc.Complete()
	<-p.eventDone

	// Error should be passed to the command
	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)
	turnCmd, ok := submitted[0].(*command.ProcessTurnCompleteCommand)
	require.True(t, ok)
	require.NotNil(t, turnCmd.Error)
	assert.Contains(t, turnCmd.Error.Error(), "exit status 1")
}

func TestHandleOutputEvent_ErrorEvent(t *testing.T) {
	// Test that EventError events (turn.failed, error) are properly handled
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("coordinator", repository.RoleCoordinator, proc, nil, eventBus)
	p.Start()

	// Send error event (like turn.failed from Codex)
	proc.events <- client.OutputEvent{
		Type: client.EventError,
		Error: &client.ErrorInfo{
			Message: "You've hit your usage limit. Try again at 6:55 PM.",
		},
	}

	// Should receive ProcessError event
	select {
	case evt := <-sub:
		require.NotNil(t, evt.Payload)
		pe, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		assert.Equal(t, events.ProcessError, pe.Type)
		assert.Contains(t, pe.Error.Error(), "usage limit")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive error event")
	}

	// Error should also appear in output buffer
	time.Sleep(20 * time.Millisecond)
	lines := p.Output().Lines()
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "⚠️ Error:")
	assert.Contains(t, lines[0], "usage limit")

	proc.Complete()
	<-p.eventDone
}

func TestEventLoop_ExtractsSessionIDFromInitEvent(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	// Send init event with session ID
	proc.events <- client.OutputEvent{
		Type:      client.EventSystem,
		SubType:   "init",
		SessionID: "session-abc-123",
	}

	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, "session-abc-123", p.SessionID())

	proc.Complete()
	<-p.eventDone
}

func TestEventLoop_HandlesToolResults(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	// Send tool result
	proc.events <- client.OutputEvent{
		Type: client.EventToolResult,
		Tool: &client.ToolContent{
			Name:   "Bash",
			Output: "command output here",
		},
	}

	time.Sleep(20 * time.Millisecond)

	lines := p.Output().Lines()
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "[Bash]")
	assert.Contains(t, lines[0], "command output here")

	proc.Complete()
	<-p.eventDone
}

func TestEventLoop_HandlesToolUseEvents(t *testing.T) {
	// Codex emits tool calls as EventToolUse with Message.Content containing tool_use blocks
	// This verifies tool calls are displayed in the UI for Codex-style events
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send tool_use event (Codex style - separate from assistant message)
	proc.events <- client.OutputEvent{
		Type: client.EventToolUse,
		Tool: &client.ToolContent{
			ID:    "item_1",
			Name:  "signal_ready",
			Input: []byte(`{}`),
		},
		Message: &client.MessageContent{
			ID:   "item_1",
			Role: "assistant",
			Content: []client.ContentBlock{
				{
					Type:  "tool_use",
					ID:    "item_1",
					Name:  "signal_ready",
					Input: []byte(`{}`),
				},
			},
		},
	}

	time.Sleep(20 * time.Millisecond)

	// Tool call should appear in output buffer
	lines := p.Output().Lines()
	require.Len(t, lines, 1, "Expected tool call to be added to output buffer")
	assert.Contains(t, lines[0], "signal_ready", "Tool name should appear in output")

	proc.Complete()
	<-p.eventDone
}

func TestEventLoop_HandlesToolUseWithArguments(t *testing.T) {
	// Test tool_use event with arguments (like MCP tool calls in Codex)
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send tool_use event with arguments
	proc.events <- client.OutputEvent{
		Type: client.EventToolUse,
		Tool: &client.ToolContent{
			ID:    "item_2",
			Name:  "fabric_send",
			Input: []byte(`{"to":"COORDINATOR","content":"Task completed"}`),
		},
		Message: &client.MessageContent{
			ID:   "item_2",
			Role: "assistant",
			Content: []client.ContentBlock{
				{
					Type:  "tool_use",
					ID:    "item_2",
					Name:  "fabric_send",
					Input: []byte(`{"to":"COORDINATOR","content":"Task completed"}`),
				},
			},
		},
	}

	time.Sleep(20 * time.Millisecond)

	lines := p.Output().Lines()
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "fabric_send")

	proc.Complete()
	<-p.eventDone
}

func TestEventLoop_TruncatesLongToolOutput(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)
	p.Start()

	// Create long output
	longOutput := make([]byte, 1000)
	for i := range longOutput {
		longOutput[i] = 'x'
	}

	proc.events <- client.OutputEvent{
		Type: client.EventToolResult,
		Tool: &client.ToolContent{
			Name:   "Read",
			Output: string(longOutput),
		},
	}

	time.Sleep(20 * time.Millisecond)

	lines := p.Output().Lines()
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "...")
	assert.Less(t, len(lines[0]), 600)

	proc.Complete()
	<-p.eventDone
}

type testError struct {
	msg string
}

func (e *testError) Error() string { return e.msg }

// ===========================================================================
// Cumulative Cost Tracking Tests
// ===========================================================================

func TestCumulativeCostAccumulation_SingleTurn(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	// Update metrics with a turn cost
	m := &metrics.TokenMetrics{TurnCostUSD: 0.05}
	p.setMetrics(m)

	// Verify cumulative cost equals turn cost
	result := p.Metrics()
	assert.Equal(t, 0.05, result.CumulativeCostUSD, "CumulativeCostUSD should equal turn cost after single turn")
	// TotalCostUSD now contains turn cost (not cumulative) to prevent double-accumulation at session level
	assert.Equal(t, 0.05, result.TotalCostUSD, "TotalCostUSD should equal turn cost for this turn")
}

func TestCumulativeCostAccumulation_MultipleTurns(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	// First turn
	p.setMetrics(&metrics.TokenMetrics{TurnCostUSD: 0.05})
	m1 := p.Metrics()
	assert.Equal(t, 0.05, m1.CumulativeCostUSD, "After turn 1")

	// Second turn
	p.setMetrics(&metrics.TokenMetrics{TurnCostUSD: 0.03})
	m2 := p.Metrics()
	assert.Equal(t, 0.08, m2.CumulativeCostUSD, "After turn 2")

	// Third turn
	p.setMetrics(&metrics.TokenMetrics{TurnCostUSD: 0.02})
	m3 := p.Metrics()
	assert.Equal(t, 0.10, m3.CumulativeCostUSD, "After turn 3")
	// TotalCostUSD now contains turn cost (not cumulative) to prevent double-accumulation at session level
	assert.Equal(t, 0.02, m3.TotalCostUSD, "TotalCostUSD should equal turn cost for this turn")
}

func TestCumulativeCostAccumulation_ZeroCostTurn(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	// First turn with cost
	p.setMetrics(&metrics.TokenMetrics{TurnCostUSD: 0.05})

	// Zero cost turn (e.g., cached response)
	p.setMetrics(&metrics.TokenMetrics{TurnCostUSD: 0.0})

	// Cumulative should still be 0.05
	result := p.Metrics()
	assert.Equal(t, 0.05, result.CumulativeCostUSD, "Zero cost turn shouldn't change cumulative")
	// TotalCostUSD now contains turn cost (not cumulative) to prevent double-accumulation at session level
	assert.Equal(t, 0.0, result.TotalCostUSD, "TotalCostUSD should equal turn cost for this turn (zero)")
}

func TestCumulativeCostAccumulation_ThreadSafe(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	const goroutines = 100
	var wg sync.WaitGroup

	// Spawn multiple goroutines updating metrics concurrently
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.setMetrics(&metrics.TokenMetrics{TurnCostUSD: 0.01})
		}()
	}
	wg.Wait()

	// Verify final cumulative cost
	result := p.Metrics()
	expected := float64(goroutines) * 0.01
	assert.InDelta(t, expected, result.CumulativeCostUSD, 0.0001, "Cumulative cost should be correct after concurrent updates")
	// TotalCostUSD now contains turn cost (not cumulative) - in this concurrent scenario,
	// it will contain the turn cost from whichever goroutine ran last (0.01)
	assert.InDelta(t, 0.01, result.TotalCostUSD, 0.0001, "TotalCostUSD should equal turn cost for the last turn")
}

func TestCumulativeCostAccumulation_EmittedInTokenUsageEvent(t *testing.T) {
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send a result event with token usage
	proc.events <- client.OutputEvent{
		Type: client.EventResult,
		Usage: &client.UsageInfo{
			TokensUsed:   1000,
			TotalTokens:  1000000,
			OutputTokens: 500,
		},
		TotalCostUSD: 0.05,
	}

	// Give it time to process
	time.Sleep(50 * time.Millisecond)

	// Receive the token usage event
	select {
	case evt := <-sub:
		require.NotNil(t, evt.Payload)
		// The event should have been published with turn cost (not cumulative)
		m := p.Metrics()
		assert.Equal(t, 0.05, m.CumulativeCostUSD, "CumulativeCostUSD should be set")
		// TotalCostUSD now contains turn cost to prevent double-accumulation at session level
		assert.Equal(t, 0.05, m.TotalCostUSD, "TotalCostUSD should equal turn cost for this turn")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive token usage event")
	}

	proc.Complete()
	<-p.eventDone
}

func TestCumulativeCostAccumulation_MultiTurnWithEvents(t *testing.T) {
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Simulate multiple turns by sending multiple result events
	turnCosts := []float64{0.02, 0.03, 0.05}
	expectedCumulative := []float64{0.02, 0.05, 0.10}

	for i, cost := range turnCosts {
		proc.events <- client.OutputEvent{
			Type: client.EventResult,
			Usage: &client.UsageInfo{
				TokensUsed:   1000,
				TotalTokens:  1000000,
				OutputTokens: 500,
			},
			TotalCostUSD: cost,
		}

		// Give it time to process
		time.Sleep(30 * time.Millisecond)

		// Drain event from subscriber
		select {
		case <-sub:
		case <-time.After(200 * time.Millisecond):
			require.FailNowf(t, "did not receive event", "turn %d", i+1)
		}

		// Verify cumulative cost
		m := p.Metrics()
		assert.InDelta(t, expectedCumulative[i], m.CumulativeCostUSD, 0.0001,
			"Turn %d: expected cumulative %.4f, got %.4f", i+1, expectedCumulative[i], m.CumulativeCostUSD)
	}

	proc.Complete()
	<-p.eventDone
}

func TestNew_InitializesCumulativeCostToZero(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	// Verify initial cumulative cost is zero
	m := p.Metrics()
	assert.Equal(t, float64(0), m.CumulativeCostUSD, "Initial cumulative cost should be zero")
}

// ===========================================================================
// PID Tests
// ===========================================================================

func TestPID_ReturnsUnderlyingPID(t *testing.T) {
	proc := newMockHeadlessProcess()
	p := New("worker-1", repository.RoleWorker, proc, nil, nil)

	pid := p.PID()
	assert.Equal(t, 12345, pid, "PID should delegate to underlying HeadlessProcess")
}

func TestPID_ReturnsZeroWhenNotRunning(t *testing.T) {
	p := &Process{}

	pid := p.PID()
	assert.Equal(t, 0, pid, "PID should return 0 when process is nil")
}

// ===========================================================================
// ContextExceededError Tests
// ===========================================================================

func TestContextExceededError_ImplementsError(t *testing.T) {
	var err error = &ContextExceededError{}
	assert.Equal(t, "context exceeded limit", err.Error())
}

func TestContextExceededError_CanBeDetectedWithErrorsAs(t *testing.T) {
	err := &ContextExceededError{}

	var contextErr *ContextExceededError
	assert.True(t, errors.As(err, &contextErr))
}

// ===========================================================================
// Context Exceeded Detection Tests
// ===========================================================================

func TestHandleOutputEvent_DetectsContextExceededInAssistantMessage(t *testing.T) {
	// Test that context exhaustion is detected when Claude returns an assistant
	// message with an error indicating context window was exceeded
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// Send assistant message with context exceeded error
	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		Message: &client.MessageContent{
			Role: "assistant",
		},
		Error: &client.ErrorInfo{
			Message: "Prompt is too long: 201234 tokens > 1000000 maximum",
			Code:    "PROMPT_TOO_LONG",
			Reason:  client.ErrReasonContextExceeded,
		},
	}

	// Should receive ProcessError event
	select {
	case evt := <-sub:
		pe, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		assert.Equal(t, events.ProcessError, pe.Type)
		assert.Contains(t, pe.Error.Error(), "context exceeded")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive error event")
	}

	// Output should show context exhausted message
	time.Sleep(20 * time.Millisecond)
	lines := p.Output().Lines()
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "⚠️ Context Exhausted")

	proc.Complete()
	<-p.eventDone

	// The turn complete command should include the ContextExceededError
	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)
	turnCmd, ok := submitted[0].(*command.ProcessTurnCompleteCommand)
	require.True(t, ok)
	require.NotNil(t, turnCmd.Error)

	var contextErr *ContextExceededError
	assert.True(t, errors.As(turnCmd.Error, &contextErr), "error should be ContextExceededError")
}

func TestHandleOutputEvent_DetectsContextExceededInResultEvent(t *testing.T) {
	// Test that context exhaustion is detected in result events (Amp pattern)
	// Amp sends context exceeded as: {"type":"result","is_error":true,"error":{...}}
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// Send result event with context exceeded error (Amp format)
	proc.events <- client.OutputEvent{
		Type:          client.EventResult,
		SubType:       "error_during_execution",
		IsErrorResult: true,
		Result:        "Prompt is too long",
		Error: &client.ErrorInfo{
			Message: "Prompt is too long",
			Code:    "invalid_request_error",
			Reason:  client.ErrReasonContextExceeded,
		},
	}

	// Should receive ProcessError event
	select {
	case evt := <-sub:
		pe, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		assert.Equal(t, events.ProcessError, pe.Type)
		assert.Contains(t, pe.Error.Error(), "context exceeded")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive error event")
	}

	// Output should show error message
	time.Sleep(20 * time.Millisecond)
	lines := p.Output().Lines()
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "⚠️ Error")

	proc.Complete()
	<-p.eventDone

	// The turn complete command should include the ContextExceededError
	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)
	turnCmd, ok := submitted[0].(*command.ProcessTurnCompleteCommand)
	require.True(t, ok)
	require.NotNil(t, turnCmd.Error)

	var contextErr *ContextExceededError
	assert.True(t, errors.As(turnCmd.Error, &contextErr), "error should be ContextExceededError")
}

func TestHandleOutputEvent_DoesNotTriggerContextExceededForNonContextErrors(t *testing.T) {
	// Test that other errors in assistant messages don't trigger context exceeded handling
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}

	p := New("worker-1", repository.RoleWorker, proc, submitter, nil)
	p.Start()

	// Send assistant message with a different error type
	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		Message: &client.MessageContent{
			Role: "assistant",
		},
		Error: &client.ErrorInfo{
			Message: "Rate limit exceeded",
			Reason:  client.ErrReasonRateLimited,
		},
	}

	time.Sleep(20 * time.Millisecond)

	// Output should NOT show context exhausted message
	lines := p.Output().Lines()
	for _, line := range lines {
		assert.NotContains(t, line, "Context Exhausted")
	}

	proc.Complete()
	<-p.eventDone

	// The turn complete command should NOT have ContextExceededError
	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)
	turnCmd := submitted[0].(*command.ProcessTurnCompleteCommand)

	var contextErr *ContextExceededError
	assert.False(t, errors.As(turnCmd.Error, &contextErr), "error should not be ContextExceededError")
}

// ===========================================================================
// EventError Context Exhaustion Tests (OpenCode pattern)
// ===========================================================================

func TestHandleOutputEvent_DetectsContextExceededInEventError(t *testing.T) {
	// Test that EventError type with context exhaustion triggers ContextExceededError.
	// This is the OpenCode pattern where errors come as {"type":"error","error":{"name":"APIError",...}}
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// Send EventError with context exceeded (OpenCode format)
	proc.events <- client.OutputEvent{
		Type: client.EventError,
		Error: &client.ErrorInfo{
			Message: "prompt is too long: 200561 tokens > 1000000 maximum",
			Code:    "APIError",
			Reason:  client.ErrReasonContextExceeded,
		},
	}

	// Should receive ProcessError event
	select {
	case evt := <-sub:
		pe, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		assert.Equal(t, events.ProcessError, pe.Type)
		assert.Contains(t, pe.Error.Error(), "context exceeded")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive error event")
	}

	// Output should show context exhausted message
	time.Sleep(20 * time.Millisecond)
	lines := p.Output().Lines()
	require.GreaterOrEqual(t, len(lines), 1)
	// Should contain both the error and the context exhausted indicator
	output := strings.Join(lines, "\n")
	assert.Contains(t, output, "⚠️ Context Exhausted")

	proc.Complete()
	<-p.eventDone

	// The turn complete command should include the ContextExceededError
	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)
	turnCmd, ok := submitted[0].(*command.ProcessTurnCompleteCommand)
	require.True(t, ok)
	require.NotNil(t, turnCmd.Error)

	var contextErr *ContextExceededError
	assert.True(t, errors.As(turnCmd.Error, &contextErr), "error should be ContextExceededError")
}

// ===========================================================================
// Error Preservation Tests
// ===========================================================================

func TestHandleError_DoesNotOverwriteContextExceededError(t *testing.T) {
	// Test that a ContextExceededError is not overwritten by a generic exit error
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// First, trigger a context exceeded error via assistant message
	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		Message: &client.MessageContent{
			Role: "assistant",
		},
		Error: &client.ErrorInfo{
			Message: "Context exceeded",
			Reason:  client.ErrReasonContextExceeded,
		},
	}

	time.Sleep(30 * time.Millisecond)

	// Then send a generic error through the errors channel (buffered, no goroutine needed)
	// (This simulates the process exiting with a generic error after context exceeded)
	proc.errors <- &testError{msg: "claude process exited: exit status 1"}

	time.Sleep(30 * time.Millisecond)

	proc.Complete()
	<-p.eventDone

	// The turn complete command should still have the ContextExceededError
	// (not the generic exit error)
	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)
	turnCmd := submitted[0].(*command.ProcessTurnCompleteCommand)
	require.NotNil(t, turnCmd.Error)

	var contextErr *ContextExceededError
	assert.True(t, errors.As(turnCmd.Error, &contextErr),
		"ContextExceededError should not be overwritten by generic exit error")
}

func TestHandleInFlightError_DoesNotOverwriteContextExceededError(t *testing.T) {
	// Test that handleInFlightError doesn't overwrite ContextExceededError
	proc := newMockHeadlessProcess()
	submitter := &mockCommandSubmitter{}
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, submitter, eventBus)
	p.Start()

	// First, trigger context exceeded error
	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		Message: &client.MessageContent{
			Role: "assistant",
		},
		Error: &client.ErrorInfo{
			Message: "Context exceeded",
			Reason:  client.ErrReasonContextExceeded,
		},
	}

	// Wait for the error event
	select {
	case <-sub:
		// Received first error
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive first error event")
	}

	// Now send a generic error event that would also call handleInFlightError
	proc.events <- client.OutputEvent{
		Type: client.EventError,
		Error: &client.ErrorInfo{
			Message: "Some other error",
		},
	}

	// Wait for the second error event
	select {
	case <-sub:
		// Received second error
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive second error event")
	}

	time.Sleep(20 * time.Millisecond)
	proc.Complete()
	<-p.eventDone

	// The turn complete command should still have ContextExceededError
	submitted := submitter.getSubmitted()
	require.Len(t, submitted, 1)
	turnCmd := submitted[0].(*command.ProcessTurnCompleteCommand)
	require.NotNil(t, turnCmd.Error)

	var contextErr *ContextExceededError
	assert.True(t, errors.As(turnCmd.Error, &contextErr),
		"ContextExceededError should be preserved even after subsequent errors")
}

// ===========================================================================
// Cost Extraction Tests
// ===========================================================================

func TestHandleOutputEvent_ExtractsCostFromResult(t *testing.T) {
	// Test that result events with TotalCostUSD > 0 trigger cost extraction
	// and a cost event is published, even when event.Usage is nil.

	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send a result event with cost but NO usage data
	// This simulates the Claude result event pattern where cost comes in result events
	proc.events <- client.OutputEvent{
		Type:         client.EventResult,
		TotalCostUSD: 0.05,
		// Usage is intentionally nil - this is the bug we're fixing
	}

	// Give it time to process
	time.Sleep(50 * time.Millisecond)

	// Receive the cost event
	select {
	case evt := <-sub:
		require.NotNil(t, evt.Payload)
		processEvent, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		require.Equal(t, events.ProcessTokenUsage, processEvent.Type)
		require.NotNil(t, processEvent.Metrics)
		assert.Equal(t, 0.05, processEvent.Metrics.TurnCostUSD, "TurnCostUSD should be extracted from result event")
		assert.Equal(t, 0.05, processEvent.Metrics.TotalCostUSD, "TotalCostUSD should be set to turn cost")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive cost event from result")
	}

	// Verify the cumulative cost was tracked
	p.mu.RLock()
	cumulativeCost := p.cumulativeCostUSD
	p.mu.RUnlock()
	assert.Equal(t, 0.05, cumulativeCost, "cumulativeCostUSD should be updated")

	proc.Complete()
	<-p.eventDone
}

func TestHandleOutputEvent_NoCostForZeroValue(t *testing.T) {
	// Test that result events with TotalCostUSD == 0 do NOT trigger cost event.
	// This is valid for cache hits where cost is legitimately zero.

	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send a result event with zero cost (e.g., cache hit)
	proc.events <- client.OutputEvent{
		Type:         client.EventResult,
		TotalCostUSD: 0.0,
	}

	// Give it time to process
	time.Sleep(50 * time.Millisecond)

	// No event should be published for zero cost
	select {
	case evt := <-sub:
		// If we get an event, it should NOT be a token usage event for zero cost
		if processEvent, ok := evt.Payload.(events.ProcessEvent); ok {
			if processEvent.Type == events.ProcessTokenUsage {
				require.FailNow(t, "should not publish cost event for zero cost")
			}
		}
	case <-time.After(100 * time.Millisecond):
		// This is expected - no event should be published
	}

	// Verify the cumulative cost was NOT updated
	p.mu.RLock()
	cumulativeCost := p.cumulativeCostUSD
	p.mu.RUnlock()
	assert.Equal(t, 0.0, cumulativeCost, "cumulativeCostUSD should remain zero for zero-cost result")

	proc.Complete()
	<-p.eventDone
}

func TestHandleOutputEvent_CostIgnoredForAssistant(t *testing.T) {
	// Test that the new cost extraction path does NOT apply to assistant events.
	// Assistant events go through the existing event.Usage != nil path, and cost
	// should only be extracted from result events to avoid double-counting.

	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send an assistant event with usage data (the normal path)
	proc.events <- client.OutputEvent{
		Type: client.EventAssistant,
		Usage: &client.UsageInfo{
			TokensUsed:   1000,
			TotalTokens:  1000000,
			OutputTokens: 500,
		},
		TotalCostUSD: 0.0, // Assistant events typically have zero cost
	}

	// Give it time to process
	time.Sleep(50 * time.Millisecond)

	// Receive the token usage event (from the normal path)
	select {
	case evt := <-sub:
		require.NotNil(t, evt.Payload)
		processEvent, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		require.Equal(t, events.ProcessTokenUsage, processEvent.Type)
		require.NotNil(t, processEvent.Metrics)
		// Token data should be present
		assert.Equal(t, 1000, processEvent.Metrics.TokensUsed)
		assert.Equal(t, 500, processEvent.Metrics.OutputTokens)
		// Cost should be zero (assistant events don't carry cost)
		assert.Equal(t, 0.0, processEvent.Metrics.TurnCostUSD)
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive token usage event")
	}

	// Now send a result event with cost
	proc.events <- client.OutputEvent{
		Type:         client.EventResult,
		TotalCostUSD: 0.03,
	}

	time.Sleep(50 * time.Millisecond)

	// Receive the cost event
	select {
	case evt := <-sub:
		require.NotNil(t, evt.Payload)
		processEvent, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok, "expected ProcessEvent")
		require.Equal(t, events.ProcessTokenUsage, processEvent.Type)
		require.NotNil(t, processEvent.Metrics)
		assert.Equal(t, 0.03, processEvent.Metrics.TurnCostUSD, "cost event should have turn cost")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive cost event from result")
	}

	// Verify cumulative cost only reflects the result event, not double-counted
	p.mu.RLock()
	cumulativeCost := p.cumulativeCostUSD
	p.mu.RUnlock()
	assert.Equal(t, 0.03, cumulativeCost, "cumulativeCostUSD should only reflect result event cost")

	proc.Complete()
	<-p.eventDone
}

// TestNoDoubleAccumulation is a multi-turn property test that verifies session-level
// accumulation produces the correct total without double-counting.
// It simulates 5 turns with varying turn costs and verifies that a session-like
// accumulator receives exactly the sum of turn costs (not 2x or higher).
func TestNoDoubleAccumulation(t *testing.T) {
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Simulate 5 turns with varying turn costs
	turnCosts := []float64{0.01, 0.02, 0.015, 0.01, 0.025}
	expectedSessionTotal := 0.0
	for _, cost := range turnCosts {
		expectedSessionTotal += cost
	}

	// Simulate session-level accumulator (like session.go:updateTokenUsage does)
	sessionTotal := 0.0

	for _, cost := range turnCosts {
		// Send a result event with the turn cost
		proc.events <- client.OutputEvent{
			Type: client.EventResult,
			Usage: &client.UsageInfo{
				TokensUsed:   1000,
				TotalTokens:  1000000,
				OutputTokens: 500,
			},
			TotalCostUSD: cost,
		}

		// Give it time to process
		time.Sleep(30 * time.Millisecond)

		// Receive the event and accumulate like session does
		select {
		case evt := <-sub:
			require.NotNil(t, evt.Payload)
			processEvent, ok := evt.Payload.(events.ProcessEvent)
			require.True(t, ok, "expected ProcessEvent")
			if processEvent.Type == events.ProcessTokenUsage && processEvent.Metrics != nil {
				// Session accumulates TotalCostUSD, which now contains turn cost (not cumulative)
				sessionTotal += processEvent.Metrics.TotalCostUSD
			}
		case <-time.After(500 * time.Millisecond):
			require.FailNow(t, "did not receive token usage event")
		}
	}

	// CRITICAL: Verify session total equals exact sum of turn costs (no double-accumulation)
	assert.InDelta(t, expectedSessionTotal, sessionTotal, 0.0001,
		"Session total should equal exact sum of turn costs (%.4f), got %.4f",
		expectedSessionTotal, sessionTotal)

	// Also verify process cumulative cost is correct
	m := p.Metrics()
	assert.InDelta(t, expectedSessionTotal, m.CumulativeCostUSD, 0.0001,
		"Process cumulative cost should also equal sum of turn costs")

	proc.Complete()
	<-p.eventDone
}

// TestPublishTokenUsageEvent_SendsTurnCost verifies that published events contain
// turn cost (not cumulative) in the TotalCostUSD field, which is what session uses
// for accumulation.
func TestPublishTokenUsageEvent_SendsTurnCost(t *testing.T) {
	proc := newMockHeadlessProcess()
	eventBus := pubsub.NewBroker[any]()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := eventBus.Subscribe(ctx)

	p := New("worker-1", repository.RoleWorker, proc, nil, eventBus)
	p.Start()

	// Send first turn with cost $0.05
	proc.events <- client.OutputEvent{
		Type: client.EventResult,
		Usage: &client.UsageInfo{
			TokensUsed:   1000,
			TotalTokens:  1000000,
			OutputTokens: 500,
		},
		TotalCostUSD: 0.05,
	}

	time.Sleep(30 * time.Millisecond)

	// Verify first event has TotalCostUSD = 0.05 (turn cost)
	select {
	case evt := <-sub:
		processEvent, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok)
		require.NotNil(t, processEvent.Metrics)
		assert.Equal(t, 0.05, processEvent.Metrics.TurnCostUSD, "TurnCostUSD should be 0.05")
		assert.Equal(t, 0.05, processEvent.Metrics.TotalCostUSD, "TotalCostUSD should be turn cost 0.05")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive event for turn 1")
	}

	// Send second turn with cost $0.03
	proc.events <- client.OutputEvent{
		Type: client.EventResult,
		Usage: &client.UsageInfo{
			TokensUsed:   1200,
			TotalTokens:  201200,
			OutputTokens: 600,
		},
		TotalCostUSD: 0.03,
	}

	time.Sleep(30 * time.Millisecond)

	// Verify second event has TotalCostUSD = 0.03 (turn cost), NOT 0.08 (cumulative)
	select {
	case evt := <-sub:
		processEvent, ok := evt.Payload.(events.ProcessEvent)
		require.True(t, ok)
		require.NotNil(t, processEvent.Metrics)
		assert.Equal(t, 0.03, processEvent.Metrics.TurnCostUSD, "TurnCostUSD should be 0.03")
		// CRITICAL: TotalCostUSD must be turn cost (0.03), not cumulative (0.08)
		// This prevents double-accumulation at session level
		assert.Equal(t, 0.03, processEvent.Metrics.TotalCostUSD,
			"TotalCostUSD should be turn cost 0.03, not cumulative 0.08")
	case <-time.After(500 * time.Millisecond):
		require.FailNow(t, "did not receive event for turn 2")
	}

	// Verify process-level cumulative is still tracked correctly
	m := p.Metrics()
	assert.InDelta(t, 0.08, m.CumulativeCostUSD, 0.0001, "Process cumulative should be 0.08")

	proc.Complete()
	<-p.eventDone
}

func TestResume_DoesNotCarryErrorIntoNextTurn(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	proc1 := newMockHeadlessProcess()
	proc1.status = client.StatusCompleted
	proc1.events <- client.OutputEvent{Type: client.EventError}
	proc1.Complete()
	p := New("worker-1", repository.RoleWorker, proc1, submitter, nil)
	p.Start()
	<-p.eventDone

	proc2 := newMockHeadlessProcess()
	proc2.status = client.StatusCompleted
	proc2.Complete()
	p.Resume(proc2)
	<-p.eventDone

	cmds := submitter.getSubmitted()
	require.Len(t, cmds, 2)
	first := cmds[0].(*command.ProcessTurnCompleteCommand)
	assert.False(t, first.Succeeded)
	require.Error(t, first.Error)
	second := cmds[1].(*command.ProcessTurnCompleteCommand)
	assert.True(t, second.Succeeded, "a clean turn should succeed after a failed one")
	assert.NoError(t, second.Error)
}

// runTurn runs one turn of p on a mock process that emits events (and errs on
// its Errors channel) and then exits with status, and returns its
// turn-complete command.
func runTurn(t *testing.T, p *Process, submitter *mockCommandSubmitter, first bool, status client.ProcessStatus, errs []error, evs ...client.OutputEvent) *command.ProcessTurnCompleteCommand {
	t.Helper()
	proc := newMockHeadlessProcess()
	proc.status = status
	for _, ev := range evs {
		proc.events <- ev
	}
	for _, err := range errs {
		proc.errors <- err
	}
	proc.Complete()
	before := len(submitter.getSubmitted())
	if first {
		p.proc = proc
		p.Start()
	} else {
		p.Resume(proc)
	}
	<-p.eventDone
	cmds := submitter.getSubmitted()
	require.Len(t, cmds, before+1)
	cmd, ok := cmds[before].(*command.ProcessTurnCompleteCommand)
	require.True(t, ok)
	return cmd
}

func initEvent(sessionID string) client.OutputEvent {
	return client.OutputEvent{Type: client.EventSystem, SubType: "init", SessionID: sessionID}
}

// D4: lastError and the session ID at turn start are reset when every turn
// starts, not only once. Turn 3 fails after an init with a new session ID, so
// it must roll back to the session the turn started with (turn 2's), not to a
// value captured at an earlier turn start; and turn 4 must not inherit turn 3's
// error.
func TestEventLoop_ResetsPerTurnStateAtTurnStart(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	p := New("worker-1", repository.RoleWorker, nil, submitter, nil)

	turn1 := runTurn(t, p, submitter, true, client.StatusCompleted, nil, initEvent("session-1"))
	require.True(t, turn1.Succeeded)
	require.Equal(t, "session-1", p.SessionID())

	turn2 := runTurn(t, p, submitter, false, client.StatusCompleted, nil, initEvent("session-2"))
	require.True(t, turn2.Succeeded)
	require.Equal(t, "session-2", p.SessionID())

	turnErr := errors.New("turn 3 failed")
	turn3 := runTurn(t, p, submitter, false, client.StatusFailed, []error{turnErr}, initEvent("session-3"))
	require.False(t, turn3.Succeeded)
	require.ErrorIs(t, turn3.Error, turnErr)
	require.Equal(t, "session-2", p.SessionID(), "rolls back to the session turn 3 started with")

	turn4 := runTurn(t, p, submitter, false, client.StatusCompleted, nil)
	require.True(t, turn4.Succeeded, "turn 3's error must not carry into turn 4")
	require.NoError(t, turn4.Error)
	require.Equal(t, "session-2", p.SessionID())
}

// D15: an oversize-line error from the client reaches the turn-complete
// result, so the turn fails with ErrOutputLineTooLarge rather than as a crash.
func TestEventLoop_OutputLineTooLargeReachesTurnComplete(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	p := New("worker-1", repository.RoleWorker, nil, submitter, nil)

	lineErr := fmt.Errorf("claude: %w", client.ErrOutputLineTooLarge)
	turn := runTurn(t, p, submitter, true, client.StatusFailed, []error{lineErr})
	require.False(t, turn.Succeeded)
	require.ErrorIs(t, turn.Error, client.ErrOutputLineTooLarge)
}

// D4: Start resets the per-turn state too, not only Resume, so the first turn
// of a Process never starts with an error or a rollback target left from
// before it. Before the fix, only Resume cleared lastError, so a stale error
// failed the first turn.
func TestStart_ResetsPerTurnState(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	p := New("worker-1", repository.RoleWorker, nil, submitter, nil)
	p.lastError = errors.New("stale error from before the turn")
	p.sessionIDAtTurnStart = "stale-session"
	p.setSessionID("session-1")

	turn := runTurn(t, p, submitter, true, client.StatusCompleted, nil)
	require.True(t, turn.Succeeded, "a stale error must not fail the first turn")
	require.NoError(t, turn.Error)

	p.mu.RLock()
	atStart := p.sessionIDAtTurnStart
	p.mu.RUnlock()
	require.Equal(t, "session-1", atStart, "the rollback target is the session the turn started with")
}

// D16: a process records the client its session belongs to, and a restored process without a
// resumable session is marked so the next delivery starts a new one.
func TestProcess_SessionClientOptions(t *testing.T) {
	p := NewDormant("worker-1", repository.RoleWorker, "", &mockCommandSubmitter{}, nil,
		WithClientType(client.ClientCodex), WithFreshSession())
	assert.Equal(t, client.ClientCodex, p.ClientType())
	assert.True(t, p.FreshSession())

	plain := NewDormant("worker-2", repository.RoleWorker, "session-2", &mockCommandSubmitter{}, nil)
	assert.Equal(t, client.ClientType(""), plain.ClientType(), "not recorded: the role's client is used")
	assert.False(t, plain.FreshSession())
}

// TestStop_ConcurrentWithResume pins perles-042: shutdown calls Stop from its own goroutine
// while the processor goroutine may be in Resume, which replaces cancel and eventDone. Stop
// must read them under the lock; under -race this fails if it does not.
func TestStop_ConcurrentWithResume(t *testing.T) {
	for range 50 {
		p := NewDormant("worker-1", repository.RoleWorker, "saved-session", nil, nil)
		newProc := &lockedMockProcess{mockProcess: newMockHeadlessProcess()}
		newProc.Complete() // the resumed event loop exits as soon as it starts

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			p.Resume(newProc)
		}()
		go func() {
			defer wg.Done()
			p.Stop()
		}()

		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			require.FailNow(t, "Stop and Resume did not both return")
		}
	}
}

// lockedMockProcess guards mockProcess's Cancel/Status, which Stop and the event loop call
// from different goroutines (real HeadlessProcess implementations synchronize them).
type lockedMockProcess struct {
	*mockProcess
	mu sync.Mutex
}

func (m *lockedMockProcess) Cancel() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mockProcess.Cancel()
}

func (m *lockedMockProcess) Status() client.ProcessStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mockProcess.Status()
}

func (m *lockedMockProcess) IsRunning() bool {
	return m.Status() == client.StatusRunning
}

// waitBlockingProcess is a finished turn whose Wait blocks until release is closed, which
// holds its event loop in handleProcessComplete. It reports entering Wait and its first
// Cancel on channels.
type waitBlockingProcess struct {
	*lockedMockProcess
	waiting   chan struct{}
	release   chan struct{}
	cancelled chan struct{}
	once      sync.Once
}

func newWaitBlockingProcess() *waitBlockingProcess {
	m := &waitBlockingProcess{
		lockedMockProcess: &lockedMockProcess{mockProcess: newMockHeadlessProcess()},
		waiting:           make(chan struct{}),
		release:           make(chan struct{}),
		cancelled:         make(chan struct{}),
	}
	m.status = client.StatusCompleted
	m.Complete()
	return m
}

func (m *waitBlockingProcess) Wait() error {
	close(m.waiting)
	<-m.release
	return nil
}

func (m *waitBlockingProcess) Cancel() error {
	m.once.Do(func() { close(m.cancelled) })
	return m.lockedMockProcess.Cancel()
}

// TestResume_StopDuringResumeCancelsNewProcess pins perles-cef: a Stop that lands while
// Resume waits for the previous event loop only sees the old handles. Resume must then
// cancel the new process instead of attaching it, and start no event loop for it.
func TestResume_StopDuringResumeCancelsNewProcess(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	oldProc := newWaitBlockingProcess()
	p := New("worker-1", repository.RoleWorker, oldProc, submitter, nil)
	p.Start()
	<-oldProc.waiting // the old loop is in handleProcessComplete, so Resume will wait for it

	newProc := &lockedMockProcess{mockProcess: newMockHeadlessProcess()} // a turn that never ends
	resumed := make(chan error, 1)
	go func() { resumed <- p.Resume(newProc) }()
	require.Eventually(t, func() bool {
		p.mu.RLock()
		defer p.mu.RUnlock()
		return p.ctx.Err() != nil // Resume cancelled the old loop and is waiting for it
	}, 2*time.Second, time.Millisecond)

	stopped := make(chan struct{})
	go func() {
		p.Stop()
		close(stopped)
	}()
	<-oldProc.cancelled // Stop has taken its snapshot of the old handles
	close(oldProc.release)

	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "Stop did not return")
	}
	select {
	case err := <-resumed:
		require.ErrorIs(t, err, ErrStopped)
	case <-time.After(2 * time.Second):
		require.FailNow(t, "Resume did not return")
	}

	require.Equal(t, client.StatusCancelled, newProc.Status(), "the new process tree is cancelled")
	p.mu.RLock()
	attached := p.proc
	eventDone := p.eventDone
	p.mu.RUnlock()
	require.NotSame(t, newProc, attached, "the new process is not attached")
	select {
	case <-eventDone:
	default:
		require.FailNow(t, "an event loop is still running after Stop returned")
	}
	require.Len(t, submitter.getSubmitted(), 1, "only the old turn completed")
}

// TestResume_AfterStopRestarts: a Resume that begins after Stop returned restarts the
// process (a paused or stopped process gets a new turn when a message is delivered).
func TestResume_AfterStopRestarts(t *testing.T) {
	submitter := &mockCommandSubmitter{}
	p := NewDormant("worker-1", repository.RoleWorker, "saved-session", submitter, nil)
	p.Stop()

	newProc := newMockHeadlessProcess()
	newProc.status = client.StatusCompleted
	newProc.Complete()
	require.NoError(t, p.Resume(newProc))
	<-p.eventDone

	require.False(t, newProc.cancelled)
	cmds := submitter.getSubmitted()
	require.Len(t, cmds, 1)
	turn, ok := cmds[0].(*command.ProcessTurnCompleteCommand)
	require.True(t, ok)
	require.True(t, turn.Succeeded)
}
