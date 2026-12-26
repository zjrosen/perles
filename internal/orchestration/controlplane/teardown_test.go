package controlplane

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	appgit "github.com/zjrosen/perles/internal/git/application"
	infragit "github.com/zjrosen/perles/internal/git/infrastructure"
	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/session"
)

// newTeardownTestControlPlane returns a control plane over the real supervisor (a real MCP
// HTTP server on a loopback port and a real session per workflow) and a recovery executor
// wired to the same registry, supervisor and event bus, as the app wires them.
// gitFactory (optional) checks the workflows' worktrees.
func newTeardownTestControlPlane(t *testing.T, gitFactory func(string) appgit.GitExecutor) (*defaultControlPlane, RecoveryExecutor, *mockInfrastructureFactory, *mocks.MockAgentProvider) {
	t.Helper()
	mockProvider := mocks.NewMockAgentProvider(t)
	mockFactory := &mockInfrastructureFactory{}
	registry := NewInMemoryRegistry()
	supervisor, err := NewSupervisor(SupervisorConfig{
		AgentProviders:        client.AgentProviders{client.RoleCoordinator: mockProvider},
		InfrastructureFactory: mockFactory,
		ListenerFactory:       &testListenerFactory{},
		SessionFactory:        session.NewFactory(session.FactoryConfig{BaseDir: t.TempDir()}),
		GitExecutorFactory:    gitFactory,
	})
	require.NoError(t, err)
	eventBus := NewCrossWorkflowEventBus()
	t.Cleanup(eventBus.Close)
	cp, err := NewControlPlane(ControlPlaneConfig{Registry: registry, Supervisor: supervisor, EventBus: eventBus})
	require.NoError(t, err)
	recovery, err := NewRecoveryExecutor(RecoveryExecutorConfig{Registry: registry, Supervisor: supervisor, EventBus: eventBus})
	require.NoError(t, err)
	return cp.(*defaultControlPlane), recovery, mockFactory, mockProvider
}

// startTeardownTestWorkflow creates and starts a workflow, returning its ID.
func startTeardownTestWorkflow(t *testing.T, cp *defaultControlPlane, mockFactory *mockInfrastructureFactory, mockProvider *mocks.MockAgentProvider) WorkflowID {
	t.Helper()
	ctx := context.Background()
	setupTestAgentProviderMock(t, mockProvider)
	infra := createTestInfrastructure(t)
	mockFactory.On("Create", mock.AnythingOfType("v2.InfrastructureConfig")).Return(infra, nil).Once()
	runCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go infra.Core.Processor.Run(runCtx)
	require.NoError(t, infra.Core.Processor.WaitForReady(runCtx))

	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
	require.NoError(t, err)
	require.NoError(t, cp.Start(ctx, id))
	cleanupWorkflowSessionOnTestEnd(t, cp, id)
	return id
}

// TestTeardown_FailReleasesWorkflowResourcesLikeStop fails a running workflow through each
// path that ends it (a user or Shutdown stop, ControlPlane.Fail, and the health monitor's
// recovery fail) and requires the same release from each: the MCP HTTP server is closed (its
// port can be listened on again), the session is closed, the instance's runtime is cleared
// and the event forwarder is detached (perles-046). Recovery's fail used to shut down only
// the infrastructure and cancel the context, and Fail released nothing.
func TestTeardown_FailReleasesWorkflowResourcesLikeStop(t *testing.T) {
	ops := map[string]func(cp *defaultControlPlane, recovery RecoveryExecutor, id WorkflowID) error{
		"stop": func(cp *defaultControlPlane, _ RecoveryExecutor, id WorkflowID) error {
			return cp.stopWorkflow(context.Background(), id, StopOptions{})
		},
		"fail": func(cp *defaultControlPlane, _ RecoveryExecutor, id WorkflowID) error {
			return cp.Fail(context.Background(), id)
		},
		"recovery-fail": func(_ *defaultControlPlane, recovery RecoveryExecutor, id WorkflowID) error {
			return recovery.ExecuteRecovery(context.Background(), id, RecoveryFail)
		},
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			cp, recovery, mockFactory, mockProvider := newTeardownTestControlPlane(t, nil)
			id := startTeardownTestWorkflow(t, cp, mockFactory, mockProvider)

			inst, err := cp.Get(context.Background(), id)
			require.NoError(t, err)
			sess := inst.Session
			require.NotNil(t, sess, "a started workflow has a session")
			require.NotNil(t, inst.HTTPServer, "a started workflow has an MCP HTTP server")
			port := inst.Snapshot().MCPPort
			require.NotZero(t, port)
			require.NotNil(t, inst.Infra())
			require.True(t, cp.eventBus.IsAttached(id))

			require.NoError(t, op(cp, recovery, id))

			require.Equal(t, WorkflowFailed, inst.CurrentState())
			require.Nil(t, inst.HTTPServer, "HTTP server left on the instance")
			// A Serve goroutine that had not started when the server was shut down closes the
			// listener as it starts, so the port is released shortly after, not at once.
			require.Eventually(t, func() bool {
				ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
				if err != nil {
					return false
				}
				return ln.Close() == nil
			}, 5*time.Second, 5*time.Millisecond, "the workflow's MCP port is still held")
			require.Nil(t, inst.Session, "session left on the instance")
			wantStatus := session.StatusFailed
			if name == "stop" {
				wantStatus = session.StatusCompleted // a stop keeps its status
			}
			require.Equal(t, wantStatus, sess.Status)
			require.ErrorIs(t, sess.Close(session.StatusCompleted), os.ErrClosed, "session not closed")
			infra, ctx, cancel := inst.lifecycleHandles()
			require.Nil(t, infra, "runtime not cleared")
			require.Nil(t, ctx, "runtime not cleared")
			require.Nil(t, cancel, "runtime not cleared")
			require.Zero(t, inst.Snapshot().MCPPort, "runtime not cleared")
			require.False(t, cp.eventBus.IsAttached(id), "event forwarder still attached")
		})
	}
}

