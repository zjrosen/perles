package integration

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// typedClient is a HeadlessClient of a given type that records every spawn config.
type typedClient struct {
	clientType client.ClientType
	spawnErr   error

	mu      sync.Mutex
	configs []client.Config
}

func (c *typedClient) Type() client.ClientType { return c.clientType }

func (c *typedClient) Spawn(_ context.Context, cfg client.Config) (client.HeadlessProcess, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.configs = append(c.configs, cfg)
	if c.spawnErr != nil {
		return nil, c.spawnErr
	}
	return &mockHeadlessProcess{}, nil
}

func (c *typedClient) spawned() []client.Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]client.Config(nil), c.configs...)
}

// stubProvider is an AgentProvider returning a fixed client and extensions.
type stubProvider struct {
	client     client.HeadlessClient
	err        error
	extensions map[string]any
}

func (p *stubProvider) Type() client.ClientType                { return p.client.Type() }
func (p *stubProvider) Client() (client.HeadlessClient, error) { return p.client, p.err }
func (p *stubProvider) Extensions() map[string]any             { return p.extensions }

// acceptingResumer accepts every resume.
type acceptingResumer struct{}

func (acceptingResumer) ResumeProcess(string, client.HeadlessProcess) error { return nil }

func newIdentityDeliverer(provider *mockSessionProvider, coord, worker, observer client.HeadlessClient, opts ...ProcessSessionDelivererOption) *ProcessSessionDeliverer {
	return NewProcessSessionDeliverer(provider, coord, worker, observer, acceptingResumer{},
		map[string]any{"role": "coordinator"}, map[string]any{"role": "worker"}, map[string]any{"role": "observer"},
		opts...)
}

func TestDeliver_RecordedClientDiffersFromRole_UsesRecordedClient(t *testing.T) {
	// worker_client was codex when worker-1 spawned; the config now says claude (D16).
	roleClient := &typedClient{clientType: client.ClientClaude}
	recorded := &typedClient{clientType: client.ClientCodex}

	type call struct {
		role       client.AgentProviderRole
		clientType client.ClientType
	}
	var calls []call
	factory := func(role client.AgentProviderRole, ct client.ClientType) client.AgentProvider {
		calls = append(calls, call{role, ct})
		return &stubProvider{client: recorded, extensions: map[string]any{"codex.model": "gpt-x"}}
	}

	provider := &mockSessionProvider{sessionID: "codex-session", clientType: client.ClientCodex}
	d := newIdentityDeliverer(provider, roleClient, roleClient, roleClient, WithProviderFactory(factory))

	require.NoError(t, d.Deliver(context.Background(), "worker-1", "hello"))
	require.NoError(t, d.Deliver(context.Background(), "worker-1", "again"))

	require.Empty(t, roleClient.spawned(), "the role's configured client must not resume another client's session")
	cfgs := recorded.spawned()
	require.Len(t, cfgs, 2)
	require.Equal(t, "codex-session", cfgs[0].SessionID)
	require.Equal(t, "hello", cfgs[0].Prompt)
	require.Equal(t, map[string]any{"codex.model": "gpt-x"}, cfgs[0].Extensions)
	require.Equal(t, []call{{client.RoleWorker, client.ClientCodex}}, calls, "provider is built once and cached")
}

func TestDeliver_RecordedClientPerRole(t *testing.T) {
	// Mixed clients: each process resumes with its own recorded client and the factory
	// is asked for the right role.
	tests := []struct {
		processID string
		recorded  client.ClientType
		wantRole  client.AgentProviderRole
	}{
		{repository.CoordinatorID, client.ClientAmp, client.RoleCoordinator},
		{repository.ObserverID, client.ClientGemini, client.RoleObserver},
		{"worker-3", client.ClientCodex, client.RoleWorker},
	}
	for _, tt := range tests {
		t.Run(tt.processID, func(t *testing.T) {
			roleClient := &typedClient{clientType: client.ClientClaude}
			recorded := &typedClient{clientType: tt.recorded}
			var gotRole client.AgentProviderRole
			factory := func(role client.AgentProviderRole, ct client.ClientType) client.AgentProvider {
				gotRole = role
				require.Equal(t, tt.recorded, ct)
				return &stubProvider{client: recorded}
			}
			provider := &mockSessionProvider{sessionID: "ref", clientType: tt.recorded}
			d := newIdentityDeliverer(provider, roleClient, roleClient, roleClient, WithProviderFactory(factory))

			require.NoError(t, d.Deliver(context.Background(), tt.processID, "msg"))
			require.Equal(t, tt.wantRole, gotRole)
			require.Len(t, recorded.spawned(), 1)
			require.Empty(t, roleClient.spawned())
		})
	}
}

func TestDeliver_RecordedClientMatchesRole_UsesRoleClientAndExtensions(t *testing.T) {
	coord := &typedClient{clientType: client.ClientClaude}
	worker := &typedClient{clientType: client.ClientCodex}
	factory := func(client.AgentProviderRole, client.ClientType) client.AgentProvider {
		t.Fatal("factory must not be used when the recorded client is the role's client")
		return nil
	}
	provider := &mockSessionProvider{sessionID: "ref", clientType: client.ClientCodex}
	d := newIdentityDeliverer(provider, coord, worker, coord, WithProviderFactory(factory))

	require.NoError(t, d.Deliver(context.Background(), "worker-1", "msg"))
	cfgs := worker.spawned()
	require.Len(t, cfgs, 1)
	require.Equal(t, map[string]any{"role": "worker"}, cfgs[0].Extensions)
}

