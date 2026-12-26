package controlplane

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	orchmock "github.com/zjrosen/perles/internal/orchestration/mock"
	"github.com/zjrosen/perles/internal/orchestration/session"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
)

// Wiring, cold resume: SupervisorConfig.TurnTimeouts reaches the processes that
// restoreProcessStateFromSession puts in the registry, so a restored worker resumed on a
// silent CLI is timed out.
func TestRestoreProcessStateFromSession_AppliesTurnTimeouts(t *testing.T) {
	sessionDir := t.TempDir()
	meta := &session.Metadata{
		SessionID:             "resumed",
		StartTime:             time.Now().Add(-time.Hour),
		Status:                session.StatusRunning,
		CoordinatorSessionRef: "coord-ref",
		Workers: []session.WorkerMetadata{
			{ID: "worker-1", SpawnedAt: time.Now(), FinalPhase: "idle", HeadlessSessionRef: "ref-1"},
		},
	}
	require.NoError(t, meta.Save(sessionDir))

	cfg, _, _ := newTestSupervisorConfig(t)
	cfg.TurnTimeouts = process.TurnTimeouts{Idle: 100 * time.Millisecond}
	sup, err := NewSupervisor(cfg)
	require.NoError(t, err)

	infra := createMinimalInfrastructure(t)
	turns := make(chan *command.ProcessTurnCompleteCommand, 1)
	infra.Core.Processor.RegisterHandler(command.CmdProcessTurnComplete, turnCaptureHandler(turns))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go infra.Core.Processor.Run(ctx)
	require.NoError(t, infra.Core.Processor.WaitForReady(ctx))
	registry := process.NewProcessRegistry()
	infra.Internal.ProcessRegistry = registry
	inst := &WorkflowInstance{SessionDir: sessionDir, Infrastructure: infra}
	require.NoError(t, sup.(*defaultSupervisor).restoreProcessStateFromSession(inst, context.Background()))

	worker := registry.Get("worker-1")
	require.NotNil(t, worker)
	cli := orchmock.NewProcess() // silent until cancelled
	worker.Resume(cli)
	t.Cleanup(worker.Stop)

	select {
	case turn := <-turns:
		require.Equal(t, "worker-1", turn.ProcessID)
		require.False(t, turn.Succeeded)
		require.ErrorIs(t, turn.Error, process.ErrTurnIdleTimeout)
	case <-time.After(5 * time.Second):
		t.Fatal("the resumed turn never completed: no turn timeout")
	}
	require.Equal(t, client.StatusCancelled, cli.Status(), "the watchdog cancelled the silent CLI")
}

// turnCaptureHandler forwards each ProcessTurnCompleteCommand to turns.
type turnCaptureHandler chan *command.ProcessTurnCompleteCommand

func (h turnCaptureHandler) Handle(_ context.Context, cmd command.Command) (*command.CommandResult, error) {
	h <- cmd.(*command.ProcessTurnCompleteCommand)
	return &command.CommandResult{Success: true}, nil
}
