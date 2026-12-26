// Package controlplane provides the foundational types and state management for
// multi-workflow orchestration. It defines the core domain entities including
// WorkflowID, WorkflowState, WorkflowSpec, and WorkflowInstance that enable
// running multiple concurrent AI orchestration workflows.
package controlplane

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/zjrosen/perles/internal/orchestration/fabric"
	fabricpersist "github.com/zjrosen/perles/internal/orchestration/fabric/persistence"
	"github.com/zjrosen/perles/internal/orchestration/metrics"
	"github.com/zjrosen/perles/internal/orchestration/session"
	v2 "github.com/zjrosen/perles/internal/orchestration/v2"
)

// WorkflowID uniquely identifies a workflow instance.
// It is a string-based type using UUID format for global uniqueness.
type WorkflowID string

// NewWorkflowID generates a new unique WorkflowID using UUID v4.
func NewWorkflowID() WorkflowID {
	return WorkflowID(uuid.New().String())
}

// String returns the string representation of the WorkflowID.
func (id WorkflowID) String() string {
	return string(id)
}

// IsValid returns true if the WorkflowID is a valid UUID format.
func (id WorkflowID) IsValid() bool {
	if id == "" {
		return false
	}
	_, err := uuid.Parse(string(id))
	return err == nil
}

// WorkflowState represents the lifecycle state of a workflow instance.
// Valid transitions:
//
//	Pending   -> Running, Failed
//	Running   -> Paused, Completed, Failed
//	Paused    -> Running, Failed
//	Completed -> (terminal)
//	Failed    -> (terminal)
type WorkflowState string

const (
	// WorkflowPending indicates the workflow is created but not yet started.
	WorkflowPending WorkflowState = "pending"
	// WorkflowRunning indicates the workflow is actively executing.
	WorkflowRunning WorkflowState = "running"
	// WorkflowPaused indicates the workflow is temporarily suspended.
	WorkflowPaused WorkflowState = "paused"
	// WorkflowCompleted indicates the workflow has successfully finished.
	WorkflowCompleted WorkflowState = "completed"
	// WorkflowFailed indicates the workflow terminated due to an error.
	WorkflowFailed WorkflowState = "failed"
)

// validTransitions defines the allowed state transitions for workflows.
// The key is the current state, the value is a set of valid target states.
var validTransitions = map[WorkflowState]map[WorkflowState]bool{
	WorkflowPending: {
		WorkflowRunning: true,
		WorkflowFailed:  true, // Allow failure from pending state (shutdown, cancel)
	},
	WorkflowRunning: {
		WorkflowPaused:    true,
		WorkflowCompleted: true,
		WorkflowFailed:    true,
	},
	WorkflowPaused: {
		WorkflowRunning: true,
		WorkflowFailed:  true, // Allow failure from paused state (recovery exhaustion)
	},
	// Terminal states have no valid transitions
	WorkflowCompleted: {},
	WorkflowFailed:    {},
}

// String returns the string representation of the WorkflowState.
func (s WorkflowState) String() string {
	return string(s)
}

// IsValid returns true if this is a recognized WorkflowState value.
func (s WorkflowState) IsValid() bool {
	_, ok := validTransitions[s]
	return ok
}

// IsTerminal returns true if this state is a terminal state
// (Completed or Failed). Terminal states cannot transition
// to any other state.
func (s WorkflowState) IsTerminal() bool {
	return s == WorkflowCompleted || s == WorkflowFailed
}

// CanTransitionTo returns true if transitioning from the current state
// to the target state is valid according to the workflow state machine.
func (s WorkflowState) CanTransitionTo(target WorkflowState) bool {
	allowed, ok := validTransitions[s]
	if !ok {
		return false
	}
	return allowed[target]
}

// ValidTargets returns all states that can be transitioned to from the current state.
func (s WorkflowState) ValidTargets() []WorkflowState {
	allowed, ok := validTransitions[s]
	if !ok {
		return nil
	}
	targets := make([]WorkflowState, 0, len(allowed))
	for target := range allowed {
		targets = append(targets, target)
	}
	return targets
}

