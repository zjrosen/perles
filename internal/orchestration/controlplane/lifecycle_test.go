package controlplane

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
	v2 "github.com/zjrosen/perles/internal/orchestration/v2"
	"github.com/zjrosen/perles/internal/pubsub"
)

// checkThenActSupervisor is a Supervisor that, like the real one, checks the workflow state
// and then acts on it, with a pause in between that widens the window in which a concurrent
// lifecycle operation could slip in. It records how many of its calls ever ran at once, how
// often the workflow's resources were allocated and torn down (the cancel func it installs is
// called by both Shutdown and recovery's fail), and how many Shutdowns completed.
type checkThenActSupervisor struct {
	newInfra func() *v2.Infrastructure
	window   time.Duration

	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	allocations atomic.Int32
	teardowns   atomic.Int32
	shutdowns   atomic.Int32
}

func (s *checkThenActSupervisor) enter() func() {
	n := s.inFlight.Add(1)
	for {
		m := s.maxInFlight.Load()
		if n <= m || s.maxInFlight.CompareAndSwap(m, n) {
			break
		}
	}
	return func() { s.inFlight.Add(-1) }
}

func (s *checkThenActSupervisor) AllocateResources(_ context.Context, inst *WorkflowInstance) error {
	defer s.enter()()
	if state := inst.CurrentState(); state != WorkflowPending && state != WorkflowPaused {
		return fmt.Errorf("%w: cannot allocate in state %s", ErrInvalidState, state)
	}
	if inst.Infra() != nil {
		return errors.New("resources already allocated")
	}
	time.Sleep(s.window)
	s.allocations.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	inst.setRuntime(ctx, func() {
		s.teardowns.Add(1)
		cancel()
	}, s.newInfra(), 0)
	return nil
}

func (s *checkThenActSupervisor) SpawnCoordinator(_ context.Context, inst *WorkflowInstance) error {
	defer s.enter()()
	if state := inst.CurrentState(); state != WorkflowPending {
		return fmt.Errorf("%w: cannot spawn coordinator in state %s", ErrInvalidState, state)
	}
	time.Sleep(s.window)
	return inst.TransitionTo(WorkflowRunning)
}

func (s *checkThenActSupervisor) Pause(_ context.Context, inst *WorkflowInstance) error {
	defer s.enter()()
	if state := inst.CurrentState(); state != WorkflowRunning {
		return fmt.Errorf("%w: cannot pause workflow in state %s", ErrInvalidState, state)
	}
	time.Sleep(s.window)
	if err := inst.TransitionTo(WorkflowPaused); err != nil {
		return err
	}
	inst.recordPaused()
	return nil
}

func (s *checkThenActSupervisor) Resume(_ context.Context, inst *WorkflowInstance) error {
	defer s.enter()()
	if state := inst.CurrentState(); state != WorkflowPaused {
		return fmt.Errorf("%w: cannot resume workflow in state %s", ErrInvalidState, state)
	}
	time.Sleep(s.window)
	return inst.TransitionTo(WorkflowRunning)
}

func (s *checkThenActSupervisor) Shutdown(_ context.Context, inst *WorkflowInstance, _ StopOptions) error {
	defer s.enter()()
	if state := inst.CurrentState(); !state.CanTransitionTo(WorkflowFailed) {
		return fmt.Errorf("%w: cannot stop workflow in state %s", ErrInvalidState, state)
	}
	_, _, cancel := inst.lifecycleHandles()
	time.Sleep(s.window)
	if cancel != nil {
		cancel()
	}
	if err := inst.TransitionTo(WorkflowFailed); err != nil {
		return err
	}
	inst.clearRuntime()
	s.shutdowns.Add(1)
	return nil
}

