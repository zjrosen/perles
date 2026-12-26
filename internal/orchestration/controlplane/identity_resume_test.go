package controlplane

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	// Registered so the recorded clients below resolve, as they do in the perles binary.
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/amp"
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/codex"
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/gemini"
	"github.com/zjrosen/perles/internal/orchestration/mcp"
	"github.com/zjrosen/perles/internal/orchestration/session"
	v2 "github.com/zjrosen/perles/internal/orchestration/v2"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/integration"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// D16: a cold resume uses the client each process was spawned with, recorded in
// metadata.json at spawn, even after the role's *_client setting changed.

// spawnRecorder is a HeadlessClient of one type that records its spawn configs.
type spawnRecorder struct {
	clientType client.ClientType

	mu      sync.Mutex
	configs []client.Config
}

func (c *spawnRecorder) Type() client.ClientType { return c.clientType }

func (c *spawnRecorder) Spawn(_ context.Context, cfg client.Config) (client.HeadlessProcess, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.configs = append(c.configs, cfg)
	return nil, nil
}

func (c *spawnRecorder) spawned() []client.Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]client.Config(nil), c.configs...)
}

// fixedProvider is an AgentProvider for a fixed client.
type fixedProvider struct{ c client.HeadlessClient }

func (p fixedProvider) Type() client.ClientType                { return p.c.Type() }
func (p fixedProvider) Client() (client.HeadlessClient, error) { return p.c, nil }
func (p fixedProvider) Extensions() map[string]any {
	return map[string]any{"client": string(p.c.Type())}
}

// noopResumer accepts every resume (the spawned processes are stubs).
type noopResumer struct{}

func (noopResumer) ResumeProcess(string, client.HeadlessProcess) error { return nil }

// d16Clients holds one recording client per client type.
type d16Clients map[client.ClientType]*spawnRecorder

func newD16Clients(types ...client.ClientType) d16Clients {
	clients := d16Clients{}
	for _, ct := range types {
		clients[ct] = &spawnRecorder{clientType: ct}
	}
	return clients
}

func (c d16Clients) factory(role client.AgentProviderRole, ct client.ClientType) client.AgentProvider {
	return fixedProvider{c[ct]}
}

// writeSpawnedSession records a session the way spawning writes it (identities at spawn,
// refs after the first turn) and closes it. It returns the session directory.
func writeSpawnedSession(t *testing.T, identities map[string]client.ClientType, refs map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "session")
	sess, err := session.New("d16", dir)
	require.NoError(t, err)
	for _, id := range []string{repository.CoordinatorID, repository.ObserverID, "worker-1", "worker-2"} {
		ct, ok := identities[id]
		if !ok {
			continue
		}
		require.NoError(t, sess.RecordProcessIdentity(id, client.CLIIdentity(ct)))
		require.NoError(t, sess.NotifySessionRef(id, refs[id], "/work"))
	}
	require.NoError(t, sess.Close(session.StatusCompleted))
	return dir
}

// coldRestore runs the supervisor's cold-resume restore with every role configured as
// configured, and returns the instance and its process registry.
func coldRestore(t *testing.T, sessionDir string, configured client.ClientType) (*WorkflowInstance, *process.ProcessRegistry) {
	t.Helper()
	provider := client.NewAgentProvider(configured, nil)
	sup, err := NewSupervisor(SupervisorConfig{
		AgentProviders: client.AgentProviders{
			client.RoleCoordinator: provider,
			client.RoleWorker:      provider,
			client.RoleObserver:    provider,
		},
		SessionFactory: session.NewFactory(session.FactoryConfig{BaseDir: t.TempDir()}),
	})
	require.NoError(t, err)

	reopened, err := session.Reopen("d16", sessionDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close(session.StatusCompleted) })

	infra := createMinimalInfrastructure(t)
	registry := process.NewProcessRegistry()
	infra.Internal.ProcessRegistry = registry
	inst := &WorkflowInstance{SessionDir: sessionDir, Infrastructure: infra, Session: reopened}
	require.NoError(t, sup.(*defaultSupervisor).restoreProcessStateFromSession(inst, context.Background()))
	return inst, registry
}

