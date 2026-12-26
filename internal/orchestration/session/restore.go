// Package session provides session tracking for orchestration mode.
// restore.go provides functions for restoring repository state from session data.
package session

import (
	"fmt"
	"time"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/message"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
	"github.com/zjrosen/perles/internal/ui/shared/chatrender"
)

// RestoredWorkerState is what a non-retired worker was doing before a cold resume. Restore
// rehydrates the worker to Idle with no task, so this is the only record of its prior phase
// and task: the supervisor carries it to the coordinator's resume message.
type RestoredWorkerState struct {
	// WorkerID is the restored worker.
	WorkerID string
	// PriorPhase is the phase recorded in final_phase before restore ("" if none was recorded).
	PriorPhase events.ProcessPhase
	// PriorTaskID is the task recorded in task_id before restore ("" for sessions written
	// before task_id existed, or when the worker held no task).
	PriorTaskID string
}

// RestoreProcessRepository populates a ProcessRepository from loaded session data.
// Creates process entities for coordinator and all workers (active and retired).
//
// Non-retired workers are rehydrated to Idle with no task: the in-memory TaskRepository does
// not survive a restart, so a worker restored mid-task could never finish or be reassigned.
// What each of them was doing is returned, one RestoredWorkerState per non-retired worker in
// session order, for the coordinator's resume message. Retired workers keep their recorded
// phase for display.
//
// CRITICAL: The SessionID field is populated from saved session refs - this enables
// seamless resume when messages start flowing (spawn uses --resume flag).
// - Coordinator gets SessionID from Metadata.CoordinatorSessionRef
// - Workers get SessionID from WorkerMetadata.HeadlessSessionRef
func RestoreProcessRepository(repo repository.ProcessRepository, session *ResumableSession) ([]RestoredWorkerState, error) {
	if session == nil {
		return nil, fmt.Errorf("session is nil")
	}

	meta := session.Metadata
	if meta == nil {
		return nil, fmt.Errorf("session metadata is nil")
	}

	// Restore coordinator with its session ref
	coordinator := &repository.Process{
		ID:               repository.CoordinatorID,
		Role:             repository.RoleCoordinator,
		Status:           repository.StatusReady, // Ready for user input (not running yet)
		SessionID:        meta.CoordinatorSessionRef,
		CreatedAt:        meta.StartTime,
		LastActivityAt:   meta.EndTime,
		HasCompletedTurn: true, // Had previous turns
	}
	session.applyResumeClientToEntity(coordinator)
	if err := repo.Save(coordinator); err != nil {
		return nil, fmt.Errorf("failed to save coordinator: %w", err)
	}

	// Restore observer if it existed in the session
	if meta.Observer != nil && meta.Observer.HeadlessSessionRef != "" {
		observer := &repository.Process{
			ID:               repository.ObserverID,
			Role:             repository.RoleObserver,
			Status:           repository.StatusReady,
			SessionID:        meta.Observer.HeadlessSessionRef,
			HasCompletedTurn: true,
		}
		session.applyResumeClientToEntity(observer)
		if err := repo.Save(observer); err != nil {
			return nil, fmt.Errorf("failed to save observer: %w", err)
		}
	}

	// Restore active workers with their session refs, rehydrated to Idle
	restored := make([]RestoredWorkerState, 0, len(session.ActiveWorkers))
	for _, w := range session.ActiveWorkers {
		proc, prior := workerMetadataToProcess(w, repository.StatusReady)
		session.applyResumeClientToEntity(proc)
		if err := repo.Save(proc); err != nil {
			return nil, fmt.Errorf("failed to save worker %s: %w", w.ID, err)
		}
		if prior != nil {
			restored = append(restored, *prior)
		}
	}

	// Restore retired workers
	for _, w := range session.RetiredWorkers {
		proc, _ := workerMetadataToProcess(w, repository.StatusRetired)
		if err := repo.Save(proc); err != nil {
			return nil, fmt.Errorf("failed to save retired worker %s: %w", w.ID, err)
		}
	}

	return restored, nil
}