// newLifecycleTestControlPlane returns a control plane and a recovery executor sharing an
// in-memory registry and a checkThenActSupervisor, whose infrastructures have a running
// command processor (recovery's fail drains it).
func newLifecycleTestControlPlane(t *testing.T, window time.Duration) (*defaultControlPlane, RecoveryExecutor, *checkThenActSupervisor) {
	t.Helper()
	return newLifecycleTestControlPlaneWith(t, window, NewInMemoryRegistry())
}

// newLifecycleTestControlPlaneWith is newLifecycleTestControlPlane over the given registry.
func newLifecycleTestControlPlaneWith(t *testing.T, window time.Duration, registry Registry) (*defaultControlPlane, RecoveryExecutor, *checkThenActSupervisor) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sup := &checkThenActSupervisor{
		window: window,
		newInfra: func() *v2.Infrastructure {
			infra := createMinimalInfrastructure(t)
			go infra.Core.Processor.Run(ctx)
			// assert, not require: this runs on whichever goroutine allocates, often not the test's.
			assert.NoError(t, infra.Core.Processor.WaitForReady(ctx))
			return infra
		},
	}
	eventBus := NewCrossWorkflowEventBus()
	t.Cleanup(eventBus.Close)
	cp, err := NewControlPlane(ControlPlaneConfig{Registry: registry, Supervisor: sup, EventBus: eventBus})
	require.NoError(t, err)
	recovery, err := NewRecoveryExecutor(RecoveryExecutorConfig{Registry: registry, Supervisor: sup, EventBus: eventBus})
	require.NoError(t, err)
	return cp.(*defaultControlPlane), recovery, sup
}

// assertLifecycleErrorOrNil fails t unless err is nil or the refusal of an operation whose
// required state a concurrent one changed first. It only marks t failed, so it may be called
// from any goroutine.
func assertLifecycleErrorOrNil(t *testing.T, op string, err error) {
	t.Helper()
	assert.Truef(t, err == nil || errors.Is(err, ErrInvalidState), "%s: unexpected error: %v", op, err)
}

// TestLifecycle_ConcurrentOperationsOnOneWorkflowAreSerialized races a user Pause, Resume and
// Stop, a Shutdown stop, a Fail, and recovery's pause and fail on one running workflow, many
// times. Each operation checks the state and then acts, so without the per-workflow lifecycle
// lock they interleave: two stops both pass the check and tear the workflow down twice, and a
// recovery fail lands between a stop's check and its teardown (perles-o4n). With the lock the
// supervisor never runs two calls at once, resources are allocated once and torn down at most
// once, the workflow always ends stopped, and a completed Shutdown leaves no infrastructure.
func TestLifecycle_ConcurrentOperationsOnOneWorkflowAreSerialized(t *testing.T) {
	cp, recovery, sup := newLifecycleTestControlPlane(t, 2*time.Millisecond)
	ctx := context.Background()

	const trials = 25
	for trial := range trials {
		id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
		require.NoError(t, err)
		require.NoError(t, cp.Start(ctx, id))

		allocationsBefore := sup.allocations.Load()
		teardownsBefore := sup.teardowns.Load()
		shutdownsBefore := sup.shutdowns.Load()

		ops := map[string]func() error{
			"pause":          func() error { return cp.Pause(ctx, id) },
			"resume":         func() error { return cp.Resume(ctx, id) },
			"pause-again":    func() error { return cp.Pause(ctx, id) },
			"user-stop":      func() error { return cp.stopWorkflow(ctx, id, StopOptions{}) },
			"shutdown-stop":  func() error { return cp.stopWorkflow(ctx, id, StopOptions{}) },
			"fail":           func() error { return cp.Fail(ctx, id) },
			"recovery-pause": func() error { return recovery.ExecuteRecovery(ctx, id, RecoveryPause) },
			"recovery-fail":  func() error { return recovery.ExecuteRecovery(ctx, id, RecoveryFail) },
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for name, op := range ops {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				assertLifecycleErrorOrNil(t, name, op())
			}()
		}
		close(start)
		wg.Wait()

		inst, err := cp.Get(ctx, id)
		require.NoError(t, err)
		require.True(t, inst.IsTerminal(), "trial %d: both stops ran, so the workflow must be stopped, got %s", trial, inst.CurrentState())
		require.Zero(t, sup.allocations.Load()-allocationsBefore, "trial %d: a warm workflow must not be allocated again", trial)
		require.LessOrEqual(t, sup.teardowns.Load()-teardownsBefore, int32(1), "trial %d: workflow torn down more than once", trial)
		shutdowns := sup.shutdowns.Load() - shutdownsBefore
		require.LessOrEqual(t, shutdowns, int32(1), "trial %d: workflow shut down more than once", trial)
		if shutdowns == 1 {
			require.Nil(t, inst.Infra(), "trial %d: a completed Shutdown must leave no infrastructure", trial)
		}
		require.Zero(t, lifecycleLockRefs(id), "trial %d: lifecycle lock entry leaked", trial)
	}
	require.Equal(t, int32(1), sup.maxInFlight.Load(), "lifecycle operations on one workflow overlapped")
}