// WorktreeMode specifies how worktree isolation is configured for a workflow.
// The zero value (empty string) means no worktree.
type WorktreeMode string

const (
	// WorktreeModeNone means no worktree isolation (the default zero value).
	WorktreeModeNone WorktreeMode = ""
	// WorktreeModeNew means a new worktree will be created for this workflow.
	WorktreeModeNew WorktreeMode = "new"
	// WorktreeModeExisting means the workflow uses a pre-existing worktree.
	WorktreeModeExisting WorktreeMode = "existing"
)

// WorkflowSpec defines parameters for creating a new workflow instance.
// It captures all the information needed to initialize and start a workflow.
type WorkflowSpec struct {
	// TemplateID is the identifier of the workflow template to use.
	// This is required and must reference a valid template.
	TemplateID string

	// InitialPrompt is the initial prompt for the coordinator.
	// This is required and provides the starting context for the workflow.
	InitialPrompt string

	// Name is the display name for the workflow.
	// If empty, defaults to the template name.
	Name string

	// WorkDir is the working directory for the workflow.
	// If empty, defaults to the current working directory.
	WorkDir string

	// Labels are arbitrary key-value pairs for filtering and organization.
	Labels map[string]string

	// EpicID is the beads epic ID associated with this workflow.
	// This links the workflow to a tracking epic in the beads issue tracker.
	// Optional - may be empty for workflows not associated with an epic.
	EpicID string

	// WorktreeEnabled indicates whether to create a git worktree for this workflow.
	// When enabled, the workflow runs in an isolated worktree directory.
	// Derived from WorktreeMode: true when WorktreeMode is New or Existing.
	WorktreeEnabled bool

	// WorktreeMode specifies the worktree isolation strategy for this workflow.
	// See WorktreeModeNone, WorktreeModeNew, WorktreeModeExisting.
	WorktreeMode WorktreeMode

	// WorktreePath is the absolute path to a pre-existing worktree.
	// Only used when WorktreeMode is WorktreeModeExisting.
	WorktreePath string

	// WorktreeBaseBranch is the branch to base the worktree on (e.g., "main", "develop").
	// Required when WorktreeEnabled is true.
	WorktreeBaseBranch string

	// WorktreeBranchName is an optional custom branch name for the worktree.
	// If empty, a branch name will be auto-generated based on workflow ID.
	WorktreeBranchName string
}

// Validate checks that the WorkflowSpec has all required fields
// and that all values are within valid ranges.
func (s *WorkflowSpec) Validate() error {
	if s.TemplateID == "" {
		return fmt.Errorf("template_id is required")
	}
	if s.InitialPrompt == "" {
		return fmt.Errorf("initial_prompt is required")
	}
	return nil
}

