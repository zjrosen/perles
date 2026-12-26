package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// configuredClients returns a configured-client lookup for PlanResumeClients.
func configuredClients(coord, worker, observer client.ClientType) func(repository.ProcessRole) client.ClientType {
	return func(role repository.ProcessRole) client.ClientType {
		switch role {
		case repository.RoleCoordinator:
			return coord
		case repository.RoleObserver:
			return observer
		default:
			return worker
		}
	}
}

// resolveOnly accepts the CLI identities of the given client types only.
func resolveOnly(types ...client.ClientType) func(client.ProcessIdentity) error {
	return func(id client.ProcessIdentity) error {
		if id.Transport != "" && id.Transport != client.TransportCLI {
			return errors.New("transport not supported")
		}
		for _, ct := range types {
			if id.ClientType == ct {
				return nil
			}
		}
		return errors.New("client not available")
	}
}

// readMetadataJSON returns metadata.json in dir decoded as a generic map.
func readMetadataJSON(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, metadataFilename))
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	return raw
}

// newOpenSession creates a session in dir that stays open for the whole test. It is closed
// before dir's cleanup, because Windows cannot delete a file that is still open.
func newOpenSession(t *testing.T, dir string) *Session {
	t.Helper()
	sess, err := New("sess-1", dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sess.Close(StatusCompleted)) })
	return sess
}

func TestRecordProcessIdentity_WrittenAtSpawnWithoutClose(t *testing.T) {
	dir := t.TempDir()
	sess := newOpenSession(t, dir)

	// Mixed clients across roles, recorded at spawn.
	require.NoError(t, sess.RecordProcessIdentity("coordinator", client.CLIIdentity(client.ClientClaude)))
	require.NoError(t, sess.RecordProcessIdentity("worker-1", client.CLIIdentity(client.ClientCodex)))
	require.NoError(t, sess.RecordProcessIdentity("worker-2", client.CLIIdentity(client.ClientAmp)))
	require.NoError(t, sess.RecordProcessIdentity("observer", client.CLIIdentity(client.ClientGemini)))

	// The session is still open (as if perles were killed): the fields are already on disk.
	meta, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, "claude", meta.CoordinatorClientType)
	require.Equal(t, "cli", meta.CoordinatorTransport)
	require.Empty(t, meta.CoordinatorAgentIdentity)
	require.Len(t, meta.Workers, 2)
	require.Equal(t, "worker-1", meta.Workers[0].ID)
	require.Equal(t, ProcessIdentity{ClientType: "codex", Transport: "cli"}, meta.Workers[0].ProcessIdentity)
	require.False(t, meta.Workers[0].SpawnedAt.IsZero())
	require.Equal(t, ProcessIdentity{ClientType: "amp", Transport: "cli"}, meta.Workers[1].ProcessIdentity)
	require.NotNil(t, meta.Observer)
	require.Equal(t, ProcessIdentity{ClientType: "gemini", Transport: "cli"}, meta.Observer.ProcessIdentity)
	require.NotEmpty(t, meta.Observer.SpawnedAt)

	// The JSON keys are the documented ones.
	raw := readMetadataJSON(t, dir)
	require.Equal(t, "claude", raw["coordinator_client_type"])
	require.Equal(t, "cli", raw["coordinator_transport"])
	require.NotContains(t, raw, "coordinator_agent_identity", "empty fields are omitted")
	worker := raw["workers"].([]any)[0].(map[string]any)
	require.Equal(t, "codex", worker["client_type"])
	require.Equal(t, "cli", worker["transport"])
	require.NotContains(t, worker, "agent_identity")
	observer := raw["observer"].(map[string]any)
	require.Equal(t, "gemini", observer["client_type"])
	require.Equal(t, "cli", observer["transport"])
}