// TestLifecycle_ConcurrentStopsTearDownOnce races a user stop with a Shutdown stop of one
// running workflow. Without the lifecycle lock both pass Shutdown's state check before either
// transitions, so the workflow is torn down twice and one stop fails its final transition.
func TestLifecycle_ConcurrentStopsTearDownOnce(t *testing.T) {
	cp, _, sup := newLifecycleTestControlPlane(t, 30*time.Millisecond)
	ctx := context.Background()
	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
	require.NoError(t, err)
	require.NoError(t, cp.Start(ctx, id))

	start := make(chan struct{})
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			errs <- cp.stopWorkflow(ctx, id, StopOptions{})
		}()
	}
	close(start)
	err1, err2 := <-errs, <-errs

	require.Equal(t, int32(1), sup.teardowns.Load(), "workflow torn down more than once")
	require.NoError(t, err1)
	require.NoError(t, err2)
	require.Equal(t, int32(1), sup.shutdowns.Load())
	inst, err := cp.Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkflowFailed, inst.CurrentState())
	require.Nil(t, inst.Infra())
}

// TestLifecycle_StopWaitingBehindPauseSeesItsState holds a pause in the supervisor while a
// stop arrives: the stop waits for the pause, then stops the paused workflow without pausing
// it again (a check made before the wait would have seen it running).
func TestLifecycle_StopWaitingBehindPauseSeesItsState(t *testing.T) {
	cp, _, sup := newLifecycleTestControlPlane(t, 50*time.Millisecond)
	ctx := context.Background()
	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
	require.NoError(t, err)
	require.NoError(t, cp.Start(ctx, id))

	pauseDone := make(chan error, 1)
	go func() { pauseDone <- cp.Pause(ctx, id) }()
	require.Eventually(t, func() bool { return sup.inFlight.Load() == 1 }, 5*time.Second, time.Millisecond)

	require.NoError(t, cp.stopWorkflow(ctx, id, StopOptions{}))
	require.NoError(t, <-pauseDone)

	inst, err := cp.Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkflowFailed, inst.CurrentState())
	require.Equal(t, int32(1), sup.shutdowns.Load())
	require.Equal(t, int32(1), sup.maxInFlight.Load())

	// A stop of the stopped workflow is a no-op, not a second teardown or an error.
	require.NoError(t, cp.stopWorkflow(ctx, id, StopOptions{}))
	require.Equal(t, int32(1), sup.teardowns.Load())
}

// TestLifecycle_StopOfFinishedWorkflowDetachesForwarder completes a running workflow, which
// leaves its event forwarder attached, then stops it: the stop does nothing else but detaches
// the forwarder.
func TestLifecycle_StopOfFinishedWorkflowDetachesForwarder(t *testing.T) {
	cp, _, sup := newLifecycleTestControlPlane(t, time.Millisecond)
	ctx := context.Background()
	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
	require.NoError(t, err)
	require.NoError(t, cp.Start(ctx, id))
	require.NoError(t, cp.Complete(ctx, id))
	require.True(t, cp.eventBus.IsAttached(id))

	require.NoError(t, cp.stopWorkflow(ctx, id, StopOptions{}))
	require.False(t, cp.eventBus.IsAttached(id))
	require.Zero(t, sup.teardowns.Load())
	inst, err := cp.Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkflowCompleted, inst.CurrentState())
}