// TestTeardown_RecoveryPauseAndFailPublishLifecycleEvents runs recovery's pause and then its
// fail on a running workflow. Both go through the control plane's own pause and fail, so each
// publishes its lifecycle event (EventWorkflowPaused, EventWorkflowFailed) and the fail
// records CompletedAt; recovery's pause used to call only Supervisor.Pause, and its fail only
// transitioned the state.
func TestTeardown_RecoveryPauseAndFailPublishLifecycleEvents(t *testing.T) {
	cp, recovery, _ := newLifecycleTestControlPlane(t, 0)
	ctx := context.Background()
	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "t", InitialPrompt: "p"})
	require.NoError(t, err)
	require.NoError(t, cp.Start(ctx, id))

	events, unsubscribe := cp.SubscribeFiltered(ctx, EventFilter{
		Types:       []EventType{EventWorkflowPaused, EventWorkflowFailed},
		WorkflowIDs: []WorkflowID{id},
	})
	t.Cleanup(unsubscribe)
	next := func() ControlPlaneEvent {
		t.Helper()
		select {
		case event := <-events:
			return event
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for a lifecycle event")
			return ControlPlaneEvent{}
		}
	}

	require.NoError(t, recovery.ExecuteRecovery(ctx, id, RecoveryPause))
	paused := next()
	require.Equal(t, EventWorkflowPaused, paused.Type)
	require.Equal(t, WorkflowPaused, paused.State)

	require.NoError(t, recovery.ExecuteRecovery(ctx, id, RecoveryFail))
	failed := next()
	require.Equal(t, EventWorkflowFailed, failed.Type)
	require.Equal(t, WorkflowFailed, failed.State)

	inst, err := cp.Get(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, inst.Snapshot().CompletedAt, "a failed workflow records when it finished")
	require.Nil(t, inst.Infra(), "the failed workflow's runtime is released")
}

// newDirtyWorktree returns a git repository with one commit and an uncommitted file in it,
// and that file's path.
func newDirtyWorktree(t *testing.T) (dir, uncommitted string) {
	t.Helper()
	dir = t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	git("init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README"), []byte("committed\n"), 0o600))
	git("add", "README")
	git("commit", "-q", "-m", "init")
	uncommitted = filepath.Join(dir, "work-in-progress.go")
	require.NoError(t, os.WriteFile(uncommitted, []byte("package wip\n"), 0o600))
	return dir, uncommitted
}

