package session

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/message"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
	"github.com/zjrosen/perles/internal/ui/shared/chatrender"
)

// --- RestoreProcessRepository Tests ---

func TestRestoreProcessRepository_CoordinatorAndWorkers(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-session-ref",
		},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", SpawnedAt: now.Add(-30 * time.Minute), HeadlessSessionRef: "worker-1-ref"},
			{ID: "worker-2", SpawnedAt: now.Add(-20 * time.Minute), HeadlessSessionRef: "worker-2-ref"},
		},
		RetiredWorkers: []WorkerMetadata{
			{ID: "worker-3", SpawnedAt: now.Add(-40 * time.Minute), RetiredAt: now.Add(-10 * time.Minute)},
		},
	}

	_, err := RestoreProcessRepository(repo, session)
	require.NoError(t, err)

	// Verify coordinator was created
	coordinator, err := repo.GetCoordinator()
	require.NoError(t, err)
	require.Equal(t, repository.CoordinatorID, coordinator.ID)
	require.Equal(t, repository.RoleCoordinator, coordinator.Role)
	require.Equal(t, repository.StatusReady, coordinator.Status)

	// Verify workers were created
	workers := repo.Workers()
	require.Len(t, workers, 3)

	// Verify active workers
	activeWorkers := repo.ActiveWorkers()
	require.Len(t, activeWorkers, 2)

	// Verify retired workers
	retiredWorkers := repo.RetiredWorkers()
	require.Len(t, retiredWorkers, 1)
}

func TestRestoreProcessRepository_CoordinatorSessionID(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()
	now := time.Now().UTC().Truncate(time.Millisecond)

	expectedSessionRef := "claude-session-abc123"
	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: expectedSessionRef,
		},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{},
	}

	_, err := RestoreProcessRepository(repo, session)
	require.NoError(t, err)

	coordinator, err := repo.GetCoordinator()
	require.NoError(t, err)
	require.Equal(t, expectedSessionRef, coordinator.SessionID,
		"Coordinator SessionID should be populated from CoordinatorSessionRef")
	require.True(t, coordinator.HasCompletedTurn)
}

func TestRestoreProcessRepository_WorkerSessionIDs(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-ref",
		},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", SpawnedAt: now, HeadlessSessionRef: "worker-1-session-ref"},
			{ID: "worker-2", SpawnedAt: now, HeadlessSessionRef: "worker-2-session-ref"},
		},
		RetiredWorkers: []WorkerMetadata{},
	}

	_, err := RestoreProcessRepository(repo, session)
	require.NoError(t, err)

	// Verify each worker has correct SessionID
	worker1, err := repo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, "worker-1-session-ref", worker1.SessionID,
		"Worker SessionID should be populated from HeadlessSessionRef")

	worker2, err := repo.Get("worker-2")
	require.NoError(t, err)
	require.Equal(t, "worker-2-session-ref", worker2.SessionID,
		"Worker SessionID should be populated from HeadlessSessionRef")
}

func TestRestoreProcessRepository_RetiredWorkers(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()
	now := time.Now().UTC().Truncate(time.Millisecond)
	retiredAt := now.Add(-10 * time.Minute)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-ref",
		},
		ActiveWorkers: []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{
			{
				ID:                 "retired-worker",
				SpawnedAt:          now.Add(-30 * time.Minute),
				RetiredAt:          retiredAt,
				FinalPhase:         "implementing",
				HeadlessSessionRef: "retired-worker-ref",
			},
		},
	}

	_, err := RestoreProcessRepository(repo, session)
	require.NoError(t, err)

	worker, err := repo.Get("retired-worker")
	require.NoError(t, err)
	require.Equal(t, repository.StatusRetired, worker.Status)
	require.Equal(t, retiredAt.UTC(), worker.RetiredAt.UTC())
}

func TestRestoreProcessRepository_EmptyWorkers(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-ref",
		},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{},
	}

	_, err := RestoreProcessRepository(repo, session)
	require.NoError(t, err)

	// Should have only coordinator
	processes := repo.List()
	require.Len(t, processes, 1)

	coordinator, err := repo.GetCoordinator()
	require.NoError(t, err)
	require.NotNil(t, coordinator)
}