// TestLifecycle_ConcurrentColdResumesAllocateOnce races two Resumes of a paused workflow that
// a restarted perles loaded from SQLite. DurableRegistry.Get builds a new instance on every
// call for a workflow without a runtime, so the two Resumes hold different instances: a lock
// on the instance would not order them, and both would allocate the workflow's resources.
// The lock keyed by workflow ID orders them, and the second one, fetching the workflow under
// the lock, finds the runtime the first attached and refuses (it is running).
func TestLifecycle_ConcurrentColdResumesAllocateOnce(t *testing.T) {
	db, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)

	paused, err := NewWorkflowInstance(&WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
	require.NoError(t, err)
	paused.State = WorkflowPaused
	require.NoError(t, NewDurableRegistry("o4n", db.SessionRepository()).Put(paused))
	id := paused.ID

	// A fresh registry over the same database, as after a restart: no runtime attached.
	registry := NewDurableRegistry("o4n", db.SessionRepository())
	first, ok := registry.Get(id)
	require.True(t, ok)
	second, ok := registry.Get(id)
	require.True(t, ok)
	require.NotSame(t, first, second, "Get must build a new instance per call for this test")

	cp, _, sup := newLifecycleTestControlPlaneWith(t, 30*time.Millisecond, registry)
	ctx := context.Background()

	start := make(chan struct{})
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			errs <- cp.Resume(ctx, id)
		}()
	}
	close(start)
	err1, err2 := <-errs, <-errs

	require.Equal(t, int32(1), sup.allocations.Load(), "cold workflow allocated more than once")
	require.Equal(t, int32(1), sup.maxInFlight.Load())
	if err1 != nil {
		err1, err2 = err2, err1
	}
	require.NoError(t, err1)
	require.ErrorIs(t, err2, ErrInvalidState, "the second Resume must see the running workflow")
	inst, ok := registry.Get(id)
	require.True(t, ok)
	require.Equal(t, WorkflowRunning, inst.CurrentState())
	require.NotNil(t, inst.Infra())
}

