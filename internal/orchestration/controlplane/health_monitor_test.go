package controlplane

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/pubsub"
)

// mockClock is a controllable clock for testing.
type mockClock struct {
	mu  sync.Mutex
	now time.Time
}

func newMockClock(t time.Time) *mockClock {
	return &mockClock{now: t}
}

func (c *mockClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *mockClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *mockClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func TestHealthMonitor_RecordHeartbeat_UpdatesLastHeartbeatAt(t *testing.T) {
	clock := newMockClock(time.Now())
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
		Clock:  clock,
	})

	workflowID := WorkflowID("workflow-1")
	monitor.TrackWorkflow(workflowID)

	// Advance clock and record heartbeat
	clock.Advance(30 * time.Second)
	monitor.RecordHeartbeat(workflowID)

	status, ok := monitor.GetStatus(workflowID)
	require.True(t, ok)
	require.Equal(t, clock.Now(), status.LastHeartbeatAt)
	require.True(t, status.IsHealthy)
}

func TestHealthMonitor_RecordProgress_UpdatesLastProgressAt(t *testing.T) {
	clock := newMockClock(time.Now())
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
		Clock:  clock,
	})

	workflowID := WorkflowID("workflow-1")
	monitor.TrackWorkflow(workflowID)

	// Advance clock and record progress
	clock.Advance(30 * time.Second)
	monitor.RecordProgress(workflowID)

	status, ok := monitor.GetStatus(workflowID)
	require.True(t, ok)
	require.Equal(t, clock.Now(), status.LastProgressAt)
	require.Equal(t, clock.Now(), status.LastHeartbeatAt, "progress should also update heartbeat")
	require.True(t, status.IsHealthy)
}

func TestHealthMonitor_GetStatus_ReturnsCorrectStatus(t *testing.T) {
	clock := newMockClock(time.Now())
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
		Clock:  clock,
	})

	workflowID := WorkflowID("workflow-1")

	// Not tracked initially
	_, ok := monitor.GetStatus(workflowID)
	require.False(t, ok)

	// Track workflow
	monitor.TrackWorkflow(workflowID)

	// Now should be found
	status, ok := monitor.GetStatus(workflowID)
	require.True(t, ok)
	require.Equal(t, workflowID, status.WorkflowID)
	require.True(t, status.IsHealthy)
}

func TestHealthMonitor_CheckLoop_MarksUnhealthyAfterHeartbeatTimeout(t *testing.T) {
	clock := newMockClock(time.Now())
	policy := HealthPolicy{
		HeartbeatTimeout: 100 * time.Millisecond,
		ProgressTimeout:  500 * time.Millisecond,
		MaxRecoveries:    3,
		RecoveryBackoff:  10 * time.Millisecond,
	}

	var receivedEvents []HealthEvent
	var eventMu sync.Mutex

	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        policy,
		CheckInterval: 20 * time.Millisecond,
		Clock:         clock,
		OnHealthEvent: func(event HealthEvent) {
			eventMu.Lock()
			receivedEvents = append(receivedEvents, event)
			eventMu.Unlock()
		},
	})

	workflowID := WorkflowID("workflow-1")
	monitor.TrackWorkflow(workflowID)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := monitor.Start(ctx)
	require.NoError(t, err)

	// Advance clock past heartbeat timeout
	clock.Advance(150 * time.Millisecond)

	// Wait for the check loop to run and its events to arrive
	require.Eventually(t, func() bool {
		eventMu.Lock()
		defer eventMu.Unlock()
		return len(receivedEvents) >= 1
	}, 10*time.Second, 5*time.Millisecond, "health events never arrived")

	status, ok := monitor.GetStatus(workflowID)
	require.True(t, ok)
	require.False(t, status.IsHealthy)

	// Should have received heartbeat missed event
	eventMu.Lock()
	require.Len(t, receivedEvents, 1)
	require.Equal(t, HealthHeartbeatMissed, receivedEvents[0].Type)
	eventMu.Unlock()

	monitor.Stop()
}