// newD16Deliverer builds the production deliverer over registry, with role clients of
// type configured and the recorded clients from clients.
func newD16Deliverer(registry *process.ProcessRegistry, clients d16Clients, configured client.ClientType) *integration.ProcessSessionDeliverer {
	roleClient := clients[configured]
	return integration.NewProcessSessionDeliverer(
		handler.NewProcessRegistrySessionProvider(registry, roleClient, roleClient, roleClient, "/work", 9999),
		roleClient, roleClient, roleClient,
		noopResumer{},
		nil, nil, nil,
		integration.WithProviderFactory(clients.factory),
	)
}

func TestColdResume_D16_ChangedRoleConfigResumesWithRecordedClients(t *testing.T) {
	// Started with coordinator_client=amp, worker_client=codex, observer_client=gemini; the
	// config now says claude for every role.
	sessionDir := writeSpawnedSession(t,
		map[string]client.ClientType{
			repository.CoordinatorID: client.ClientAmp,
			repository.ObserverID:    client.ClientGemini,
			"worker-1":               client.ClientCodex,
			"worker-2":               client.ClientCodex,
		},
		map[string]string{
			repository.CoordinatorID: "amp-coord-ref",
			repository.ObserverID:    "gemini-observer-ref",
			"worker-1":               "codex-w1-ref",
			"worker-2":               "codex-w2-ref",
		})

	inst, registry := coldRestore(t, sessionDir, client.ClientClaude)
	require.Empty(t, inst.FreshSessions)

	clients := newD16Clients(client.ClientClaude, client.ClientAmp, client.ClientCodex, client.ClientGemini)
	d := newD16Deliverer(registry, clients, client.ClientClaude)

	want := []struct {
		id     string
		client client.ClientType
		ref    string
	}{
		{repository.CoordinatorID, client.ClientAmp, "amp-coord-ref"},
		{repository.ObserverID, client.ClientGemini, "gemini-observer-ref"},
		{"worker-1", client.ClientCodex, "codex-w1-ref"},
		{"worker-2", client.ClientCodex, "codex-w2-ref"},
	}
	for _, w := range want {
		require.Equal(t, w.client, registry.Get(w.id).ClientType(), w.id)
		require.NoError(t, d.Deliver(context.Background(), w.id, "resume"), w.id)
	}

	require.Empty(t, clients[client.ClientClaude].spawned(), "the newly configured client never sees another client's session ref")
	refs := func(ct client.ClientType) []string {
		var out []string
		for _, cfg := range clients[ct].spawned() {
			out = append(out, cfg.SessionID)
			require.Equal(t, map[string]any{"client": string(ct)}, cfg.Extensions, "the recorded client's own extensions")
		}
		return out
	}
	require.Equal(t, []string{"amp-coord-ref"}, refs(client.ClientAmp))
	require.Equal(t, []string{"gemini-observer-ref"}, refs(client.ClientGemini))
	require.Equal(t, []string{"codex-w1-ref", "codex-w2-ref"}, refs(client.ClientCodex))

	// The MCP config is in the recorded client's format, not the configured client's.
	require.Equal(t, mcp.GenerateWorkerConfigCodex(9999, "worker-1"), clients[client.ClientCodex].spawned()[0].MCPConfig)
}