func TestRestoreProcessRepository_NilSession(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()

	_, err := RestoreProcessRepository(repo, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "session is nil")
}

func TestRestoreProcessRepository_NilMetadata(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()

	session := &ResumableSession{
		Metadata: nil,
	}

	_, err := RestoreProcessRepository(repo, session)
	require.Error(t, err)
	require.Contains(t, err.Error(), "metadata is nil")
}

func TestRestoreProcessRepository_WithObserver(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()
	now := time.Now().UTC().Truncate(time.Millisecond)

	expectedObserverRef := "observer-session-abc123"
	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-ref",
			Observer: &ObserverMetadata{
				HeadlessSessionRef: expectedObserverRef,
			},
		},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{},
	}

	_, err := RestoreProcessRepository(repo, session)
	require.NoError(t, err)

	// Verify observer was created
	observer, err := repo.Get(repository.ObserverID)
	require.NoError(t, err)
	require.Equal(t, repository.ObserverID, observer.ID)
	require.Equal(t, repository.RoleObserver, observer.Role)
	require.Equal(t, repository.StatusReady, observer.Status)
	require.Equal(t, expectedObserverRef, observer.SessionID,
		"Observer.SessionID must be populated from HeadlessSessionRef for --resume to work")
}

func TestRestoreProcessRepository_NoObserver(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-ref",
			Observer:              nil, // No observer
		},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{},
	}

	_, err := RestoreProcessRepository(repo, session)
	require.NoError(t, err)

	// Observer should NOT be created
	observer, err := repo.Get(repository.ObserverID)
	require.Error(t, err) // Should fail - observer not found
	require.Nil(t, observer)
}

// --- workerMetadataToProcess Tests ---

func TestWorkerMetadataToProcess_ActiveWorker(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	worker := WorkerMetadata{
		ID:                 "worker-1",
		SpawnedAt:          now,
		HeadlessSessionRef: "worker-session-ref",
	}

	proc, _ := workerMetadataToProcess(worker, repository.StatusReady)

	require.Equal(t, "worker-1", proc.ID)
	require.Equal(t, repository.RoleWorker, proc.Role)
	require.Equal(t, repository.StatusReady, proc.Status)
	require.Equal(t, "worker-session-ref", proc.SessionID)
	require.Equal(t, now.UTC(), proc.CreatedAt.UTC())
	require.True(t, proc.HasCompletedTurn)
	require.True(t, proc.RetiredAt.IsZero())
	require.Nil(t, proc.Phase)
}

func TestWorkerMetadataToProcess_RetiredWorker(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	retiredAt := now.Add(-10 * time.Minute)

	worker := WorkerMetadata{
		ID:                 "worker-retired",
		SpawnedAt:          now.Add(-30 * time.Minute),
		RetiredAt:          retiredAt,
		HeadlessSessionRef: "retired-session-ref",
	}

	proc, _ := workerMetadataToProcess(worker, repository.StatusRetired)

	require.Equal(t, "worker-retired", proc.ID)
	require.Equal(t, repository.StatusRetired, proc.Status)
	require.Equal(t, retiredAt.UTC(), proc.RetiredAt.UTC())
}

func TestWorkerMetadataToProcess_WithPhase(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	worker := WorkerMetadata{
		ID:         "worker-with-phase",
		SpawnedAt:  now,
		FinalPhase: "implementing",
		TaskID:     "perles-abc.1",
	}

	proc, prior := workerMetadataToProcess(worker, repository.StatusReady)

	// D10: a restored non-retired worker is Idle with no task...
	require.NotNil(t, proc.Phase)
	require.Equal(t, events.ProcessPhaseIdle, *proc.Phase)
	require.Empty(t, proc.TaskID)
	// ...and what it was doing is recorded for the resume message.
	require.Equal(t, &RestoredWorkerState{
		WorkerID:    "worker-with-phase",
		PriorPhase:  events.ProcessPhaseImplementing,
		PriorTaskID: "perles-abc.1",
	}, prior)
}