func TestHealthMonitor_CheckLoop_MarksStuckAfterProgressTimeout(t *testing.T) {
	clock := newMockClock(time.Now())
	policy := HealthPolicy{
		HeartbeatTimeout: 50 * time.Millisecond,
		ProgressTimeout:  100 * time.Millisecond,
		MaxRecoveries:    3,
		RecoveryBackoff:  10 * time.Millisecond,
	}

	var receivedEvents []HealthEvent
	var eventMu sync.Mutex

	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        policy,
		CheckInterval: 20 * time.Millisecond,
		Clock:         clock,
		OnHealthEvent: func(event HealthEvent) {
			eventMu.Lock()
			receivedEvents = append(receivedEvents, event)
			eventMu.Unlock()
		},
	})

	workflowID := WorkflowID("workflow-1")
	monitor.TrackWorkflow(workflowID)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := monitor.Start(ctx)
	require.NoError(t, err)

	// Advance clock past progress timeout (also past heartbeat timeout)
	clock.Advance(150 * time.Millisecond)

	// Wait for the check loop to run and its events to arrive
	require.Eventually(t, func() bool {
		eventMu.Lock()
		defer eventMu.Unlock()
		return len(receivedEvents) >= 2
	}, 10*time.Second, 5*time.Millisecond, "health events never arrived")

	status, ok := monitor.GetStatus(workflowID)
	require.True(t, ok)
	require.True(t, status.IsStuckAt(policy, clock.Now()))

	// Should have received both heartbeat missed and stuck suspected events
	eventMu.Lock()
	require.GreaterOrEqual(t, len(receivedEvents), 2)
	eventTypes := make(map[HealthEventType]bool)
	for _, e := range receivedEvents {
		eventTypes[e.Type] = true
	}
	require.True(t, eventTypes[HealthHeartbeatMissed])
	require.True(t, eventTypes[HealthStuckSuspected])
	eventMu.Unlock()

	monitor.Stop()
}

func TestHealthMonitor_EventBus_TriggersHeartbeatOnAnyEvent(t *testing.T) {
	clock := newMockClock(time.Now())
	eventBus := pubsub.NewBroker[ControlPlaneEvent]()
	defer eventBus.Close()

	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        DefaultHealthPolicy(),
		CheckInterval: 1 * time.Second, // Long interval so we test event handling
		Clock:         clock,
		EventBus:      eventBus,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := monitor.Start(ctx)
	require.NoError(t, err)

	// Wait for subscription to be established
	require.Eventually(t, func() bool { return eventBus.SubscriberCount() == 1 },
		10*time.Second, 5*time.Millisecond, "the monitor never subscribed")

	// Publish a process event wrapped in ControlPlaneEvent
	processEvent := events.NewProcessEvent(events.ProcessOutput, "workflow-1", events.RoleCoordinator).
		WithOutput("some output")
	cpEvent := ControlPlaneEvent{
		WorkflowID: "workflow-1",
		Payload:    processEvent,
	}
	eventBus.Publish(pubsub.UpdatedEvent, cpEvent)

	// Wait for event to be processed
	require.Eventually(t, func() bool {
		_, ok := monitor.GetStatus(WorkflowID("workflow-1"))
		return ok
	}, 10*time.Second, 5*time.Millisecond, "the event was never processed")

	// Should have auto-tracked and recorded heartbeat
	status, ok := monitor.GetStatus(WorkflowID("workflow-1"))
	require.True(t, ok)
	require.True(t, status.IsHealthy)

	monitor.Stop()
}

func TestHealthMonitor_Stop_CleanlyShutsDownCheckLoop(t *testing.T) {
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        DefaultHealthPolicy(),
		CheckInterval: 10 * time.Millisecond,
	})

	ctx := context.Background()

	err := monitor.Start(ctx)
	require.NoError(t, err)

	// Wait a bit for loop to run
	time.Sleep(30 * time.Millisecond)

	// Stop should return without hanging
	done := make(chan struct{})
	go func() {
		monitor.Stop()
		close(done)
	}()

	select {
	case <-done:
		// Success - Stop returned
	case <-time.After(1 * time.Second):
		t.Fatal("Stop did not return within timeout")
	}
}

