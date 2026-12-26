package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/mcp"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt/roles"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
)

// recordedIdentity is one RecordProcessIdentity call.
type recordedIdentity struct {
	processID string
	identity  client.ProcessIdentity
}

// fakeIdentityRecorder records RecordProcessIdentity calls.
type fakeIdentityRecorder struct {
	calls []recordedIdentity
	err   error
}

func (r *fakeIdentityRecorder) RecordProcessIdentity(processID string, identity client.ProcessIdentity) error {
	r.calls = append(r.calls, recordedIdentity{processID, identity})
	return r.err
}

func TestUnifiedSpawner_RecordsIdentityPerRoleAtSpawn(t *testing.T) {
	// Mixed clients across roles: each spawn records the client that spawned it.
	coord := &mockHeadlessClient{clientType: client.ClientClaude, spawnedProc: newMockHeadlessProcess("c")}
	worker := &mockHeadlessClient{clientType: client.ClientCodex, spawnedProc: newMockHeadlessProcess("w")}
	observer := &mockHeadlessClient{clientType: client.ClientGemini, spawnedProc: newMockHeadlessProcess("o")}
	recorder := &fakeIdentityRecorder{}

	spawner := NewUnifiedProcessSpawner(UnifiedSpawnerConfig{
		CoordinatorClient: coord,
		WorkerClient:      worker,
		ObserverClient:    observer,
		Port:              8080,
		Submitter:         &mockCommandSubmitter{},
		EventBus:          pubsub.NewBroker[any](),
		IdentityRecorder:  recorder,
	})

	tests := []struct {
		id   string
		role repository.ProcessRole
		want client.ClientType
	}{
		{repository.CoordinatorID, repository.RoleCoordinator, client.ClientClaude},
		{"worker-1", repository.RoleWorker, client.ClientCodex},
		{repository.ObserverID, repository.RoleObserver, client.ClientGemini},
	}
	for _, tt := range tests {
		proc, err := spawner.SpawnProcess(context.Background(), tt.id, tt.role, SpawnOptions{})
		require.NoError(t, err)
		require.Equal(t, tt.want, proc.ClientType(), "process carries its spawn client")
		proc.Stop()
	}

	require.Equal(t, []recordedIdentity{
		{repository.CoordinatorID, client.CLIIdentity(client.ClientClaude)},
		{"worker-1", client.CLIIdentity(client.ClientCodex)},
		{repository.ObserverID, client.CLIIdentity(client.ClientGemini)},
	}, recorder.calls)
}

func TestUnifiedSpawner_RecordIdentityFailureDoesNotFailSpawn(t *testing.T) {
	worker := &mockHeadlessClient{clientType: client.ClientCodex, spawnedProc: newMockHeadlessProcess("w")}
	recorder := &fakeIdentityRecorder{err: errors.New("disk full")}
	spawner := NewUnifiedProcessSpawner(UnifiedSpawnerConfig{
		CoordinatorClient: worker,
		Submitter:         &mockCommandSubmitter{},
		EventBus:          pubsub.NewBroker[any](),
		IdentityRecorder:  recorder,
	})

	proc, err := spawner.SpawnProcess(context.Background(), "worker-1", repository.RoleWorker, SpawnOptions{})
	require.NoError(t, err)
	proc.Stop()
	require.Len(t, recorder.calls, 1)
}

func TestUnifiedSpawner_SpawnFailureRecordsNothing(t *testing.T) {
	worker := &mockHeadlessClient{clientType: client.ClientCodex, spawnErr: errors.New("boom")}
	recorder := &fakeIdentityRecorder{}
	spawner := NewUnifiedProcessSpawner(UnifiedSpawnerConfig{
		CoordinatorClient: worker,
		IdentityRecorder:  recorder,
	})

	_, err := spawner.SpawnProcess(context.Background(), "worker-1", repository.RoleWorker, SpawnOptions{})
	require.Error(t, err)
	require.Empty(t, recorder.calls)
}

