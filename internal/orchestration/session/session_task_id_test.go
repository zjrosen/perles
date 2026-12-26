package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
)

// newWorkerSession creates a session with worker-1 spawned, and closes it on cleanup.
func newWorkerSession(t *testing.T) (*Session, string) {
	t.Helper()
	sessionDir := filepath.Join(t.TempDir(), "session")
	sess, err := New("task-id-test", sessionDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close(StatusCompleted) })
	sess.handleProcessEvent(events.NewProcessEvent(events.ProcessSpawned, "worker-1", events.RoleWorker))
	return sess, sessionDir
}

func statusChange(phase events.ProcessPhase, taskID string) events.ProcessEvent {
	ev := events.NewProcessEvent(events.ProcessStatusChange, "worker-1", events.RoleWorker).
		WithStatus(events.ProcessStatusWorking).
		WithTaskID(taskID)
	if phase != "" {
		ev = ev.WithPhase(phase)
	}
	return ev
}

func TestUpdateProcessPhase_WritesTaskIDAndClearsOnIdle(t *testing.T) {
	sess, _ := newWorkerSession(t)

	sess.handleProcessEvent(statusChange(events.ProcessPhaseImplementing, "perles-abc.1"))
	require.Equal(t, "implementing", sess.workers[0].FinalPhase)
	require.Equal(t, "perles-abc.1", sess.workers[0].TaskID)

	sess.handleProcessEvent(statusChange(events.ProcessPhaseAwaitingReview, "perles-abc.1"))
	require.Equal(t, "awaiting_review", sess.workers[0].FinalPhase)
	require.Equal(t, "perles-abc.1", sess.workers[0].TaskID)

	// Idle clears the task even when the event names one (stop reports the old task ID).
	sess.handleProcessEvent(statusChange(events.ProcessPhaseIdle, "perles-abc.1"))
	require.Equal(t, "idle", sess.workers[0].FinalPhase)
	require.Empty(t, sess.workers[0].TaskID)
}

func TestUpdateProcessPhase_EventWithoutPhaseKeepsPhaseAndTask(t *testing.T) {
	// A pause (or resume) event carries no phase. It must not clear final_phase/task_id:
	// cold resume reports them to the coordinator.
	sess, _ := newWorkerSession(t)

	sess.handleProcessEvent(statusChange(events.ProcessPhaseImplementing, "perles-abc.1"))
	sess.handleProcessEvent(events.NewProcessEvent(events.ProcessStatusChange, "worker-1", events.RoleWorker).
		WithStatus(events.ProcessStatusPaused).
		WithTaskID("perles-abc.1"))

	require.Equal(t, "implementing", sess.workers[0].FinalPhase)
	require.Equal(t, "perles-abc.1", sess.workers[0].TaskID)
}

func TestRetireWorker_ClearsTaskID(t *testing.T) {
	sess, _ := newWorkerSession(t)

	sess.handleProcessEvent(statusChange(events.ProcessPhaseImplementing, "perles-abc.1"))
	sess.handleProcessEvent(events.NewProcessEvent(events.ProcessStatusChange, "worker-1", events.RoleWorker).
		WithStatus(events.ProcessStatusRetired).
		WithTaskID("perles-abc.1"))

	require.False(t, sess.workers[0].RetiredAt.IsZero())
	require.Empty(t, sess.workers[0].TaskID)
}

func TestWorkerMetadata_TaskIDRoundTrips(t *testing.T) {
	sess, sessionDir := newWorkerSession(t)

	sess.handleProcessEvent(statusChange(events.ProcessPhaseCommitting, "perles-abc.2"))
	require.NoError(t, sess.Close(StatusCompleted))

	data, err := os.ReadFile(filepath.Join(sessionDir, "metadata.json"))
	require.NoError(t, err)
	require.Contains(t, string(data), `"task_id": "perles-abc.2"`)

	meta, err := Load(sessionDir)
	require.NoError(t, err)
	require.Len(t, meta.Workers, 1)
	require.Equal(t, "committing", meta.Workers[0].FinalPhase)
	require.Equal(t, "perles-abc.2", meta.Workers[0].TaskID)
}

func TestWorkerMetadata_TaskIDOmittedWhenEmpty(t *testing.T) {
	data, err := json.Marshal(WorkerMetadata{ID: "worker-1", FinalPhase: "idle"})
	require.NoError(t, err)
	require.NotContains(t, string(data), "task_id")
}