// WorkflowInstance represents a running orchestration workflow.
// Each instance has its own Infrastructure, Session, and resource allocations.
// This is the primary aggregate root for the control plane domain.
//
// Concurrency: an instance is shared by several goroutines (the cross-workflow event
// forwarder, lifecycle calls from the TUI, the HTTP API and health recovery, the registries,
// and the dashboard and session viewer that read it). mu guards:
//
//   - the status fields: Name, State, StartedAt, PausedAt, CompletedAt, UpdatedAt,
//     TokensUsed, ActiveWorkers, LastHeartbeatAt, LastProgressAt and IsLocked;
//   - the fields the lifecycle calls change and other goroutines read: WorkDir,
//     WorktreePath, WorktreeBranch, SessionDir, MCPPort, Infrastructure, Ctx and Cancel.
//
// Once an instance is shared (stored in a Registry), read these through CurrentState,
// Snapshot, Infra or the Is* methods and change them only through the methods that take
// mu. The lifecycle call that writes a field may read it back without the lock. Composite
// literals and code that owns an instance no other goroutine can see yet may set fields
// directly. The remaining fields are either fixed at creation (ID, TemplateID, Labels, ...)
// or used only by the lifecycle calls (Session, HTTPServer, FabricBroker, FabricLogger,
// RestoredWorkers, FreshSessions, WorktreeMode).
//
// Lock ordering: mu is a leaf lock. Nothing is called while it is held, so it may be taken
// under a registry's lock (Registry.Update, List, Count) but no other lock is ever taken
// under it. Lifecycle operations are serialized separately, by the per-workflow lifecycle
// lock (see workflowLifecycles), which is held across their I/O and taken before the others:
// lifecycle lock -> registry lock -> mu.
type WorkflowInstance struct {
	// mu guards the status fields listed above.
	mu sync.RWMutex

	// Identity
	ID         WorkflowID
	TemplateID string
	Name       string

	// Configuration
	WorkDir       string // Working directory for the workflow
	InitialPrompt string // Initial prompt for the coordinator
	EpicID        string // Beads epic ID associated with this workflow (optional)

	// Worktree configuration (from WorkflowSpec)
	WorktreeEnabled    bool         // Whether worktree was requested (derived from WorktreeMode)
	WorktreeMode       WorktreeMode // Worktree isolation strategy (none, new, existing)
	WorktreeBaseBranch string       // Branch to base worktree on
	WorktreeBranchName string       // Custom branch name (may be empty)

	// Worktree state (set by Supervisor.AllocateResources() when worktree is created)
	WorktreePath   string // Path to created worktree (empty if not using worktree)
	WorktreeBranch string // Actual branch name (auto-generated or custom)

	// Session storage path (for file-based session logs in ~/.perles/sessions/)
	// Set by Supervisor.AllocateResources() when the session is created.
	// Used for cold resume to reopen the existing session directory.
	SessionDir string

	// State
	State  WorkflowState
	Labels map[string]string

	// Timestamps
	CreatedAt   time.Time
	StartedAt   *time.Time
	PausedAt    time.Time  // When workflow was paused (zero if never paused)
	CompletedAt *time.Time // When workflow was completed (nil if not completed)
	UpdatedAt   time.Time

	// RestoredWorkers is what each non-retired worker was doing before a cold resume
	// rehydrated it to Idle. Set by AllocateResources on cold resume, read by Resume for the
	// coordinator's resume message, and cleared once that message is sent.
	RestoredWorkers []session.RestoredWorkerState

	// FreshSessions are the processes a cold resume started in a new session because their
	// recorded session could not be resumed (D16). Set with RestoredWorkers, reported in the
	// coordinator's resume message, and cleared with it.
	FreshSessions []session.ResumeClient

	// Runtime (owned by this instance, set when workflow is started)
	Infrastructure *v2.Infrastructure
	Session        *session.Session
	HTTPServer     *http.Server // MCP HTTP server for this workflow

	// Fabric messaging layer (set when workflow is started)
	FabricBroker *fabric.Broker             // Batches @mention notifications
	FabricLogger *fabricpersist.EventLogger // Persists events to JSONL

	// Resource tracking
	MCPPort       int
	TokensUsed    int64
	ActiveWorkers int

	// Health tracking
	LastHeartbeatAt time.Time
	LastProgressAt  time.Time

	// Ownership tracking
	// IsLocked is true when this workflow is owned by another running Perles process.
	// Locked workflows cannot be started, stopped, or resumed by this process.
	IsLocked bool

	// Lifecycle context (for cancellation)
	Ctx    context.Context
	Cancel context.CancelFunc
}