func TestRecordProcessIdentity_SurvivesLaterSavesAndClose(t *testing.T) {
	dir := t.TempDir()
	sess, err := New("sess-1", dir)
	require.NoError(t, err)

	require.NoError(t, sess.RecordProcessIdentity("worker-1", client.CLIIdentity(client.ClientCodex)))
	require.NoError(t, sess.RecordProcessIdentity("observer", client.CLIIdentity(client.ClientGemini)))
	require.NoError(t, sess.RecordProcessIdentity("coordinator", client.CLIIdentity(client.ClientClaude)))

	// ProcessSpawned arrives after the spawn-time record: no duplicate worker.
	sess.addWorker("worker-1", sess.StartTime, "/w")
	require.NoError(t, sess.SetWorkerSessionRef("worker-1", "codex-ref", "/w"))
	require.NoError(t, sess.NotifySessionRef("coordinator", "claude-ref", "/w"))
	require.NoError(t, sess.SetObserverSessionRef("gemini-ref"))
	sess.updateTokenUsage("observer", 10, 5, 0.01)

	require.NoError(t, sess.Close(StatusCompleted))

	meta, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, meta.Workers, 1)
	require.Equal(t, "codex", meta.Workers[0].ClientType)
	require.Equal(t, "codex-ref", meta.Workers[0].HeadlessSessionRef)
	require.Equal(t, "claude", meta.CoordinatorClientType)
	require.Equal(t, "claude-ref", meta.CoordinatorSessionRef)
	require.Equal(t, "gemini", meta.Observer.ClientType)
	require.Equal(t, "gemini-ref", meta.Observer.HeadlessSessionRef)
}

func TestRecordProcessIdentity_ChangedIdentityClearsSessionRef(t *testing.T) {
	dir := t.TempDir()
	sess := newOpenSession(t, dir)

	require.NoError(t, sess.RecordProcessIdentity("coordinator", client.CLIIdentity(client.ClientCodex)))
	require.NoError(t, sess.RecordProcessIdentity("worker-1", client.CLIIdentity(client.ClientCodex)))
	require.NoError(t, sess.RecordProcessIdentity("observer", client.CLIIdentity(client.ClientCodex)))
	require.NoError(t, sess.NotifySessionRef("coordinator", "codex-coord", ""))
	require.NoError(t, sess.SetWorkerSessionRef("worker-1", "codex-worker", ""))
	require.NoError(t, sess.SetObserverSessionRef("codex-observer"))

	// Same identity again (e.g. a same-client replacement): refs are kept.
	require.NoError(t, sess.RecordProcessIdentity("coordinator", client.CLIIdentity(client.ClientCodex)))
	require.NoError(t, sess.RecordProcessIdentity("worker-1", client.CLIIdentity(client.ClientCodex)))
	require.NoError(t, sess.RecordProcessIdentity("observer", client.CLIIdentity(client.ClientCodex)))
	meta, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, "codex-coord", meta.CoordinatorSessionRef)
	require.Equal(t, "codex-worker", meta.Workers[0].HeadlessSessionRef)
	require.Equal(t, "codex-observer", meta.Observer.HeadlessSessionRef)

	// A different client: the codex refs must never reach claude.
	require.NoError(t, sess.RecordProcessIdentity("coordinator", client.CLIIdentity(client.ClientClaude)))
	require.NoError(t, sess.RecordProcessIdentity("worker-1", client.CLIIdentity(client.ClientClaude)))
	require.NoError(t, sess.RecordProcessIdentity("observer", client.CLIIdentity(client.ClientClaude)))
	meta, err = Load(dir)
	require.NoError(t, err)
	require.Empty(t, meta.CoordinatorSessionRef)
	require.Equal(t, "claude", meta.CoordinatorClientType)
	require.Empty(t, meta.Workers[0].HeadlessSessionRef)
	require.Equal(t, "claude", meta.Workers[0].ClientType)
	require.Empty(t, meta.Observer.HeadlessSessionRef)
	require.Equal(t, "claude", meta.Observer.ClientType)
}

func TestRecordProcessIdentity_ClosedSession(t *testing.T) {
	sess, err := New("sess-1", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, sess.Close(StatusCompleted))
	require.ErrorIs(t, sess.RecordProcessIdentity("worker-1", client.CLIIdentity(client.ClientClaude)), os.ErrClosed)
}