// TestLifecycle_OperationsWaitForOperationInProgress holds a lifecycle operation inside the
// supervisor (a Start allocating, or a stop pausing and shutting down) and runs Start,
// Complete, Fail or Archive meanwhile: each must wait for the operation in progress, then see
// the state it left. Without the lock Complete and Fail would finish a workflow mid-shutdown
// (the stop then fails its final transition), Archive would drop a runtime mid-stop, and a
// second Start would allocate the workflow again.
func TestLifecycle_OperationsWaitForOperationInProgress(t *testing.T) {
	tests := []struct {
		name string
		// holdStart holds a Start rather than a stop of a started workflow.
		holdStart bool
		op        func(cp *defaultControlPlane, id WorkflowID) error
		// wantState is the workflow state after both ran.
		wantState WorkflowState
		// wantOpErr is whether op is refused for the state the held operation left.
		wantOpErr bool
	}{
		{"start", true, func(cp *defaultControlPlane, id WorkflowID) error { return cp.Start(context.Background(), id) }, WorkflowRunning, true},
		{"complete", false, func(cp *defaultControlPlane, id WorkflowID) error { return cp.Complete(context.Background(), id) }, WorkflowFailed, true},
		{"fail", false, func(cp *defaultControlPlane, id WorkflowID) error { return cp.Fail(context.Background(), id) }, WorkflowFailed, true},
		{"archive", false, func(cp *defaultControlPlane, id WorkflowID) error { return cp.Archive(context.Background(), id) }, WorkflowFailed, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cp, _, sup := newLifecycleTestControlPlane(t, 50*time.Millisecond)
			ctx := context.Background()
			id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
			require.NoError(t, err)

			var hold func() error
			if tt.holdStart {
				hold = func() error { return cp.Start(ctx, id) }
			} else {
				require.NoError(t, cp.Start(ctx, id))
				hold = func() error { return cp.stopWorkflow(ctx, id, StopOptions{}) }
			}
			held := make(chan error, 1)
			go func() { held <- hold() }()
			require.Eventually(t, func() bool { return sup.inFlight.Load() == 1 }, 5*time.Second, time.Millisecond)

			opErr := tt.op(cp, id)
			// The held operation reaches its final state before it releases the lock. Don't ask
			// whether it has returned: op can finish between the release and the return.
			require.Zero(t, sup.inFlight.Load(), "%s returned while another lifecycle operation was in progress", tt.name)
			inst, err := cp.Get(ctx, id)
			require.NoError(t, err)
			require.Equal(t, tt.wantState, inst.CurrentState(), "state when %s returned", tt.name)
			select {
			case holdErr := <-held:
				require.NoError(t, holdErr, "the held operation must not be disturbed")
			case <-time.After(5 * time.Second):
				t.Fatal("the held operation did not finish")
			}
			if tt.wantOpErr {
				require.ErrorIs(t, opErr, ErrInvalidState)
			} else {
				require.NoError(t, opErr)
			}
			require.Equal(t, tt.wantState, inst.CurrentState())
			require.LessOrEqual(t, sup.allocations.Load(), int32(1))
			require.Equal(t, int32(1), sup.maxInFlight.Load())
		})
	}
}

// TestLifecycle_NestedAndCallbackPathsDoNotDeadlock runs the paths that call one lifecycle
// operation from another on the same workflow: a stop of a running workflow (which pauses it
// first) and a workflow-complete event, whose lifecycle callback completes the workflow while
// a lifecycle operation holds the lock. Each must finish in time.
func TestLifecycle_NestedAndCallbackPathsDoNotDeadlock(t *testing.T) {
	cp, _, _ := newLifecycleTestControlPlane(t, time.Millisecond)
	ctx := context.Background()

	within := func(t *testing.T, what string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			fn()
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not finish: deadlock", what)
		}
	}
	startWorkflow := func(t *testing.T) (WorkflowID, *WorkflowInstance) {
		t.Helper()
		id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
		require.NoError(t, err)
		require.NoError(t, cp.Start(ctx, id))
		inst, err := cp.Get(ctx, id)
		require.NoError(t, err)
		return id, inst
	}
	publishComplete := func(inst *WorkflowInstance) {
		inst.Infra().Core.EventBus.Publish(pubsub.UpdatedEvent,
			events.NewProcessEvent(events.ProcessWorkflowComplete, "", events.RoleCoordinator))
	}

	t.Run("stop of a running workflow", func(t *testing.T) {
		id, inst := startWorkflow(t)
		within(t, "stop", func() { assert.NoError(t, cp.stopWorkflow(ctx, id, StopOptions{})) })
		require.Equal(t, WorkflowFailed, inst.CurrentState())
	})

	t.Run("completion event while the lock is held", func(t *testing.T) {
		id, inst := startWorkflow(t)
		release, err := lockWorkflow(ctx, id)
		require.NoError(t, err)
		publishComplete(inst)
		// The completion waits for the lock: the workflow is not completed behind its back.
		waitForLockRefs(t, id, 2)
		require.Equal(t, WorkflowRunning, inst.CurrentState())
		release()

		within(t, "completion", func() {
			for inst.CurrentState() != WorkflowCompleted {
				time.Sleep(time.Millisecond)
			}
		})
	})

	t.Run("completion event during a stop", func(t *testing.T) {
		id, inst := startWorkflow(t)
		release, err := lockWorkflow(ctx, id)
		require.NoError(t, err)
		publishComplete(inst)
		waitForLockRefs(t, id, 2)
		stopped := make(chan error, 1)
		go func() { stopped <- cp.stopWorkflow(ctx, id, StopOptions{}) }()
		waitForLockRefs(t, id, 3)
		release()

		within(t, "stop and completion", func() {
			assert.NoError(t, <-stopped)
			for lifecycleLockRefs(id) > 0 {
				time.Sleep(time.Millisecond)
			}
		})
		// Whichever ran first, the other saw its terminal state and did nothing.
		require.True(t, inst.IsTerminal())
	})
}