// TestTeardown_FailWithDirtyWorktreeIsNotRefused fails a running workflow whose worktree has
// uncommitted changes, which are normal mid-task, through each path that fails a workflow:
// ControlPlane.Fail, recovery's fail and a workflow.failed lifecycle event. None is refused:
// each reaches Failed and releases every resource, closes the session as failed, leaves the
// worktree and its uncommitted file untouched, and names the worktree in the
// EventWorkflowFailed payload.
func TestTeardown_FailWithDirtyWorktreeIsNotRefused(t *testing.T) {
	ops := map[string]func(cp *defaultControlPlane, recovery RecoveryExecutor, inst *WorkflowInstance) error{
		"fail": func(cp *defaultControlPlane, _ RecoveryExecutor, inst *WorkflowInstance) error {
			return cp.Fail(context.Background(), inst.ID)
		},
		"recovery-fail": func(_ *defaultControlPlane, recovery RecoveryExecutor, inst *WorkflowInstance) error {
			return recovery.ExecuteRecovery(context.Background(), inst.ID, RecoveryFail)
		},
		"lifecycle-event": func(cp *defaultControlPlane, _ RecoveryExecutor, inst *WorkflowInstance) error {
			cp.applyLifecycleEvent(inst, EventWorkflowFailed)
			return nil
		},
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			dir, uncommitted := newDirtyWorktree(t)
			cp, recovery, mockFactory, mockProvider := newTeardownTestControlPlane(t, func(path string) appgit.GitExecutor {
				return infragit.NewRealExecutor(path)
			})
			id := startTeardownTestWorkflow(t, cp, mockFactory, mockProvider)
			inst, err := cp.Get(context.Background(), id)
			require.NoError(t, err)
			inst.setCreatedWorktree(dir, "perles-046")
			sess := inst.Session
			require.NotNil(t, sess)
			port := inst.Snapshot().MCPPort

			events, unsubscribe := cp.SubscribeFiltered(context.Background(), EventFilter{
				Types: []EventType{EventWorkflowFailed}, WorkflowIDs: []WorkflowID{id},
			})
			t.Cleanup(unsubscribe)

			require.NoError(t, op(cp, recovery, inst))

			require.Equal(t, WorkflowFailed, inst.CurrentState())
			require.Nil(t, inst.HTTPServer, "HTTP server left on the instance")
			require.Eventually(t, func() bool {
				ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
				if err != nil {
					return false
				}
				return ln.Close() == nil
			}, 5*time.Second, 5*time.Millisecond, "the workflow's MCP port is still held")
			require.Nil(t, inst.Session, "session left on the instance")
			require.Equal(t, session.StatusFailed, sess.Status)
			require.ErrorIs(t, sess.Close(session.StatusCompleted), os.ErrClosed, "session not closed")
			require.Nil(t, inst.Infra(), "runtime not cleared")
			require.False(t, cp.eventBus.IsAttached(id), "event forwarder still attached")

			content, err := os.ReadFile(uncommitted)
			require.NoError(t, err, "the uncommitted file must be left in place")
			require.Equal(t, "package wip\n", string(content))
			dirty, err := infragit.NewRealExecutor(dir).HasUncommittedChanges()
			require.NoError(t, err)
			require.True(t, dirty, "the worktree's uncommitted changes must be left as they were")

			select {
			case event := <-events:
				require.Equal(t, WorkflowFailedPayload{UncommittedWorktree: dir}, event.Payload)
			case <-time.After(5 * time.Second):
				t.Fatal("no workflow.failed event")
			}
		})
	}
}

// TestTeardown_StopWithDirtyWorktreeIsStillRefused stops a running workflow whose worktree
// has uncommitted changes: the stop is refused with ErrUncommittedChanges as before, after
// pausing it, and the workflow keeps its resources.
func TestTeardown_StopWithDirtyWorktreeIsStillRefused(t *testing.T) {
	dir, uncommitted := newDirtyWorktree(t)
	cp, _, mockFactory, mockProvider := newTeardownTestControlPlane(t, func(path string) appgit.GitExecutor {
		return infragit.NewRealExecutor(path)
	})
	id := startTeardownTestWorkflow(t, cp, mockFactory, mockProvider)
	inst, err := cp.Get(context.Background(), id)
	require.NoError(t, err)
	inst.setCreatedWorktree(dir, "perles-046")

	err = cp.stopWorkflow(context.Background(), id, StopOptions{})
	require.ErrorIs(t, err, ErrUncommittedChanges)

	require.Equal(t, WorkflowPaused, inst.CurrentState())
	require.NotNil(t, inst.HTTPServer, "a refused stop keeps the HTTP server")
	require.NotNil(t, inst.Session, "a refused stop keeps the session")
	require.NotNil(t, inst.Infra(), "a refused stop keeps the runtime")
	_, err = os.Stat(uncommitted)
	require.NoError(t, err)
}