func TestHealthMonitor_MultipleWorkflows_TrackedIndependently(t *testing.T) {
	clock := newMockClock(time.Now())
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
		Clock:  clock,
	})

	workflow1 := WorkflowID("workflow-1")
	workflow2 := WorkflowID("workflow-2")

	monitor.TrackWorkflow(workflow1)
	monitor.TrackWorkflow(workflow2)

	// Advance clock
	clock.Advance(30 * time.Second)

	// Record heartbeat for workflow1 only
	monitor.RecordHeartbeat(workflow1)

	status1, ok := monitor.GetStatus(workflow1)
	require.True(t, ok)
	require.Equal(t, clock.Now(), status1.LastHeartbeatAt)

	status2, ok := monitor.GetStatus(workflow2)
	require.True(t, ok)
	// workflow2's heartbeat should still be at the initial time
	require.True(t, status2.LastHeartbeatAt.Before(status1.LastHeartbeatAt))
}

func TestHealthMonitor_GetAllStatuses_ReturnsAllTracked(t *testing.T) {
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
	})

	workflow1 := WorkflowID("workflow-1")
	workflow2 := WorkflowID("workflow-2")
	workflow3 := WorkflowID("workflow-3")

	monitor.TrackWorkflow(workflow1)
	monitor.TrackWorkflow(workflow2)
	monitor.TrackWorkflow(workflow3)

	statuses := monitor.GetAllStatuses()
	require.Len(t, statuses, 3)

	ids := make(map[WorkflowID]bool)
	for _, s := range statuses {
		ids[s.WorkflowID] = true
	}
	require.True(t, ids[workflow1])
	require.True(t, ids[workflow2])
	require.True(t, ids[workflow3])
}

func TestHealthMonitor_UntrackWorkflow_RemovesWorkflow(t *testing.T) {
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
	})

	workflowID := WorkflowID("workflow-1")

	monitor.TrackWorkflow(workflowID)
	_, ok := monitor.GetStatus(workflowID)
	require.True(t, ok)

	monitor.UntrackWorkflow(workflowID)
	_, ok = monitor.GetStatus(workflowID)
	require.False(t, ok)
}

func TestHealthMonitor_RecordProgress_ResetsRecoveryCounter(t *testing.T) {
	clock := newMockClock(time.Now())
	policy := HealthPolicy{
		HeartbeatTimeout: 50 * time.Millisecond,
		ProgressTimeout:  100 * time.Millisecond,
		MaxRecoveries:    3,
		RecoveryBackoff:  10 * time.Millisecond,
	}
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: policy,
		Clock:  clock,
	})

	workflowID := WorkflowID("workflow-1")
	monitor.TrackWorkflow(workflowID)

	// Make workflow stuck by setting LastProgressAt in the past
	m := monitor.(*defaultHealthMonitor)
	m.mu.Lock()
	m.statuses[workflowID].LastProgressAt = clock.Now().Add(-150 * time.Millisecond)
	m.statuses[workflowID].RecoveryCount = 2 // Simulate previous recovery attempts
	m.mu.Unlock()

	status, _ := monitor.GetStatus(workflowID)
	require.True(t, status.IsStuck(policy))
	require.Equal(t, 2, status.RecoveryCount)

	// Record progress should reset recovery counter and update LastProgressAt
	monitor.RecordProgress(workflowID)

	status, _ = monitor.GetStatus(workflowID)
	require.False(t, status.IsStuck(policy))
	require.Equal(t, 0, status.RecoveryCount)
}

func TestHealthMonitor_SetPolicy_UpdatesPolicy(t *testing.T) {
	clock := newMockClock(time.Now())
	initialPolicy := DefaultHealthPolicy()

	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: initialPolicy,
		Clock:  clock,
	})

	newPolicy := HealthPolicy{
		HeartbeatTimeout: 1 * time.Minute,
		ProgressTimeout:  3 * time.Minute,
		MaxRecoveries:    5,
		RecoveryBackoff:  1 * time.Minute,
	}

	monitor.SetPolicy(newPolicy)

	// The internal policy should be updated
	m := monitor.(*defaultHealthMonitor)
	m.mu.RLock()
	require.Equal(t, newPolicy.HeartbeatTimeout, m.policy.HeartbeatTimeout)
	require.Equal(t, newPolicy.ProgressTimeout, m.policy.ProgressTimeout)
	require.Equal(t, newPolicy.MaxRecoveries, m.policy.MaxRecoveries)
	m.mu.RUnlock()
}

