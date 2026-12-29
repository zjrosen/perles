# Control Plane Internals

This is the contributor half of the control plane documentation: architecture, event types, the Go API
and usage examples for code inside the Perles module. The user-facing half (workflow states,
configuration, health monitoring, the HTTP API and troubleshooting) is on the documentation site:
[Daemon and HTTP API](https://zjrosen.github.io/perles/orchestration/daemon/), source
[`docs/orchestration/daemon.md`](../../../docs/orchestration/daemon.md).

The control plane runs multiple concurrent orchestration workflows. It provides lifecycle management,
health monitoring, an aggregated event stream, and the HTTP API in [`api/`](api/). It is the engine
behind the [Dashboard](https://zjrosen.github.io/perles/usage/dashboard/) and `perles daemon`. The
Kanban/Search chat panel does not use it. For the command processor each workflow runs, see the
[V2 architecture docs](../v2/docs/README.md).

- **Multi-Workflow Support**: Run multiple concurrent workflows on different epics/tasks, each with its own coordinator, workers, MCP server, and session
- **Resource Tracking**: Per-workflow MCP server port, session directory, optional git worktree, and active worker count (there are no limits on workflows, workers, or tokens)
- **Persistence**: Optional SQLite-backed registry for cold resume and archiving across restarts
- **Health Monitoring**: Detection of stuck workflows, with automatic coordinator nudges in the TUI
- **Event Aggregation**: Unified event stream from all workflows
- **HTTP API**: REST and Server-Sent Events under `/api/v1`, served by the TUI and by `perles daemon`

---

## Architecture

```mermaid
flowchart TB
    subgraph Hosts["Hosts"]
        TUI["perles (TUI)<br/>Dashboard + API server"]
        Daemon["perles daemon<br/>API server"]
    end

    subgraph CP["Control Plane"]
        CtrlPlane["ControlPlane<br/>Main API"]
        Registry["Registry<br/>In-memory or DurableRegistry"]
        Supervisor["Supervisor<br/>Lifecycle Mgmt"]
        Monitor["HealthMonitor<br/>Health Tracking"]
        Recovery["RecoveryExecutor<br/>Recovery Actions"]
        EventBus["CrossWorkflowEventBus<br/>Event Aggregation"]
    end

    subgraph W1["Workflow 1"]
        Infra1["V2 Infrastructure"]
        Coord1["Coordinator"]
        Workers1["Workers"]
    end

    subgraph W2["Workflow 2"]
        Infra2["V2 Infrastructure"]
        Coord2["Coordinator"]
        Workers2["Workers"]
    end

    TUI --> CtrlPlane
    Daemon --> CtrlPlane

    CtrlPlane --> Registry
    CtrlPlane --> Supervisor
    CtrlPlane --> EventBus
    Monitor --> Recovery

    Supervisor --> Infra1
    Supervisor --> Infra2
    Infra1 --> Coord1
    Infra1 --> Workers1
    Infra2 --> Coord2
    Infra2 --> Workers2

    Infra1 -- events --> EventBus
    Infra2 -- events --> EventBus
    EventBus --> Monitor
    EventBus --> TUI
    EventBus -- SSE --> Daemon
    Recovery -- nudges --> Infra1
    Recovery -- nudges --> Infra2
```

### Core Components

| Component | Purpose |
|-----------|---------|
| **ControlPlane** | Main entry point for workflow lifecycle management (`NewControlPlane`) |
| **Registry** | Stores and queries workflow instances. In-memory by default (always for `perles daemon`); SQLite-backed `DurableRegistry` (`~/.perles/perles.db`) in the TUI when the `session-persistence` flag is enabled |
| **Supervisor** | Allocates a workflow's resources, spawns its coordinator, and pauses, resumes, and shuts it down |
| **HealthMonitor** | Tracks heartbeats and progress from the event stream and detects stuck workflows |
| **RecoveryExecutor** | Executes health recovery actions (nudge, replace, pause, fail) for stuck workflows |
| **CrossWorkflowEventBus** | Aggregates events from all workflows and republishes them as `ControlPlaneEvent`s |
| **API Server** | HTTP API (`controlplane/api`) plus the web session viewer, served by the TUI and `perles daemon` |

### Where the Control Plane Runs

- **TUI (`perles`)**: The control plane and its API server are created the first time you open the dashboard. Leaving the dashboard does not stop workflows. They are shut down when Perles exits (10-second timeout).
- **`perles daemon`**: A headless control plane with no TUI; it serves the HTTP API and the web session viewer. It always uses the in-memory registry, and workflows are shut down on `SIGINT`, `SIGTERM` or `SIGHUP` (30-second timeout; see `proctree.NotifyExit` in `cmd/daemon.go`). See [HTTP API](https://zjrosen.github.io/perles/orchestration/daemon/#http-api).

### Workflow Resources

`Start()` runs the Supervisor in two phases. `AllocateResources` sets up, in order:

1. **Git worktree** (optional). `new` mode creates a worktree on a new branch (custom name, or `perles-workflow-<first 8 chars of the workflow ID>`) from the chosen base branch, with the `orchestration.timeouts.worktree_creation` timeout. `existing` mode uses an existing worktree directory and only logs a warning if it has uncommitted changes. The workflow's working directory becomes the worktree path.
2. **MCP listener** on `127.0.0.1:0`. The OS assigns the port (`WorkflowInstance.MCPPort`), so there is no port range to configure.
3. **Session** directory at `{session_storage.base_dir}/{application_name}/{YYYY-MM-DD}/{workflow-id}/`, or the existing directory on cold resume.
4. **Runtime** (`v2/runtime.Build`): the V2 infrastructure (command processor, repositories, Fabric messaging), started with its own context; the Fabric chain (fabric.jsonl, @mention broker, event-bus forwarder); and the coordinator, worker and observer MCP servers. On cold resume, Fabric state is restored before the infrastructure starts.
5. **MCP HTTP server** on the listener, serving the runtime's mux: `/mcp` (coordinator), `/worker/{id}`, and `/observer`.

`SpawnCoordinator` then spawns the coordinator with the workflow's `InitialPrompt`, spawns the observer if `orchestration.observer_enabled` is set (failures are only logged), and moves the workflow to `Running`. If `AllocateResources` fails partway, it releases what it allocated (including a worktree created in `new` mode). If `SpawnCoordinator` fails, the resources `AllocateResources` created are not released. In either phase, a failure leaves the workflow `Pending` and `Start()` returns the error.

### Registries

| Registry | Used by | Behavior |
|----------|---------|----------|
| `NewInMemoryRegistry()` | `perles daemon`; the TUI when `session-persistence` is off | Workflows exist only for the life of the process. `Archive` is a no-op |
| `NewDurableRegistry(project, sessionRepo)` | The TUI when `flags.session-persistence: true` | Workflow state is persisted to `~/.perles/perles.db`, keyed by project, and merged with in-memory runtime data |

With the `DurableRegistry`:

- **Project key**: The resolved application name (`orchestration.session_storage.application_name`, else the git `origin` repo name, else the working directory name). Changing it hides workflows persisted under the old name.
- **Cold resume**: A paused workflow loaded from SQLite has no runtime. Resuming it allocates resources again, reopens its session directory, and restores Fabric and process state before resuming the coordinator.
- **Archive**: Archived workflows are excluded from `List`.
- **Cross-process ownership**: Each workflow records the PID of the Perles process that owns it. When listing, workflows owned by a dead process are claimed by the current process. Workflows owned by another live process are marked `IsLocked`, and the dashboard refuses to start, pause, resume, rename, or archive them.

---

## Workflow States (Go API)

The states, the diagram and the user-visible triggers are described in
[Workflow States](https://zjrosen.github.io/perles/orchestration/daemon/#workflow-states) on the site.
This is how they map onto the `ControlPlane` methods:

| Transition | Method | Called by |
|------------|--------|-----------|
| Pending → Running | `Start()` | The New Workflow dialog, `s` on a pending workflow, `POST /api/v1/workflows/{id}/start` |
| Running → Paused | `Pause()` | `x`, `POST .../pause`, health auto-pause (`EnableAutoPause`), and `stopWorkflow` before it tears a running workflow down |
| Paused → Running | `Resume()` | `s` on a paused workflow, `POST .../resume`. Workers are resumed first, then the coordinator, which receives a system message explaining that the workflow was paused and resumed |
| Running → Completed | `Complete()` | The coordinator's `signal_workflow_complete` MCP tool (any status: `success`, `partial`, or `aborted`), through `handleLifecycleEvent` |
| → Failed | `Fail()` | Go API only (nothing in Perles calls it today), and health auto-fail (`EnableAutoFail`, off in the TUI and the daemon) |
| → Failed | `Supervisor.Shutdown` | `stopWorkflow`, from `Shutdown()` (not forced) |

`Completed` and `Failed` are terminal. `Fail()` and health auto-fail release the workflow's resources the
way a stop does (event forwarder, fabric, session, MCP HTTP server, processes, infrastructure and
context), close the session as failed, and persist `Failed`. Unlike a stop they are never refused for
uncommitted changes: the worktree is left in place with them, and the `workflow.failed` event's
`WorkflowFailedPayload.UncommittedWorktree` names it.

`Shutdown()` stops each running or paused workflow this process owns with `StopOptions{}` (not forced),
so a workflow whose worktree has uncommitted changes is refused with `ErrUncommittedChanges` and stays
`Paused` with its resources in place. The workflows it does tear down are marked `Failed` only in memory
(`Supervisor.Shutdown` transitions the instance but does not update the registry). With the
`DurableRegistry`, the paused state saved just before teardown is what gets persisted, so those workflows
come back as `Paused` and can be cold-resumed.

---

## Health Monitoring

The user-facing behavior (the Health column, the TUI and daemon policies) is described in
[Health Monitoring](https://zjrosen.github.io/perles/orchestration/daemon/#health-monitoring) on the site.

### How Health Is Tracked

The HealthMonitor subscribes to the control-plane event bus:

- Any forwarded `events.ProcessEvent` counts as a **heartbeat**. Only worker `ProcessOutput` events count as **progress**, which also resets the recovery count. Coordinator output does not count, since it could be a reply to a nudge.
- A workflow is tracked from its first process event and untracked when the coordinator signals completion or its state becomes terminal. Later events of a finished workflow (its coordinator stays available for chat) are ignored. Paused workflows stay tracked.
- Every check interval, the monitor marks a workflow unhealthy if it has had no events for longer than `HeartbeatTimeout`, and stuck if it has had no progress for longer than `ProgressTimeout`.
- If a `RecoveryExecutor` is configured, a stuck workflow goes through this escalation: nudge (up to `MaxNudges` times, if `EnableAutoNudge`), then replace the coordinator (if `EnableAutoReplace`), then pause (if `EnableAutoPause`), then fail (if `EnableAutoFail`, once `MaxRecoveries` is reached). Attempts are at least `RecoveryBackoff` apart. When no action is left, the workflow stays `Running` in a "limbo" state.
- A nudge sends the coordinator a `[SYSTEM] Automatic System Health Check` message asking it to check worker status and its Fabric inbox, and to call `notify_user` if it is blocked.

Current health is available from `ControlPlane.GetHealthStatus(id)` (`IsHealthy`, `RecoveryCount`, `LastHeartbeatAt`, `LastProgressAt`, `LastRecoveryAt`), from the `is_healthy`, `recovery_count`, `last_heartbeat_at`, and `last_progress_at` fields in the HTTP API, and in the dashboard's Health column. That column shows `❤️ <time since last event>`, `💀 <time>` once `HeartbeatTimeout` is exceeded, or `-` for workflows that are not running or not yet tracked.

### Health Policy

The policy is a Go `HealthPolicy` struct set in code. It cannot be set in `config.yaml`. To change it, edit `createControlPlane` in `internal/app/app.go` (TUI) or `createDaemonControlPlane` in `cmd/daemon.go`.

| Setting | TUI (`perles`) | `perles daemon` |
|---------|----------------|-----------------|
| `HeartbeatTimeout` | 2m | 2m |
| `ProgressTimeout` | 2m | 10m |
| `MaxRecoveries` | 3 | 3 |
| `RecoveryBackoff` | 2m | 30s |
| `EnableAutoNudge` / `MaxNudges` | on / 3 | off / 0 |
| `EnableAutoReplace`, `EnableAutoPause`, `EnableAutoFail` | off | off |
| `CheckInterval` | 10s (default) | 30s |
| `RecoveryExecutor` | configured | none |
| `OnHealthEvent` callbacks | write debug-level log lines | none (events are dropped) |

The TUI values are identical to `DefaultHealthPolicy()`. In practice:

- **TUI**: A workflow with no worker output for more than 2 minutes gets its coordinator nudged, up to 3 times at least 2 minutes apart. After that it stays `Running` and writes `health.still.stuck` to the debug log every 2 minutes. It is never replaced, paused, or failed automatically.
- **Daemon**: Health is only tracked (for the API fields). No recovery is ever performed, and `recovery_count` stays 0.

### Health Events

Health signals are **not** published on the `ControlPlaneEvent` stream (`Subscribe`, SSE). They are delivered as `HealthEvent` values to the `OnHealthEvent` callbacks on `HealthMonitorConfig` and `RecoveryExecutorConfig`:

| `HealthEventType` | Emitted by | Meaning |
|-------------------|------------|---------|
| `health.heartbeat.missed` | HealthMonitor | No events for longer than `HeartbeatTimeout`; sets `IsHealthy = false` |
| `health.stuck.suspected` | HealthMonitor | No progress for longer than `ProgressTimeout` while `RecoveryCount` is 0 |
| `health.still.stuck` | HealthMonitor | Stuck with no recovery action left (at most once per `RecoveryBackoff`) |
| `health.recovery.started` | RecoveryExecutor | A recovery action (`RecoveryAction` field: nudge, replace, pause, fail) is starting |
| `health.recovery.succeeded` | RecoveryExecutor | The action ran without error (not that the workflow recovered) |
| `health.recovery.failed` | RecoveryExecutor | The action failed, for example a nudge to a paused workflow |

The `EventHealthUnhealthy`, `EventHealthStuck`, `EventHealthRecovering`, and `EventHealthRecovered` event types are declared but never published.

---

## Event Types

Every event on the stream is a `ControlPlaneEvent`:

```go
type ControlPlaneEvent struct {
    Type      EventType
    Timestamp time.Time

    // Workflow context
    WorkflowID   WorkflowID
    TemplateID   string
    WorkflowName string
    State        WorkflowState

    // Optional correlation IDs
    ProcessID string
    TaskID    string

    // Event-specific payload (depends on Type)
    Payload any
}
```

Lifecycle events are published directly by the ControlPlane. All other events are forwarded from each workflow's V2 event bus and classified with `ClassifyEvent`. For forwarded process events, `Payload` is an `events.ProcessEvent`. The envelope's `ProcessID` and `TaskID` are only filled when the payload has `GetProcessID()`/`GetTaskID()` methods, which `events.ProcessEvent` does not, so read them from the payload. Delivery is non-blocking: each subscriber has a small buffer, and events are dropped for subscribers that fall behind.

### Lifecycle Events

| Event Type | Value | Published when |
|------------|-------|----------------|
| `EventWorkflowCreated` | `workflow.created` | `Create()` stores a new workflow |
| `EventWorkflowStarted` | `workflow.started` | `Start()` succeeds, after resources are allocated and the coordinator is spawned. `Timestamp` is the workflow's start time and `Payload` is nil. Not published on `Resume()` or when `Start()` fails |
| `EventWorkflowPaused` | `workflow.paused` | `Pause()` succeeds, or health auto-pause pauses the workflow |
| `EventWorkflowResumed` | `workflow.resumed` | `Resume()` succeeds |
| `EventWorkflowCompleted` | `workflow.completed` | The coordinator calls `signal_workflow_complete`. It can arrive more than once: once from `Complete()` (nil payload), plus the forwarded event (with an `events.ProcessEvent` payload) each time the tool is called |
| `EventWorkflowFailed` | `workflow.failed` | `Fail()` succeeds, or health auto-fail fails the workflow (neither is triggered in Perles today). `Payload` is a `WorkflowFailedPayload`, whose `UncommittedWorktree` names a worktree left in place with uncommitted changes. Shutdown teardown does not publish it |

`EventCoordinatorSpawned` is forwarded asynchronously and may arrive before or after `workflow.started`, so don't rely on their order.

### Process Events

| Event Type | Value | Source |
|------------|-------|--------|
| `EventCoordinatorSpawned` | `coordinator.spawned` | Coordinator process spawned |
| `EventCoordinatorReplaced` | `coordinator.replaced` | Coordinator process retired (replaced) |
| `EventCoordinatorOutput` | `coordinator.output` | Coordinator output, plus ready/working, status, token-usage, and queue changes, and coordinator (and observer) process errors |
| `EventCoordinatorIncoming` | `coordinator.incoming` | Message delivered to the coordinator |
| `EventWorkerSpawned` | `worker.spawned` | Worker spawned (increments `ActiveWorkers`) |
| `EventWorkerRetired` | `worker.retired` | Worker retired (decrements `ActiveWorkers`) |
| `EventWorkerOutput` | `worker.output` | Worker output, plus ready/working, status, token-usage, and queue changes |
| `EventWorkerIncoming` | `worker.incoming` | Message delivered to a worker |
| `EventObserverSpawned` | `observer.spawned` | Observer spawned |
| `EventObserverOutput` | `observer.output` | Observer output, state changes, and incoming messages |
| `EventTaskFailed` | `task.failed` | A worker process reported an error |
| `EventUserNotification` | `user.notification` | The coordinator called `notify_user` (sets the dashboard 🔔) |
| `EventFabricPosted` | `fabric.posted` | Fabric (inter-agent messaging) event; payload is a `fabric.Event` |
| `EventCommandLog` | `command.log` | One per processed V2 command; payload is a `processor.CommandLogEvent` (shown in the dashboard in debug mode) |
| `EventUnknown` | `unknown` | Any other forwarded payload |

`EventTaskAssigned` and `EventTaskCompleted` are declared but not currently emitted. For health events, see [Health Events](#health-events).

---

## Go API

These types are in `github.com/zjrosen/perles/internal/orchestration/controlplane`. Because the package is under `internal/`, it can only be imported from within the Perles module.

### ControlPlane Interface

```go
type ControlPlane interface {
    // Create creates a new workflow instance in Pending state.
    Create(ctx context.Context, spec WorkflowSpec) (WorkflowID, error)

    // Start allocates resources, spawns the coordinator, and transitions to Running.
    Start(ctx context.Context, id WorkflowID) error

    // Pause stops all processes and clears queues; infrastructure stays allocated.
    Pause(ctx context.Context, id WorkflowID) error

    // Resume resumes processes and sends the coordinator a resume message
    // (allocating resources first on cold resume).
    Resume(ctx context.Context, id WorkflowID) error

    // Complete marks a workflow as completed and persists the final state.
    Complete(ctx context.Context, id WorkflowID) error

    // Fail marks a workflow as failed, releases its resources as a stop does (but is
    // never refused for uncommitted changes), and persists the final state.
    Fail(ctx context.Context, id WorkflowID) error

    // Get retrieves a workflow by ID (ErrWorkflowNotFound if missing).
    Get(ctx context.Context, id WorkflowID) (*WorkflowInstance, error)

    // List returns workflows matching the query, newest first.
    List(ctx context.Context, q ListQuery) ([]*WorkflowInstance, error)

    // Registry returns the underlying workflow registry.
    Registry() Registry

    // Archive hides a workflow from List (DurableRegistry only; no-op in memory).
    Archive(ctx context.Context, id WorkflowID) error

    // Subscribe returns all control plane events. Call the returned func to unsubscribe.
    Subscribe(ctx context.Context) (<-chan ControlPlaneEvent, func())

    // SubscribeWorkflow returns events for a single workflow.
    SubscribeWorkflow(ctx context.Context, id WorkflowID) (<-chan ControlPlaneEvent, func())

    // SubscribeFiltered returns events matching the filter.
    SubscribeFiltered(ctx context.Context, filter EventFilter) (<-chan ControlPlaneEvent, func())

    // GetHealthStatus returns false if the workflow is not tracked by the HealthMonitor.
    GetHealthStatus(id WorkflowID) (HealthStatus, bool)

    // Shutdown stops the HealthMonitor, stops every running or paused workflow
    // owned by this process, and closes the event bus.
    Shutdown(ctx context.Context) error
}
```

`Start`, `Pause`, `Resume`, `Complete`, `Fail`, and `Get` return `ErrWorkflowNotFound` for unknown IDs. Supervisor state errors wrap `ErrInvalidState` (for example, pausing a workflow that is not running). `Shutdown` reports `ErrUncommittedChanges` for a workflow whose worktree has uncommitted changes and leaves that workflow's resources in place.

`NewControlPlane` requires a `Registry` and a `Supervisor`. If `EventBus` is nil, a new `CrossWorkflowEventBus` is created. `HealthMonitor` is optional and is stopped by `Shutdown`, but you must start it yourself.

```go
type ControlPlaneConfig struct {
    Registry      Registry
    Supervisor    Supervisor
    EventBus      *CrossWorkflowEventBus // optional
    HealthMonitor HealthMonitor          // optional
}
```

### WorkflowSpec

`Create` rejects a spec with an empty `TemplateID` (`template_id is required`) or `InitialPrompt` (`initial_prompt is required`). `TemplateID` is not checked against the template registry.

```go
type WorkflowSpec struct {
    TemplateID    string // Required: workflow template key (e.g. "cook")
    InitialPrompt string // Required: initial prompt for the coordinator
    Name          string // Display name; defaults to TemplateID
    WorkDir       string // Defaults to the process's current working directory
    Labels        map[string]string
    EpicID        string // Beads epic ID associated with the workflow (optional)

    WorktreeEnabled    bool         // With an empty WorktreeMode, true means WorktreeModeNew
    WorktreeMode       WorktreeMode // WorktreeModeNone (""), WorktreeModeNew ("new"), WorktreeModeExisting ("existing")
    WorktreePath       string       // Existing worktree path (WorktreeModeExisting only)
    WorktreeBaseBranch string       // Base branch for a new worktree
    WorktreeBranchName string       // Custom branch name; auto-generated if empty
}
```

The coordinator receives `InitialPrompt` as-is. The dashboard and the HTTP API build it from the template's system prompt plus an epic section that tells the coordinator to run `bd show <epic>` (`bd show <epic> --json` from the dashboard). A new worktree is only created if the Supervisor has a `GitExecutorFactory`.

### WorkflowInstance

```go
type WorkflowInstance struct {
    // Identity
    ID         WorkflowID // UUID
    TemplateID string
    Name       string

    // Configuration
    WorkDir       string
    InitialPrompt string
    EpicID        string

    // Worktree configuration (from WorkflowSpec)
    WorktreeEnabled    bool
    WorktreeMode       WorktreeMode
    WorktreeBaseBranch string
    WorktreeBranchName string

    // Worktree state (set by AllocateResources)
    WorktreePath   string
    WorktreeBranch string

    // Session directory (reopened on cold resume)
    SessionDir string

    // State: pending, running, paused, completed, failed
    State  WorkflowState
    Labels map[string]string

    // Timestamps
    CreatedAt   time.Time
    StartedAt   *time.Time
    PausedAt    time.Time  // zero if never paused
    CompletedAt *time.Time // set by Complete() and Fail()
    UpdatedAt   time.Time

    // Runtime (set when the workflow is started)
    Infrastructure *v2.Infrastructure
    Session        *session.Session
    HTTPServer     *http.Server
    FabricBroker   *fabric.Broker
    FabricLogger   *fabricpersist.EventLogger

    // Resource tracking
    MCPPort       int   // OS-assigned MCP server port
    TokensUsed    int64 // persisted, but not currently incremented by the control plane
    ActiveWorkers int   // updated from worker spawn/retire events

    // Health tracking (use GetHealthStatus for the monitor's view)
    LastHeartbeatAt time.Time // updated on every forwarded event
    LastProgressAt  time.Time

    // IsLocked is true when another running Perles process owns the workflow.
    IsLocked bool

    // Lifecycle context
    Ctx    context.Context
    Cancel context.CancelFunc
}
```

### ListQuery and EventFilter

```go
type ListQuery struct {
    States     []WorkflowState   // empty = all states
    Labels     map[string]string // must match all
    TemplateID string
    OwnerPID   *int              // honored by DurableRegistry only
    Limit      int               // 0 = no limit
    Offset     int
}

// All criteria are AND'd; an empty filter matches everything.
type EventFilter struct {
    Types        []EventType  // include only these types
    WorkflowIDs  []WorkflowID // include only these workflows
    ExcludeTypes []EventType  // applied after Types
}
```

### Registry Interface

```go
type Registry interface {
    Put(inst *WorkflowInstance) error
    Get(id WorkflowID) (*WorkflowInstance, bool)
    Update(id WorkflowID, fn func(*WorkflowInstance)) error
    List(q ListQuery) []*WorkflowInstance
    Remove(id WorkflowID) error
    Count() map[WorkflowState]int
    Archive(id WorkflowID) error
}
```

---

## Usage Examples

These examples are written for code inside the Perles module.

### Creating a Control Plane

This is a minimal version of `createDaemonControlPlane` in `cmd/daemon.go`. The daemon also sets `WorkflowRegistry`, `GitExecutorFactory` (required for new worktrees), `TaskExecutor`, `BeadsDir`, `SoundService`, and `Tracer`.

```go
import (
    "context"
    "fmt"

    "github.com/zjrosen/perles/internal/config"
    "github.com/zjrosen/perles/internal/orchestration/controlplane"
    "github.com/zjrosen/perles/internal/orchestration/session"

    // Register the AI client providers you use, as cmd/daemon.go does.
    _ "github.com/zjrosen/perles/internal/orchestration/client/providers/claude"
)

func newControlPlane(ctx context.Context, cfg config.Config) (controlplane.ControlPlane, error) {
    orch := cfg.Orchestration

    supervisor, err := controlplane.NewSupervisor(controlplane.SupervisorConfig{
        AgentProviders: orch.AgentProviders(),
        SessionFactory: session.NewFactory(session.FactoryConfig{
            BaseDir:         orch.SessionStorage.BaseDir,
            ApplicationName: orch.SessionStorage.ApplicationName,
        }),
        WorktreeTimeout: orch.Timeouts.WorktreeCreation,
    })
    if err != nil {
        return nil, fmt.Errorf("creating supervisor: %w", err)
    }

    registry := controlplane.NewInMemoryRegistry()
    eventBus := controlplane.NewCrossWorkflowEventBus()

    // Optional: nudge stuck coordinators, as the TUI does. Recovery's pause and fail run the
    // control plane's own, so it takes the same registry, supervisor and event bus.
    recovery, err := controlplane.NewRecoveryExecutor(controlplane.RecoveryExecutorConfig{
        Registry:   registry,
        Supervisor: supervisor,
        EventBus:   eventBus,
    })
    if err != nil {
        return nil, fmt.Errorf("creating recovery executor: %w", err)
    }

    healthMonitor := controlplane.NewHealthMonitor(controlplane.HealthMonitorConfig{
        Policy:           controlplane.DefaultHealthPolicy(),
        EventBus:         eventBus.Broker(),
        RecoveryExecutor: recovery,
        OnHealthEvent: func(e controlplane.HealthEvent) {
            fmt.Printf("%s %s: %s\n", e.Type, e.WorkflowID, e.Details)
        },
    })

    cp, err := controlplane.NewControlPlane(controlplane.ControlPlaneConfig{
        Registry:      registry,
        Supervisor:    supervisor,
        EventBus:      eventBus,
        HealthMonitor: healthMonitor,
    })
    if err != nil {
        return nil, fmt.Errorf("creating control plane: %w", err)
    }

    if err := healthMonitor.Start(ctx); err != nil {
        return nil, fmt.Errorf("starting health monitor: %w", err)
    }
    return cp, nil
}
```

### Creating and Starting a Workflow

```go
id, err := cp.Create(ctx, controlplane.WorkflowSpec{
    TemplateID:    "cook",
    Name:          "Cook perles-abc",
    InitialPrompt: "Work through the tasks in epic perles-abc. Run `bd show perles-abc` for details.",
    EpicID:        "perles-abc",
    Labels:        map[string]string{"epic": "perles-abc"},
})
if err != nil {
    return fmt.Errorf("creating workflow: %w", err)
}

if err := cp.Start(ctx, id); err != nil {
    // The workflow stays Pending and can be started again.
    return fmt.Errorf("starting workflow: %w", err)
}
```

### Subscribing to Events

```go
ch, unsubscribe := cp.Subscribe(ctx)
defer unsubscribe()

for event := range ch {
    switch event.Type {
    case controlplane.EventWorkflowStarted:
        fmt.Println("workflow started:", event.WorkflowID)
    case controlplane.EventCoordinatorOutput:
        if pe, ok := event.Payload.(events.ProcessEvent); ok && pe.Output != "" {
            fmt.Printf("[%s] %s\n", pe.ProcessID, pe.Output)
        }
    case controlplane.EventWorkflowCompleted:
        fmt.Println("workflow completed:", event.WorkflowID)
    }
}
```

`events` is `github.com/zjrosen/perles/internal/orchestration/events`. To watch one workflow without command logs:

```go
ch, unsubscribe := cp.SubscribeFiltered(ctx, controlplane.EventFilter{
    WorkflowIDs:  []controlplane.WorkflowID{id},
    ExcludeTypes: []controlplane.EventType{controlplane.EventCommandLog},
})
defer unsubscribe()
```

### Listing Workflows and Checking Health

```go
// List all running workflows
running, err := cp.List(ctx, controlplane.ListQuery{
    States: []controlplane.WorkflowState{controlplane.WorkflowRunning},
})
if err != nil {
    return err
}

// List workflows by label
byEpic, err := cp.List(ctx, controlplane.ListQuery{
    Labels: map[string]string{"epic": "perles-abc"},
})
if err != nil {
    return err
}
fmt.Println(len(byEpic), "workflows for perles-abc")

for _, wf := range running {
    if status, ok := cp.GetHealthStatus(wf.ID); ok {
        fmt.Printf("%s healthy=%v recoveries=%d last event %s ago\n",
            wf.Name, status.IsHealthy, status.RecoveryCount,
            time.Since(status.LastHeartbeatAt).Round(time.Second))
    }
}
```

### Pausing and Resuming

```go
if err := cp.Pause(ctx, id); err != nil {
    if errors.Is(err, controlplane.ErrInvalidState) {
        fmt.Println("workflow is not running")
    }
    return err
}

if err := cp.Resume(ctx, id); err != nil {
    return fmt.Errorf("resuming workflow: %w", err)
}
```

### Graceful Shutdown

```go
shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
defer cancel()

if err := cp.Shutdown(shutdownCtx); err != nil {
    fmt.Println("shutdown completed with errors:", err)
}
```