// TestLifecycle_ForwarderKeepsDrainingWhileLockHeld signals completion while a lifecycle
// operation holds the lock, then sends worker events one at a time: the forwarder must keep
// forwarding them (a forwarder blocked on the lock would leave them to fill its subscription
// and be dropped), and the completion applies once the lock is released.
func TestLifecycle_ForwarderKeepsDrainingWhileLockHeld(t *testing.T) {
	cp, _, _ := newLifecycleTestControlPlane(t, time.Millisecond)
	ctx := context.Background()
	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
	require.NoError(t, err)
	require.NoError(t, cp.Start(ctx, id))
	inst, err := cp.Get(ctx, id)
	require.NoError(t, err)
	bus := inst.Infra().Core.EventBus

	release, err := lockWorkflow(ctx, id)
	require.NoError(t, err)
	defer release()
	bus.Publish(pubsub.UpdatedEvent, events.NewProcessEvent(events.ProcessWorkflowComplete, "", events.RoleCoordinator))

	// More events than a subscription buffers, each awaited before the next.
	const spawns = 100
	for i := 1; i <= spawns; i++ {
		bus.Publish(pubsub.UpdatedEvent, events.ProcessEvent{Type: events.ProcessSpawned, ProcessID: "worker-x", Role: events.RoleWorker})
		require.Eventually(t, func() bool { return inst.Snapshot().ActiveWorkers == i }, 5*time.Second, 100*time.Microsecond,
			"worker event %d was not forwarded while the lifecycle lock was held", i)
	}
	require.Equal(t, WorkflowRunning, inst.CurrentState())

	release()
	require.Eventually(t, func() bool { return inst.CurrentState() == WorkflowCompleted }, 5*time.Second, time.Millisecond)
}

// TestLifecycle_WaitHonorsContext checks that an operation waiting for the lifecycle lock
// gives up when its context ends, and that the lock is then still usable.
func TestLifecycle_WaitHonorsContext(t *testing.T) {
	cp, _, _ := newLifecycleTestControlPlane(t, time.Millisecond)
	ctx := context.Background()
	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
	require.NoError(t, err)
	require.NoError(t, cp.Start(ctx, id))

	release, err := lockWorkflow(ctx, id)
	require.NoError(t, err)
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, cp.Pause(waitCtx, id), context.DeadlineExceeded)
	release()
	release() // a second release does nothing

	// A done context still takes a free lock.
	doneCtx, cancelDone := context.WithCancel(ctx)
	cancelDone()
	require.NoError(t, cp.Pause(doneCtx, id))
	require.Zero(t, lifecycleLockRefs(id))
}

// lifecycleLockRefs returns how many goroutines hold or wait for workflow id's lifecycle lock.
func lifecycleLockRefs(id WorkflowID) int {
	workflowLifecycles.mu.Lock()
	defer workflowLifecycles.mu.Unlock()
	if lk, ok := workflowLifecycles.locks[id]; ok {
		return lk.refs
	}
	return 0
}

// waitForLockRefs waits until n goroutines hold or wait for workflow id's lifecycle lock.
func waitForLockRefs(t *testing.T, id WorkflowID, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return lifecycleLockRefs(id) == n }, 5*time.Second, 100*time.Microsecond,
		"lifecycle lock refs never reached %d (now %d)", n, lifecycleLockRefs(id))
}