func TestRestorePhase_NonRetiredPhasesMapToIdle(t *testing.T) {
	phases := []events.ProcessPhase{
		events.ProcessPhaseIdle,
		events.ProcessPhaseImplementing,
		events.ProcessPhaseAwaitingReview,
		events.ProcessPhaseReviewing,
		events.ProcessPhaseAddressingFeedback,
		events.ProcessPhaseCommitting,
	}
	for _, p := range phases {
		t.Run(string(p), func(t *testing.T) {
			w := WorkerMetadata{ID: "worker-1", FinalPhase: string(p), TaskID: "perles-xyz"}

			phase, prior := restorePhase(w, repository.StatusReady)

			require.NotNil(t, phase)
			require.Equal(t, events.ProcessPhaseIdle, *phase)
			require.NotNil(t, prior)
			require.Equal(t, "worker-1", prior.WorkerID)
			require.Equal(t, p, prior.PriorPhase)
			require.Equal(t, "perles-xyz", prior.PriorTaskID)
		})
	}
}

func TestRestorePhase_NoRecordedPhase(t *testing.T) {
	// Old or never-assigned workers: no final_phase. The phase stays nil (counts as Idle)
	// and the prior state is still recorded, with nothing in it.
	phase, prior := restorePhase(WorkerMetadata{ID: "worker-1"}, repository.StatusReady)

	require.Nil(t, phase)
	require.Equal(t, &RestoredWorkerState{WorkerID: "worker-1"}, prior)
}

func TestRestorePhase_RetiredKeepsRecordedPhase(t *testing.T) {
	retiredAt := time.Now().UTC()
	w := WorkerMetadata{ID: "worker-r", RetiredAt: retiredAt, FinalPhase: "committing", TaskID: "perles-old"}

	phase, prior := restorePhase(w, repository.StatusRetired)

	require.NotNil(t, phase)
	require.Equal(t, events.ProcessPhaseCommitting, *phase)
	require.Nil(t, prior, "retired workers are not reported as restored")

	phase, prior = restorePhase(WorkerMetadata{ID: "worker-r2", RetiredAt: retiredAt}, repository.StatusRetired)
	require.Nil(t, phase)
	require.Nil(t, prior)
}

func TestRestoreProcessRepository_RehydratesActiveWorkersToIdle(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	repo := repository.NewMemoryProcessRepository()

	session := &ResumableSession{
		Metadata: &Metadata{SessionID: "d10", CoordinatorSessionRef: "coord-ref"},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", SpawnedAt: now, FinalPhase: "implementing", TaskID: "perles-abc.1"},
			{ID: "worker-2", SpawnedAt: now, FinalPhase: "committing", TaskID: "perles-abc.2"},
			{ID: "worker-3", SpawnedAt: now, FinalPhase: "reviewing"}, // pre-task_id session
			{ID: "worker-4", SpawnedAt: now},                          // never assigned
		},
		RetiredWorkers: []WorkerMetadata{
			{ID: "worker-0", SpawnedAt: now, RetiredAt: now, FinalPhase: "awaiting_review"},
		},
	}

	restored, err := RestoreProcessRepository(repo, session)
	require.NoError(t, err)

	// The prior state is returned for every non-retired worker, in session order...
	require.Equal(t, []RestoredWorkerState{
		{WorkerID: "worker-1", PriorPhase: events.ProcessPhaseImplementing, PriorTaskID: "perles-abc.1"},
		{WorkerID: "worker-2", PriorPhase: events.ProcessPhaseCommitting, PriorTaskID: "perles-abc.2"},
		{WorkerID: "worker-3", PriorPhase: events.ProcessPhaseReviewing},
		{WorkerID: "worker-4"},
	}, restored)

	// ...while no restored non-retired worker keeps a non-Idle phase or a task.
	for _, id := range []string{"worker-1", "worker-2", "worker-3", "worker-4"} {
		proc, err := repo.Get(id)
		require.NoError(t, err)
		require.Equal(t, repository.StatusReady, proc.Status)
		if proc.Phase != nil {
			require.Equal(t, events.ProcessPhaseIdle, *proc.Phase, id)
		}
		require.Empty(t, proc.TaskID, id)
	}

	// Retired workers keep their recorded phase (display only) and hold no task.
	retired, err := repo.Get("worker-0")
	require.NoError(t, err)
	require.Equal(t, repository.StatusRetired, retired.Status)
	require.NotNil(t, retired.Phase)
	require.Equal(t, events.ProcessPhaseAwaitingReview, *retired.Phase)
	require.Empty(t, retired.TaskID)
}

