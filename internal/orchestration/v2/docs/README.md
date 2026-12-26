# V2 Orchestration Architecture

The v2 orchestration package provides a **command-driven, FIFO-processed** multi-agent coordination system for AI-assisted development workflows. It manages a coordinator process and multiple worker processes that collaborate on software development tasks.

## Architecture Overview

```mermaid
flowchart TB
    TUI["TUI"]

    subgraph Processes["AI Processes (live objects in ProcessRegistry)"]
        AI["Coordinator, Workers 1-N,<br/>optional Observer"]
    end

    MCP["MCP Servers<br/>(tool calls)"]
    V2A["V2Adapter<br/>MCP → Commands"]
    FS["FabricService<br/>Channels & Threads"]

    subgraph Core["Core Processing"]
        CP["CommandProcessor<br/>FIFO Queue"]
        HR["20 Handlers"]
    end

    subgraph State["State Layer (in-memory)"]
        Repos["ProcessRepository<br/>TaskRepository<br/>QueueRepository"]
    end

    EB["EventBus<br/>pubsub.Broker"]

    AI -->|tool calls| MCP
    MCP -->|orchestration tools| V2A
    MCP -->|fabric_* tools| FS
    V2A -->|commands| CP
    V2A -.->|query_worker_state, read-only| Repos
    TUI -->|commands| CP
    FS -->|nudges, via fabric.Broker| CP
    CP --> HR
    HR -->|read / write| Repos
    HR -->|spawn, resume, stop| AI
    AI -->|ProcessTurnComplete| CP
    AI -->|output, token usage| EB
    HR -->|result events| EB
    EB --> TUI
```