func TestHealthMonitor_Start_Idempotent(t *testing.T) {
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        DefaultHealthPolicy(),
		CheckInterval: 10 * time.Millisecond,
	})

	ctx := context.Background()

	err1 := monitor.Start(ctx)
	require.NoError(t, err1)

	err2 := monitor.Start(ctx)
	require.NoError(t, err2, "second Start should be no-op")

	monitor.Stop()
}

func TestHealthMonitor_RecordHeartbeat_AutoTracksUnknownWorkflow(t *testing.T) {
	clock := newMockClock(time.Now())
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
		Clock:  clock,
	})

	workflowID := WorkflowID("unknown-workflow")

	// Not tracked initially
	_, ok := monitor.GetStatus(workflowID)
	require.False(t, ok)

	// Record heartbeat should auto-track
	monitor.RecordHeartbeat(workflowID)

	status, ok := monitor.GetStatus(workflowID)
	require.True(t, ok)
	require.Equal(t, workflowID, status.WorkflowID)
}

func TestHealthMonitor_RecordProgress_AutoTracksUnknownWorkflow(t *testing.T) {
	clock := newMockClock(time.Now())
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
		Clock:  clock,
	})

	workflowID := WorkflowID("unknown-workflow")

	// Not tracked initially
	_, ok := monitor.GetStatus(workflowID)
	require.False(t, ok)

	// Record progress should auto-track
	monitor.RecordProgress(workflowID)

	status, ok := monitor.GetStatus(workflowID)
	require.True(t, ok)
	require.Equal(t, workflowID, status.WorkflowID)
}

func TestHealthMonitor_EventBus_WorkflowCompleteUntracksWorkflow(t *testing.T) {
	clock := newMockClock(time.Now())
	eventBus := pubsub.NewBroker[ControlPlaneEvent]()
	defer eventBus.Close()

	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        DefaultHealthPolicy(),
		CheckInterval: 1 * time.Second,
		Clock:         clock,
		EventBus:      eventBus,
	})

	workflowID := WorkflowID("workflow-1")
	monitor.TrackWorkflow(workflowID)

	// Verify workflow is tracked
	_, found := monitor.GetStatus(workflowID)
	require.True(t, found, "workflow should be tracked initially")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := monitor.Start(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return eventBus.SubscriberCount() == 1 },
		10*time.Second, 5*time.Millisecond, "the monitor never subscribed")

	// Workflow complete should untrack the workflow (not just record progress)
	processEvent := events.NewProcessEvent(events.ProcessWorkflowComplete, string(workflowID), events.RoleCoordinator)
	cpEvent := ControlPlaneEvent{
		WorkflowID: workflowID,
		Payload:    processEvent,
	}
	eventBus.Publish(pubsub.UpdatedEvent, cpEvent)
	require.Eventually(t, func() bool {
		_, found := monitor.GetStatus(workflowID)
		return !found
	}, 10*time.Second, 5*time.Millisecond, "the event was never processed")

	// Workflow should be untracked after completion
	_, found = monitor.GetStatus(workflowID)
	require.False(t, found, "completed workflow should be untracked")

	monitor.Stop()
}

func TestHealthMonitor_Stop_SafeToCallBeforeStart(t *testing.T) {
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy: DefaultHealthPolicy(),
	})

	// Should not panic
	monitor.Stop()
}

func TestHealthMonitor_Stop_SafeToCallMultipleTimes(t *testing.T) {
	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        DefaultHealthPolicy(),
		CheckInterval: 10 * time.Millisecond,
	})

	ctx := context.Background()
	err := monitor.Start(ctx)
	require.NoError(t, err)

	// Multiple stops should not panic
	monitor.Stop()
	monitor.Stop()
	monitor.Stop()
}

