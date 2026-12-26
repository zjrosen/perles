# Commands and Handlers Reference

This document describes all command types in the v2 orchestration system and their corresponding handlers.

Every handler below is registered by `NewInfrastructure` (`v2/infrastructure.go`), which dashboard and daemon workflows use. The Kanban/Search chat panel uses `SimpleInfrastructure`, which registers only `SpawnProcess`, `SendToProcess`, `DeliverProcessQueued` and `ProcessTurnComplete`; any other command submitted there fails with `ErrUnknownCommandType`.

## Command Architecture

```mermaid
classDiagram
    class Command {
        <<interface>>
        +ID() string
        +Type() CommandType
        +Validate() error
        +Priority() int
        +CreatedAt() time.Time
    }
    
    class BaseCommand {
        -id string
        -cmdType CommandType
        -priority int
        -createdAt time.Time
        -source CommandSource
        -traceID string
        -spanContext trace.SpanContext
    }
    
    class CommandResult {
        +Success bool
        +Events []any
        +FollowUp []Command
        +Error error
        +Data any
    }
    
    class CommandHandler {
        <<interface>>
        +Handle(ctx, cmd) CommandResult, error
    }
    
    Command <|.. BaseCommand
    CommandHandler ..> Command : handles
    CommandHandler ..> CommandResult : returns
```

## Command Sources

| Source | Description | Example |
|--------|-------------|---------|
| `mcp_tool` | From AI tool calls via MCP protocol | Coordinator calls `assign_task` |
| `internal` | System-generated commands | Queue drain after status change |
| `callback` | Process event-loop callbacks (any role) | `ProcessTurnComplete` after AI turn |
| `user` | Direct user input from TUI | Manual process control |

## Command Types by Category

### Process Lifecycle Commands

```mermaid
flowchart LR
    subgraph Lifecycle["Process Lifecycle"]
        Spawn["SpawnProcess"]
        Retire["RetireProcess"]
        StopProcess["StopProcess"]
        Replace["ReplaceProcess"]
        Pause["PauseProcess"]
        Resume["ResumeProcess"]
    end

    Spawn -->|creates| Process
    Retire -->|terminates| Process
    StopProcess -->|graceful→force| Process
    Replace -->|fresh context| Process
    Pause -->|suspends| Process
    Resume -->|continues| Process
```

| Command | Handler | Purpose |
|---------|---------|---------|
| `CmdSpawnProcess` | `SpawnProcessHandler` | Creates new coordinator, worker, or observer process |
| `CmdRetireProcess` | `RetireProcessHandler` | Gracefully terminates a process (terminal state). With `WithRetireTaskRepository`, retiring an implementer also releases its task's review |
| `CmdStopProcess` | `StopWorkerHandler` | Stops process with tiered graceful→force escalation (resumable) |
| `CmdReplaceProcess` | `ReplaceProcessHandler` | Replaces a process with fresh context: coordinator/observer use spawn-before-retire with a handoff/resume prompt; workers are retired and replaced by a new `worker-N` (always the generic agent type; the old worker's task and queued messages are not carried over: the old worker is reset to `Idle` with no task; if it was the implementer, its task entry is marked `TaskInterrupted` so the task can be reassigned, and if it was the reviewer, the entry's reviewer is cleared so a new review can be assigned; replacing an implementer mid-review also releases its review, see Releasing an implementer mid-review) |
| `CmdPauseProcess` | `PauseProcessHandler` | Pauses process (Ready/Working → Paused) |
| `CmdResumeProcess` | `ResumeProcessHandler` | Resumes paused or stopped process (triggers queue drain) |

### Message Delivery Commands

```mermaid
flowchart TB
    Send["SendToProcess"]
    Queue[("Process<br/>message queue")]
    Deliver["DeliverProcessQueued"]
    Proc["Process<br/>(any role)"]
    TurnComplete["ProcessTurnComplete"]

    Send -->|always enqueues| Queue
    Send -->|follow-up unless Working| Deliver
    Queue -->|dequeues one message| Deliver
    Deliver -->|"→ Working, resumes session"| Proc
    Proc -->|turn ends| TurnComplete
    TurnComplete -->|follow-up if queue not empty| Deliver
```