func TestRestoreProcessRepository_NoWorkersMissingPhase(t *testing.T) {
	repo := repository.NewMemoryProcessRepository()
	session := &ResumableSession{Metadata: &Metadata{SessionID: "empty"}}

	restored, err := RestoreProcessRepository(repo, session)

	require.NoError(t, err)
	require.Empty(t, restored)
}

func TestWorkerMetadataToProcess_SessionID(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	expectedSessionRef := "unique-session-ref-123"

	worker := WorkerMetadata{
		ID:                 "worker-session-test",
		SpawnedAt:          now,
		HeadlessSessionRef: expectedSessionRef,
	}

	proc, _ := workerMetadataToProcess(worker, repository.StatusReady)

	require.Equal(t, expectedSessionRef, proc.SessionID,
		"Process.SessionID must be populated from HeadlessSessionRef for --resume to work")
}

// --- BuildRestoredUIState Tests ---

func TestBuildRestoredUIState_FullSession(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID: "test-session-id",
			StartTime: now.Add(-time.Hour),
			EndTime:   now,
		},
		CoordinatorMessages: []chatrender.Message{
			{Role: "user", Content: "Hello coordinator"},
			{Role: "assistant", Content: "Hello user"},
		},
		WorkerMessages: map[string][]chatrender.Message{
			"worker-1": {{Role: "user", Content: "Task for worker-1"}},
			"worker-2": {{Role: "user", Content: "Task for worker-2"}},
		},
		InterAgentMessages: []message.Entry{
			{ID: "msg-1", From: "COORDINATOR", To: "WORKER.1", Content: "Assign task"},
		},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", SpawnedAt: now.Add(-30 * time.Minute), FinalPhase: "implementing"},
			{ID: "worker-2", SpawnedAt: now.Add(-20 * time.Minute)},
		},
		RetiredWorkers: []WorkerMetadata{
			{ID: "worker-3", SpawnedAt: now.Add(-50 * time.Minute), RetiredAt: now.Add(-10 * time.Minute), FinalPhase: "committing"},
		},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)
	require.Equal(t, "test-session-id", state.SessionID)
	require.Equal(t, now.Add(-time.Hour), state.StartTime)
	require.Equal(t, now, state.EndTime)
	require.True(t, state.IsResumed)

	// Check coordinator messages
	require.Len(t, state.CoordinatorMessages, 2)
	require.Equal(t, "Hello coordinator", state.CoordinatorMessages[0].Content)

	// Check worker messages
	require.Len(t, state.WorkerMessages["worker-1"], 1)
	require.Len(t, state.WorkerMessages["worker-2"], 1)

	// Check inter-agent messages
	require.Len(t, state.MessageLogEntries, 1)
	require.Equal(t, "msg-1", state.MessageLogEntries[0].ID)
}

func TestBuildRestoredUIState_NoWorkers(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID: "empty-session",
			StartTime: now.Add(-time.Hour),
			EndTime:   now,
		},
		CoordinatorMessages: []chatrender.Message{
			{Role: "user", Content: "Hello"},
		},
		WorkerMessages:     map[string][]chatrender.Message{},
		InterAgentMessages: []message.Entry{},
		ActiveWorkers:      []WorkerMetadata{},
		RetiredWorkers:     []WorkerMetadata{},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)
	require.Empty(t, state.WorkerIDs)
	require.Empty(t, state.WorkerStatus)
	require.Empty(t, state.WorkerPhases)
	require.Empty(t, state.WorkerMessages)
	require.Empty(t, state.RetiredOrder)
	require.Len(t, state.CoordinatorMessages, 1)
}

func TestBuildRestoredUIState_OnlyRetiredWorkers(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID: "retired-only-session",
			StartTime: now.Add(-time.Hour),
			EndTime:   now,
		},
		WorkerMessages: map[string][]chatrender.Message{
			"worker-1": {{Role: "user", Content: "Old task"}},
		},
		ActiveWorkers: []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{
			{ID: "worker-1", SpawnedAt: now.Add(-50 * time.Minute), RetiredAt: now.Add(-10 * time.Minute)},
		},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)
	require.Len(t, state.WorkerIDs, 1)
	require.Equal(t, "worker-1", state.WorkerIDs[0])
	require.Equal(t, events.ProcessStatusRetired, state.WorkerStatus["worker-1"])
	require.Len(t, state.RetiredOrder, 1)
	require.Equal(t, "worker-1", state.RetiredOrder[0])
}