// NewWorkflowInstance creates a new WorkflowInstance from a WorkflowSpec.
// The instance is created in Pending state and must be started via the Supervisor.
func NewWorkflowInstance(spec *WorkflowSpec) (*WorkflowInstance, error) {
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("invalid spec: %w", err)
	}

	now := time.Now()
	name := spec.Name
	if name == "" {
		name = spec.TemplateID
	}

	// Copy labels to avoid external mutation
	labels := make(map[string]string, len(spec.Labels))
	maps.Copy(labels, spec.Labels)

	// Derive WorktreeEnabled from WorktreeMode using explicit conditional.
	// When WorktreeMode is set (non-zero), it drives WorktreeEnabled.
	// When WorktreeMode is not set (zero value), fall back to spec.WorktreeEnabled
	// for backward compatibility with existing code that hasn't adopted WorktreeMode yet.
	worktreeEnabled := spec.WorktreeEnabled
	if spec.WorktreeMode == WorktreeModeNew || spec.WorktreeMode == WorktreeModeExisting {
		worktreeEnabled = true
	}

	inst := &WorkflowInstance{
		ID:            NewWorkflowID(),
		TemplateID:    spec.TemplateID,
		Name:          name,
		WorkDir:       spec.WorkDir,
		InitialPrompt: spec.InitialPrompt,
		EpicID:        spec.EpicID,
		// Worktree configuration from spec
		WorktreeEnabled:    worktreeEnabled,
		WorktreeMode:       spec.WorktreeMode,
		WorktreeBaseBranch: spec.WorktreeBaseBranch,
		WorktreeBranchName: spec.WorktreeBranchName,
		State:              WorkflowPending,
		Labels:             labels,
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	// For existing worktree mode, copy the worktree path and pre-set WorkDir
	if spec.WorktreeMode == WorktreeModeExisting {
		inst.WorktreePath = spec.WorktreePath
		inst.WorkDir = spec.WorktreePath
	}

	return inst, nil
}

// InstanceSnapshot is a consistent copy of a WorkflowInstance's status fields,
// taken under the instance lock.
type InstanceSnapshot struct {
	Name            string
	State           WorkflowState
	StartedAt       *time.Time
	PausedAt        time.Time
	CompletedAt     *time.Time
	UpdatedAt       time.Time
	TokensUsed      int64
	ActiveWorkers   int
	LastHeartbeatAt time.Time
	LastProgressAt  time.Time
	IsLocked        bool

	WorkDir        string
	WorktreePath   string
	WorktreeBranch string
	SessionDir     string
	MCPPort        int
	Infrastructure *v2.Infrastructure
}

// Snapshot returns a consistent copy of the instance's status fields.
func (w *WorkflowInstance) Snapshot() InstanceSnapshot {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return InstanceSnapshot{
		Name:            w.Name,
		State:           w.State,
		StartedAt:       w.StartedAt,
		PausedAt:        w.PausedAt,
		CompletedAt:     w.CompletedAt,
		UpdatedAt:       w.UpdatedAt,
		TokensUsed:      w.TokensUsed,
		ActiveWorkers:   w.ActiveWorkers,
		LastHeartbeatAt: w.LastHeartbeatAt,
		LastProgressAt:  w.LastProgressAt,
		IsLocked:        w.IsLocked,
		WorkDir:         w.WorkDir,
		WorktreePath:    w.WorktreePath,
		WorktreeBranch:  w.WorktreeBranch,
		SessionDir:      w.SessionDir,
		MCPPort:         w.MCPPort,
		Infrastructure:  w.Infrastructure,
	}
}

// Infra returns the workflow's infrastructure, nil when no resources are allocated.
func (w *WorkflowInstance) Infra() *v2.Infrastructure {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.Infrastructure
}

// lifecycleHandles returns the infrastructure and lifecycle context of the workflow, read
// together under the lock (all nil when no resources are allocated).
func (w *WorkflowInstance) lifecycleHandles() (*v2.Infrastructure, context.Context, context.CancelFunc) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.Infrastructure, w.Ctx, w.Cancel
}

// setWorkDir sets the workflow's working directory.
func (w *WorkflowInstance) setWorkDir(dir string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.WorkDir = dir
}

// setCreatedWorktree records a worktree created for the workflow, which becomes its WorkDir.
func (w *WorkflowInstance) setCreatedWorktree(path, branch string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.WorktreePath = path
	w.WorktreeBranch = branch
	w.WorkDir = path
}

// setSessionDir records the workflow's session directory.
func (w *WorkflowInstance) setSessionDir(dir string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.SessionDir = dir
}

// setRuntime stores the resources allocated for the workflow.
func (w *WorkflowInstance) setRuntime(ctx context.Context, cancel context.CancelFunc, infra *v2.Infrastructure, port int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Infrastructure = infra
	w.MCPPort = port
	w.Ctx = ctx
	w.Cancel = cancel
}

// clearRuntime drops the workflow's released resources.
func (w *WorkflowInstance) clearRuntime() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Infrastructure = nil
	w.MCPPort = 0
	w.Ctx = nil
	w.Cancel = nil
}

