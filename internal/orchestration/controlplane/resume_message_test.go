package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	appgit "github.com/zjrosen/perles/internal/git/application"
	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/session"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

func gitFactoryReturning(t *testing.T, dirty bool, err error) func(string) appgit.GitExecutor {
	t.Helper()
	return func(string) appgit.GitExecutor {
		git := mocks.NewMockGitExecutor(t)
		git.EXPECT().HasUncommittedChanges().Return(dirty, err).Maybe()
		return git
	}
}

// resumeAndCapture resumes a paused instance carrying restored and returns the message sent
// to the coordinator.
func resumeAndCapture(t *testing.T, restored []session.RestoredWorkerState, gitFactory func(string) appgit.GitExecutor, setup ...func(*WorkflowInstance)) (string, *WorkflowInstance) {
	t.Helper()
	cfg, mockProvider, mockFactory := newTestSupervisorConfig(t)
	cfg.GitExecutorFactory = gitFactory
	supervisor, err := NewSupervisor(cfg)
	require.NoError(t, err)

	inst := newTestInstance(t, "resume-message")
	inst.State = WorkflowPaused
	inst.WorkDir = "/work/repo"
	inst.RestoredWorkers = restored
	for _, f := range setup {
		f(inst)
	}

	infra := createMinimalInfrastructure(t)
	mockFactory.On("Create", mock.AnythingOfType("v2.InfrastructureConfig")).Return(infra, nil).Maybe()
	setupAgentProviderMock(t, mockProvider)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go infra.Core.Processor.Run(ctx)
	require.NoError(t, infra.Core.Processor.WaitForReady(ctx))
	inst.Infrastructure = infra
	inst.Ctx = ctx
	require.NoError(t, infra.Repositories.ProcessRepo.Save(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusPaused,
	}))

	capture := &sendCapture{}
	infra.Core.Processor.RegisterHandler(command.CmdResumeProcess, &handlerTracker{})
	infra.Core.Processor.RegisterHandler(command.CmdSendToProcess, capture)

	require.NoError(t, supervisor.Resume(ctx, inst))
	sent := capture.commands()
	require.Len(t, sent, 1)
	return sent[0].Content, inst
}

func TestResumeMessage_ListsPriorPhaseTaskAndUncommittedChanges(t *testing.T) {
	msg, inst := resumeAndCapture(t, []session.RestoredWorkerState{
		{WorkerID: "worker-1", PriorPhase: events.ProcessPhaseImplementing, PriorTaskID: "perles-abc.1"},
		{WorkerID: "worker-2", PriorPhase: events.ProcessPhaseIdle},
		{WorkerID: "worker-3"}, // no recorded phase
	}, gitFactoryReturning(t, true, nil))

	require.Contains(t, msg, "query_worker_state", "the base resume message is kept")
	require.Contains(t, msg, "Every worker below is now idle with no task assigned")
	require.Contains(t, msg, "still in_progress and assigned in bd")
	require.Contains(t, msg, "- worker-1: was implementing on task perles-abc.1 (bd issue still in_progress)\n")
	require.Contains(t, msg, "- worker-2: was idle\n")
	require.Contains(t, msg, "- worker-3: was idle\n")
	require.Contains(t, msg, "Uncommitted changes in /work/repo: yes.")
	require.NotContains(t, msg, "A worker was committing", "no worker was committing")
	require.Nil(t, inst.RestoredWorkers, "cleared once reported")
}

func TestResumeMessage_OldSessionWithoutTaskID(t *testing.T) {
	// A pre-task_id metadata.json gives a prior phase only: no task line.
	msg, _ := resumeAndCapture(t, []session.RestoredWorkerState{
		{WorkerID: "worker-1", PriorPhase: events.ProcessPhaseReviewing},
	}, gitFactoryReturning(t, false, nil))

	require.Contains(t, msg, "- worker-1: was reviewing\n")
	require.NotContains(t, msg, "on task")
	require.NotContains(t, msg, "(bd issue still in_progress)")
	require.Contains(t, msg, "Uncommitted changes in /work/repo: no.")
}

func TestResumeMessage_WarmResumeHasNoRestoredSection(t *testing.T) {
	msg, _ := resumeAndCapture(t, nil, gitFactoryReturning(t, true, nil))

	require.NotContains(t, msg, "restored after a restart")
	require.NotContains(t, msg, "Uncommitted changes")
}