func TestIsProgressEvent(t *testing.T) {
	tests := []struct {
		name     string
		event    events.ProcessEvent
		expected bool
	}{
		{
			name:     "worker output is progress",
			event:    events.NewProcessEvent(events.ProcessOutput, "", events.RoleWorker),
			expected: true,
		},
		{
			name:     "coordinator output is not progress",
			event:    events.NewProcessEvent(events.ProcessOutput, "", events.RoleCoordinator),
			expected: false,
		},
		{
			name:     "status change is not progress",
			event:    events.NewProcessEvent(events.ProcessStatusChange, "", "").WithStatus(events.ProcessStatusWorking),
			expected: false,
		},
		{
			name:     "spawned is not progress",
			event:    events.NewProcessEvent(events.ProcessSpawned, "", ""),
			expected: false,
		},
		{
			name:     "error is not progress",
			event:    events.NewProcessEvent(events.ProcessError, "", ""),
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isProgressEvent(tt.event)
			require.Equal(t, tt.expected, result)
		})
	}
}

func TestHealthMonitor_EventBus_WorkerOutputResetsRecovery(t *testing.T) {
	clock := newMockClock(time.Now())
	eventBus := pubsub.NewBroker[ControlPlaneEvent]()
	defer eventBus.Close()

	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        DefaultHealthPolicy(),
		CheckInterval: 1 * time.Second,
		Clock:         clock,
		EventBus:      eventBus,
	})

	workflowID := WorkflowID("workflow-1")
	monitor.TrackWorkflow(workflowID)

	// Set RecoveryCount to 2 to simulate previous recovery attempts
	m := monitor.(*defaultHealthMonitor)
	m.mu.Lock()
	m.statuses[workflowID].RecoveryCount = 2
	m.mu.Unlock()

	status, _ := monitor.GetStatus(workflowID)
	require.Equal(t, 2, status.RecoveryCount, "precondition: recovery count should be 2")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := monitor.Start(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return eventBus.SubscriberCount() == 1 },
		10*time.Second, 5*time.Millisecond, "the monitor never subscribed")

	// Publish worker output event - should reset recovery via RecordProgress
	processEvent := events.NewProcessEvent(events.ProcessOutput, string(workflowID), events.RoleWorker).
		WithOutput("worker is doing work")
	cpEvent := ControlPlaneEvent{
		WorkflowID: workflowID,
		Payload:    processEvent,
	}
	eventBus.Publish(pubsub.UpdatedEvent, cpEvent)
	require.Eventually(t, func() bool {
		status, _ := monitor.GetStatus(workflowID)
		return status.RecoveryCount == 0
	}, 10*time.Second, 5*time.Millisecond, "the event was never processed")

	// Recovery count should be reset to 0
	status, _ = monitor.GetStatus(workflowID)
	require.Equal(t, 0, status.RecoveryCount, "worker output should reset recovery count")

	monitor.Stop()
}

func TestHealthMonitor_EventBus_CoordinatorOutputDoesNotResetRecovery(t *testing.T) {
	clock := newMockClock(time.Now())
	eventBus := pubsub.NewBroker[ControlPlaneEvent]()
	defer eventBus.Close()

	monitor := NewHealthMonitor(HealthMonitorConfig{
		Policy:        DefaultHealthPolicy(),
		CheckInterval: 1 * time.Second,
		Clock:         clock,
		EventBus:      eventBus,
	})

	workflowID := WorkflowID("workflow-1")
	monitor.TrackWorkflow(workflowID)

	// Set RecoveryCount to 2 to simulate previous recovery attempts
	m := monitor.(*defaultHealthMonitor)
	m.mu.Lock()
	m.statuses[workflowID].RecoveryCount = 2
	m.mu.Unlock()

	status, _ := monitor.GetStatus(workflowID)
	require.Equal(t, 2, status.RecoveryCount, "precondition: recovery count should be 2")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := monitor.Start(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return eventBus.SubscriberCount() == 1 },
		10*time.Second, 5*time.Millisecond, "the monitor never subscribed")

	// Publish coordinator output event - should NOT reset recovery (only heartbeat)
	processEvent := events.NewProcessEvent(events.ProcessOutput, string(workflowID), events.RoleCoordinator).
		WithOutput("coordinator responding to nudge")
	cpEvent := ControlPlaneEvent{
		WorkflowID: workflowID,
		Payload:    processEvent,
	}
	clock.Advance(time.Second) // so the heartbeat shows the event was processed
	eventBus.Publish(pubsub.UpdatedEvent, cpEvent)
	require.Eventually(t, func() bool {
		status, _ := monitor.GetStatus(workflowID)
		return status.LastHeartbeatAt.Equal(clock.Now())
	}, 10*time.Second, 5*time.Millisecond, "the event was never processed")

	// Recovery count should remain unchanged (coordinator output only triggers heartbeat)
	status, _ = monitor.GetStatus(workflowID)
	require.Equal(t, 2, status.RecoveryCount, "coordinator output should NOT reset recovery count")

	monitor.Stop()
}

