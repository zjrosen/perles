# Process Lifecycle and State Management

This document describes the lifecycle of processes (coordinator, workers, and the optional observer) in the v2 orchestration system, including status transitions, worker phases, and event emission.

## Process Types

The v2 system manages three types of processes:

| Type | Count | Purpose |
|------|-------|---------|
| **Coordinator** | 1 (singleton, ID `coordinator`) | Orchestrates work, doesn't write code |
| **Worker** | 1-N (IDs `worker-1`, `worker-2`, ...) | Executes tasks, writes code, performs reviews |
| **Observer** | 0-1 (singleton, ID `observer`; enabled by `orchestration.observer_enabled`, default false) | Passive monitor that reads all Fabric channels and writes only to #observer |

All roles use the same `Process` struct with role-based differentiation (`RoleCoordinator`, `RoleWorker`, `RoleObserver`). The observer has its own MCP server, and spawning a second one fails with `ErrObserverExists`. Like the coordinator, it is replaced spawn-before-retire and is auto-refreshed when its context is exhausted.

## Process Status State Machine

**Turns, pause and stop:**

```mermaid
stateDiagram-v2
    [*] --> Pending : SpawnProcess (saved to repo)
    Pending --> Working : Live process spawned (first turn)
    Working --> Ready : Turn complete
    Ready --> Working : Message delivered
    Working --> Failed : Turn failed
    Failed --> Working : Queued message drained, or user message
    Ready --> Paused : PauseProcess
    Working --> Paused : PauseProcess
    Paused --> Ready : ResumeProcess
    Ready --> Stopped : StopProcess
    Working --> Stopped : StopProcess
    Failed --> Stopped : StopProcess
    Stopped --> Ready : ResumeProcess
    Stopped --> Working : User message
```

**Replacement and retirement:**

```mermaid
stateDiagram-v2
    state "Any status except Retired" as Any
    Any --> Retiring : ReplaceProcess (coordinator / observer)
    Retiring --> Retired : Replacement spawned
    Retiring --> Ready : Replacement spawn failed
    Any --> Retired : RetireProcess, or ReplaceProcess (worker)
    Retired --> [*]
```

The first diagram shows the common paths. Details it leaves out:

- **Stop** accepts any status except `Stopped`/`Retired`. A worker in the `Committing` phase also needs `Force`.
- **Message delivery** starts a turn only on a `Ready` process, or on a `Stopped`/`Failed` one when the user sends the message (perles-9g9). Every other message is queued, `Retired` targets excepted, and waits: a `Paused` process gets its queue after `ResumeProcess`, a `Stopped` one after `ResumeProcess` or the user's next message, and a `Failed` one with the user's next message. A system message (fabric nudge, uncommitted-changes or released-review notice, health nudge) therefore never wakes a paused, stopped or failed process.
- **Early Ready:** `ReportComplete`, `ReportVerdict` and `MarkTaskComplete` set workers to `Ready` without waiting for the current turn to end.
- **Replacements skip `Working`:** a new coordinator/observer is saved directly as `Ready`, and a replacement worker goes `Pending` → `Ready`, although its first turn is running.
- **Context exhaustion** in a coordinator or observer goes `Working` → `Failed`, then follows the replacement path automatically. A worker only takes the context-exhaustion path after its first successful turn; a context-exceeded error on its startup turn is a startup failure.
- With no spawner configured (tests), `SpawnProcess` saves `Ready` instead of `Working`.

### Status Definitions

| Status | Description | Terminal? |
|--------|-------------|-----------|
| `Pending` | Saved to the repository by `SpawnProcess`; live process not yet spawned | No |
| `Starting` | Defined, but never set by v2 handlers; only handled in UI rendering and adapter status mapping | No |
| `Ready` | Idle, waiting for input | No |
| `Working` | Actively processing an AI turn (including the first turn right after spawn) | No |
| `Paused` | Temporarily suspended by user; AI subprocess stopped | No |
| `Stopped` | Stopped via `Stop()` (queue drained, task cleared), can be resumed | No |
| `Retiring` | Coordinator/observer being replaced (spawn-before-retire); still live until the replacement spawns | No |
| `Retired` | Gracefully shut down | Yes |
| `Failed` | Turn failed. Startup (first-turn) failures and context-exhausted processes are effectively unrecoverable. Mid-session failures (`HasCompletedTurn=true`) still accept the user's messages: the next delivery moves the process to `Working`; system messages stay queued until then | Treated as terminal by `IsTerminal()` and Pause/Resume, but not by Send/Deliver/Stop |

