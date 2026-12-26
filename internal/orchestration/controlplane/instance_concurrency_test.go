package controlplane

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
)

// TestWorkflowInstance_ConcurrentLifecycleAndEventForwarding drives a started workflow through
// Pause/Resume and direct TransitionTo calls while its processes' events flow through the
// cross-workflow event bus, a subscriber reads the forwarded events, and readers and a rename
// go through the registry the way the dashboard and HTTP API do. Run under -race it checks
// that every WorkflowInstance field shared by those goroutines is read and written under the
// instance lock (perles-9fy).
func TestWorkflowInstance_ConcurrentLifecycleAndEventForwarding(t *testing.T) {
	cp, mockFactory, mockProvider := newTestControlPlane(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "test-template", InitialPrompt: "Build a feature", Name: "race"})
	require.NoError(t, err)
	cleanupWorkflowSessionOnTestEnd(t, cp, id)

	infra := createMinimalInfrastructure(t)
	infra.Core.Processor.RegisterHandler(command.CmdPauseProcess, &handlerTracker{})
	infra.Core.Processor.RegisterHandler(command.CmdResumeProcess, &handlerTracker{})
	require.NoError(t, infra.Repositories.ProcessRepo.Save(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady,
	}))
	mockFactory.On("Create", mock.AnythingOfType("v2.InfrastructureConfig")).Return(infra, nil)
	setupTestAgentProviderMock(t, mockProvider)

	go infra.Core.Processor.Run(ctx)
	require.NoError(t, infra.Core.Processor.WaitForReady(ctx))
	require.NoError(t, cp.Start(ctx, id))
	inst, err := cp.Get(ctx, id)
	require.NoError(t, err)

	// Subscriber: read every forwarded event's workflow context and count the worker events.
	subCtx, unsubscribe := context.WithCancel(ctx)
	defer unsubscribe()
	forwarded, stopSub := cp.SubscribeWorkflow(subCtx, id)
	defer stopSub()
	var forwardedWorkerEvents atomic.Int64
	subscriberDone := make(chan struct{})
	t.Cleanup(func() {
		unsubscribe()
		<-subscriberDone
	})
	go func() {
		defer close(subscriberDone)
		for ev := range forwarded {
			assert.True(t, ev.State.IsValid(), "forwarded event state %q", ev.State)
			if ev.Type == EventWorkerSpawned || ev.Type == EventWorkerRetired {
				forwardedWorkerEvents.Add(1)
			}
		}
	}()

	const (
		spawns = 200
		cycles = 30
	)
	retires := 0

	var writers sync.WaitGroup

	// Event producer: worker spawns (and every third a retire) on the workflow's own event
	// bus. Each event is awaited before the next so no non-blocking publish drops one.
	writers.Add(1)
	go func() {
		defer writers.Done()
		var published int64
		// publish reports false when the event is not forwarded in time (dropped).
		publish := func(ev events.ProcessEvent) bool {
			infra.Core.EventBus.Publish(pubsub.UpdatedEvent, ev)
			published++
			deadline := time.Now().Add(5 * time.Second)
			for forwardedWorkerEvents.Load() < published {
				if time.Now().After(deadline) {
					t.Errorf("worker event %d was not forwarded within 5s (forwarded %d)", published, forwardedWorkerEvents.Load())
					return false
				}
				time.Sleep(50 * time.Microsecond)
			}
			return true
		}
		for i := range spawns {
			if !publish(events.ProcessEvent{Type: events.ProcessSpawned, ProcessID: "worker-x", Role: events.RoleWorker}) {
				return
			}
			if i%3 == 0 {
				retires++
				if !publish(events.ProcessEvent{
					Type: events.ProcessStatusChange, ProcessID: "worker-x", Role: events.RoleWorker,
					Status: events.ProcessStatusRetired,
				}) {
					return
				}
			}
		}
	}()

	// Lifecycle: Pause and Resume through the ControlPlane. The TransitionTo goroutine below
	// can move the state first, so state errors are expected.
	writers.Add(1)
	go func() {
		defer writers.Done()
		for range cycles {
			assertStateErrorOrNil(t, cp.Pause(ctx, id))
			assertStateErrorOrNil(t, cp.Resume(ctx, id))
		}
	}()

	// Direct transitions, as recovery's legacy pause path makes them.
	writers.Add(1)
	go func() {
		defer writers.Done()
		for range cycles {
			assertStateErrorOrNil(t, inst.TransitionTo(WorkflowPaused))
			assertStateErrorOrNil(t, inst.TransitionTo(WorkflowRunning))
		}
	}()

	// Readers and a rename through the registry: the dashboard's list, rename and lock check,
	// and the HTTP API's response building.
	readersDone := make(chan struct{})
	stopReaders := make(chan struct{})
	go func() {
		defer close(readersDone)
		for {
			select {
			case <-stopReaders:
				return
			default:
			}
			for _, wf := range cp.Registry().List(ListQuery{States: []WorkflowState{WorkflowRunning, WorkflowPaused}}) {
				snap := wf.Snapshot()
				assert.True(t, snap.State.IsValid())
				assert.False(t, snap.IsLocked)
				if wfInfra := wf.Infra(); assert.NotNil(t, wfInfra) {
					assert.NotNil(t, wfInfra.Core.EventBus)
				}
			}
			assert.NoError(t, cp.Registry().Update(id, func(w *WorkflowInstance) { w.SetName("renamed") }))
			assert.Equal(t, id, ControlPlaneEvent{}.WithWorkflow(inst).WorkflowID)
		}
	}()

	writers.Wait()
	close(stopReaders)
	<-readersDone

	// Every worker event reached the forwarder, which counted the workers under the lock.
	require.Equal(t, int64(spawns+retires), forwardedWorkerEvents.Load())
	snap := inst.Snapshot()
	require.Equal(t, spawns-retires, snap.ActiveWorkers)
	require.Equal(t, "renamed", snap.Name)
	require.False(t, snap.LastHeartbeatAt.IsZero())
}

// assertStateErrorOrNil fails t unless err is nil or a workflow state error (a transition
// lost to a concurrent one).
func assertStateErrorOrNil(t *testing.T, err error) {
	t.Helper()
	if err == nil || errors.Is(err, ErrInvalidState) || strings.Contains(err.Error(), "invalid state transition") {
		return
	}
	assert.NoError(t, err)
}