The loop at the heart of the system: handlers spawn or resume an AI process, the process calls MCP tools while it works, and when its turn ends it submits `ProcessTurnComplete`, which may deliver the next queued message. The full version, including middleware and Fabric fan-out, is in [Message Flow](./message-flow.md#high-level-flow).

## Core Design Principles

### 1. Single-Threaded FIFO Processing
All state mutations flow through a single-threaded command processor, eliminating race conditions and ensuring deterministic execution order.

### 2. Command-Driven Architecture
Every action is represented as an explicit command with:
- Unique ID for tracing
- Command type for routing
- Validation before execution
- Source tracking (MCP, internal, callback, user)

### 3. Event-Driven Updates
Handlers and process event loops publish events to subscribers (TUI, session logger, control plane) via pub/sub, enabling real-time UI updates without tight coupling. Events are notifications only: the repositories hold the state, and nothing is rebuilt by replaying events.

### 4. Read/Write Separation (CQRS)
- **Writes**: Go through CommandProcessor for ordering guarantees
- **Reads**: Bypass processor for low-latency direct repository access

## Package Structure

```
v2/
├── infrastructure.go         # NewInfrastructure: full stack for dashboard/daemon workflows
├── simple_infrastructure.go  # NewSimpleInfrastructure: single-process stack for the chat panel
├── adapter/                  # MCP protocol adapter (JSON → Commands)
├── command/                  # Command types and base definitions
├── handler/                  # Command handlers with business logic
├── integration/              # Message delivery to live processes via session resume (ProcessSessionDeliverer)
├── process/                  # AI process management and event loops
├── processor/                # FIFO command processor with middleware
├── prompt/                   # Prompt generation (roles/ = prompts per agent type)
├── repository/               # In-memory state repositories
├── runtime/                  # runtime.Build: started infrastructure + Fabric chain + MCP servers and mux (used by the Supervisor)
├── types/                    # Shared types and error definitions
└── docs/                     # This documentation
```

## Key Components

| Component | Purpose |
|-----------|---------|
| **V2Adapter** | Converts MCP tool calls to typed commands |
| **CommandProcessor** | FIFO queue with handler dispatch |
| **Handlers** | 20 handlers for lifecycle, messaging, tasks, state. `NewInfrastructure` registers them through `handler.HandlerDeps`: `RegisterCoreHandlers` (spawn, send, deliver queued, turn complete) and `RegisterOrchestrationHandlers` (the other 16); the chat panel registers only the core 4 |
| **Repositories** | In-memory stores for processes, tasks, and per-process message queues |
| **EventBus** | Pub/sub broker for async TUI notification |
| **Process** | Unified struct managing AI event loops |
| **TurnCompletionEnforcer** | Ensures workers call required MCP tools each turn |

## Documentation

- [Commands and Handlers](./commands.md) - Complete command reference
- [Process Lifecycle](./process-lifecycle.md) - States, phases, and transitions
- [Message Flow](./message-flow.md) - End-to-end request processing

## Control Plane Integration

The v2 orchestration package integrates with the **Control Plane** (`internal/orchestration/controlplane/`) to support multi-workflow orchestration. The Control Plane provides:

### Architecture

```mermaid
flowchart TB
    subgraph UI["TUI Layer"]
        Dashboard["Dashboard Mode<br/>Multi-Workflow View"]
    end

    subgraph CP["Control Plane"]
        CtrlPlane["ControlPlane<br/>Main API"]
        Registry["Registry<br/>Workflow Storage"]
        Supervisor["Supervisor<br/>Lifecycle Mgmt"]
        Monitor["HealthMonitor<br/>Health Tracking"]
        EventBus["CrossWorkflowEventBus<br/>Event Aggregation"]
    end

    subgraph W1["Workflow 1"]
        V2_1["V2 Infrastructure"]
        Procs1["Coordinator + Workers"]
    end

    subgraph W2["Workflow 2"]
        V2_2["V2 Infrastructure"]
        Procs2["Coordinator + Workers"]
    end

    Dashboard -->|create, start, pause, ...| CtrlPlane
    CtrlPlane --> Registry
    CtrlPlane --> Supervisor

    Supervisor --> V2_1
    Supervisor --> V2_2
    V2_1 --> Procs1
    V2_2 --> Procs2

    V2_1 -.->|events| EventBus
    V2_2 -.->|events| EventBus
    EventBus -.-> Dashboard
    EventBus -.-> Monitor
    Monitor -.->|recovery nudges| V2_1
    Monitor -.->|recovery nudges| V2_2
```

Solid arrows are calls, dotted arrows are events and the nudges they trigger.

### Component Responsibilities

| Component | Package | Purpose |
|-----------|---------|---------|
| **ControlPlane** | `controlplane/` | Unified API for multi-workflow lifecycle management |
| **Registry** | `controlplane/` | Workflow instance storage/querying: `DurableRegistry` (SQLite, `~/.perles/perles.db`) when `flags.session-persistence` is enabled, otherwise in-memory (always in-memory in `perles daemon`) |
| **Supervisor** | `controlplane/` | Allocates resources (worktree, MCP listener, session, cold-resume restore), spawns the coordinator, pauses/resumes and shuts down workflows |
| **Runtime** | `v2/runtime/` | `runtime.Build`: creates and starts a workflow's V2 infrastructure, wires the Fabric chain (fabric.jsonl logger → @mention broker → EventBus forwarder), and builds the coordinator, worker and observer MCP servers and the mux serving `/mcp`, `/worker/<id>` and `/observer` |
| **HealthMonitor** | `controlplane/` | Detects missed heartbeats and stuck workflows; triggers recovery actions (coordinator nudges) when a `RecoveryExecutor` is configured, which the TUI does and `perles daemon` does not |
| **CrossWorkflowEventBus** | `controlplane/` | Aggregates events from all workflows for unified subscription |
| **V2 Infrastructure** | `v2/` | Per-workflow command processor, handlers, and repositories (`v2.NewInfrastructure`) |

The Kanban/Search chat panel does not go through the Control Plane. It creates its own `v2.NewSimpleInfrastructure`, a single-process stack that registers only 4 handlers (spawn, send, deliver queued, turn complete) and has no MCP server or tasks.

### Workflow Lifecycle Flow

Workflow states are `Pending`, `Running`, `Paused`, `Completed`, and `Failed`. All lifecycle methods take a `context.Context`.

1. **Create**: `ControlPlane.Create(ctx, spec)` → Workflow in `Pending` state, stored in Registry
2. **Start**: `ControlPlane.Start(ctx, id)` → Supervisor allocates resources (worktree, listener, session, then `runtime.Build` for the V2 infrastructure, Fabric chain and MCP servers) and spawns the coordinator → `Running`
3. **Execute**: V2 command processor handles MCP tool calls, coordinator delegates to workers
4. **Monitor**: HealthMonitor tracks heartbeats and progress, detects stuck workflows
5. **Pause/Resume**: `ControlPlane.Pause(ctx, id)` clears message queues and pauses all processes while keeping the infrastructure allocated → `Paused`. `ControlPlane.Resume(ctx, id)` resumes workers, then the coordinator, and sends the coordinator a resume message → `Running`. A paused workflow loaded from SQLite after a restart has its resources allocated again first (cold resume).
6. **Complete/Fail**: `ControlPlane.Complete(ctx, id)` / `ControlPlane.Fail(ctx, id)` (`Complete` is normally triggered by the coordinator's `signal_workflow_complete` tool) → terminal `Completed` / `Failed` state, persisted to the Registry
7. **Shutdown**: `ControlPlane.Shutdown(ctx)` → Stops the HealthMonitor, then shuts down every running or paused workflow owned by this process (running ones are paused first so their state is persisted for cold resume), releases their resources, and closes the event bus. A workflow whose worktree has uncommitted changes is not shut down; its error is included in the aggregated error `Shutdown` returns

## Quick Start

### Initialization Flow

```go
// 1. Create repositories
processRepo := repository.NewMemoryProcessRepository()
taskRepo := repository.NewMemoryTaskRepository()
queueRepo := repository.NewMemoryQueueRepository(1000)

// 2. Create event bus
eventBus := pubsub.NewBroker[any]()

// 3. Create processor with dependencies
proc := processor.NewCommandProcessor(
    processor.WithEventBus(eventBus),
    processor.WithTaskRepository(taskRepo),
    processor.WithQueueRepository(queueRepo),
)

// 4. Register handlers
proc.RegisterHandler(command.CmdSpawnProcess, handler.NewSpawnProcessHandler(...))
// ... register remaining handlers

// 5. Create adapter
v2Adapter := adapter.NewV2Adapter(proc,
    adapter.WithProcessRepository(processRepo),
    adapter.WithTaskRepository(taskRepo),
)

// 6. Start processor and wait until it accepts commands
// (Submit/SubmitAndWait return command.ErrQueueFull until Run has started)
go proc.Run(ctx)
if err := proc.WaitForReady(ctx); err != nil {
    return err
}
```

In production, don't wire this by hand. `infra, err := v2.NewInfrastructure(cfg)` creates all repositories, middleware, handlers, and the adapter, and `infra.Start(ctx)` runs the processor, waits for it to be ready, and initializes the Fabric session. The components are exposed as `infra.Core` (`Processor`, `Adapter`, `EventBus`, ...) and `infra.Repositories`; `infra.Shutdown()` stops all processes and drains the processor.

### Submitting Commands

```go
// Fire-and-forget
err := proc.Submit(command.NewSpawnProcessCommand(command.SourceUser, repository.RoleWorker))

// Synchronous with result
result, err := proc.SubmitAndWait(ctx, cmd)
if err != nil {
    return err // Never ran to completion here: queue full, ctx done, or shutdown
}
if !result.Success {
    return result.Error // Validation, routing, or handler error
}
```

Check both: `err` only covers submission and waiting. Validation and handler failures come back in `result.Error` with a nil `err`.

### Subscribing to Events

```go
eventCh := eventBus.Subscribe(ctx)
for evt := range eventCh {
    if processEvt, ok := evt.Payload.(events.ProcessEvent); ok {
        // Handle process event
    }
}
```
