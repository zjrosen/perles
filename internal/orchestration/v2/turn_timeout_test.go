package v2

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
	orchmock "github.com/zjrosen/perles/internal/orchestration/mock"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
)

// Wiring: SimpleInfrastructure (the chat panel) passes TurnTimeouts to the process it
// spawns, so a silent chat CLI is timed out and its turn fails "timed out".
func TestSimpleInfrastructure_AppliesTurnTimeouts(t *testing.T) {
	provider := mocks.NewMockAgentProvider(t)
	provider.EXPECT().Client().Return(orchmock.NewClient(), nil) // silent mock processes
	provider.EXPECT().Extensions().Return(map[string]any{})

	infra, err := NewSimpleInfrastructure(SimpleInfrastructureConfig{
		AgentProvider: provider,
		WorkDir:       t.TempDir(),
		SystemPrompt:  "test",
		TurnTimeouts:  process.TurnTimeouts{Idle: 100 * time.Millisecond},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := infra.EventBus.Subscribe(ctx)
	require.NoError(t, infra.Start())
	t.Cleanup(infra.Shutdown)

	infra.CmdSubmitter.Submit(command.NewSpawnProcessCommand(command.SourceUser, repository.RoleWorker))

	waitCtx, waitCancel := context.WithTimeout(ctx, 10*time.Second)
	defer waitCancel()
	requireTimedOutError(t, waitCtx, sub)
}

// Wiring: NewInfrastructure (dashboard workflows) passes InfrastructureConfig.TurnTimeouts
// to the processes its spawner starts, so a silent worker CLI is timed out.
func TestNewInfrastructure_AppliesTurnTimeouts(t *testing.T) {
	provider := mocks.NewMockAgentProvider(t)
	provider.EXPECT().Client().Return(orchmock.NewClient(), nil).Maybe() // silent mock processes
	provider.EXPECT().Extensions().Return(map[string]any{}).Maybe()
	provider.EXPECT().Type().Return(client.ClientMock).Maybe()

	infra, err := NewInfrastructure(InfrastructureConfig{
		Port:           8080,
		AgentProviders: client.AgentProviders{client.RoleCoordinator: provider},
		WorkDir:        t.TempDir(),
		TaskExecutor:   createTestTaskExecutor(t),
		TurnTimeouts:   process.TurnTimeouts{Idle: 100 * time.Millisecond},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sub := infra.Core.EventBus.Subscribe(ctx)
	require.NoError(t, infra.Start(ctx))
	defer infra.Shutdown()

	_, err = infra.Core.Processor.SubmitAndWait(ctx,
		command.NewSpawnProcessCommand(command.SourceMCPTool, repository.RoleWorker))
	require.NoError(t, err)
	requireTimedOutError(t, ctx, sub)
}

// requireTimedOutError waits for a ProcessError carrying ErrTurnIdleTimeout.
func requireTimedOutError(t *testing.T, ctx context.Context, sub <-chan pubsub.Event[any]) {
	t.Helper()
	for {
		select {
		case ev := <-sub:
			pe, ok := ev.Payload.(events.ProcessEvent)
			if !ok || pe.Type != events.ProcessError {
				continue
			}
			require.ErrorIs(t, pe.Error, process.ErrTurnIdleTimeout)
			require.Contains(t, pe.Error.Error(), "timed out")
			return
		case <-ctx.Done():
			t.Fatal("no timed-out ProcessError")
		}
	}
}