func TestSessionProvider_MCPConfigFollowsRecordedClient(t *testing.T) {
	// The role clients are claude, but each process was recorded with another client:
	// its MCP config must be in its recorded client's format.
	registry := process.NewProcessRegistry()
	claudeClient := &mockHeadlessClient{clientType: client.ClientClaude}
	provider := NewProcessRegistrySessionProvider(registry, claudeClient, claudeClient, claudeClient, "/w", 8765)

	registry.Register(process.NewDormant(repository.CoordinatorID, repository.RoleCoordinator, "c", nil, nil,
		process.WithClientType(client.ClientCodex)))
	registry.Register(process.NewDormant(repository.ObserverID, repository.RoleObserver, "o", nil, nil,
		process.WithClientType(client.ClientOpenCode)))
	registry.Register(process.NewDormant("worker-1", repository.RoleWorker, "w", nil, nil,
		process.WithClientType(client.ClientGemini)))
	registry.Register(process.NewDormant("worker-2", repository.RoleWorker, "w2", nil, nil)) // nothing recorded

	got, err := provider.GenerateProcessMCPConfig(repository.CoordinatorID)
	require.NoError(t, err)
	require.Equal(t, mcp.GenerateCoordinatorConfigCodex(8765), got)

	got, err = provider.GenerateProcessMCPConfig(repository.ObserverID)
	require.NoError(t, err)
	want, err := mcp.GenerateObserverConfigOpenCode(8765)
	require.NoError(t, err)
	require.Equal(t, want, got)

	got, err = provider.GenerateProcessMCPConfig("worker-1")
	require.NoError(t, err)
	want, err = mcp.GenerateWorkerConfigGemini(8765, "worker-1")
	require.NoError(t, err)
	require.Equal(t, want, got)

	got, err = provider.GenerateProcessMCPConfig("worker-2")
	require.NoError(t, err)
	want, err = mcp.GenerateWorkerConfigHTTP(8765, "worker-2")
	require.NoError(t, err)
	require.Equal(t, want, got, "no recorded client: the role's (claude) format")
}

func TestSessionProvider_ClientTypeAndFreshSession(t *testing.T) {
	registry := process.NewProcessRegistry()
	provider := NewProcessRegistrySessionProvider(registry, nil, nil, nil, "/w", 8765)
	registry.Register(process.NewDormant("worker-1", repository.RoleWorker, "", nil, nil,
		process.WithClientType(client.ClientCodex), process.WithFreshSession()))
	registry.Register(process.NewDormant("worker-2", repository.RoleWorker, "ref", nil, nil))

	ct, err := provider.GetProcessClientType("worker-1")
	require.NoError(t, err)
	require.Equal(t, client.ClientCodex, ct)
	require.True(t, provider.IsFreshSession("worker-1"))

	ct, err = provider.GetProcessClientType("worker-2")
	require.NoError(t, err)
	require.Empty(t, ct)
	require.False(t, provider.IsFreshSession("worker-2"))

	_, err = provider.GetProcessClientType("missing")
	require.ErrorContains(t, err, "process missing not found")
	require.False(t, provider.IsFreshSession("missing"))
}

func TestMCPConfigHelpers_AllClientTypes(t *testing.T) {
	types := []client.ClientType{"", client.ClientClaude, client.ClientAmp, client.ClientCodex,
		client.ClientCursor, client.ClientGemini, client.ClientOpenCode}
	for _, ct := range types {
		t.Run(string(ct), func(t *testing.T) {
			c, err := coordinatorMCPConfig(ct, 9000)
			require.NoError(t, err)
			require.NotEmpty(t, c)
			w, err := workerMCPConfig(ct, 9000, "worker-7")
			require.NoError(t, err)
			require.Contains(t, w, "worker-7")
			o, err := observerMCPConfig(ct, 9000)
			require.NoError(t, err)
			require.NotEmpty(t, o)
		})
	}
}

func TestFreshSessionSystemPrompt(t *testing.T) {
	coord, err := FreshSessionSystemPrompt(repository.CoordinatorID)
	require.NoError(t, err)
	want, err := prompt.BuildCoordinatorSystemPrompt()
	require.NoError(t, err)
	require.Equal(t, want, coord)

	observer, err := FreshSessionSystemPrompt(repository.ObserverID)
	require.NoError(t, err)
	require.Equal(t, roles.ObserverSystemPrompt(), observer)

	worker, err := FreshSessionSystemPrompt("worker-5")
	require.NoError(t, err)
	require.Equal(t, roles.ComposeSystemPrompt("worker-5", roles.AgentTypeGeneric, nil), worker)
}

func TestFreshSessionNotice(t *testing.T) {
	notice := FreshSessionNotice(client.ClientCodex)
	require.Contains(t, notice, "new codex session")
	require.Contains(t, notice, "none of your earlier conversation")
}