| Command | Handler | Purpose |
|---------|---------|---------|
| `CmdSendToProcess` | `SendToProcessHandler` | Queue message; deliver via follow-up unless the process is Working |
| `CmdDeliverProcessQueued` | `DeliverProcessQueuedHandler` | Dequeue and deliver message to process |
| `CmdProcessTurnComplete` | `ProcessTurnCompleteHandler` | Transition Working→Ready (or Failed), enforce worker tools, drain queue |

### Task Assignment Commands

```mermaid
flowchart LR
    subgraph Assignment["Task Workflow"]
        Assign["AssignTask"]
        Review["AssignReview"]
        Approve["ApproveCommit"]
        Feedback["AssignReviewFeedback"]
    end
    
    Assign -->|Idle→Implementing| Worker
    Review -->|Idle→Reviewing| Reviewer
    Approve -->|AwaitingReview→Committing| Worker
    Feedback -->|AddressingFeedback| Worker
```

Each of these sets the phase, queues a prompt as `SenderCoordinator`, and returns a `DeliverProcessQueued` follow-up.

| Command | Handler | Purpose |
|---------|---------|---------|
| `CmdAssignTask` | `AssignTaskHandler` | Assign BD task to idle worker |
| `CmdAssignReview` | `AssignReviewHandler` | Assign reviewer to completed task. Requires an `AwaitingReview` implementer (D19), and returns `ErrTaskAlreadyInReview` (`task is already being reviewed by worker-2`) while a live reviewer is still `Reviewing` the task |
| `CmdApproveCommit` | `ApproveCommitHandler` | Approve implementation for commit |
| `CmdAssignReviewFeedback` | `AssignReviewFeedbackHandler` | Send denial feedback to implementer. Requires a denied task and an implementer in `AddressingFeedback` (where the DENIED verdict puts it) or `AwaitingReview` |

### State Transition Commands

| Command | Handler | Purpose |
|---------|---------|---------|
| `CmdReportComplete` | `ReportCompleteHandler` | Implementer → `AwaitingReview`, task → in review, "Implementation complete" comment on the BD task. Accepted from `Implementing` or `AddressingFeedback` |
| `CmdReportVerdict` | `ReportVerdictHandler` | Reviewer → `Idle`, verdict comment on the BD task. APPROVED: task → approved. DENIED: task → denied, reviewer cleared, implementer → `AddressingFeedback` |

`ReportComplete` and `ReportVerdict` set the reporting worker to `Ready` as soon as the MCP tool is called, before its turn has actually ended. If messages are queued, they also return a `DeliverProcessQueued` follow-up.

### BD Integration Commands

| Command | Handler | Purpose |
|---------|---------|---------|
| `CmdMarkTaskComplete` | `MarkTaskCompleteHandler` | Close BD task, add "Task completed" comment, reset implementer/reviewer to Ready/Idle (skipped if retired, stopped, failed, or already on other work), delete assignment |
| `CmdMarkTaskFailed` | `MarkTaskFailedHandler` | Add a `Task failed: <reason>` comment to the BD task (status, process state and assignment unchanged) |

### Workflow & User Interaction Commands

| Command | Handler | Purpose |
|---------|---------|---------|
| `CmdGenerateAccountabilitySummary` | `GenerateAccountabilitySummaryHandler` | Queue the aggregation prompt to an existing worker (`WorkerID` and `SessionDir` required); delivered via follow-up unless the worker is Working |
| `CmdSignalWorkflowComplete` | `SignalWorkflowCompleteHandler` | Record workflow completion (`success`/`partial`/`aborted` + required summary) in session metadata, emit `ProcessWorkflowComplete` |
| `CmdNotifyUser` | `NotifyUserHandler` | Request user attention (`Message` required), request the `user_notification` sound (silent unless `sound.events.user_notification.override_sounds` is set), emit `ProcessUserNotification` |

These back the coordinator MCP tools `generate_accountability_summary`, `signal_workflow_complete` and `notify_user`. Repeated `signal_workflow_complete` calls keep the original completion timestamp and play the completion sound only once, but still emit the event.