func TestRestoredWorkersSection_UncommittedCheck(t *testing.T) {
	restored := []session.RestoredWorkerState{
		{WorkerID: "worker-1", PriorPhase: events.ProcessPhaseCommitting, PriorTaskID: "perles-abc.2"},
	}

	t.Run("worktree preferred and committing warning", func(t *testing.T) {
		var checked string
		s := &defaultSupervisor{gitExecutorFactory: func(dir string) appgit.GitExecutor {
			checked = dir
			return gitFactoryReturning(t, true, nil)(dir)
		}}
		inst := &WorkflowInstance{WorkDir: "/work/repo", WorktreePath: "/work/tree", RestoredWorkers: restored}

		section := s.restoredWorkersSection(inst)

		require.Equal(t, "/work/tree", checked)
		require.Contains(t, section, "- worker-1: was committing on task perles-abc.2")
		require.Contains(t, section, "Uncommitted changes in /work/tree: yes. A worker was committing")
	})

	t.Run("check error is reported", func(t *testing.T) {
		s := &defaultSupervisor{gitExecutorFactory: gitFactoryReturning(t, false, errors.New("not a git repo"))}
		inst := &WorkflowInstance{WorkDir: "/work/repo", RestoredWorkers: restored}

		require.Contains(t, s.restoredWorkersSection(inst), "Uncommitted changes in /work/repo: could not be checked (not a git repo).")
	})

	t.Run("no git executor or no directory", func(t *testing.T) {
		s := &defaultSupervisor{}
		inst := &WorkflowInstance{WorkDir: "/work/repo", RestoredWorkers: restored}
		require.NotContains(t, s.restoredWorkersSection(inst), "Uncommitted changes")

		s = &defaultSupervisor{gitExecutorFactory: gitFactoryReturning(t, true, nil)}
		inst = &WorkflowInstance{RestoredWorkers: restored}
		require.NotContains(t, s.restoredWorkersSection(inst), "Uncommitted changes")
	})

	t.Run("nothing restored", func(t *testing.T) {
		s := &defaultSupervisor{gitExecutorFactory: gitFactoryReturning(t, true, nil)}
		require.Empty(t, s.restoredWorkersSection(&WorkflowInstance{PausedAt: time.Now()}))
	})
}

func TestRestoreProcessStateFromSession_PreTaskIDMetadata(t *testing.T) {
	// metadata.json as written before task_id existed, plus a worker with no final_phase.
	sessionDir := t.TempDir()
	meta := &session.Metadata{
		SessionID: "old-session",
		StartTime: time.Now().Add(-time.Hour),
		Status:    session.StatusRunning,
		Workers: []session.WorkerMetadata{
			{ID: "worker-1", SpawnedAt: time.Now(), FinalPhase: "implementing"},
			{ID: "worker-2", SpawnedAt: time.Now()},
		},
	}
	require.NoError(t, meta.Save(sessionDir))

	infra := createMinimalInfrastructure(t)
	inst := &WorkflowInstance{SessionDir: sessionDir, Infrastructure: infra}
	s := &defaultSupervisor{}

	require.NoError(t, s.restoreProcessStateFromSession(inst, context.Background()))

	require.Equal(t, []session.RestoredWorkerState{
		{WorkerID: "worker-1", PriorPhase: events.ProcessPhaseImplementing},
		{WorkerID: "worker-2"},
	}, inst.RestoredWorkers)
	proc, err := infra.Repositories.ProcessRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseIdle, *proc.Phase)

	section := s.restoredWorkersSection(inst)
	require.Contains(t, section, "- worker-1: was implementing\n")
	require.NotContains(t, section, "on task")
}

// Recording the restored workers as idle in metadata.json is not fatal: with the session
// already closed, restore still succeeds, the process registry is still restored, and the
// prior state is still carried for the resume message.
func TestRestoreProcessStateFromSession_MarkIdleFailureIsNotFatal(t *testing.T) {
	sessionDir := filepath.Join(t.TempDir(), "session")
	sess, err := session.New("closed-session", sessionDir)
	require.NoError(t, err)
	require.NoError(t, sess.Close(session.StatusCompleted))
	meta := &session.Metadata{
		SessionID: "closed-session",
		StartTime: time.Now().Add(-time.Hour),
		Status:    session.StatusRunning,
		Workers: []session.WorkerMetadata{
			{ID: "worker-1", SpawnedAt: time.Now(), FinalPhase: "implementing", TaskID: "perles-abc.1", HeadlessSessionRef: "ref-1"},
		},
	}
	require.NoError(t, meta.Save(sessionDir))
	require.ErrorIs(t, sess.MarkRestoredWorkersIdle([]string{"worker-1"}), os.ErrClosed, "precondition: the write fails")

	infra := createMinimalInfrastructure(t)
	registry := process.NewProcessRegistry()
	infra.Internal.ProcessRegistry = registry
	inst := &WorkflowInstance{SessionDir: sessionDir, Infrastructure: infra, Session: sess}
	s := &defaultSupervisor{}

	require.NoError(t, s.restoreProcessStateFromSession(inst, context.Background()))

	require.NotNil(t, registry.Get(repository.CoordinatorID), "registry restored: coordinator")
	require.NotNil(t, registry.Get("worker-1"), "registry restored: worker")
	require.Equal(t, []session.RestoredWorkerState{
		{WorkerID: "worker-1", PriorPhase: events.ProcessPhaseImplementing, PriorTaskID: "perles-abc.1"},
	}, inst.RestoredWorkers)
	proc, err := infra.Repositories.ProcessRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseIdle, *proc.Phase)
}