On a mid-session failure the repository status is `Failed`, but the emitted `ProcessError` event carries status `Ready`, and a `DeliverProcessQueued` follow-up delivers any messages queued during the failed turn. The session continues, and the next clean turn returns the process to `Ready`. A context-exhausted coordinator or observer is auto-replaced; a context-exhausted worker stays `Failed`, its task is released (see [Releasing a task](#releasing-a-task)) and the coordinator is sent an out-of-context message.

## Worker Phase State Machine

Workers have an additional **phase** layer that tracks their task workflow state:

```mermaid
stateDiagram-v2
    [*] --> Idle : Worker spawned (phase unset)

    Idle --> Implementing : AssignTask
    Idle --> Reviewing : AssignReview

    Implementing --> AwaitingReview : ReportComplete

    AwaitingReview --> Committing : ApproveCommit
    AwaitingReview --> AddressingFeedback : DENIED verdict

    AddressingFeedback --> AwaitingReview : ReportComplete

    Reviewing --> Idle : ReportVerdict (reviewer)

    Committing --> Idle : MarkTaskComplete
```

- A new worker's `Phase` is nil until its first assignment; handlers treat nil as `Idle`.
- `MarkTaskComplete` resets the implementer and reviewer to `Idle` from whatever phase they are in, not only from `Committing`, unless they have moved on to another task.
- `StopProcess` resets the worker to `Idle` from any phase (`Committing` needs `Force`).
- Replacing a worker and a worker's context exhaustion also reset it to `Idle` from any phase and release its task (below).
- `ValidTransitions` below also allows `Implementing`, `AwaitingReview` and `AddressingFeedback` to go straight to `Idle` (cancel or error). No handler consults that table; each handler checks the current phase itself.

### Releasing a task

When a worker is replaced (`ReplaceProcess`), runs out of context or has a turn timed out (after its first successful turn; see [Turn Liveness](#turn-liveness)), it can no longer finish its task. These paths release it, and so does a worker's startup failure when the worker holds a task (a replacement worker is saved `Ready` while its first turn runs, so it can be assigned before that turn fails):

1. `forceIdle` resets the worker's phase to `Idle` (a nil phase stays nil) and clears its `TaskID`. The worker is then `Retired` (replace) or `Failed` (context exhausted, timed out, startup failure). A timeout's release is reported with a `ProcessStatusChange` (`Failed`, phase `Idle`) before its `ProcessError`, so the session records the worker idle with no task.
2. `releaseTask` updates the task's `TaskAssignment` according to the worker's role in it:
   - **Implementer:** the entry becomes `TaskInterrupted` (implementer and reviewer kept).
   - **Reviewer:** only the review is released. `Reviewer` is cleared and the entry stays `TaskInReview`; the implementer stays `AwaitingReview` with its `TaskID`, so `AssignReview` can give the review to a new reviewer (the same shape as `StopProcess`).
   - **Neither** (a stale `TaskID`): nothing changes. It is also a no-op when the worker held no task or the task has no entry.

An interrupted task can be given to another worker with `AssignTask`, which overwrites the entry with a new `TaskImplementing` assignment. The bd issue is not changed by a release; it stays `in_progress`. The retired event of a replaced worker and the coordinator's out-of-context message still name the released task.

Task assignment statuses (`repository.TaskStatus`): `implementing`, `in_review`, `approved`, `denied`, `committing`, `completed` and `interrupted`.

### Phase Definitions

| Phase | Description | Valid Transitions To |
|-------|-------------|---------------------|
| `Idle` | Ready for task assignment | Implementing, Reviewing |
| `Implementing` | Actively coding a task | AwaitingReview, Idle |
| `AwaitingReview` | Code complete, waiting for review | Committing, AddressingFeedback, Idle |
| `Reviewing` | Reviewing another worker's code | Idle |
| `AddressingFeedback` | Fixing review issues | AwaitingReview, Idle |
| `Committing` | Creating git commit | Idle |

### Phase Transition Validation

```go
var ValidTransitions = map[ProcessPhase][]ProcessPhase{
    Idle:               {Implementing, Reviewing},
    Implementing:       {AwaitingReview, Idle},
    AwaitingReview:     {Committing, AddressingFeedback, Idle},
    Reviewing:          {Idle},
    AddressingFeedback: {AwaitingReview, Idle},
    Committing:         {Idle},
}
```

## Process Struct

`repository.Process` is the persisted entity that handlers read and save (the source of truth for status and phase):

```go
type Process struct {
    ID               string              // "coordinator", "observer", "worker-1", etc.
    Role             ProcessRole         // RoleCoordinator, RoleWorker, or RoleObserver
    Status           ProcessStatus       // Current lifecycle status
    SessionID        string              // Claude/Amp session ID
    Metrics          *TokenMetrics       // Token usage and costs
    CreatedAt        time.Time
    LastActivityAt   time.Time
    HasCompletedTurn bool                // Distinguishes startup vs mid-session failures
    Phase            *ProcessPhase       // Worker-only: task phase
    TaskID           string              // Worker-only: current task
    RetiredAt        time.Time           // Zero if active
    AgentType        roles.AgentType     // Worker specialization: generic (""), implementer, reviewer, researcher
}
```

The live runtime object is `process.Process` (`v2/process/process.go`), which owns the AI subprocess, output buffer, and event loop. It is tracked in the [Process Registry](#process-registry).

## Event Types

The system emits events for all significant process state changes:

| Event | Meaning | Published by |
|-------|---------|--------------|
| `ProcessSpawned` | New process created | Spawn and replace handlers |
| `ProcessOutput` | AI generated text or a tool call | Event loop (also the stop handler's `Committing` warning) |
| `ProcessStatusChange` | Status or phase changed | Lifecycle, task assignment and state transition handlers |
| `ProcessTokenUsage` | Metrics update | Event loop |
| `ProcessIncoming` | Message delivered to the process | `DeliverProcessQueuedHandler` |
| `ProcessError` | Error occurred | Event loop (errors during the turn), then `ProcessTurnCompleteHandler` (failed turn), so one failure can publish two |
| `ProcessQueueChanged` | Message queue size changed | Send, deliver, stop and accountability summary handlers |
| `ProcessReady` | Turn finished, ready for input | `ProcessTurnCompleteHandler` |
| `ProcessWorking` | Started processing | `DeliverProcessQueuedHandler` |
| `ProcessWorkflowComplete` | Workflow signaled complete | `SignalWorkflowCompleteHandler` |
| `ProcessAutoRefreshRequired` | Coordinator/observer context exhausted, replacement follows | `ProcessTurnCompleteHandler` |
| `ProcessUserNotification` | Coordinator requests user attention | `NotifyUserHandler` |

### ProcessEvent Structure

```go
type ProcessEvent struct {
    Type       ProcessEventType    // Event type enum
    ProcessID  string              // Which process
    Role       ProcessRole         // Coordinator, Worker, or Observer
    Timestamp  time.Time           // Set by NewProcessEvent
    Output     string              // For output events
    Delta      bool                // Streaming chunk to merge with the previous output
    Status     ProcessStatus       // For status changes
    Phase      *ProcessPhase       // Worker phase (if applicable)
    TaskID     string              // Worker task (if applicable)
    Metrics    *TokenMetrics       // For token usage events
    Message    string              // For incoming events
    Sender     string              // For ProcessIncoming: "user", "coordinator", or "system"
    Error      error               // For error events
    RawJSON    []byte              // Raw API response
    QueueCount int                 // Pending queue messages
}
```

Events are built with `events.NewProcessEvent(type, processID, role)`, which sets `Timestamp`, followed by chained `WithX(...)` builders (`WithOutput`, `WithStatus`, `WithSender`, ...).

## Process Event Loop

Each process runs an event loop that handles AI process events:

```mermaid
sequenceDiagram
    participant AI as AI Process
    participant EL as Event Loop
    participant EB as EventBus
    participant CP as CommandProcessor
    participant TE as TurnEnforcer

    loop While the turn is running
        AI->>EL: Output event
        EL->>EL: Buffer output
        EL->>EB: Publish ProcessOutput
        AI->>EL: Token usage
        EL->>EL: Update metrics
        EL->>EB: Publish ProcessTokenUsage
    end

    AI->>EL: Events and errors channels close
    EL->>CP: Submit ProcessTurnComplete

    alt Turn failed
        CP->>CP: → Failed
        CP->>EB: Publish ProcessError
    else Worker, required tool missing, retries left
        CP->>TE: CheckTurnCompletion
        TE-->>CP: Missing tools
        CP->>CP: Enqueue reminder (SenderSystem)
        CP->>CP: Working → Ready, then DeliverProcessQueued
    else Compliant or exempt worker, coordinator, observer
        CP->>CP: Working → Ready
        CP->>EB: Publish ProcessReady
    end
```

Context exhaustion is a failed turn with its own handling; see [ProcessTurnCompleteHandler](./commands.md#processturncompletehandler). If the loop is cancelled (`Stop()`), it exits without submitting `ProcessTurnComplete`.

### Turn Liveness

A turn ends in one of three ways: the CLI exits (its channels close), it is cancelled (`Stop()`,
pause, stop or replace), or a turn limit is reached. So, unless both limits are `0`, no turn stays
Working forever, even with a hung CLI. The limits come from `process.TurnTimeouts` (`process.WithTurnTimeouts`, passed by
both spawners and by cold-resume restore):

| Limit | Config key | Default | Fails the turn with |
|-------|------------|---------|---------------------|
| Idle: no stdout line for this long | `orchestration.turn_idle_timeout` | `15m` | `ErrTurnIdleTimeout` |
| Max: the whole turn | `orchestration.turn_max_duration` | `0` (off) | `ErrTurnMaxDuration` |

`0` disables a limit. Every stdout line counts as activity, including empty and unparsed ones
(`client.BaseProcess.LastEventTime`); for a process without it, the events the loop receives do.
Both limits are per turn: measured from `Start`/`Resume`, and only while the event loop runs, so a
process that is Ready, Paused or Stopped between turns is never timed out.

On expiry the watchdog (`v2/process/turn_watchdog.go`, one timer re-armed only when it fires)
records the error, appends it to the output buffer and cancels the CLI, which stops its whole
process tree (SIGTERM, grace period, SIGKILL). The loop drains until the channels close and
submits `ProcessTurnComplete` with `Succeeded=false` and that error, which takes precedence over
any error the CLI reports while it is being stopped (a `ContextExceededError` is kept). A CLI
that exited on its own just as the watchdog fired (`StatusCompleted`; its `Cancel` was a no-op) is
not timed out: the turn keeps its own outcome. A timed-out turn also keeps the session ID the CLI
reported (no rollback), since the CLI ran and its session can be resumed. The handler then takes
its usual failed-turn path, and its `ProcessError` reads
`turn timed out: no output from the CLI for 15m0s (orchestration.turn_idle_timeout)`, not an exit
or crash. A timed-out worker (`process.IsTurnTimeout`) also has its task released, as below, in any
phase (`Implementing`, `AwaitingReview`, `AddressingFeedback` or `Committing`), the same as on
context exhaustion.

The watchdog is disarmed once the CLI's events channel closes (stdout reached EOF): the CLI is
exiting, and the turn ends when its errors channel closes after the exit. A clean exit that races
the timer is therefore never reported as timed out. (A CLI that closed stdout but never exits is
not covered by the limits; its process tree is still released when it does exit.)

### Event Loop Implementation

```go
func (p *Process) eventLoop() {
    defer close(p.eventDone)

    p.mu.Lock()
    proc := p.proc
    p.sessionIDAtTurnStart = p.sessionID // Restored if the AI process exits unsuccessfully
    p.mu.Unlock()
    if proc == nil {
        return
    }

    // Only while this turn's loop runs; see Turn Liveness
    watchdog := newTurnWatchdog(proc, p.turnTimeouts, time.Now())
    defer watchdog.stop()

    procEvents := proc.Events()
    procErrors := proc.Errors()

    // Wait for BOTH channels to close so every error is processed
    var eventsClosed, errorsClosed bool
    for !eventsClosed || !errorsClosed {
        select {
        case <-p.ctx.Done():
            return

        case now := <-watchdog.C(): // nil channel when both turn limits are off
            if err := watchdog.fire(now); err != nil {
                p.timeOutTurn(proc, err) // records err, cancels the CLI; the loop keeps draining
            }

        case event, ok := <-procEvents:
            if !ok {
                eventsClosed = true
                procEvents = nil // Nil channel blocks; prevents busy loop
                continue
            }
            watchdog.observe(time.Now())
            p.handleOutputEvent(&event)

        case err, ok := <-procErrors:
            if !ok {
                errorsClosed = true
                procErrors = nil
                continue
            }
            p.handleError(err)
        }
    }

    p.handleProcessComplete() // Submits ProcessTurnCompleteCommand
}
```

## Turn Completion Enforcement

Workers are required to call specific MCP tools to properly complete their turn. This ensures workers always communicate their state back to the coordinator.

### Required Tools

| Tool | Purpose |
|------|---------|
| `fabric_send` | Post a message to a Fabric channel |
| `fabric_reply` | Reply in a Fabric thread |
| `fabric_ack` | Acknowledge a Fabric message |
| `fabric_join` | Join Fabric and signal ready (called on the first turn after spawn) |
| `report_implementation_complete` | Report task implementation done |
| `report_review_verdict` | Report code review result |

Calling any one of these satisfies the turn (`handler.RequiredTools`). Only workers are enforced; the coordinator and observer are not. See [Fabric Messaging Integration](./message-flow.md#fabric-messaging-integration) for the Fabric tools.

### Enforcement Mechanism

The `TurnCompletionEnforcer` (implemented by `TurnCompletionTracker`) tracks tool calls during each turn:

```go
type TurnCompletionEnforcer interface {
    RecordToolCall(processID, toolName string)                                  // Called from worker MCP handlers
    ResetTurn(processID string)                                                 // Clear state for new turn
    MarkAsNewlySpawned(processID string)                                        // Called by SpawnProcessHandler
    CheckTurnCompletion(processID string, role repository.ProcessRole) []string // Returns missing tools
    IsNewlySpawned(processID string) bool                                       // First turn after spawn is exempt
    ShouldRetry(processID string) bool                                          // Check retry limit
    IncrementRetry(processID string)                                            // Increment retry count
    GetReminderMessage(processID string, missingTools []string) string          // Build reminder prompt
    OnMaxRetriesExceeded(processID string, missingTools []string)               // Hook; logs only if a logger is set
    CleanupProcess(processID string)                                            // Called by RetireProcessHandler
}
```

### Enforcement Flow

1. **Turn completes** without required tool call
2. **Check exemptions**: Failed turns and newly spawned workers (`IsNewlySpawned`) are exempt. Only `SpawnProcess` marks a worker as newly spawned; a replacement worker's first turn is enforced, which its startup `fabric_join` call normally satisfies
3. **Retry check**: If retries < 2, enqueue the `GetReminderMessage` reminder as `SenderSystem` and set the worker `Ready`
4. **Delivery**: Reminder delivered via `DeliverProcessQueuedHandler`
5. **Preserve state**: Delivering a `SenderSystem` message doesn't reset turn tracking (recorded tool calls, retry count, first-turn exemption)
6. **Max exceeded**: After 2 retries, `OnMaxRetriesExceeded` is called and the turn completes normally. It logs a warning only when the tracker was built with `WithLogger`; the production tracker (`NewTurnCompletionTracker()`) has no logger, so nothing is logged

### Sender Types

| Type | Description | Resets Turn? |
|------|-------------|--------------|
| `SenderUser` | Message from TUI user | Yes |
| `SenderCoordinator` | Prompts queued on the coordinator's behalf (task, review, commit, feedback, aggregation) | Yes |
| `SenderSystem` | System-generated: enforcement reminders, worker out-of-context notices, and every `SourceInternal` send (Fabric nudges, health-recovery nudges) | No |

## Output Buffer

Each process maintains a ring buffer for recent output:

```go
type OutputBuffer struct {
    lines    []string  // Fixed-size array (default 100)
    capacity int
    start    int       // Index of oldest line
    count    int       // Lines stored
}
```

**Methods:**
- `Append(line)` - Add line, evict oldest if full
- `Lines()` - All lines chronologically (copy)
- `Last(n)` - Last n lines
- `Clear()` - Empty buffer

## Process Registry

The `ProcessRegistry` tracks live `Process` instances for runtime operations:

```mermaid
flowchart TB
    H["Command Handlers"]

    subgraph Persistence["Recorded State"]
        PR["ProcessRepository<br/>status, phase, task<br/>(source of truth)"]
    end

    subgraph Runtime["Live Processes"]
        REG["ProcessRegistry<br/>Process objects by ID"]
        P1["Process 1<br/>(event loop)"]
        PN["Process N<br/>(event loop)"]
    end

    CP["CommandProcessor"]

    H -->|read / save| PR
    H -->|register, get, stop, resume| REG
    REG --> P1
    REG --> PN
    P1 -->|ProcessTurnComplete| CP
    PN -->|ProcessTurnComplete| CP
    CP --> H
```

The two stores never talk to each other. Handlers keep them consistent by updating both.

**Registry Methods:**
```go
Register(p *Process)                                               // Add/replace process
Unregister(id string) bool                                         // Remove process; true if removed
Get(id string) *Process                                            // Get by ID
GetCoordinator() *Process                                          // Get coordinator
Workers() []*Process                                               // All workers (copy)
ActiveCount() int                                                  // Non-retired workers
All() []*Process                                                   // All processes (copy)
IDs() []string                                                     // All registered process IDs
StopAll()                                                          // Stop every registered process (shutdown)
ResumeProcess(processID string, proc client.HeadlessProcess) error // Resume with new AI process
```

## Token Metrics

Each process tracks token usage across turns:

```go
type TokenMetrics struct { // internal/orchestration/metrics
    TokensUsed        int       // Cumulative context tokens (input + cache_read + cache_create)
    TotalTokens       int       // Context window size
    OutputTokens      int       // Tokens generated this turn
    TurnCostUSD       float64   // This turn's cost
    TotalCostUSD      float64   // Published as the turn cost; the session accumulates its own total
    CumulativeCostUSD float64   // Running total across turns
    LastUpdatedAt     time.Time
}
// Helpers: ContextUsage(), FormatContextDisplay(), FormatCostDisplay()
```

### Cumulative Cost Tracking

```go
func (p *Process) setMetrics(m *TokenMetrics) {
    p.cumulativeCostUSD += m.TurnCostUSD
    m.CumulativeCostUSD = p.cumulativeCostUSD
    m.TotalCostUSD = m.TurnCostUSD // Publish turn cost; session accumulates its own total
    p.metrics = m
}
```

`TotalCostUSD` deliberately carries the turn cost, not the cumulative cost, so the session doesn't count costs twice; only `CumulativeCostUSD` holds the running total. Cost-only result events (`Usage == nil`, `TotalCostUSD > 0`) take a separate path: `addTurnCost` adds to the cumulative total and `publishCostEvent` emits a cost-only `ProcessTokenUsage` event.

## Complete Task Workflow Example

```mermaid
sequenceDiagram
    participant Coord as Coordinator
    participant CP as CommandProcessor
    participant W1 as Worker 1
    participant W2 as Worker 2 (Reviewer)
    
    Note over W1: Phase: Idle
    
    Coord->>CP: AssignTask(W1, task-123)
    CP->>W1: Transition to Implementing
    Note over W1: Phase: Implementing
    
    W1->>CP: ReportComplete
    CP->>W1: Transition to AwaitingReview
    Note over W1: Phase: AwaitingReview
    
    Coord->>CP: AssignReview(W2, task-123)
    CP->>W2: Transition to Reviewing
    Note over W2: Phase: Reviewing
    
    W2->>CP: ReportVerdict(APPROVED)
    CP->>W2: Transition to Idle
    Note over W2: Phase: Idle
    
    Coord->>CP: ApproveCommit(W1, task-123)
    CP->>W1: Transition to Committing (commit prompt queued)
    Note over W1: Phase: Committing
    
    W1-->>Coord: (Fabric) commit done
    Coord->>CP: MarkTaskComplete(task-123)
    CP->>W1: Reset to Idle (Ready, TaskID cleared)
    Note over W1: Phase: Idle
```

## Concurrency Patterns

### 1. Mutex Protection
All mutable process state protected by `sync.RWMutex`.

### 2. Context-Based Cancellation
```go
ctx, cancel := context.WithCancel(context.Background())
// In event loop:
case <-p.ctx.Done():
    return  // Clean exit
```

### 3. Done Channel Synchronization
```go
eventDone := make(chan struct{})
// In goroutine:
defer close(p.eventDone)
// To wait:
<-p.eventDone
```

### 4. Copy-on-Read
Registry returns slice copies to prevent data races:
```go
func (r *ProcessRegistry) All() []*Process {
    r.mu.RLock()
    defer r.mu.RUnlock()
    result := make([]*Process, 0, len(r.processes))
    for _, p := range r.processes {
        result = append(result, p)
    }
    return result
}
```