func TestReopen_KeepsCoordinatorAndObserverState(t *testing.T) {
	dir := t.TempDir()
	sess, err := New("sess-1", dir)
	require.NoError(t, err)
	require.NoError(t, sess.RecordProcessIdentity("coordinator", client.CLIIdentity(client.ClientCodex)))
	require.NoError(t, sess.RecordProcessIdentity("observer", client.CLIIdentity(client.ClientGemini)))
	require.NoError(t, sess.SetObserverSessionRef("gemini-ref"))
	sess.updateTokenUsage("observer", 10, 5, 0.25)
	require.NoError(t, sess.Close(StatusCompleted))

	reopened, err := Reopen("sess-1", dir)
	require.NoError(t, err)
	// Any save after reopening rebuilds the coordinator and observer fields from memory.
	require.NoError(t, reopened.RecordProcessIdentity("worker-9", client.CLIIdentity(client.ClientAmp)))

	meta, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, "codex", meta.CoordinatorClientType)
	require.NotNil(t, meta.Observer)
	require.Equal(t, "gemini", meta.Observer.ClientType)
	require.Equal(t, "gemini-ref", meta.Observer.HeadlessSessionRef)
	require.InDelta(t, 0.25, meta.Observer.TokenUsage.TotalCostUSD, 1e-9)
	require.NotEmpty(t, meta.Observer.SpawnedAt)
	require.NoError(t, reopened.Close(StatusCompleted))
}

func TestPlanResumeClients_RecordedClientWinsOverChangedConfig(t *testing.T) {
	// Started with coordinator_client=amp, worker_client=codex, observer_client=gemini;
	// all three are claude now (D16).
	rs := &ResumableSession{
		Metadata: &Metadata{
			CoordinatorSessionRef: "amp-ref",
			CoordinatorClientType: "amp",
			CoordinatorTransport:  "cli",
			Observer: &ObserverMetadata{
				HeadlessSessionRef: "gemini-ref",
				ProcessIdentity:    ProcessIdentity{ClientType: "gemini", Transport: "cli"},
			},
		},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", HeadlessSessionRef: "codex-ref", ProcessIdentity: ProcessIdentity{ClientType: "codex", Transport: "cli"}},
		},
	}
	plan := PlanResumeClients(rs, configuredClients(client.ClientClaude, client.ClientClaude, client.ClientClaude),
		resolveOnly(client.ClientAmp, client.ClientCodex, client.ClientGemini, client.ClientClaude))

	require.Len(t, plan, 3)
	require.Equal(t, ResumeClient{
		ProcessID: "coordinator", Role: repository.RoleCoordinator,
		Recorded: client.CLIIdentity(client.ClientAmp), ClientType: client.ClientAmp,
	}, plan["coordinator"])
	require.Equal(t, client.ClientGemini, plan["observer"].ClientType)
	require.False(t, plan["observer"].Fresh)
	require.Equal(t, client.ClientCodex, plan["worker-1"].ClientType)
	require.False(t, plan["worker-1"].Fresh)
}

func TestPlanResumeClients_UnresolvableRecordedClientStartsFresh(t *testing.T) {
	rs := &ResumableSession{
		Metadata: &Metadata{CoordinatorSessionRef: "c", CoordinatorClientType: "claude"},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", HeadlessSessionRef: "x-ref", ProcessIdentity: ProcessIdentity{ClientType: "removed-client", Transport: "cli"}},
			{ID: "worker-2", HeadlessSessionRef: "acp-ref", ProcessIdentity: ProcessIdentity{ClientType: "acp", Transport: "acp", AgentIdentity: "gemini"}},
		},
	}
	plan := PlanResumeClients(rs, configuredClients(client.ClientClaude, client.ClientCodex, client.ClientClaude),
		resolveOnly(client.ClientClaude, client.ClientCodex))

	require.False(t, plan["coordinator"].Fresh)
	w1 := plan["worker-1"]
	require.True(t, w1.Fresh)
	require.Equal(t, client.ClientCodex, w1.ClientType, "fresh session with the configured worker client")
	require.Equal(t, client.ClientType("removed-client"), w1.Recorded.ClientType)
	require.Contains(t, w1.Reason, "recorded client removed-client could not be used (client not available)")
	w2 := plan["worker-2"]
	require.True(t, w2.Fresh)
	require.Contains(t, w2.Reason, "transport not supported")
}