// recordingRecovery records the workflows recovery ran for.
type recordingRecovery struct {
	mu  sync.Mutex
	ids []WorkflowID
}

func (r *recordingRecovery) ExecuteRecovery(_ context.Context, id WorkflowID, _ RecoveryAction) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, id)
	return nil
}

// A finished workflow keeps its coordinator for chat, so its process events go on. They must
// not make the monitor track it again, call it stuck or run recovery against it.
func TestHealthMonitor_FinishedWorkflow_IsNotRecovered(t *testing.T) {
	const done, running = WorkflowID("done"), WorkflowID("running")
	output := func(id WorkflowID, state WorkflowState) ControlPlaneEvent {
		return ControlPlaneEvent{WorkflowID: id, State: state,
			Payload: events.NewProcessEvent(events.ProcessOutput, "coordinator", events.RoleCoordinator)}
	}
	signal := ControlPlaneEvent{WorkflowID: done, State: WorkflowRunning,
		Payload: events.NewProcessEvent(events.ProcessWorkflowComplete, "coordinator", events.RoleCoordinator)}

	for name, sequence := range map[string][]ControlPlaneEvent{
		"chat after completion": {signal, output(done, WorkflowRunning),
			{Type: EventWorkflowCompleted, WorkflowID: done, State: WorkflowCompleted}, output(done, WorkflowCompleted)},
		"completion event missed": {signal, output(done, WorkflowRunning), output(done, WorkflowCompleted)},
		"late event with the old state": {signal,
			{Type: EventWorkflowCompleted, WorkflowID: done, State: WorkflowCompleted}, output(done, WorkflowRunning)},
		"failed": {output(done, WorkflowRunning),
			{Type: EventWorkflowFailed, WorkflowID: done, State: WorkflowFailed}, output(done, WorkflowFailed)},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newMockClock(time.Now())
			recovery := &recordingRecovery{}
			var mu sync.Mutex
			var stuck []WorkflowID
			m := NewHealthMonitor(HealthMonitorConfig{
				Policy:           DefaultHealthPolicy(),
				Clock:            clock,
				RecoveryExecutor: recovery,
				OnHealthEvent: func(e HealthEvent) {
					mu.Lock()
					defer mu.Unlock()
					stuck = append(stuck, e.WorkflowID)
				},
			}).(*defaultHealthMonitor)
			m.ctx = context.Background()

			for _, e := range append(sequence, output(running, WorkflowRunning)) {
				m.processEvent(pubsub.Event[ControlPlaneEvent]{Payload: e})
			}
			_, tracked := m.GetStatus(done)
			require.False(t, tracked)

			clock.Advance(DefaultHealthPolicy().ProgressTimeout + time.Minute)
			m.runHealthCheck()
			m.wg.Wait()

			// The running workflow is the control: it is stuck and gets recovered.
			require.Equal(t, []WorkflowID{running}, recovery.ids)
			require.Eventually(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return len(stuck) == 2 // heartbeat missed, stuck suspected
			}, 10*time.Second, time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			require.NotContains(t, stuck, done)
		})
	}
}