func TestColdResume_D16_UnavailableRecordedClientStartsFreshSession(t *testing.T) {
	sessionDir := writeSpawnedSession(t,
		map[string]client.ClientType{
			repository.CoordinatorID: client.ClientClaude,
			"worker-1":               "retired-client", // not registered in this build
		},
		map[string]string{
			repository.CoordinatorID: "claude-coord-ref",
			"worker-1":               "foreign-ref",
		})

	inst, registry := coldRestore(t, sessionDir, client.ClientClaude)

	require.Len(t, inst.FreshSessions, 1)
	fresh := inst.FreshSessions[0]
	require.Equal(t, "worker-1", fresh.ProcessID)
	require.Equal(t, client.ClientClaude, fresh.ClientType)
	require.Contains(t, fresh.Reason, "recorded client retired-client could not be used")

	worker := registry.Get("worker-1")
	require.Empty(t, worker.SessionID())
	require.True(t, worker.FreshSession())
	require.Equal(t, client.ClientClaude, worker.ClientType())
	entity, err := inst.Infrastructure.Repositories.ProcessRepo.Get("worker-1")
	require.NoError(t, err)
	require.Empty(t, entity.SessionID)
	require.False(t, entity.HasCompletedTurn)
	require.Equal(t, "claude-coord-ref", registry.Get(repository.CoordinatorID).SessionID())

	// metadata.json records the new client and drops the foreign ref, so a crash before
	// the new session's first turn cannot hand it to claude on the next resume.
	meta, err := session.Load(sessionDir)
	require.NoError(t, err)
	require.Equal(t, "claude", meta.Workers[0].ClientType)
	require.Empty(t, meta.Workers[0].HeadlessSessionRef)

	clients := newD16Clients(client.ClientClaude)
	d := newD16Deliverer(registry, clients, client.ClientClaude)
	require.NoError(t, d.Deliver(context.Background(), "worker-1", "continue"))
	cfgs := clients[client.ClientClaude].spawned()
	require.Len(t, cfgs, 1)
	require.Empty(t, cfgs[0].SessionID, "the foreign session ref is never passed to a resume flag")
	require.NotEmpty(t, cfgs[0].SystemPrompt)
	require.Contains(t, cfgs[0].Prompt, "Your previous session could not be resumed")

	section := freshSessionsSection(inst)
	require.Contains(t, section, "- worker-1: now on client claude; its recorded client retired-client could not be used")
	require.Contains(t, section, sessionDir)
}

func TestColdResume_D16_PreA3bSessionResumesWithConfiguredClients(t *testing.T) {
	// metadata.json written before per-process identities: refs only.
	sessionDir := filepath.Join(t.TempDir(), "session")
	sess, err := session.New("old", sessionDir)
	require.NoError(t, err)
	require.NoError(t, sess.Close(session.StatusCompleted))
	meta := &session.Metadata{
		SessionID:             "old",
		StartTime:             time.Now().Add(-time.Hour),
		Status:                session.StatusRunning,
		CoordinatorSessionRef: "coord-ref",
		Workers:               []session.WorkerMetadata{{ID: "worker-1", SpawnedAt: time.Now(), HeadlessSessionRef: "w1-ref"}},
		Observer:              &session.ObserverMetadata{HeadlessSessionRef: "obs-ref"},
	}
	require.NoError(t, meta.Save(sessionDir))

	inst, registry := coldRestore(t, sessionDir, client.ClientCodex)
	require.Empty(t, inst.FreshSessions)

	clients := newD16Clients(client.ClientCodex)
	d := newD16Deliverer(registry, clients, client.ClientCodex)
	for _, id := range []string{repository.CoordinatorID, repository.ObserverID, "worker-1"} {
		require.NoError(t, d.Deliver(context.Background(), id, "resume"), id)
	}
	var refs []string
	for _, cfg := range clients[client.ClientCodex].spawned() {
		refs = append(refs, cfg.SessionID)
		require.Empty(t, cfg.SystemPrompt, "a resume, not a fresh session")
	}
	require.Equal(t, []string{"coord-ref", "obs-ref", "w1-ref"}, refs)

	// The client each process resumed with is backfilled, refs untouched.
	after, err := session.Load(sessionDir)
	require.NoError(t, err)
	require.Equal(t, "codex", after.CoordinatorClientType)
	require.Equal(t, "coord-ref", after.CoordinatorSessionRef)
	require.Equal(t, "codex", after.Workers[0].ClientType)
	require.Equal(t, "w1-ref", after.Workers[0].HeadlessSessionRef)
}

func TestResumeMessage_ListsFreshSessions(t *testing.T) {
	msg, inst := resumeAndCapture(t, nil, gitFactoryReturning(t, false, nil), func(inst *WorkflowInstance) {
		inst.SessionDir = "/sessions/d16"
		inst.FreshSessions = []session.ResumeClient{{
			ProcessID: "worker-2", ClientType: client.ClientClaude,
			Reason: "its recorded client gone could not be used (unknown client type)",
		}}
	})

	require.Contains(t, msg, "could not resume their previous session")
	require.Contains(t, msg, "- worker-2: now on client claude; its recorded client gone could not be used (unknown client type).\n")
	require.Contains(t, msg, "/sessions/d16")
	require.Nil(t, inst.FreshSessions, "cleared once reported")
}