func TestPlanResumeClients_FallbacksForMissingFields(t *testing.T) {
	// Session-level client_type, then the configured client: how pre-A3b sessions resume.
	rs := &ResumableSession{
		Metadata: &Metadata{CoordinatorSessionRef: "c", ClientType: "codex"},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", HeadlessSessionRef: "w"},
		},
	}
	plan := PlanResumeClients(rs, configuredClients(client.ClientClaude, client.ClientClaude, client.ClientClaude),
		resolveOnly(client.ClientCodex, client.ClientClaude))
	require.Equal(t, client.ClientCodex, plan["coordinator"].ClientType)
	require.Equal(t, client.CLIIdentity(client.ClientCodex), plan["coordinator"].Recorded)
	require.True(t, plan["coordinator"].Backfill, "resolved through the session-level client_type: record it per process")
	require.Equal(t, client.ClientCodex, plan["worker-1"].ClientType)

	// The session-level fallback is checked too.
	plan = PlanResumeClients(rs, configuredClients(client.ClientClaude, client.ClientClaude, client.ClientClaude),
		resolveOnly(client.ClientClaude))
	require.True(t, plan["coordinator"].Fresh)
	require.Equal(t, client.ClientClaude, plan["coordinator"].ClientType)

	// Nothing recorded anywhere: the configured client, never fresh.
	rs.Metadata.ClientType = ""
	plan = PlanResumeClients(rs, configuredClients(client.ClientAmp, client.ClientCodex, client.ClientClaude),
		resolveOnly())
	require.Equal(t, ResumeClient{ProcessID: "coordinator", Role: repository.RoleCoordinator, ClientType: client.ClientAmp, Backfill: true}, plan["coordinator"])
	require.Equal(t, ResumeClient{ProcessID: "worker-1", Role: repository.RoleWorker, ClientType: client.ClientCodex, Backfill: true}, plan["worker-1"])
}

func TestPlanResumeClients_RecordedIdentityWithoutSessionRefStartsFresh(t *testing.T) {
	rs := &ResumableSession{
		Metadata: &Metadata{CoordinatorClientType: "codex"},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", ProcessIdentity: ProcessIdentity{ClientType: "codex", Transport: "cli"}},
		},
	}
	plan := PlanResumeClients(rs, configuredClients(client.ClientClaude, client.ClientClaude, client.ClientClaude),
		resolveOnly(client.ClientCodex))
	for _, id := range []string{"coordinator", "worker-1"} {
		require.True(t, plan[id].Fresh, id)
		require.Equal(t, client.ClientCodex, plan[id].ClientType, id)
		require.Equal(t, "no session was recorded for it", plan[id].Reason, id)
	}
}

func TestPlanResumeClients_ObserverWithoutRefNotPlanned(t *testing.T) {
	rs := &ResumableSession{Metadata: &Metadata{
		Observer: &ObserverMetadata{ProcessIdentity: ProcessIdentity{ClientType: "gemini"}},
	}}
	plan := PlanResumeClients(rs, configuredClients(client.ClientClaude, client.ClientClaude, client.ClientClaude), resolveOnly())
	require.NotContains(t, plan, "observer")
	require.Nil(t, PlanResumeClients(nil, nil, nil))
	require.Nil(t, PlanResumeClients(&ResumableSession{}, nil, nil))
}

func TestRestore_WithResumeClients(t *testing.T) {
	rs := &ResumableSession{
		Metadata: &Metadata{
			CoordinatorSessionRef: "codex-coord",
			CoordinatorClientType: "codex",
			Observer: &ObserverMetadata{
				HeadlessSessionRef: "gone-ref",
				ProcessIdentity:    ProcessIdentity{ClientType: "gone"},
			},
		},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", HeadlessSessionRef: "codex-w1", ProcessIdentity: ProcessIdentity{ClientType: "codex"}},
			{ID: "worker-2", HeadlessSessionRef: "gone-w2", ProcessIdentity: ProcessIdentity{ClientType: "gone"}},
		},
	}
	rs.ResumeClients = PlanResumeClients(rs, configuredClients(client.ClientClaude, client.ClientClaude, client.ClientClaude),
		resolveOnly(client.ClientCodex, client.ClientClaude))

	repo := repository.NewMemoryProcessRepository()
	_, err := RestoreProcessRepository(repo, rs)
	require.NoError(t, err)

	coord, err := repo.Get("coordinator")
	require.NoError(t, err)
	require.Equal(t, "codex-coord", coord.SessionID)
	require.True(t, coord.HasCompletedTurn)
	w2, err := repo.Get("worker-2")
	require.NoError(t, err)
	require.Empty(t, w2.SessionID, "a fresh session never carries the foreign ref")
	require.False(t, w2.HasCompletedTurn, "the new session's ref is captured after its first turn")
	obs, err := repo.Get("observer")
	require.NoError(t, err)
	require.Empty(t, obs.SessionID)

	registry := process.NewProcessRegistry()
	require.NoError(t, RestoreProcessRegistry(registry, rs, nil, nil))

	tests := []struct {
		id        string
		ref       string
		client    client.ClientType
		freshness bool
	}{
		{"coordinator", "codex-coord", client.ClientCodex, false},
		{"worker-1", "codex-w1", client.ClientCodex, false},
		{"worker-2", "", client.ClientClaude, true},
		{"observer", "", client.ClientClaude, true},
	}
	for _, tt := range tests {
		p := registry.Get(tt.id)
		require.NotNil(t, p, tt.id)
		require.Equal(t, tt.ref, p.SessionID(), tt.id)
		require.Equal(t, tt.client, p.ClientType(), tt.id)
		require.Equal(t, tt.freshness, p.FreshSession(), tt.id)
	}
}