func TestBuildRestoredUIState_OnlyActiveWorkers(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID: "active-only-session",
			StartTime: now.Add(-time.Hour),
			EndTime:   now,
		},
		WorkerMessages: map[string][]chatrender.Message{
			"worker-1": {{Role: "user", Content: "Current task"}},
			"worker-2": {{Role: "user", Content: "Another task"}},
		},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", SpawnedAt: now.Add(-30 * time.Minute)},
			{ID: "worker-2", SpawnedAt: now.Add(-20 * time.Minute)},
		},
		RetiredWorkers: []WorkerMetadata{},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)
	require.Len(t, state.WorkerIDs, 2)
	require.Equal(t, "worker-1", state.WorkerIDs[0])
	require.Equal(t, "worker-2", state.WorkerIDs[1])
	require.Equal(t, events.ProcessStatusReady, state.WorkerStatus["worker-1"])
	require.Equal(t, events.ProcessStatusReady, state.WorkerStatus["worker-2"])
	require.Empty(t, state.RetiredOrder)
}

func TestBuildRestoredUIState_WorkerDisplayOrder(t *testing.T) {
	// Test that active workers come first, then retired workers
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID: "order-test-session",
			StartTime: now.Add(-time.Hour),
			EndTime:   now,
		},
		WorkerMessages: map[string][]chatrender.Message{},
		ActiveWorkers: []WorkerMetadata{
			{ID: "active-1", SpawnedAt: now.Add(-30 * time.Minute)},
			{ID: "active-2", SpawnedAt: now.Add(-25 * time.Minute)},
		},
		RetiredWorkers: []WorkerMetadata{
			{ID: "retired-1", SpawnedAt: now.Add(-50 * time.Minute), RetiredAt: now.Add(-15 * time.Minute)},
			{ID: "retired-2", SpawnedAt: now.Add(-45 * time.Minute), RetiredAt: now.Add(-10 * time.Minute)},
		},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)
	require.Len(t, state.WorkerIDs, 4)

	// Active workers first
	require.Equal(t, "active-1", state.WorkerIDs[0])
	require.Equal(t, "active-2", state.WorkerIDs[1])

	// Then retired workers
	require.Equal(t, "retired-1", state.WorkerIDs[2])
	require.Equal(t, "retired-2", state.WorkerIDs[3])

	// Check status mapping
	require.Equal(t, events.ProcessStatusReady, state.WorkerStatus["active-1"])
	require.Equal(t, events.ProcessStatusReady, state.WorkerStatus["active-2"])
	require.Equal(t, events.ProcessStatusRetired, state.WorkerStatus["retired-1"])
	require.Equal(t, events.ProcessStatusRetired, state.WorkerStatus["retired-2"])
}

func TestBuildRestoredUIState_RetiredOrderPreserved(t *testing.T) {
	// Test that RetiredOrder is sorted by RetiredAt (oldest first)
	now := time.Now().UTC().Truncate(time.Millisecond)

	// RetiredWorkers in ResumableSession are already sorted by RetiredAt per loader.go
	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID: "retired-order-test",
			StartTime: now.Add(-time.Hour),
			EndTime:   now,
		},
		WorkerMessages: map[string][]chatrender.Message{},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{
			// Already sorted by RetiredAt (oldest first) per loader.go
			{ID: "oldest-retired", SpawnedAt: now.Add(-60 * time.Minute), RetiredAt: now.Add(-30 * time.Minute)},
			{ID: "middle-retired", SpawnedAt: now.Add(-50 * time.Minute), RetiredAt: now.Add(-20 * time.Minute)},
			{ID: "newest-retired", SpawnedAt: now.Add(-40 * time.Minute), RetiredAt: now.Add(-10 * time.Minute)},
		},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)
	require.Len(t, state.RetiredOrder, 3)

	// Verify order is preserved (oldest first)
	require.Equal(t, "oldest-retired", state.RetiredOrder[0])
	require.Equal(t, "middle-retired", state.RetiredOrder[1])
	require.Equal(t, "newest-retired", state.RetiredOrder[2])
}