## Handler Details

### SpawnProcessHandler

Creates a new AI process (coordinator, worker, or observer).

**Input:**
```go
type SpawnProcessCommand struct {
    *BaseCommand
    Role           repository.ProcessRole // RoleCoordinator, RoleWorker, or RoleObserver
    ProcessID      string                 // Optional custom ID (auto worker-N for workers)
    AgentType      roles.AgentType        // Optional specialization (default: generic), set via WithAgentType
    WorkflowConfig *roles.WorkflowConfig  // Optional workflow prompt customizations, set via WithWorkflowConfig
}
```

**Behavior:**
1. Enforces singleton coordinator/observer (`ErrCoordinatorExists` / `ErrObserverExists`); workers get the next `worker-N` ID unless `ProcessID` is provided (no worker count limit is enforced)
2. Saves a `Pending` process entity to ProcessRepository
3. Spawns via UnifiedProcessSpawner (role-specific prompts, MCP config) and registers in ProcessRegistry
4. Sets status to `Working` (first turn; becomes `Ready` when the turn completes)
5. Marks process newly spawned (first-turn enforcement exemption)
6. Emits `ProcessSpawned` event

If the spawn itself fails, the command returns the error and the `Pending` entity stays in the repository.

**Result Events:** `ProcessEvent{Type: ProcessSpawned}`

### StopWorkerHandler

Handles `CmdStopProcess`. Stops a process (coordinator, worker, or observer) with tiered termination escalation. Constructed with `NewStopWorkerHandler`; the `WithFabricUnsubscriber` option enables observer channel cleanup.

**Input:**
```go
type StopProcessCommand struct {
    *BaseCommand
    ProcessID string  // Process to stop (e.g., "coordinator", "worker-1")
    Force     bool    // Skip graceful shutdown, go straight to a process-tree SIGKILL
    Reason    string  // Optional reason for stopping
}
```

**Behavior:**
1. Looks up process in repository
2. If already stopped or retired, returns success (idempotent)
3. If worker is in `Committing` phase and `Force=false`, returns warning without terminating
4. Attempts graceful shutdown via `Cancel()` with a `GracefulStopTimeout` of 7s (`client.KillGracePeriod` + 2s; skipped when `Force=true`; if the process is not in the live registry, termination is skipped and it goes straight to steps 6-10). `Cancel()` stops the CLI's whole process tree: SIGTERM to its process group, then SIGKILL after the 5s grace period (on Windows its job object is terminated at once)
5. If the graceful timeout expires (or `Force=true`), kills the CLI's process tree with `proctree.KillPID`: SIGKILL to its process group (its job object is terminated on Windows). Only a tree that is still attached is killed; once the CLI has been waited for (an idle worker), its PID may belong to an unrelated process and nothing is signalled. After a graceful or forced stop, the live process's event loop is stopped
6. For observers, unsubscribes from all Fabric channels (best effort)
7. Cleans up task assignment (clears implementer/reviewer). A stopped implementer first releases its task's review, as every implementer release does (see Releasing an implementer mid-review below)
8. Drains any queued messages for the process
9. Clears the process `TaskID`, resets a worker's `Phase` to `Idle`, and updates status to `Stopped` (can be resumed later)
10. Emits `ProcessStatusChange` event (and `ProcessQueueChanged` if messages were drained)

**Releasing an implementer mid-review (perles-68x):**
Every path that releases an implementer (stop, retire, replace, context-exceeded, a turn timeout,
a failed startup turn) also releases the review of its task, through `releaseReview` in
`handler/phase.go`: the entry's `Reviewer` is cleared, the reviewer (if still on the task) is reset
to `Idle` with no task (its status is unchanged, so a reviewer mid-turn stays `Working`), a
`ProcessStatusChange` is emitted for it, and the coordinator gets a queued `SendToProcess` notice
naming the task, reviewer and implementer. The reviewer's later verdict is rejected
(`ErrNoTaskAssigned`). `mark_task_failed` already resets both workers.