func TestPreA3bMetadataFixture_ResumesAsBefore(t *testing.T) {
	// metadata.json as written before per-process identities existed.
	src, err := os.ReadFile(filepath.Join("testdata", "metadata_pre_a3b.json"))
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, metadataFilename), src, 0600))

	meta, err := Load(dir)
	require.NoError(t, err)
	require.Empty(t, meta.CoordinatorClientType)
	require.Empty(t, meta.Workers[0].ProcessIdentity)
	require.Empty(t, meta.Observer.ProcessIdentity)

	build := func() *ResumableSession {
		rs := &ResumableSession{Metadata: meta}
		for _, w := range meta.Workers {
			if w.RetiredAt.IsZero() {
				rs.ActiveWorkers = append(rs.ActiveWorkers, w)
			} else {
				rs.RetiredWorkers = append(rs.RetiredWorkers, w)
			}
		}
		return rs
	}

	// Restore without a plan (exactly as before A3b) and with one: same entities and refs.
	before := build()
	withPlan := build()
	withPlan.ResumeClients = PlanResumeClients(withPlan,
		configuredClients(client.ClientClaude, client.ClientCodex, client.ClientGemini), resolveOnly())

	for id, rc := range withPlan.ResumeClients {
		require.False(t, rc.Fresh, id)
		require.Empty(t, rc.Recorded, id)
		require.True(t, rc.Backfill, id)
	}
	require.Equal(t, client.ClientClaude, withPlan.ResumeClients["coordinator"].ClientType)
	require.Equal(t, client.ClientCodex, withPlan.ResumeClients["worker-1"].ClientType)
	require.Equal(t, client.ClientGemini, withPlan.ResumeClients["observer"].ClientType)

	repoBefore := repository.NewMemoryProcessRepository()
	restoredBefore, err := RestoreProcessRepository(repoBefore, before)
	require.NoError(t, err)
	repoAfter := repository.NewMemoryProcessRepository()
	restoredAfter, err := RestoreProcessRepository(repoAfter, withPlan)
	require.NoError(t, err)
	require.Equal(t, restoredBefore, restoredAfter)
	for _, id := range []string{"coordinator", "observer", "worker-1", "worker-2"} {
		a, err := repoBefore.Get(id)
		require.NoError(t, err)
		b, err := repoAfter.Get(id)
		require.NoError(t, err)
		require.Equal(t, a, b, id)
	}

	regBefore := process.NewProcessRegistry()
	require.NoError(t, RestoreProcessRegistry(regBefore, before, nil, nil))
	regAfter := process.NewProcessRegistry()
	require.NoError(t, RestoreProcessRegistry(regAfter, withPlan, nil, nil))
	require.ElementsMatch(t, regBefore.IDs(), regAfter.IDs())
	for _, id := range regBefore.IDs() {
		require.Equal(t, regBefore.Get(id).SessionID(), regAfter.Get(id).SessionID(), id)
		require.False(t, regAfter.Get(id).FreshSession(), id)
	}
	require.Equal(t, "coord-ref-old", regAfter.Get("coordinator").SessionID())
	require.Equal(t, "worker-1-ref-old", regAfter.Get("worker-1").SessionID())
	require.Equal(t, "observer-ref-old", regAfter.Get("observer").SessionID())

	// Saving the old metadata again adds none of the new keys (additive, omitempty).
	require.NoError(t, meta.Save(dir))
	raw := readMetadataJSON(t, dir)
	for _, key := range []string{"coordinator_client_type", "coordinator_transport", "coordinator_agent_identity"} {
		require.NotContains(t, raw, key)
	}
	for _, w := range raw["workers"].([]any) {
		for _, key := range []string{"client_type", "transport", "agent_identity"} {
			require.NotContains(t, w.(map[string]any), key)
		}
	}
	for _, key := range []string{"client_type", "transport", "agent_identity"} {
		require.NotContains(t, raw["observer"].(map[string]any), key)
	}
}

