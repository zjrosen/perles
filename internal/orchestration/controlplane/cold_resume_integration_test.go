package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	appgit "github.com/zjrosen/perles/internal/git/application"
	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/metrics"
	"github.com/zjrosen/perles/internal/orchestration/session"
	v2 "github.com/zjrosen/perles/internal/orchestration/v2"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// D10 cold-resume harness: a ControlPlane over a DurableRegistry on a temp SQLite file (what
// the session-persistence flag selects), with an infrastructure that runs the real
// assign_task, report_implementation_complete and pause handlers. AI delivery, spawn and
// resume are stubbed, and SendToProcess is captured so the resume message can be read.

// coldResumeInfra is one "process lifetime" of a workflow's v2 infrastructure.
type coldResumeInfra struct {
	infra    *v2.Infrastructure
	taskRepo *repository.MemoryTaskRepository
	sends    *sendCapture
}

func newColdResumeInfra(t *testing.T) *coldResumeInfra {
	t.Helper()

	infra := createMinimalInfrastructureWithFabric(t)
	taskRepo := repository.NewMemoryTaskRepository()
	queueRepo := repository.NewMemoryQueueRepository(repository.DefaultQueueMaxSize)
	processRepo := infra.Repositories.ProcessRepo
	infra.Repositories.TaskRepo = taskRepo
	infra.Repositories.QueueRepo = queueRepo
	infra.Internal.ProcessRegistry = process.NewProcessRegistry()

	bd := mocks.NewMockTaskExecutor(t)
	bd.EXPECT().ShowIssue(mock.Anything).Return(&taskpkg.Issue{ID: "perles-d10.1", Status: taskpkg.StatusInProgress}, nil).Maybe()
	bd.EXPECT().UpdateStatus(mock.Anything, mock.Anything).Return(nil).Maybe()
	bd.EXPECT().AddComment(mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()

	sends := &sendCapture{}
	p := infra.Core.Processor
	p.RegisterHandler(command.CmdAssignTask,
		handler.NewAssignTaskHandler(processRepo, taskRepo, handler.WithBDExecutor(bd), handler.WithQueueRepository(queueRepo)))
	p.RegisterHandler(command.CmdReportComplete,
		handler.NewReportCompleteHandler(processRepo, taskRepo, queueRepo, handler.WithReportCompleteBDExecutor(bd)))
	p.RegisterHandler(command.CmdPauseProcess, handler.NewPauseProcessHandler(processRepo))
	p.RegisterHandler(command.CmdProcessTurnComplete,
		handler.NewProcessTurnCompleteHandler(processRepo, queueRepo, handler.WithTurnCompleteTaskRepository(taskRepo)))
	// No AI behind the processes: delivery and resume only need to succeed.
	p.RegisterHandler(command.CmdDeliverProcessQueued, &handlerTracker{})
	p.RegisterHandler(command.CmdResumeProcess, &handlerTracker{})
	p.RegisterHandler(command.CmdSendToProcess, sends)

	return &coldResumeInfra{infra: infra, taskRepo: taskRepo, sends: sends}
}

// newColdResumeControlPlane builds a ControlPlane whose supervisor hands out infra and whose
// git executor reports hasUncommitted.
func newColdResumeControlPlane(t *testing.T, registry Registry, sessionsDir string, infra *coldResumeInfra, hasUncommitted bool) (ControlPlane, *CrossWorkflowEventBus) {
	t.Helper()

	mockProvider := mocks.NewMockAgentProvider(t)
	setupAgentProviderMock(t, mockProvider)
	factory := &mockInfrastructureFactory{}
	factory.On("Create", mock.AnythingOfType("v2.InfrastructureConfig")).Return(infra.infra, nil).Once()

	supervisor, err := NewSupervisor(SupervisorConfig{
		AgentProviders:        client.AgentProviders{client.RoleCoordinator: mockProvider},
		InfrastructureFactory: factory,
		ListenerFactory:       &mockListenerFactory{},
		SessionFactory:        session.NewFactory(session.FactoryConfig{BaseDir: sessionsDir}),
		GitExecutorFactory: func(string) appgit.GitExecutor {
			git := mocks.NewMockGitExecutor(t)
			git.EXPECT().HasUncommittedChanges().Return(hasUncommitted, nil).Maybe()
			return git
		},
	})
	require.NoError(t, err)

	bus := NewCrossWorkflowEventBus()
	cp, err := NewControlPlane(ControlPlaneConfig{Registry: registry, Supervisor: supervisor, EventBus: bus})
	require.NoError(t, err)
	return cp, bus
}

// runUntilPausedInPhase starts a workflow, assigns perles-d10.1 to worker-1, moves the worker
// to phase (via the real handlers where a handler exists), pauses the workflow, and then
// simulates the app going away: the session is flushed and closed and the runtime dropped,
// while the SQLite row stays Paused. It returns the workflow ID and the session directory.
func runUntilPausedInPhase(t *testing.T, ctx context.Context, cp ControlPlane, bus *CrossWorkflowEventBus, rt *coldResumeInfra, workDir string, phase events.ProcessPhase) (WorkflowID, string) {
	t.Helper()
	return runUntilPaused(t, ctx, cp, bus, rt, workDir, d10Run{
		phase: phase, hasCompletedTurn: true, wantPhase: string(phase), wantTaskID: "perles-d10.1",
	})
}

// d10Run configures runUntilPaused.
type d10Run struct {
	phase            events.ProcessPhase // phase to put worker-1 in after assign_task
	hasCompletedTurn bool                // false: worker-1 is a replacement whose first turn is still running
	beforePause      func(t *testing.T, ctx context.Context, rt *coldResumeInfra)
	wantPhase        string // final_phase on disk before the restart
	wantTaskID       string // task_id on disk before the restart
}

func runUntilPaused(t *testing.T, ctx context.Context, cp ControlPlane, bus *CrossWorkflowEventBus, rt *coldResumeInfra, workDir string, run d10Run) (WorkflowID, string) {
	t.Helper()
	phase := run.phase

	id, err := cp.Create(ctx, WorkflowSpec{TemplateID: "cook", InitialPrompt: "Do the epic", Name: "d10", WorkDir: workDir})
	require.NoError(t, err)
	require.NoError(t, cp.Start(ctx, id))
	inst, err := cp.Get(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, inst.Session)
	// The cross-workflow forwarder reads WorkflowInstance fields without a lock while Pause
	// writes them (a pre-existing race, outside D10). Detach it so -race checks D10 only.
	bus.DetachWorkflow(id)

	// The worker exists (its spawn event registers it in the session metadata).
	coord := &repository.Process{ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady}
	require.NoError(t, rt.infra.Repositories.ProcessRepo.Save(coord))
	worker := &repository.Process{ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady,
		HasCompletedTurn: run.hasCompletedTurn}
	require.NoError(t, rt.infra.Repositories.ProcessRepo.Save(worker))
	rt.infra.Core.EventBus.Publish(pubsub.UpdatedEvent, events.NewProcessEvent(events.ProcessSpawned, "worker-1", events.RoleWorker))

	submit := func(cmd command.Command) {
		t.Helper()
		result, err := rt.infra.Core.Processor.SubmitAndWait(ctx, cmd)
		require.NoError(t, err)
		require.True(t, result.Success, "%v", result.Error)
	}
	submit(command.NewAssignTaskCommand(command.SourceMCPTool, "worker-1", "perles-d10.1", "implement it", ""))

	if phase == events.ProcessPhaseCommitting {
		// approve_commit needs a review cycle; write the phase the way it would arrive.
		rt.infra.Core.EventBus.Publish(pubsub.UpdatedEvent,
			events.NewProcessEvent(events.ProcessStatusChange, "worker-1", events.RoleWorker).
				WithStatus(events.ProcessStatusReady).
				WithPhase(events.ProcessPhaseCommitting).
				WithTaskID("perles-d10.1"))
	}

	if run.beforePause != nil {
		run.beforePause(t, ctx, rt)
	}

	// Pause mid-phase. The pause event carries no phase and must not clear final_phase.
	require.NoError(t, cp.Pause(ctx, id))
	if run.beforePause == nil {
		proc, err := rt.infra.Repositories.ProcessRepo.Get("worker-1")
		require.NoError(t, err)
		require.Equal(t, repository.StatusPaused, proc.Status)
	}

	// A token-usage event saves metadata.json; once it is visible, every earlier event
	// (spawn, assign, pause) has been applied, because the session handles them in order.
	rt.infra.Core.EventBus.Publish(pubsub.UpdatedEvent,
		events.NewProcessEvent(events.ProcessTokenUsage, "worker-1", events.RoleWorker).
			WithMetrics(&metrics.TokenMetrics{TokensUsed: 4242}))
	sessionDir := inst.SessionDir
	require.Eventually(t, func() bool {
		meta, err := session.Load(sessionDir)
		return err == nil && len(meta.Workers) == 1 && meta.Workers[0].TokenUsage.ContextTokens == 4242
	}, 5*time.Second, 10*time.Millisecond)

	meta, err := session.Load(sessionDir)
	require.NoError(t, err)
	require.Equal(t, run.wantPhase, meta.Workers[0].FinalPhase, "final_phase on disk before the restart")
	require.Equal(t, run.wantTaskID, meta.Workers[0].TaskID, "task_id on disk before the restart")

	// "Restart": the process exits without stopping the workflow.
	require.NoError(t, inst.Session.Close(session.StatusCompleted))
	require.NoError(t, inst.HTTPServer.Close())
	inst.Cancel()
	return id, sessionDir
}

func TestColdResume_D10_WorkerRestoredMidImplementing(t *testing.T) {
	ctx := context.Background()
	db, cleanup := setupTestDB(t)
	defer cleanup()
	sessionsDir := t.TempDir()
	workDir := t.TempDir()

	// Step 1: pause a worker mid-Implementing, restart.
	before := newColdResumeInfra(t)
	cp1, bus1 := newColdResumeControlPlane(t, NewDurableRegistry("d10", db.SessionRepository()), sessionsDir, before, false)
	id, sessionDir := runUntilPausedInPhase(t, ctx, cp1, bus1, before, workDir, events.ProcessPhaseImplementing)

	after := newColdResumeInfra(t)
	cp2, _ := newColdResumeControlPlane(t, NewDurableRegistry("d10", db.SessionRepository()), sessionsDir, after, false)
	inst, err := cp2.Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkflowPaused, inst.State)
	require.Nil(t, inst.Infrastructure, "restart: the workflow is loaded from SQLite with no runtime")

	// ...resume (cold).
	require.NoError(t, cp2.Resume(ctx, id))
	inst, err = cp2.Get(ctx, id)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = inst.Session.Close(session.StatusCompleted)
		_ = inst.HTTPServer.Close()
		inst.Cancel()
	})

	// Step 2: the worker is Idle with no task, and metadata.json shows final_phase "idle".
	proc, err := after.infra.Repositories.ProcessRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, repository.StatusReady, proc.Status)
	require.NotNil(t, proc.Phase)
	require.Equal(t, events.ProcessPhaseIdle, *proc.Phase)
	require.Empty(t, proc.TaskID)
	meta, err := session.Load(sessionDir)
	require.NoError(t, err)
	require.Len(t, meta.Workers, 1)
	require.Equal(t, "idle", meta.Workers[0].FinalPhase)
	require.Empty(t, meta.Workers[0].TaskID)

	// Step 3: the resume message lists the prior phase and task, says the bd issue is still
	// in_progress, and reports HasUncommittedChanges.
	sent := after.sends.commands()
	require.Len(t, sent, 1)
	require.Equal(t, repository.CoordinatorID, sent[0].ProcessID)
	msg := sent[0].Content
	require.Contains(t, msg, "- worker-1: was implementing on task perles-d10.1 (bd issue still in_progress)")
	require.Contains(t, msg, "still in_progress and assigned in bd")
	require.Contains(t, msg, "Uncommitted changes in "+workDir+": no.")
	require.Empty(t, inst.RestoredWorkers, "restored state is cleared once reported")

	// Step 4: assign_task of the same task succeeds, and report_implementation_complete succeeds.
	result, err := after.infra.Core.Processor.SubmitAndWait(ctx,
		command.NewAssignTaskCommand(command.SourceMCPTool, "worker-1", "perles-d10.1", "continue", ""))
	require.NoError(t, err)
	require.True(t, result.Success, "%v", result.Error)
	result, err = after.infra.Core.Processor.SubmitAndWait(ctx,
		command.NewReportCompleteCommand(command.SourceMCPTool, "worker-1", "done"))
	require.NoError(t, err)
	require.True(t, result.Success, "%v", result.Error)

	proc, err = after.infra.Repositories.ProcessRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseAwaitingReview, *proc.Phase)
	task, err := after.taskRepo.Get("perles-d10.1")
	require.NoError(t, err)
	require.Equal(t, repository.TaskInReview, task.Status)
}