Stop and retire release the review best effort: an error is logged and the stop or retire still
completes. `assign_task` is the backstop for those and for the paths that keep the task (a
generic failed turn leaves a `Failed` implementer holding it, which D20 overwrites): before it
overwrites an entry that still names a reviewer, it releases that review the same way, and returns
the reviewer's event and the coordinator notice with its own result.

**Phase-Aware Protection:**
Workers in the `Committing` phase are protected from accidental termination. Use `Force=true` to override.

**Resumable:**
Unlike `Retired`, stopped processes can be resumed via `ResumeProcess` command.

**Result Events:** `ProcessEvent{Type: ProcessStatusChange, Status: Stopped}`, optionally `ProcessEvent{Type: ProcessQueueChanged}`

### SendToProcessHandler

Implements the **queue-or-deliver pattern**.

```mermaid
flowchart TD
    Send["SendToProcess"]
    
    Send --> Check{Process Status?}
    Check -->|Not found / Retired| Error["ErrProcessNotFound / ErrProcessRetired"]
    Check -->|Ready, or Stopped/Failed with source user| QueueThenDeliver["Enqueue + FollowUp: Deliver"]
    Check -->|Any other status| Queue["Enqueue message"]
    
    Queue --> EmitQueueChanged["Emit QueueChanged"]
    QueueThenDeliver --> DeliverCmd["DeliverProcessQueued"]
```

**Logic** (`startsTurnOnSend`): every message is queued first; only a target that can take a turn now gets a delivery follow-up, so a system message never wakes a paused, stopped or failed process (perles-9g9):
- **Not found / Retired**: Return `ErrProcessNotFound` / `ErrProcessRetired`
- **Ready**: Queue message, return `DeliverProcessQueued` as follow-up with no event of its own (a successful delivery emits `ProcessWorking`, `ProcessIncoming` and `ProcessQueueChanged`)
- **Stopped / Failed, source `user`**: the same as Ready. A message the user sends restarts a stopped process (it keeps its session) or retries after a mid-session failure
- **Any other status or source** (Working, Paused, Pending, Retiring; Stopped/Failed from `internal` or `mcp_tool`): Queue message, emit `ProcessQueueChanged` and start no turn (logged at debug unless Working). The message waits for whatever readies the process next: the end of the current or first turn (`ProcessTurnComplete` drains the queue), `ResumeProcess` (Paused or Stopped → Ready, then drains), or a message from the user (Stopped, Failed). So fabric nudges, the uncommitted-changes and released-review notices and health-check nudges sent to a paused workflow are delivered after it resumes, and nothing is dropped

`DeliverProcessQueuedHandler` also leaves the queue untouched and starts no turn when the target is Working or Paused. It still delivers to a Stopped or Failed target, because the user's message above and a mid-session failed turn's own drain go through it. If delivery fails (for example, there is no session ID yet), the message goes back on the end of the queue and the status is set to `Ready`, whatever it was before.

The queued message's sender comes from the command source: `mcp_tool` → `coordinator`, `internal` → `system`, anything else → `user`.

### ProcessTurnCompleteHandler

Called when AI process completes a turn.

**Flow:**
1. If the process is already Retired → no-op success
2. **Context exhausted** (`ContextExceededError`):
   - Coordinator/observer → `Failed`, emit `ProcessAutoRefreshRequired`, return a `ReplaceProcess` follow-up (reason `context_exceeded_auto_refresh`)
   - Worker, after its first successful turn → `Failed`, reset to `Idle` with no task, its task released as on replace (implementer: `TaskInterrupted`; reviewer: reviewer cleared); queue an out-of-context notice (naming the task) to the coordinator and return a `DeliverProcessQueued` follow-up for the coordinator. On the startup turn the error takes the failed-turn path (step 4) instead