func TestPlanResumeClients_NoBackfillWithoutRefOrWithOwnIdentity(t *testing.T) {
	rs := &ResumableSession{
		Metadata: &Metadata{}, // coordinator: no identity and no ref
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", HeadlessSessionRef: "r", ProcessIdentity: ProcessIdentity{ClientType: "codex", Transport: "cli"}},
		},
	}
	plan := PlanResumeClients(rs, configuredClients(client.ClientClaude, client.ClientClaude, client.ClientClaude),
		resolveOnly(client.ClientCodex))
	require.False(t, plan["coordinator"].Backfill, "no ref: nothing to protect")
	require.False(t, plan["worker-1"].Backfill, "already recorded")
}

func TestRecordProcessIdentity_FirstRecordKeepsRef(t *testing.T) {
	// Backfilling a pre-A3b process: its ref belongs to the client it resumes with, keep it.
	dir := t.TempDir()
	sess := newOpenSession(t, dir)
	require.NoError(t, sess.NotifySessionRef("coordinator", "coord-ref", ""))
	sess.addWorker("worker-1", sess.StartTime, "/w")
	require.NoError(t, sess.SetWorkerSessionRef("worker-1", "w1-ref", "/w"))
	require.NoError(t, sess.SetObserverSessionRef("obs-ref"))

	for _, id := range []string{"coordinator", "worker-1", "observer"} {
		require.NoError(t, sess.RecordProcessIdentity(id, client.CLIIdentity(client.ClientCodex)))
	}
	meta, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, "coord-ref", meta.CoordinatorSessionRef)
	require.Equal(t, "codex", meta.CoordinatorClientType)
	require.Equal(t, "w1-ref", meta.Workers[0].HeadlessSessionRef)
	require.Equal(t, "codex", meta.Workers[0].ClientType)
	require.Equal(t, "obs-ref", meta.Observer.HeadlessSessionRef)
	require.Equal(t, "codex", meta.Observer.ClientType)
}

func TestRecordFreshProcessSession_AlwaysClearsRef(t *testing.T) {
	dir := t.TempDir()
	sess := newOpenSession(t, dir)
	require.NoError(t, sess.NotifySessionRef("coordinator", "foreign-coord", ""))
	sess.addWorker("worker-1", sess.StartTime, "/w")
	require.NoError(t, sess.SetWorkerSessionRef("worker-1", "foreign-w1", "/w"))
	require.NoError(t, sess.SetObserverSessionRef("foreign-obs"))

	for _, id := range []string{"coordinator", "worker-1", "observer"} {
		require.NoError(t, sess.RecordFreshProcessSession(id, client.CLIIdentity(client.ClientClaude)))
	}
	meta, err := Load(dir)
	require.NoError(t, err)
	require.Empty(t, meta.CoordinatorSessionRef)
	require.Equal(t, "claude", meta.CoordinatorClientType)
	require.Empty(t, meta.Workers[0].HeadlessSessionRef)
	require.Equal(t, "claude", meta.Workers[0].ClientType)
	require.Empty(t, meta.Observer.HeadlessSessionRef)
	require.Equal(t, "claude", meta.Observer.ClientType)
}

func TestRecordProcessIdentity_EmptyClientTypeIsNotRecorded(t *testing.T) {
	dir := t.TempDir()
	sess := newOpenSession(t, dir)
	require.NoError(t, sess.NotifySessionRef("coordinator", "coord-ref", ""))

	empty := client.ProcessIdentity{Transport: client.TransportCLI}
	for _, id := range []string{"coordinator", "worker-1", "observer"} {
		require.NoError(t, sess.RecordProcessIdentity(id, empty))
		require.NoError(t, sess.RecordFreshProcessSession(id, empty))
	}

	meta, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, "coord-ref", meta.CoordinatorSessionRef, "nothing recorded, nothing cleared")
	require.Empty(t, meta.CoordinatorTransport, "no half-identity")
	require.Empty(t, meta.Workers, "no worker added for an empty identity")
	require.Nil(t, meta.Observer)
	raw := readMetadataJSON(t, dir)
	require.NotContains(t, raw, "coordinator_transport")
}