func TestDeliver_NoRecordedClient_UsesRoleClient(t *testing.T) {
	// Pre-A3b process: nothing recorded, so the role's configured client is used as before.
	coord := &typedClient{clientType: client.ClientClaude}
	observer := &typedClient{clientType: client.ClientGemini}
	provider := &mockSessionProvider{sessionID: "ref"}
	d := newIdentityDeliverer(provider, coord, coord, observer)

	require.NoError(t, d.Deliver(context.Background(), repository.ObserverID, "msg"))
	require.Len(t, observer.spawned(), 1)
	require.Equal(t, map[string]any{"role": "observer"}, observer.spawned()[0].Extensions)
	require.Empty(t, coord.spawned())
}

func TestDeliver_RecordedClientUnavailable_ErrorsWithoutSwitching(t *testing.T) {
	roleClient := &typedClient{clientType: client.ClientClaude}
	// No factory: the default provider uses client.NewClient, which rejects an unknown type.
	provider := &mockSessionProvider{sessionID: "ref", clientType: "no-such-client"}
	d := newIdentityDeliverer(provider, roleClient, roleClient, roleClient)

	err := d.Deliver(context.Background(), "worker-2", "msg")
	require.Error(t, err)
	require.ErrorIs(t, err, client.ErrUnknownClientType)
	require.Contains(t, err.Error(), "worker-2 was spawned with client no-such-client")
	require.Empty(t, roleClient.spawned(), "an unusable recorded client must not silently fall back to the role's client")
}

func TestDeliver_RecordedClientSpawnFails_NamesClient(t *testing.T) {
	// The recorded client is known but its CLI cannot start (e.g. no longer installed).
	roleClient := &typedClient{clientType: client.ClientClaude}
	recorded := &typedClient{clientType: client.ClientCodex, spawnErr: errors.New("executable file not found")}
	factory := func(client.AgentProviderRole, client.ClientType) client.AgentProvider {
		return &stubProvider{client: recorded}
	}
	provider := &mockSessionProvider{sessionID: "ref", clientType: client.ClientCodex}
	d := newIdentityDeliverer(provider, roleClient, roleClient, roleClient, WithProviderFactory(factory))

	err := d.Deliver(context.Background(), "worker-1", "msg")
	require.ErrorContains(t, err, "failed to resume session for process worker-1 with client codex: executable file not found")
	require.Empty(t, roleClient.spawned())
}

func TestDeliver_ClientTypeLookupError(t *testing.T) {
	roleClient := &typedClient{clientType: client.ClientClaude}
	provider := &mockSessionProvider{sessionID: "ref", clientTypeErr: errors.New("gone")}
	d := newIdentityDeliverer(provider, roleClient, roleClient, roleClient)

	require.ErrorContains(t, d.Deliver(context.Background(), "worker-1", "msg"), "failed to get client for process worker-1: gone")
}

func TestDeliver_NoRoleClient_Errors(t *testing.T) {
	provider := &mockSessionProvider{sessionID: "ref"}
	d := newIdentityDeliverer(provider, nil, nil, nil)

	require.ErrorContains(t, d.Deliver(context.Background(), "worker-1", "msg"), "no client configured for process worker-1")
}

func TestDeliver_FreshSession_StartsNewSessionWithSystemPrompt(t *testing.T) {
	for _, processID := range []string{repository.CoordinatorID, repository.ObserverID, "worker-4"} {
		t.Run(processID, func(t *testing.T) {
			roleClient := &typedClient{clientType: client.ClientClaude}
			provider := &mockSessionProvider{sessionID: "", fresh: true, clientType: client.ClientClaude}
			d := newIdentityDeliverer(provider, roleClient, roleClient, roleClient)

			require.NoError(t, d.Deliver(context.Background(), processID, "resume context"))
			cfgs := roleClient.spawned()
			require.Len(t, cfgs, 1)
			require.Empty(t, cfgs[0].SessionID, "a fresh session must not be given any session ref")
			require.NotEmpty(t, cfgs[0].SystemPrompt)
			require.True(t, strings.HasPrefix(cfgs[0].Prompt, "[SYSTEM] Your previous session could not be resumed"))
			require.True(t, strings.HasSuffix(cfgs[0].Prompt, "resume context"))
			require.Contains(t, cfgs[0].Prompt, "new claude session")
		})
	}
}

func TestDeliver_EmptySessionNotFresh_StillErrors(t *testing.T) {
	roleClient := &typedClient{clientType: client.ClientClaude}
	provider := &mockSessionProvider{sessionID: ""}
	d := newIdentityDeliverer(provider, roleClient, roleClient, roleClient)

	require.ErrorContains(t, d.Deliver(context.Background(), "worker-1", "msg"), "has no session ID")
	require.Empty(t, roleClient.spawned())
}