3. **[Workers only] Turn completion enforcement** (see below). When a reminder is sent, the process goes to `Ready` (metrics updated) with a `DeliverProcessQueued` follow-up, and the handler returns without emitting `ProcessReady`
4. **Failed turn** → `Failed` + `ProcessError` event. A failure on the first turn is terminal, and a worker that already holds a task (a replacement assigned during its first turn) is reset to `Idle` and its task released as on replace; a failure after an earlier successful turn still returns a `DeliverProcessQueued` follow-up if messages are queued. A worker whose turn hit a turn limit (`ErrTurnIdleTimeout`/`ErrTurnMaxDuration`) after an earlier successful turn is also reset to `Idle` and its task released as on replace, reported with a `ProcessStatusChange` (`Failed`, phase `Idle`) before the `ProcessError`
5. On the first successful turn, capture the session ref for resumption
6. → `Ready`, update token metrics, emit `ProcessReady`, and return a `DeliverProcessQueued` follow-up if the queue is not empty

#### Turn Completion Enforcement (Workers Only)

Workers must call one of the required MCP tools to properly complete their turn:
- `fabric_send` / `fabric_reply` / `fabric_ack` - Communicate via Fabric channels/threads
- `report_implementation_complete` - Report task completion
- `report_review_verdict` - Report review result
- `fabric_join` - Join Fabric and signal ready for task assignment (called once at boot)

**Enforcement Flow:**
```mermaid
flowchart TD
    TC["Turn complete"]
    TC --> Succeeded{Turn succeeded?}
    Succeeded -->|No| Failed["→ Failed<br/>(ProcessError event)"]
    Succeeded -->|Yes| Role{Worker?}
    Role -->|"No (coordinator / observer)"| Ready["→ Ready<br/>(ProcessReady event)"]
    Role -->|Yes| New{Newly spawned?}
    New -->|"Yes (exempt)"| Ready
    New -->|No| Called{Required tool called?}
    Called -->|Yes| Ready
    Called -->|No| Retry{Retry count < 2?}
    Retry -->|No| MaxExceeded["OnMaxRetriesExceeded<br/>(allow the turn)"]
    MaxExceeded --> Ready
    Retry -->|Yes| Remind["Retry count + 1, enqueue reminder<br/>→ Ready (no ProcessReady event)"]
    Remind --> Deliver["DeliverProcessQueued follow-up<br/>→ Working"]
    Deliver -.->|worker takes another turn| TC
```

**Sender Types:**
- `SenderUser` - Message from the TUI user (any `SendToProcess` whose source is not `mcp_tool` or `internal`)
- `SenderCoordinator` - Prompts the task-assignment and aggregation handlers queue on the coordinator's behalf (task, review, commit, feedback and aggregation prompts), plus any `SendToProcess` with source `mcp_tool`
- `SenderSystem` - System-generated message: enforcement reminders, worker out-of-context notices, and every `SourceInternal` send (Fabric new-message nudges, health-recovery nudges, workflow-resume context messages)

**Key Behavior:**
- Delivering a system message (`SenderSystem`) does not reset turn tracking: recorded tool calls, the retry count and the first-turn exemption carry over
- Delivering a normal message (`SenderUser`, `SenderCoordinator`) starts a fresh turn and clears all three
- Maximum 2 enforcement retries before allowing turn to complete. `OnMaxRetriesExceeded` logs nothing in production, because the tracker is built without a logger
- First turn after spawn is exempt (workers call `fabric_join`)

### AssignTaskHandler

Assigns a BD task to an idle worker.

**Preconditions:**
- Worker must be in Ready status
- Worker must be in Idle phase
- Worker must not already have a task (checked on the process and in the task repository)
- The BD issue must exist (checked with `ShowIssue`)
- The task's current assignment must not be active (D20). It is active when the entry is neither
  `interrupted` nor `completed` and its implementer exists, is not Retired, Failed or Stopped, and
  still holds this task ID. The handler then returns `ErrTaskAlreadyAssigned` wrapped with the
  implementer's ID (`task is already assigned to worker-3`). A missing, interrupted or stale entry
  (implementer stopped, retired, failed, gone, or holding another task) is overwritten. Replace,
  context-exceeded, a turn timeout, `mark_task_failed`, stop and retire all free the task for reassignment

**Actions:**
1. Validate worker state, that the BD issue exists and that the task is not actively assigned
2. Create TaskAssignment in repository (overwriting a released or stale entry; a review the old entry still names is released first, see Releasing an implementer mid-review)
3. Transition phase Idle → Implementing (status stays Ready until delivery)
4. Call `TaskExecutor.UpdateStatus(taskID, task.StatusInProgress)`
5. Queue task prompt to worker
6. Emit `ProcessStatusChange` event (with `Phase=implementing`)
7. Return `DeliverProcessQueued` follow-up