func TestBuildRestoredUIState_WorkerPhasesExtracted(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID: "phases-test",
			StartTime: now.Add(-time.Hour),
			EndTime:   now,
		},
		WorkerMessages: map[string][]chatrender.Message{},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-implementing", SpawnedAt: now.Add(-30 * time.Minute), FinalPhase: "implementing"},
			{ID: "worker-reviewing", SpawnedAt: now.Add(-25 * time.Minute), FinalPhase: "reviewing"},
			{ID: "worker-no-phase", SpawnedAt: now.Add(-20 * time.Minute)}, // No FinalPhase set
		},
		RetiredWorkers: []WorkerMetadata{
			{ID: "retired-committing", SpawnedAt: now.Add(-50 * time.Minute), RetiredAt: now.Add(-10 * time.Minute), FinalPhase: "committing"},
		},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)

	// Decision (perles-4qy.7): active workers are restored Idle, so the UI shows idle for
	// them; their prior phase is in the coordinator's resume message.
	require.Equal(t, events.ProcessPhaseIdle, state.WorkerPhases["worker-implementing"])
	require.Equal(t, events.ProcessPhaseIdle, state.WorkerPhases["worker-reviewing"])
	// Retired workers keep their recorded phase.
	require.Equal(t, events.ProcessPhase("committing"), state.WorkerPhases["retired-committing"])

	// Worker without FinalPhase should not have an entry
	_, hasPhase := state.WorkerPhases["worker-no-phase"]
	require.False(t, hasPhase, "Worker without FinalPhase should not have an entry in WorkerPhases")
}

func TestBuildRestoredUIState_EmptyMessages(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID: "empty-messages-test",
			StartTime: now.Add(-time.Hour),
			EndTime:   now,
		},
		CoordinatorMessages: []chatrender.Message{}, // Empty
		WorkerMessages:      map[string][]chatrender.Message{},
		InterAgentMessages:  []message.Entry{}, // Empty
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", SpawnedAt: now.Add(-30 * time.Minute)},
		},
		RetiredWorkers: []WorkerMetadata{},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)
	require.Empty(t, state.CoordinatorMessages)
	require.Empty(t, state.MessageLogEntries)
	require.Empty(t, state.WorkerMessages["worker-1"]) // Worker exists but has no messages
}

func TestBuildRestoredUIState_NilSession(t *testing.T) {
	state := BuildRestoredUIState(nil)
	require.Nil(t, state)
}

func TestBuildRestoredUIState_NilMetadata(t *testing.T) {
	// Even with nil metadata, should not panic and should handle gracefully
	session := &ResumableSession{
		Metadata:            nil,
		CoordinatorMessages: []chatrender.Message{{Role: "user", Content: "test"}},
		WorkerMessages:      map[string][]chatrender.Message{},
		ActiveWorkers:       []WorkerMetadata{},
		RetiredWorkers:      []WorkerMetadata{},
	}

	state := BuildRestoredUIState(session)

	require.NotNil(t, state)
	require.Empty(t, state.SessionID)
	require.True(t, state.StartTime.IsZero())
	require.True(t, state.EndTime.IsZero())
	require.True(t, state.IsResumed)
	require.Len(t, state.CoordinatorMessages, 1)
}

// --- RestoreProcessRegistry Tests ---