// RestoreProcessRegistry populates a ProcessRegistry with dormant processes from session data.
// Creates dormant process.Process instances for coordinator and active workers only.
// Retired workers are NOT added to the registry (they can't receive messages).
//
// Dormant processes:
// - Have session IDs set (for --resume flag when spawning)
// - Have no live AI subprocess attached
// - Can be activated via Resume() when a message is delivered
//
// Parameters:
//   - registry: ProcessRegistry to populate with dormant processes
//   - session: loaded session data containing coordinator and worker metadata
//   - submitter: CommandSubmitter for processes to submit commands on state transitions
//   - eventBus: event bus for processes to publish events
//   - opts: applied to every restored process (e.g. process.WithTurnTimeouts)
func RestoreProcessRegistry(
	registry *process.ProcessRegistry,
	session *ResumableSession,
	submitter process.CommandSubmitter,
	eventBus *pubsub.Broker[any],
	opts ...process.Option,
) error {
	if session == nil {
		return fmt.Errorf("session is nil")
	}

	meta := session.Metadata
	if meta == nil {
		return fmt.Errorf("session metadata is nil")
	}

	// Restore coordinator as dormant process
	ref, procOpts := session.dormantResumeOptions(repository.CoordinatorID, meta.CoordinatorSessionRef, opts)
	coordinator := process.NewDormant(
		repository.CoordinatorID,
		repository.RoleCoordinator,
		ref,
		submitter,
		eventBus,
		procOpts...,
	)
	registry.Register(coordinator)

	// Restore observer as dormant process if it existed
	if meta.Observer != nil && meta.Observer.HeadlessSessionRef != "" {
		ref, procOpts := session.dormantResumeOptions(repository.ObserverID, meta.Observer.HeadlessSessionRef, opts)
		observer := process.NewDormant(
			repository.ObserverID,
			repository.RoleObserver,
			ref,
			submitter,
			eventBus,
			procOpts...,
		)
		registry.Register(observer)
	}

	// Restore active workers as dormant processes
	// Retired workers are NOT added - they can't receive messages
	for _, w := range session.ActiveWorkers {
		ref, procOpts := session.dormantResumeOptions(w.ID, w.HeadlessSessionRef, opts)
		worker := process.NewDormant(
			w.ID,
			repository.RoleWorker,
			ref,
			submitter,
			eventBus,
			procOpts...,
		)
		registry.Register(worker)
	}

	return nil
}

// ResumeClient is the client a restored process resumes with (D16).
type ResumeClient struct {
	// ProcessID is the restored process.
	ProcessID string
	// Role is the process's role.
	Role repository.ProcessRole
	// Recorded is the identity the process's session belongs to: its own recorded identity,
	// else the session-level client_type with transport cli. It is empty when neither was
	// recorded (sessions written before A3b).
	Recorded client.ProcessIdentity
	// ClientType is the client the process resumes with: Recorded's client when it can
	// still be resolved, whatever the role is configured with now; else the role's
	// configured client.
	ClientType client.ClientType
	// Fresh means the recorded session cannot be resumed: Recorded can no longer be resolved,
	// or no session ref was recorded for it. The process starts a new session with
	// ClientType and its old session ref is never passed to a resume flag.
	Fresh bool
	// Reason says why the process starts a fresh session ("" unless Fresh).
	Reason string
	// Backfill means the process resumes its session but has no identity of its own in
	// metadata.json (a session written before A3b): the client it resumes with should be
	// recorded now, so a later *_client change cannot send its ref to another client.
	Backfill bool
}

// PlanResumeClients decides the client each process restored from session resumes with:
// the coordinator, the observer (when it has a session ref, as RestoreProcessRegistry
// requires) and every active worker.
//
//   - A process resumes with the client recorded for it, even if its role's configured
//     client (configured) has changed since: a session ref only means something to the
//     client that created it.
//   - A process with no recorded identity uses the session-level client_type, else its
//     role's configured client, which is how sessions written before A3b resume.
//   - A recorded identity that resolve rejects (the client is unknown or unavailable in this
//     build) cannot resume: the process starts a fresh session with its role's configured
//     client. So does a process with a recorded identity but no session ref.
//
// resolve is normally client.ProcessIdentity.Resolve.
func PlanResumeClients(
	session *ResumableSession,
	configured func(repository.ProcessRole) client.ClientType,
	resolve func(client.ProcessIdentity) error,
) map[string]ResumeClient {
	if session == nil || session.Metadata == nil {
		return nil
	}
	meta := session.Metadata

	plan := make(map[string]ResumeClient, len(session.ActiveWorkers)+2)
	add := func(id string, role repository.ProcessRole, own ProcessIdentity, ref string) {
		plan[id] = planResumeClient(id, role, own, ref, meta.ClientType, configured(role), resolve)
	}

	add(repository.CoordinatorID, repository.RoleCoordinator, meta.CoordinatorIdentity(), meta.CoordinatorSessionRef)
	if meta.Observer != nil && meta.Observer.HeadlessSessionRef != "" {
		add(repository.ObserverID, repository.RoleObserver, meta.Observer.ProcessIdentity, meta.Observer.HeadlessSessionRef)
	}
	for _, w := range session.ActiveWorkers {
		add(w.ID, repository.RoleWorker, w.ProcessIdentity, w.HeadlessSessionRef)
	}
	return plan
}