## Command Validation

Every command implements `Validate()` for pre-execution checks:

```go
func (c *AssignTaskCommand) Validate() error {
    if c.WorkerID == "" {
        return fmt.Errorf("worker_id is required")
    }
    if c.TaskID == "" {
        return fmt.Errorf("task_id is required")
    }
    if !validation.IsValidTaskID(c.TaskID) {
        return fmt.Errorf("invalid task_id format: %s", c.TaskID)
    }
    return nil
}
```

## Follow-Up Commands

Handlers can return additional commands in `CommandResult.FollowUp`:

```go
// Example: SendToProcessHandler returns a delivery follow-up
deliverCmd := command.NewDeliverProcessQueuedCommand(command.SourceInternal, sendCmd.ProcessID)
return SuccessWithFollowUp(result, deliverCmd), nil
```

Helpers in `v2/handler/handler.go` build results: `SuccessResult`, `SuccessWithEvents`, `SuccessWithFollowUp` and `SuccessWithEventsAndFollowUp`. Not every multi-step handler uses follow-ups: `ReplaceProcessHandler` retires and spawns inline and returns `SuccessWithEvents`.

Follow-ups are appended to the end of the processor queue (FIFO) with a non-blocking send; if the queue is full they are dropped.

## Error Handling

### Sentinel Errors

Sentinels live in `v2/types/errors.go`. To avoid import cycles, `ErrProcessNotFound`, `ErrTaskNotFound` and `ErrQueueFull` are defined in `v2/repository`, and a second, different `ErrQueueFull` in `v2/command`; `v2/handler/errors.go` and `v2/processor/errors.go` re-export subsets. The most common ones (a listing across packages, not one compilable block):

```go
var (
    // Process lifecycle
    ErrProcessNotFound   = errors.New("process not found") // repository
    ErrProcessRetired    = errors.New("process is retired")
    ErrCoordinatorExists = errors.New("coordinator already exists")
    ErrObserverExists    = errors.New("observer already exists")

    // Queue
    ErrQueueEmpty = errors.New("message queue is empty")
    ErrQueueFull  = errors.New("message queue is full") // repository: a process's message queue
    ErrQueueFull  = errors.New("command queue is full") // command: the processor's queue, or the processor isn't running

    // Process state and task workflow
    ErrInvalidPhaseTransition   = errors.New("invalid phase transition") // handler.ErrInvalidPhase
    ErrProcessNotReady          = errors.New("process is not ready")
    ErrProcessNotIdle           = errors.New("process is not in idle phase")
    ErrProcessAlreadyAssigned   = errors.New("process already has a task assigned")
    ErrTaskAlreadyAssigned      = errors.New("task is already assigned") // wrapped: "... to worker-3"
    ErrTaskAlreadyInReview      = errors.New("task is already being reviewed") // wrapped: "... by worker-2"
    ErrProcessNotAwaitingReview = errors.New("process is not awaiting review")
    ErrProcessNotImplementer    = errors.New("process is not the implementer of the task")
    ErrReviewerIsImplementer    = errors.New("reviewer cannot be the same as implementer")
    ErrTaskNotApproved          = errors.New("task has not been approved")

    // Processor
    ErrUnknownCommandType = errors.New("unknown command type")
)
```

`ErrMaxProcessesReached` is still defined but never returned, because no worker count limit is enforced.

### Error Flow

```mermaid
flowchart TD
    Handler["Handler.Handle()"]
    Handler -->|error| Wrap["Wrap in CommandResult"]
    Wrap --> Emit["Emit CommandErrorEvent"]
    Emit --> Return["Return to caller"]
    
    Handler -->|success| Result["CommandResult{Success: true}"]
    Result --> Events["Publish Events"]
    Events --> FollowUp["Enqueue FollowUps"]
```

`Validate()` failures and unregistered command types (`ErrUnknownCommandType`) take the same error path before any handler runs.