func TestRestoreProcessRegistry_CoordinatorAndActiveWorkers(t *testing.T) {
	registry := process.NewProcessRegistry()
	eventBus := pubsub.NewBroker[any]()
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-session-ref",
		},
		ActiveWorkers: []WorkerMetadata{
			{ID: "worker-1", SpawnedAt: now.Add(-30 * time.Minute), HeadlessSessionRef: "worker-1-ref"},
			{ID: "worker-2", SpawnedAt: now.Add(-20 * time.Minute), HeadlessSessionRef: "worker-2-ref"},
		},
		RetiredWorkers: []WorkerMetadata{
			{ID: "worker-3", SpawnedAt: now.Add(-40 * time.Minute), RetiredAt: now.Add(-10 * time.Minute)},
		},
	}

	err := RestoreProcessRegistry(registry, session, nil, eventBus)
	require.NoError(t, err)

	// Verify coordinator was registered with session ID
	coordinator := registry.GetCoordinator()
	require.NotNil(t, coordinator)
	require.Equal(t, repository.CoordinatorID, coordinator.ID)
	require.Equal(t, "coord-session-ref", coordinator.SessionID())

	// Verify active workers were registered with session IDs
	worker1 := registry.Get("worker-1")
	require.NotNil(t, worker1)
	require.Equal(t, "worker-1-ref", worker1.SessionID())

	worker2 := registry.Get("worker-2")
	require.NotNil(t, worker2)
	require.Equal(t, "worker-2-ref", worker2.SessionID())

	// Verify retired workers are NOT registered (they can't receive messages)
	worker3 := registry.Get("worker-3")
	require.Nil(t, worker3, "Retired workers should not be in registry")
}

func TestRestoreProcessRegistry_DormantProcessesCanBeResumed(t *testing.T) {
	registry := process.NewProcessRegistry()
	eventBus := pubsub.NewBroker[any]()
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-session-ref",
		},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{},
	}

	err := RestoreProcessRegistry(registry, session, nil, eventBus)
	require.NoError(t, err)

	// Get the dormant coordinator
	coordinator := registry.GetCoordinator()
	require.NotNil(t, coordinator)

	// Verify it's dormant (no live process)
	// The process should be resumable without blocking
	// This is tested more thoroughly in process_test.go
}

func TestRestoreProcessRegistry_NilSession(t *testing.T) {
	registry := process.NewProcessRegistry()

	err := RestoreProcessRegistry(registry, nil, nil, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "session is nil")
}

func TestRestoreProcessRegistry_NilMetadata(t *testing.T) {
	registry := process.NewProcessRegistry()

	session := &ResumableSession{
		Metadata: nil,
	}

	err := RestoreProcessRegistry(registry, session, nil, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "metadata is nil")
}

func TestRestoreProcessRegistry_EmptyActiveWorkers(t *testing.T) {
	registry := process.NewProcessRegistry()
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-ref",
		},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{},
	}

	err := RestoreProcessRegistry(registry, session, nil, nil)
	require.NoError(t, err)

	// Should only have coordinator
	all := registry.All()
	require.Len(t, all, 1)

	coordinator := registry.GetCoordinator()
	require.NotNil(t, coordinator)
}

func TestRestoreProcessRegistry_WithObserver(t *testing.T) {
	registry := process.NewProcessRegistry()
	eventBus := pubsub.NewBroker[any]()
	now := time.Now().UTC().Truncate(time.Millisecond)

	expectedObserverRef := "observer-session-abc123"
	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-ref",
			Observer: &ObserverMetadata{
				HeadlessSessionRef: expectedObserverRef,
			},
		},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{},
	}

	err := RestoreProcessRegistry(registry, session, nil, eventBus)
	require.NoError(t, err)

	// Should have coordinator and observer
	all := registry.All()
	require.Len(t, all, 2)

	// Verify observer exists in registry
	observer := registry.Get(repository.ObserverID)
	require.NotNil(t, observer, "Observer should be registered")
	require.Equal(t, expectedObserverRef, observer.SessionID(),
		"Observer.SessionID must be populated from HeadlessSessionRef for --resume to work")
}

func TestRestoreProcessRegistry_NoObserver(t *testing.T) {
	registry := process.NewProcessRegistry()
	now := time.Now().UTC().Truncate(time.Millisecond)

	session := &ResumableSession{
		Metadata: &Metadata{
			SessionID:             "test-session",
			StartTime:             now.Add(-time.Hour),
			EndTime:               now,
			CoordinatorSessionRef: "coord-ref",
			Observer:              nil, // No observer
		},
		ActiveWorkers:  []WorkerMetadata{},
		RetiredWorkers: []WorkerMetadata{},
	}

	err := RestoreProcessRegistry(registry, session, nil, nil)
	require.NoError(t, err)

	// Should only have coordinator (no observer)
	all := registry.All()
	require.Len(t, all, 1)

	// Observer should NOT be in registry
	observer := registry.Get(repository.ObserverID)
	require.Nil(t, observer, "Observer should NOT be registered when not in session")
}