func TestFreshSessionsSection_EmptyAndOrder(t *testing.T) {
	require.Empty(t, freshSessionsSection(&WorkflowInstance{}))

	s := &defaultSupervisor{}
	got := s.recordResumeIdentities(&WorkflowInstance{}, map[string]session.ResumeClient{
		"worker-10":              {ProcessID: "worker-10", Fresh: true},
		"worker-2":               {ProcessID: "worker-2", Fresh: true},
		"worker-9":               {ProcessID: "worker-9", Fresh: true},
		"custom":                 {ProcessID: "custom", Fresh: true},
		repository.ObserverID:    {ProcessID: repository.ObserverID, Fresh: true},
		repository.CoordinatorID: {ProcessID: repository.CoordinatorID, Fresh: true},
		"worker-3":               {ProcessID: "worker-3"},
	})
	var ids []string
	for _, rc := range got {
		ids = append(ids, rc.ProcessID)
	}
	require.Equal(t, []string{repository.CoordinatorID, repository.ObserverID, "worker-2", "worker-9", "worker-10", "custom"}, ids,
		"workers by number, not by string")
}

func TestColdResume_D16_PreA3bIdentityIsBackfilledThenKept(t *testing.T) {
	// A pre-A3b session resumes on the configured codex clients; their identities are
	// recorded then, so after the config changes to claude the next cold resume still uses
	// codex and the claude client never sees a codex ref.
	sessionDir := filepath.Join(t.TempDir(), "session")
	sess, err := session.New("d16", sessionDir)
	require.NoError(t, err)
	require.NoError(t, sess.Close(session.StatusCompleted))
	require.NoError(t, (&session.Metadata{
		SessionID:             "d16",
		StartTime:             time.Now().Add(-time.Hour),
		Status:                session.StatusRunning,
		CoordinatorSessionRef: "codex-coord-ref",
		Workers:               []session.WorkerMetadata{{ID: "worker-1", SpawnedAt: time.Now(), HeadlessSessionRef: "codex-w1-ref"}},
		Observer:              &session.ObserverMetadata{HeadlessSessionRef: "codex-obs-ref"},
	}).Save(sessionDir))

	// First cold resume: worker_client etc. = codex.
	inst, _ := coldRestore(t, sessionDir, client.ClientCodex)
	require.Empty(t, inst.FreshSessions)
	require.NoError(t, inst.Session.Close(session.StatusCompleted))

	meta, err := session.Load(sessionDir)
	require.NoError(t, err)
	require.Equal(t, "codex", meta.CoordinatorClientType)
	require.Equal(t, "codex-coord-ref", meta.CoordinatorSessionRef, "backfilling keeps the ref")
	require.Equal(t, "codex", meta.Workers[0].ClientType)
	require.Equal(t, "codex-w1-ref", meta.Workers[0].HeadlessSessionRef)
	require.Equal(t, "codex", meta.Observer.ClientType)
	require.Equal(t, "codex-obs-ref", meta.Observer.HeadlessSessionRef)

	// The config changes to claude; the next cold resume keeps every process on codex.
	inst, registry := coldRestore(t, sessionDir, client.ClientClaude)
	require.Empty(t, inst.FreshSessions)
	clients := newD16Clients(client.ClientClaude, client.ClientCodex)
	d := newD16Deliverer(registry, clients, client.ClientClaude)
	for _, id := range []string{repository.CoordinatorID, repository.ObserverID, "worker-1"} {
		require.Equal(t, client.ClientCodex, registry.Get(id).ClientType(), id)
		require.NoError(t, d.Deliver(context.Background(), id, "resume"), id)
	}
	require.Empty(t, clients[client.ClientClaude].spawned(), "no codex ref reaches claude")
	var refs []string
	for _, cfg := range clients[client.ClientCodex].spawned() {
		refs = append(refs, cfg.SessionID)
	}
	require.Equal(t, []string{"codex-coord-ref", "codex-obs-ref", "codex-w1-ref"}, refs)
}