// planResumeClient applies PlanResumeClients' rules to one process.
func planResumeClient(
	id string,
	role repository.ProcessRole,
	own ProcessIdentity,
	ref string,
	sessionClientType string,
	configured client.ClientType,
	resolve func(client.ProcessIdentity) error,
) ResumeClient {
	rc := ResumeClient{ProcessID: id, Role: role, Recorded: own.Client()}
	if rc.Recorded.ClientType == "" && sessionClientType != "" {
		rc.Recorded = client.CLIIdentity(client.ClientType(sessionClientType))
	}

	if rc.Recorded.ClientType == "" {
		// Nothing recorded at all: resume as before A3b, with the role's configured client.
		rc.ClientType = configured
		rc.Backfill = ref != ""
		return rc
	}

	if err := resolve(rc.Recorded); err != nil {
		rc.ClientType = configured
		rc.Fresh = true
		rc.Reason = fmt.Sprintf("its recorded client %s could not be used (%v)", rc.Recorded.ClientType, err)
		return rc
	}

	rc.ClientType = rc.Recorded.ClientType
	switch {
	case own.ClientType == "":
		// Resolved through the session-level client_type.
		rc.Backfill = ref != ""
	case ref == "":
		rc.Fresh = true
		rc.Reason = "no session was recorded for it"
	}
	return rc
}

// applyResumeClientToEntity drops the session ref of a restored process entity that starts a
// fresh session, and marks it as having no completed turn so the new session's ref is
// captured after its first turn.
func (s *ResumableSession) applyResumeClientToEntity(proc *repository.Process) {
	if rc, ok := s.ResumeClients[proc.ID]; ok && rc.Fresh {
		proc.SessionID = ""
		proc.HasCompletedTurn = false
	}
}

// dormantResumeOptions returns the session ref and options for a dormant restored process:
// the client to resume with, and for a fresh session no ref at all plus WithFreshSession.
func (s *ResumableSession) dormantResumeOptions(processID, ref string, opts []process.Option) (string, []process.Option) {
	rc, ok := s.ResumeClients[processID]
	if !ok {
		return ref, opts
	}
	procOpts := make([]process.Option, 0, len(opts)+2)
	procOpts = append(procOpts, opts...)
	procOpts = append(procOpts, process.WithClientType(rc.ClientType))
	if rc.Fresh {
		return "", append(procOpts, process.WithFreshSession())
	}
	return ref, procOpts
}

// workerMetadataToProcess converts WorkerMetadata to a repository.Process entity.
// The status parameter determines whether this is an active or retired worker.
//
// Key points:
//   - SessionID is populated from HeadlessSessionRef to enable --resume
//   - Phase comes from restorePhase: Idle for non-retired workers, the recorded phase for
//     retired ones. TaskID is never restored (TaskRepo is not persisted).
//   - RetiredAt is preserved for retired workers
//
// The returned RestoredWorkerState is non-nil for non-retired workers only.
func workerMetadataToProcess(w WorkerMetadata, status repository.ProcessStatus) (*repository.Process, *RestoredWorkerState) {
	proc := &repository.Process{
		ID:               w.ID,
		Role:             repository.RoleWorker,
		Status:           status,
		SessionID:        w.HeadlessSessionRef, // KEY: enables --resume for workers
		CreatedAt:        w.SpawnedAt,
		LastActivityAt:   w.SpawnedAt,
		HasCompletedTurn: true, // Had previous turns
		RetiredAt:        w.RetiredAt,
	}

	phase, prior := restorePhase(w, status)
	proc.Phase = phase
	return proc, prior
}

// restorePhase decides the phase a restored worker starts in. It is the restore path's only
// phase writer and does not go through ValidTransitions: restore builds a fresh process, it
// does not move an existing one.
//
//   - Non-retired workers start Idle, whatever final_phase says. Their task assignment lived
//     in the in-memory TaskRepository, which a restart loses, so any other phase would leave
//     the worker stuck: it could neither report nor be assigned again. The recorded phase and
//     task are returned as the RestoredWorkerState for the resume message. A worker with no
//     recorded phase keeps a nil phase (never assigned), which counts as Idle everywhere.
//   - Retired workers keep their recorded phase (nil if none), for display only. They hold
//     no task and cannot be assigned (assign_task requires Ready), so it carries no behavior.
func restorePhase(w WorkerMetadata, status repository.ProcessStatus) (*events.ProcessPhase, *RestoredWorkerState) {
	if status == repository.StatusRetired {
		if w.FinalPhase == "" {
			return nil, nil
		}
		phase := events.ProcessPhase(w.FinalPhase)
		return &phase, nil
	}

	prior := &RestoredWorkerState{
		WorkerID:    w.ID,
		PriorPhase:  events.ProcessPhase(w.FinalPhase),
		PriorTaskID: w.TaskID,
	}
	if w.FinalPhase == "" {
		return nil, prior
	}
	idle := events.ProcessPhaseIdle
	return &idle, prior
}

