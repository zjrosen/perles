package controlplane

import (
	"context"
	"fmt"
	"sync"
)

// workflowLifecycles serializes the lifecycle operations of each workflow: Start, Pause,
// Resume, Complete, Fail, stop (ControlPlane.Shutdown), Archive and every recovery action.
// Each checks the workflow's state and then acts on it, often with I/O in between (stopping
// processes, tearing down infrastructure, persisting), so two of them on one workflow must
// not interleave (perles-o4n). The lock is held for the whole operation, I/O included.
//
// It is keyed by WorkflowID rather than stored on the WorkflowInstance because
// DurableRegistry.Get builds a new instance on every call for a workflow without an attached
// runtime (a cold paused workflow): two Resumes of that workflow hold different instances.
// It is one table for the package so the control plane and the recovery executor share it
// however they are wired (the app builds the recovery executor before the control plane, and
// workflow IDs are UUIDs, unique across control planes).
//
// Lock ordering: lifecycle lock -> registry lock -> instance lock (WorkflowInstance.mu). The
// lifecycle lock is never taken while a registry or instance lock is held, so nothing run
// under a Registry.Update or List (the ownership reclaim, a rename) may take it. It is not
// reentrant: an operation that runs another one on the same workflow (stop pauses first)
// calls that operation's *Locked variant. Readers (the dashboard, the HTTP API, the event
// forwarder) never take it, so slow I/O under it blocks only other lifecycle operations.
var workflowLifecycles = &lifecycleLocks{locks: make(map[WorkflowID]*lifecycleLock)}

// lifecycleLocks is a table of per-workflow lifecycle locks. An entry exists only while some
// goroutine holds or waits for its lock.
type lifecycleLocks struct {
	mu    sync.Mutex
	locks map[WorkflowID]*lifecycleLock
}

// lifecycleLock is one workflow's lifecycle lock: a one-slot semaphore, so a waiter can give
// up when its context ends, and the number of goroutines holding or waiting for it.
type lifecycleLock struct {
	sem  chan struct{}
	refs int
}

// lockWorkflow takes the lifecycle lock of workflow id, waiting until it is free or ctx ends.
// The returned release function unlocks it (calling it again does nothing).
func lockWorkflow(ctx context.Context, id WorkflowID) (release func(), err error) {
	return workflowLifecycles.acquire(ctx, id)
}

func (l *lifecycleLocks) acquire(ctx context.Context, id WorkflowID) (func(), error) {
	l.mu.Lock()
	lk := l.locks[id]
	if lk == nil {
		lk = &lifecycleLock{sem: make(chan struct{}, 1)}
		l.locks[id] = lk
	}
	lk.refs++
	l.mu.Unlock()

	// Take a free lock even when ctx is already done (a select with both ready picks at
	// random); wait for it only while ctx lasts.
	select {
	case lk.sem <- struct{}{}:
	default:
		select {
		case lk.sem <- struct{}{}:
		case <-ctx.Done():
			l.drop(id, lk)
			return nil, fmt.Errorf("waiting for another lifecycle operation on workflow %s: %w", id, ctx.Err())
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			<-lk.sem
			l.drop(id, lk)
		})
	}, nil
}

// drop releases a reference to lk and removes its entry once nobody holds or waits for it.
func (l *lifecycleLocks) drop(id WorkflowID, lk *lifecycleLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lk.refs--
	if lk.refs == 0 {
		delete(l.locks, id)
	}
}

// lifecycleOps holds the lifecycle operations that a caller holding the workflow's lifecycle
// lock runs: the control plane's Pause, Complete, Fail and stop, and the recovery executor's
// pause and fail. Both embed one built over the same registry, supervisor and event bus, so a
// workflow failed by the health monitor is torn down, persisted and announced exactly as one
// failed through the control plane (perles-046).
type lifecycleOps struct {
	registry   Registry
	supervisor Supervisor
	eventBus   *CrossWorkflowEventBus
}

func newLifecycleOps(registry Registry, supervisor Supervisor, eventBus *CrossWorkflowEventBus) *lifecycleOps {
	return &lifecycleOps{registry: registry, supervisor: supervisor, eventBus: eventBus}
}

// shutdownLocked releases everything a workflow holds, for a caller that holds its lifecycle
// lock: it detaches the event forwarder, then the supervisor closes the fabric, the session
// and the MCP HTTP server, shuts down the infrastructure, cancels the workflow context,
// transitions the workflow to Failed and clears its runtime. Stop and Fail both end here.
func (o *lifecycleOps) shutdownLocked(ctx context.Context, inst *WorkflowInstance, opts StopOptions) error {
	// Detach from the cross-workflow event bus first: this stops forwarding events from the
	// workflow's infrastructure.
	o.eventBus.DetachWorkflow(inst.ID)
	return o.supervisor.Shutdown(ctx, inst, opts)
}