func TestColdResume_D16_NoProvidersRecordsNoHalfIdentity(t *testing.T) {
	// With no providers configured the configured client type is "": an unresolvable
	// recorded client still starts fresh, but nothing with an empty client type is written.
	sessionDir := writeSpawnedSession(t,
		map[string]client.ClientType{"worker-1": "retired-client"},
		map[string]string{"worker-1": "foreign-ref"})
	// A pre-A3b coordinator ref, which would otherwise be backfilled.
	meta, err := session.Load(sessionDir)
	require.NoError(t, err)
	meta.CoordinatorSessionRef = "coord-ref"
	require.NoError(t, meta.Save(sessionDir))

	reopened, err := session.Reopen("d16", sessionDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close(session.StatusCompleted) })
	infra := createMinimalInfrastructure(t)
	infra.Internal.ProcessRegistry = process.NewProcessRegistry()
	inst := &WorkflowInstance{SessionDir: sessionDir, Infrastructure: infra, Session: reopened}
	require.NoError(t, (&defaultSupervisor{}).restoreProcessStateFromSession(inst, context.Background()))

	require.Len(t, inst.FreshSessions, 1)
	require.Empty(t, inst.FreshSessions[0].ClientType)

	after, err := session.Load(sessionDir)
	require.NoError(t, err)
	require.Empty(t, after.CoordinatorClientType)
	require.Empty(t, after.CoordinatorTransport, "no half-identity for the coordinator")
	require.Equal(t, session.ProcessIdentity{ClientType: "retired-client", Transport: "cli"}, after.Workers[0].ProcessIdentity,
		"the worker keeps its recorded identity rather than a half one")
}

func TestConfiguredClientType_PerRole(t *testing.T) {
	s := &defaultSupervisor{agentProviders: client.AgentProviders{
		client.RoleCoordinator: client.NewAgentProvider(client.ClientAmp, nil),
		client.RoleWorker:      client.NewAgentProvider(client.ClientCodex, nil),
		client.RoleObserver:    client.NewAgentProvider(client.ClientGemini, nil),
	}}
	require.Equal(t, client.ClientAmp, s.configuredClientType(repository.RoleCoordinator))
	require.Equal(t, client.ClientCodex, s.configuredClientType(repository.RoleWorker))
	require.Equal(t, client.ClientGemini, s.configuredClientType(repository.RoleObserver))
	require.Empty(t, (&defaultSupervisor{}).configuredClientType(repository.RoleWorker))
}

// Wiring: the supervisor gives the infrastructure its ProviderFactory and the workflow's
// session as the identity recorder.
func TestSupervisor_AllocateResources_WiresProcessIdentity(t *testing.T) {
	cfg, mockProvider, mockFactory := newTestSupervisorConfig(t)
	var factoryCalls []client.ClientType
	cfg.ProviderFactory = func(_ client.AgentProviderRole, ct client.ClientType) client.AgentProvider {
		factoryCalls = append(factoryCalls, ct)
		return client.NewAgentProvider(ct, nil)
	}
	supervisor, err := NewSupervisor(cfg)
	require.NoError(t, err)

	inst := newTestInstance(t, "test-workflow-identity")
	cleanupSessionOnTestEnd(t, inst)

	infra := createMinimalInfrastructure(t)
	var gotCfg v2.InfrastructureConfig
	mockFactory.On("Create", mock.AnythingOfType("v2.InfrastructureConfig")).
		Run(func(args mock.Arguments) { gotCfg = args.Get(0).(v2.InfrastructureConfig) }).
		Return(infra, nil)
	setupAgentProviderMock(t, mockProvider)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go infra.Core.Processor.Run(ctx)
	require.NoError(t, infra.Core.Processor.WaitForReady(ctx))

	require.NoError(t, startWorkflow(ctx, supervisor, inst))

	require.NotNil(t, gotCfg.ProviderFactory)
	gotCfg.ProviderFactory(client.RoleWorker, client.ClientCodex)
	require.Equal(t, []client.ClientType{client.ClientCodex}, factoryCalls)
	require.Same(t, inst.Session, gotCfg.ProcessIdentityRecorder)
}