// CurrentState returns the workflow's current state.
func (w *WorkflowInstance) CurrentState() WorkflowState {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.State
}

// SetName renames the workflow.
func (w *WorkflowInstance) SetName(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Name = name
}

// setLocked records whether another live Perles process owns this workflow.
func (w *WorkflowInstance) setLocked(locked bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.IsLocked = locked
}

// TransitionTo attempts to transition the workflow to the target state.
// Returns an error wrapping ErrInvalidState if the transition is not valid from the current
// state.
func (w *WorkflowInstance) TransitionTo(target WorkflowState) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.transitionLocked(target)
}

// transitionLocked is TransitionTo for a caller that holds mu.
func (w *WorkflowInstance) transitionLocked(target WorkflowState) error {
	if !w.State.CanTransitionTo(target) {
		return fmt.Errorf("%w: invalid state transition from %s to %s", ErrInvalidState, w.State, target)
	}
	w.State = target
	w.UpdatedAt = time.Now()

	// Set StartedAt when transitioning to Running for the first time
	if target == WorkflowRunning && w.StartedAt == nil {
		now := w.UpdatedAt
		w.StartedAt = &now
	}

	return nil
}

// finish transitions the workflow to a terminal state (Completed or Failed) and records
// completedAt as its CompletedAt, in one step.
func (w *WorkflowInstance) finish(target WorkflowState, completedAt time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.transitionLocked(target); err != nil {
		return err
	}
	w.CompletedAt = &completedAt
	return nil
}

// recordCompletedAt records t as the time the workflow finished, for a workflow that a stop
// already transitioned to a terminal state.
func (w *WorkflowInstance) recordCompletedAt(t time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.CompletedAt = &t
}

// recordPaused records now as the time the workflow was paused.
func (w *WorkflowInstance) recordPaused() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.PausedAt = time.Now()
}

// recordWorkerEvent applies the worker count change of a forwarded spawn or retire event
// (other event types change nothing) and returns the name and state to tag the forwarded
// event with, read in the same critical section.
func (w *WorkflowInstance) recordWorkerEvent(eventType EventType) (name string, state WorkflowState) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch eventType {
	case EventWorkerSpawned:
		w.ActiveWorkers++
	case EventWorkerRetired:
		if w.ActiveWorkers > 0 {
			w.ActiveWorkers--
		}
	}
	return w.Name, w.State
}

// IsTerminal returns true if the workflow is in a terminal state.
func (w *WorkflowInstance) IsTerminal() bool {
	return w.CurrentState().IsTerminal()
}

// IsActive returns true if the workflow is in an active (non-terminal) state.
func (w *WorkflowInstance) IsActive() bool {
	return !w.CurrentState().IsTerminal()
}

// IsRunning returns true if the workflow is currently running.
func (w *WorkflowInstance) IsRunning() bool {
	return w.CurrentState() == WorkflowRunning
}

// IsPaused returns true if the workflow is currently paused.
func (w *WorkflowInstance) IsPaused() bool {
	return w.CurrentState() == WorkflowPaused
}

// RecordHeartbeat updates the last heartbeat timestamp.
// This should be called when any activity is detected from the workflow.
func (w *WorkflowInstance) RecordHeartbeat() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.LastHeartbeatAt = time.Now()
	w.UpdatedAt = w.LastHeartbeatAt
}

// RecordProgress updates the last progress timestamp.
// This should be called when meaningful forward progress is made
// (e.g., phase transition, task completion).
func (w *WorkflowInstance) RecordProgress() {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	w.LastProgressAt = now
	w.LastHeartbeatAt = now // Progress implies heartbeat
	w.UpdatedAt = now
}

// AddTokens adds tokens to the usage counter.
func (w *WorkflowInstance) AddTokens(tokens int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.TokensUsed += tokens
	w.UpdatedAt = time.Now()
}

// TokenMetrics returns token usage metrics for this workflow.
func (w *WorkflowInstance) TokenMetrics() *metrics.TokenMetrics {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return &metrics.TokenMetrics{
		TotalTokens: int(w.TokensUsed),
	}
}