func TestWorkerMetadata_PreTaskIDMetadataLoads(t *testing.T) {
	// metadata.json written before task_id existed.
	raw := `{"id":"worker-1","spawned_at":"2026-12-01T10:00:00Z","final_phase":"implementing"}`
	var w WorkerMetadata
	require.NoError(t, json.Unmarshal([]byte(raw), &w))
	require.Equal(t, "implementing", w.FinalPhase)
	require.Empty(t, w.TaskID)
}

func TestMarkRestoredWorkersIdle(t *testing.T) {
	sessionDir := filepath.Join(t.TempDir(), "session")
	orig, err := New("mark-idle", sessionDir)
	require.NoError(t, err)
	now := time.Now().UTC()
	orig.addWorker("worker-1", now, "/project")
	orig.addWorker("worker-2", now, "/project")
	orig.addWorker("worker-r", now, "/project")
	orig.updateProcessPhase("worker-1", "implementing", "perles-abc.1")
	orig.updateProcessPhase("worker-2", "committing", "perles-abc.2")
	orig.updateProcessPhase("worker-r", "reviewing", "perles-abc.3")
	orig.retireWorker("worker-r", now, "committing")
	require.NoError(t, orig.Close(StatusCompleted))

	sess, err := Reopen("mark-idle", sessionDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close(StatusCompleted) })

	require.NoError(t, sess.MarkRestoredWorkersIdle([]string{"worker-1", "worker-r", "unknown"}))

	meta, err := Load(sessionDir)
	require.NoError(t, err)
	byID := map[string]WorkerMetadata{}
	for _, w := range meta.Workers {
		byID[w.ID] = w
	}
	require.Equal(t, "idle", byID["worker-1"].FinalPhase)
	require.Empty(t, byID["worker-1"].TaskID)
	// Not listed: unchanged.
	require.Equal(t, "committing", byID["worker-2"].FinalPhase)
	require.Equal(t, "perles-abc.2", byID["worker-2"].TaskID)
	// Retired: keeps its recorded phase even when listed.
	require.Equal(t, "committing", byID["worker-r"].FinalPhase)

	// The in-memory list was updated too, so a later save does not write the old phase back.
	require.NoError(t, sess.Close(StatusCompleted))
	meta, err = Load(sessionDir)
	require.NoError(t, err)
	require.Equal(t, "idle", meta.Workers[0].FinalPhase)
}

func TestMarkRestoredWorkersIdle_EmptyAndClosed(t *testing.T) {
	sess, _ := newWorkerSession(t)
	require.NoError(t, sess.MarkRestoredWorkersIdle(nil))

	require.NoError(t, sess.Close(StatusCompleted))
	require.ErrorIs(t, sess.MarkRestoredWorkersIdle([]string{"worker-1"}), os.ErrClosed)
}

func TestHandleProcessEvent_FailedWorkerDropsPhaseAndTask(t *testing.T) {
	failed := map[string]events.ProcessEvent{
		// Context exceeded: a status change to Failed (phase idle after forceIdle).
		"status change": events.NewProcessEvent(events.ProcessStatusChange, "worker-1", events.RoleWorker).
			WithStatus(events.ProcessStatusFailed).
			WithPhase(events.ProcessPhaseIdle),
		// Same, from a worker whose phase was nil: no phase on the event.
		"status change without phase": events.NewProcessEvent(events.ProcessStatusChange, "worker-1", events.RoleWorker).
			WithStatus(events.ProcessStatusFailed),
		// Startup failure: only a ProcessError carries the Failed status.
		"startup failure error": events.NewProcessEvent(events.ProcessError, "worker-1", events.RoleWorker).
			WithStatus(events.ProcessStatusFailed).
			WithError(errors.New("first turn failed")),
	}
	for name, ev := range failed {
		t.Run(name, func(t *testing.T) {
			sess, _ := newWorkerSession(t)
			sess.handleProcessEvent(statusChange(events.ProcessPhaseImplementing, "perles-abc.1"))

			sess.handleProcessEvent(ev)

			require.Equal(t, "idle", sess.workers[0].FinalPhase)
			require.Empty(t, sess.workers[0].TaskID)
		})
	}
}

func TestHandleProcessEvent_NonFailedErrorKeepsPhaseAndTask(t *testing.T) {
	sess, _ := newWorkerSession(t)
	sess.handleProcessEvent(statusChange(events.ProcessPhaseImplementing, "perles-abc.1"))

	sess.handleProcessEvent(events.NewProcessEvent(events.ProcessError, "worker-1", events.RoleWorker).
		WithError(errors.New("transient")))

	require.Equal(t, "implementing", sess.workers[0].FinalPhase)
	require.Equal(t, "perles-abc.1", sess.workers[0].TaskID)
}