// RestoredUIState contains all TUI-ready state extracted from a loaded session.
// This is the output of BuildRestoredUIState and is used by the orchestration model
// to populate its panes on session resume.
type RestoredUIState struct {
	// CoordinatorMessages contains the coordinator's chat history ready for display.
	CoordinatorMessages []chatrender.Message

	// WorkerIDs is the ordered list of worker IDs for display.
	// Order: active workers first, then retired workers (sorted by RetiredAt).
	WorkerIDs []string

	// WorkerStatus maps worker IDs to their current status (Ready or Retired).
	WorkerStatus map[string]events.ProcessStatus

	// WorkerPhases maps worker IDs to their phase: idle for active workers with a recorded
	// phase (restore rehydrates them to Idle; their prior phase goes to the coordinator's
	// resume message) and the recorded final phase for retired workers. Workers with no
	// recorded phase have no entry.
	WorkerPhases map[string]events.ProcessPhase

	// WorkerMessages maps worker IDs to their chat histories.
	WorkerMessages map[string][]chatrender.Message

	// RetiredOrder contains retired worker IDs sorted by RetiredAt (oldest first).
	RetiredOrder []string

	// MessageLogEntries contains the inter-agent communication log.
	MessageLogEntries []message.Entry

	// SessionID is the unique identifier for this session.
	SessionID string

	// StartTime is when the session was originally started.
	StartTime time.Time

	// EndTime is when the session was last saved.
	EndTime time.Time

	// IsResumed indicates this is a restored session.
	IsResumed bool
}

// BuildRestoredUIState extracts TUI-ready state from a loaded ResumableSession.
// It transforms the session data into a format suitable for directly populating
// the orchestration model's panes.
//
// Worker display order:
// - Active workers come first (in their original order)
// - Retired workers come after (sorted by RetiredAt, oldest first)
//
// Returns nil if the session is nil.
func BuildRestoredUIState(session *ResumableSession) *RestoredUIState {
	if session == nil {
		return nil
	}

	state := &RestoredUIState{
		WorkerStatus:   make(map[string]events.ProcessStatus),
		WorkerPhases:   make(map[string]events.ProcessPhase),
		WorkerMessages: make(map[string][]chatrender.Message),
		IsResumed:      true,
	}

	// Extract metadata
	if session.Metadata != nil {
		state.SessionID = session.Metadata.SessionID
		state.StartTime = session.Metadata.StartTime
		state.EndTime = session.Metadata.EndTime
	}

	// Extract coordinator messages
	state.CoordinatorMessages = session.CoordinatorMessages

	// Build worker IDs list: active workers first
	for _, w := range session.ActiveWorkers {
		state.WorkerIDs = append(state.WorkerIDs, w.ID)
		state.WorkerStatus[w.ID] = events.ProcessStatusReady

		// Active workers are restored Idle (see restorePhase), so that is what the UI shows.
		// A worker with no recorded phase was never assigned and gets no entry.
		if w.FinalPhase != "" {
			state.WorkerPhases[w.ID] = events.ProcessPhaseIdle
		}

		// Copy messages
		if msgs, ok := session.WorkerMessages[w.ID]; ok {
			state.WorkerMessages[w.ID] = msgs
		}
	}

	// Build retired order sorted by RetiredAt (oldest first)
	// Note: ResumableSession.RetiredWorkers is already sorted by RetiredAt per loader.go
	state.RetiredOrder = make([]string, 0, len(session.RetiredWorkers))
	for _, w := range session.RetiredWorkers {
		state.RetiredOrder = append(state.RetiredOrder, w.ID)
	}

	// Add retired workers to WorkerIDs (after active workers)
	for _, w := range session.RetiredWorkers {
		state.WorkerIDs = append(state.WorkerIDs, w.ID)
		state.WorkerStatus[w.ID] = events.ProcessStatusRetired

		// Extract phase from FinalPhase if available
		if w.FinalPhase != "" {
			state.WorkerPhases[w.ID] = events.ProcessPhase(w.FinalPhase)
		}

		// Copy messages
		if msgs, ok := session.WorkerMessages[w.ID]; ok {
			state.WorkerMessages[w.ID] = msgs
		}
	}

	// Extract inter-agent messages
	state.MessageLogEntries = session.InterAgentMessages

	return state
}