func TestColdResume_D10_CommittingWithDirtyWorktree(t *testing.T) {
	ctx := context.Background()
	db, cleanup := setupTestDB(t)
	defer cleanup()
	sessionsDir := t.TempDir()
	workDir := t.TempDir()

	before := newColdResumeInfra(t)
	cp1, bus1 := newColdResumeControlPlane(t, NewDurableRegistry("d10", db.SessionRepository()), sessionsDir, before, true)
	id, sessionDir := runUntilPausedInPhase(t, ctx, cp1, bus1, before, workDir, events.ProcessPhaseCommitting)

	after := newColdResumeInfra(t)
	cp2, _ := newColdResumeControlPlane(t, NewDurableRegistry("d10", db.SessionRepository()), sessionsDir, after, true)
	require.NoError(t, cp2.Resume(ctx, id))
	inst, err := cp2.Get(ctx, id)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = inst.Session.Close(session.StatusCompleted)
		_ = inst.HTTPServer.Close()
		inst.Cancel()
	})

	sent := after.sends.commands()
	require.Len(t, sent, 1)
	msg := sent[0].Content
	require.Contains(t, msg, "- worker-1: was committing on task perles-d10.1 (bd issue still in_progress)")
	require.Contains(t, msg, "Uncommitted changes in "+workDir+": yes. A worker was committing")

	proc, err := after.infra.Repositories.ProcessRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseIdle, *proc.Phase)
	meta, err := session.Load(sessionDir)
	require.NoError(t, err)
	require.Equal(t, "idle", meta.Workers[0].FinalPhase)
}

