package v2

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	orchmock "github.com/zjrosen/perles/internal/orchestration/mock"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// identityRecorder captures RecordProcessIdentity calls.
type identityRecorder struct {
	mu    sync.Mutex
	calls map[string]client.ProcessIdentity
}

func (r *identityRecorder) RecordProcessIdentity(processID string, identity client.ProcessIdentity) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[processID] = identity
	return nil
}

func (r *identityRecorder) recorded() map[string]client.ProcessIdentity {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]client.ProcessIdentity, len(r.calls))
	for k, v := range r.calls {
		out[k] = v
	}
	return out
}

// Wiring: NewInfrastructure hands InfrastructureConfig.ProcessIdentityRecorder to its
// spawner, so every spawned process's client is recorded at spawn (D16).
func TestNewInfrastructure_RecordsProcessIdentityAtSpawn(t *testing.T) {
	provider := mocks.NewMockAgentProvider(t)
	provider.EXPECT().Client().Return(orchmock.NewClient(), nil).Maybe()
	provider.EXPECT().Extensions().Return(map[string]any{}).Maybe()
	provider.EXPECT().Type().Return(client.ClientMock).Maybe()
	recorder := &identityRecorder{calls: map[string]client.ProcessIdentity{}}

	infra, err := NewInfrastructure(InfrastructureConfig{
		Port:                    8080,
		AgentProviders:          client.AgentProviders{client.RoleCoordinator: provider},
		WorkDir:                 t.TempDir(),
		TaskExecutor:            createTestTaskExecutor(t),
		ProcessIdentityRecorder: recorder,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, infra.Start(ctx))
	defer infra.Shutdown()

	result, err := infra.Core.Processor.SubmitAndWait(ctx,
		command.NewSpawnProcessCommand(command.SourceMCPTool, repository.RoleWorker))
	require.NoError(t, err)
	require.True(t, result.Success, "%v", result.Error)

	require.Equal(t, map[string]client.ProcessIdentity{
		"worker-1": client.CLIIdentity(client.ClientMock),
	}, recorder.recorded())
	require.Equal(t, client.ClientMock, infra.Internal.ProcessRegistry.Get("worker-1").ClientType())
}