// After a release that ends in Failed (out of context, or a replacement's startup failure),
// metadata.json holds no task_id and an idle phase, and a cold resume does not report the
// released task as still held.
func TestColdResume_ReleasedWorkerIsNotReportedOnItsTask(t *testing.T) {
	cases := map[string]struct {
		hasCompletedTurn bool
		turnErr          error
	}{
		"context exceeded":            {hasCompletedTurn: true, turnErr: &process.ContextExceededError{}},
		"replacement startup failure": {hasCompletedTurn: false, turnErr: errors.New("first turn failed")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db, cleanup := setupTestDB(t)
			defer cleanup()
			sessionsDir := t.TempDir()
			workDir := t.TempDir()

			before := newColdResumeInfra(t)
			cp1, bus1 := newColdResumeControlPlane(t, NewDurableRegistry("d10", db.SessionRepository()), sessionsDir, before, false)
			id, sessionDir := runUntilPaused(t, ctx, cp1, bus1, before, workDir, d10Run{
				phase:            events.ProcessPhaseImplementing,
				hasCompletedTurn: tc.hasCompletedTurn,
				beforePause: func(t *testing.T, ctx context.Context, rt *coldResumeInfra) {
					result, err := rt.infra.Core.Processor.SubmitAndWait(ctx,
						command.NewProcessTurnCompleteCommand("worker-1", false, nil, tc.turnErr))
					require.NoError(t, err)
					require.True(t, result.Success, "%v", result.Error)
					proc, err := rt.infra.Repositories.ProcessRepo.Get("worker-1")
					require.NoError(t, err)
					require.Equal(t, repository.StatusFailed, proc.Status)
					require.Empty(t, proc.TaskID)
				},
				wantPhase:  "idle",
				wantTaskID: "",
			})

			after := newColdResumeInfra(t)
			cp2, _ := newColdResumeControlPlane(t, NewDurableRegistry("d10", db.SessionRepository()), sessionsDir, after, false)
			require.NoError(t, cp2.Resume(ctx, id))
			inst, err := cp2.Get(ctx, id)
			require.NoError(t, err)
			t.Cleanup(func() {
				_ = inst.Session.Close(session.StatusCompleted)
				_ = inst.HTTPServer.Close()
				inst.Cancel()
			})

			sent := after.sends.commands()
			require.Len(t, sent, 1)
			msg := sent[0].Content
			require.Contains(t, msg, "- worker-1: was idle\n")
			require.NotContains(t, msg, "perles-d10.1", "the released task is not listed")

			meta, err := session.Load(sessionDir)
			require.NoError(t, err)
			require.Equal(t, "idle", meta.Workers[0].FinalPhase)
			require.Empty(t, meta.Workers[0].TaskID)
		})
	}
}
