# Daemon and HTTP API

!!! warning "The API has no authentication"
    The HTTP API and the web session viewer accept every request, with no authentication or access
    control. The server binds to `localhost`, so only processes on your machine can reach it. Do not put
    it behind a reverse proxy, forward its port, or expose it on a network: anyone who can reach it can
    start AI workflows that run with full permissions in your project.

!!! note "Dashboard keys moved"
    Dashboard keys moved to [Usage › Dashboard](../usage/dashboard.md).

The control plane runs the dashboard's workflows, several at once if you like, each with its own
coordinator, workers, MCP server and session. It tracks their state and health, and serves an HTTP API
for them. This page covers what you can see and control from outside: the workflow states, the settings
that affect them, health monitoring, the HTTP API and troubleshooting.

## Overview

The control plane runs in two places:

- **TUI (`perles`)**: The control plane and its API server start the first time you open the dashboard.
  Leaving the dashboard does not stop workflows. They are shut down when Perles exits (10-second
  timeout).
- **`perles daemon`**: A headless control plane with no TUI. It serves the HTTP API and the web session
  viewer, keeps workflows in memory only, and shuts them down on `SIGINT` (`ctrl+c`), `SIGTERM` or
  `SIGHUP` (30-second timeout). It also stops the agent processes its workflows started, and a second
  signal during the shutdown exits at once.

The Kanban/Search chat panel does not use the control plane.

Each workflow gets, when it starts:

1. A **git worktree**, if you asked for one: a new worktree on a new branch (a custom name, or
   `perles-workflow-<first 8 characters of the workflow ID>`) from the chosen base branch, or an
   existing worktree directory. The workflow then works in that directory.
2. An **MCP server** on `127.0.0.1`, on a port the operating system picks. There is no port range to
   configure.
3. A **session** directory at
   `{session_storage.base_dir}/{application_name}/{YYYY-MM-DD}/{workflow-id}/`, holding its logs and
   messages.
4. Its **coordinator**, then the observer if `orchestration.observer_enabled` is set.

If any step fails, the workflow stays `Pending` and the dashboard shows the error. When one of the
first three steps fails, Perles releases what it already set up, including a worktree it created; your
own worktrees are never removed.

### Persistence

By default, workflows exist only for the life of the process. With `flags.session-persistence: true`, the
TUI stores them in `~/.perles/perles.db`, so they survive a restart:

- Workflows are stored under the resolved application name (`orchestration.session_storage.application_name`,
  else the git `origin` repository name, else the working directory name). Changing it hides workflows
  stored under the old name.
- A paused workflow from an earlier run can be resumed (`s`). Perles sets up its resources again,
  reopens its session directory and restores its messages and processes before resuming the
  coordinator.
- `a` archives a workflow, which hides it from the list.
- Each workflow records the Perles process that owns it. Workflows owned by a process that has exited
  are taken over by the current one. Workflows owned by another running Perles are shown as locked, and
  the dashboard refuses to start, pause, resume, rename or archive them.

`perles daemon` ignores `session-persistence` and always keeps workflows in memory.

---

## Workflow States

| State | Description |
|-------|-------------|
| `Pending` | Created but not yet started (or a start attempt failed) |
| `Running` | Actively executing |
| `Paused` | Processes stopped and message queues cleared; the workflow keeps its resources (or gets them back when resumed after a restart) |
| `Completed` | The coordinator signaled completion |
| `Failed` | Terminal failure (torn down during shutdown, or a persisted session that timed out) |

### State Transitions

```mermaid
stateDiagram-v2
    [*] --> Pending: create
    Pending --> Running: start
    Pending --> Failed: fail
    Running --> Paused: pause
    Paused --> Running: resume
    Running --> Completed: complete
    Running --> Failed: fail / shutdown
    Paused --> Failed: fail / shutdown
    Completed --> [*]
    Failed --> [*]
```

| Transition | Triggered by |
|------------|--------------|
| Pending → Running | Submitting the New Workflow dialog, `s` on a pending workflow, or `POST /api/v1/workflows/{id}/start` |
| Running → Paused | `x`, or `POST .../pause`. Shutting down also pauses running workflows first |
| Paused → Running | `s` on a paused workflow, or `POST .../resume`. Workers are resumed first, then the coordinator, which receives a system message explaining that the workflow was paused and resumed |
| Running → Completed | The coordinator calls the `signal_workflow_complete` MCP tool (with any status: `success`, `partial`, or `aborted`) |
| → Failed | Shutting down tears a workflow down. Nothing else in Perles fails a workflow today: health monitoring never does in the TUI or the daemon |

`Completed` and `Failed` are terminal. A failed workflow's resources are released the way a stop releases
them, but a failure is never refused for uncommitted changes: the worktree is left in place with them.

A shutdown is not forced: a workflow whose worktree has uncommitted changes is refused ("please commit,
stash, or force stop to discard changes"). It stays `Paused`, with its worktree left in place, instead
of being torn down (see [Worktree Safety](index.md#worktree-safety)).

A workflow torn down by a shutdown is `Failed` only until the process exits. With `session-persistence`,
the paused state saved just before the teardown is what gets stored, so the workflow comes back as
`Paused` and can be resumed.

---

## Configuration

The control plane has no configuration section of its own. There are no limits on concurrent workflows,
workers, AI calls or tokens, and MCP ports are assigned by the operating system. The health policy is
fixed (see [Health Monitoring](#health-monitoring)).

The settings that affect it:

| Option | Default | Effect |
|--------|---------|--------|
| `orchestration.api_port` | `0` | Port for the HTTP API server of the TUI and `perles daemon` (`0` = auto-assign). `-p/--port` on either command overrides it |
| `orchestration.timeouts.worktree_creation` | `30s` | Timeout for creating a workflow's git worktree |
| `orchestration.session_storage.base_dir` | `$HOME/.perles/sessions` | Root directory for workflow sessions |
| `orchestration.session_storage.application_name` | derived | Application directory for sessions, and the key persisted workflows are stored under |
| `orchestration.coordinator_client` / `worker_client` | `client`, else `claude` | AI clients for the coordinator and workers |
| `orchestration.observer_enabled` / `observer_client` | `false` / `claude` | Spawn an observer after the coordinator |
| `orchestration.tracing.*` | disabled | OpenTelemetry spans for workflow commands and coordinator MCP tool calls |
| `flags.session-persistence` | `false` | Persist dashboard workflows in the TUI (enables resuming after a restart, and `a` to archive). No effect in `perles daemon` |
| `ui.keybindings.dashboard` | `ctrl+o` | Key that opens the dashboard from kanban mode |

```yaml
orchestration:
  api_port: 19999                 # Fixed API port instead of auto-assign
  timeouts:
    worktree_creation: 60s        # Allow slower worktree checkouts
  session_storage:
    base_dir: ~/.perles/sessions  # Leading ~ is expanded; must be absolute
    application_name: my-app

flags:
  session-persistence: true       # Persist dashboard workflows to ~/.perles/perles.db
```

See the [Configuration Reference](../configuration/index.md#orchestration) for all orchestration,
[tracing](../configuration/index.md#tracing), and [feature flag](../configuration/index.md#feature-flags)
options.

---

## Health Monitoring

The control plane watches every running workflow's events:

- Any event from one of its processes counts as a **heartbeat**. Only **worker output** counts as
  **progress**, since coordinator output could be a reply to a nudge.
- A workflow with no events for longer than the heartbeat timeout is marked **unhealthy**. One with no
  progress for longer than the progress timeout is **stuck**.
- In the TUI, a stuck workflow's coordinator is **nudged**: it receives a
  `[SYSTEM] Automatic System Health Check` message asking it to check worker status and its Fabric inbox,
  and to call `notify_user` if it is blocked. Worker output resets the count.
- A completed or failed workflow is no longer watched, even while you chat with its coordinator.

The dashboard's Health column shows `❤️ <time since last event>`, `💀 <time>` once the heartbeat timeout
is exceeded, or `-` for workflows that are not running or not yet tracked. The HTTP API reports the same
health in the `is_healthy`, `recovery_count`, `last_heartbeat_at` and `last_progress_at` fields.

### Health Policy

The policy is fixed in Perles and cannot be set in `config.yaml`.

| Setting | TUI (`perles`) | `perles daemon` |
|---------|----------------|-----------------|
| Heartbeat timeout | 2m | 2m |
| Progress timeout | 2m | 10m |
| Nudges | on, up to 3, at least 2m apart | off |
| Replace the coordinator, pause or fail automatically | off | off |
| Check interval | 10s | 30s |

In practice:

- **TUI**: A workflow with no worker output for more than 2 minutes gets its coordinator nudged, up to 3
  times at least 2 minutes apart. After that it stays `Running`, and a `health.still.stuck` line is
  written to the debug log every 2 minutes. It is never replaced, paused or failed automatically.
- **Daemon**: Health is only tracked, for the API fields. No recovery is ever performed, and
  `recovery_count` stays 0.

---

## HTTP API

The same HTTP API is served by `perles daemon` and by the TUI. Routes are under `/api/v1`, on
`localhost`, with no authentication (see the warning at the top of this page).

- **`perles daemon`** listens on `--port`/`-p` if given, else `orchestration.api_port`, else an
  auto-assigned port, and prints `Perles daemon started on port <port>`.
- **TUI** starts the server the first time you open the dashboard, on `perles -p/--port` if given, else
  `orchestration.api_port` (`0` = auto-assign). The port is logged in the debug log (`API server started`)
  and used by the dashboard's `o` key.

```bash
perles daemon              # auto-assigned port (or orchestration.api_port)
perles daemon --port 19999
perles daemon -d           # also write debug.log
```

### Routes

| Method & Path | Description | Success |
|---------------|-------------|---------|
| `GET /api/v1/templates` | List workflow templates (registry namespace `workflow`), including their arguments | 200 |
| `POST /api/v1/workflows` | Create a workflow in `Pending` state (does not start it) | 201 `{"id": "..."}` |
| `GET /api/v1/workflows` | List workflows; optional `?state=running` and `?template_id=cook` | 200 |
| `GET /api/v1/workflows/{id}` | Get one workflow | 200 |
| `POST /api/v1/workflows/{id}/start` | Start a pending workflow | 204 |
| `POST /api/v1/workflows/{id}/pause` | Pause a running workflow | 204 |
| `POST /api/v1/workflows/{id}/resume` | Resume a paused workflow | 204 |
| `GET /api/v1/workflows/{id}/events` | SSE stream of one workflow's events | stream |
| `GET /api/v1/events` | SSE stream of all events | stream |
| `GET /api/v1/health` | `{"status": "ok", "workflows": [...]}` with per-workflow health | 200 |

There is no stop or delete endpoint. Errors return `{"error": "...", "code": "...", "details": "..."}`:
404 `not_found` for unknown IDs; 400 for `invalid_json`, `validation_error`, `create_failed`,
`start_failed`, and `invalid_state`; 500 for `epic_creation_failed` and other failures.

`POST /api/v1/workflows` accepts:

| Field | Description |
|-------|-------------|
| `template_id` | Required. A template key from `/templates` |
| `name` | Display name (defaults to the template ID) |
| `args` | Template arguments. Required arguments are validated (`<Label> is required`) |
| `labels` | Key-value labels |
| `worktree_enabled` | Create a new git worktree |
| `worktree_base_branch` | Base branch for the worktree |
| `branch_name` | Custom worktree branch name |

As in the dashboard, an epic-driven template (a single `epic_id` argument and no nodes, such as `cook`)
uses `args.epic_id`. Any other template first creates a beads epic and tasks. The workflow runs in the
server's working directory. Existing-worktree mode is not available over the API.

Workflow responses include `id`, `template_id`, `name`, `state`, `initial_prompt`, `labels`,
`created_at`, `started_at`, `ended_at`, `port` (MCP port), `worktree_enabled`, `worktree_path`,
`is_healthy`, `last_heartbeat_at`, `last_progress_at`, and `recovery_count`. Empty optional fields are
left out. When health monitoring is not tracking a workflow, `is_healthy` is true only if it is running.

```bash
BASE=http://localhost:19999/api/v1

curl -s $BASE/templates
curl -s -X POST $BASE/workflows \
  -H 'Content-Type: application/json' \
  -d '{"template_id": "cook", "name": "Cook perles-abc", "args": {"epic_id": "perles-abc"}}'
curl -s -X POST $BASE/workflows/<id>/start
curl -N $BASE/events
```

### Event Streams

The SSE endpoints send `event: connected` first, then one `event: <type>` (for example
`event: worker.output`) per event, with a `: heartbeat` comment every 30 seconds. Each event's `data` is
JSON with `type`, `workflow_id`, `workflow_name`, `template_id`, `state`, `timestamp`, optional
`process_id`/`task_id`, and `payload`. Process events (`coordinator.*`, `worker.*`, `observer.*`,
`task.failed`, `user.notification`) leave `process_id` and `task_id` out: read the IDs from the payload,
which uses Go field names such as `Type`, `ProcessID`, `TaskID`, `Role`, and `Output`.

The event types:

| Type | Sent when |
|------|-----------|
| `workflow.created`, `workflow.started`, `workflow.paused`, `workflow.resumed`, `workflow.completed`, `workflow.failed` | The workflow changes state. `workflow.completed` can arrive more than once |
| `coordinator.spawned`, `coordinator.replaced`, `coordinator.output`, `coordinator.incoming` | The coordinator starts, is replaced, produces output or a status change, or receives a message |
| `worker.spawned`, `worker.retired`, `worker.output`, `worker.incoming` | The same for workers |
| `observer.spawned`, `observer.output` | The same for the observer |
| `task.failed` | A worker process reported an error |
| `user.notification` | The coordinator called `notify_user` (the dashboard's 🔔) |
| `fabric.posted` | A Fabric (inter-agent messaging) event |
| `command.log` | One per processed orchestration command |
| `unknown` | Any other forwarded event, such as a coordinator context-refresh notice |

`coordinator.spawned` may arrive before or after `workflow.started`, so don't rely on their order. Slow
clients can miss events: each stream has a small buffer, and events that don't fit are dropped.

### Session Viewer

The same server also serves the web session viewer at `/`, with its own endpoints under `/api/`
(sessions, Fabric messaging, and files). The dashboard's `o` key opens
`http://localhost:<port>/?path=<session dir>`. The viewer reads sessions from
`orchestration.session_storage.base_dir` (default `~/.perles/sessions`) and refuses paths outside it.

---

## Troubleshooting

Most dashboard errors appear as toasts. For details, run `perles -d` (or `perles daemon -d`) and check
`debug.log`.

### Workflow Stuck in "Pending"

**Symptoms**: An error toast appears after creating or starting a workflow, and it stays `Pending`.

**Possible Causes**:

- Git worktree creation failed: the branch is already checked out in another worktree, the worktree path
  already exists, or creation timed out
- The existing worktree path is missing or not a directory
- `creating MCP listener`: binding to `127.0.0.1` failed (loopback blocked by a sandbox or firewall)
- `creating session`: the session directory under `orchestration.session_storage.base_dir` could not be
  created
- `spawning coordinator`: the coordinator process could not be spawned (check that its AI CLI is
  installed and on `PATH`)
- A `🔒 Workflow is owned by another Perles process` warning toast: another running Perles process owns
  the workflow, so the dashboard does not start it

**Resolution**:

1. Read the toast or the debug log and fix the git, filesystem, or provider problem
2. For slow checkouts, raise `orchestration.timeouts.worktree_creation`
3. Press `s` to retry the start

### Pause or Resume Does Nothing

**Symptoms**: Pressing `x` or `s` shows no toast and the state doesn't change.

**Cause**: The dashboard only shows toasts for wrong states (for example, `Workflow is already paused`).
Errors from pausing or resuming itself are written to the debug log, not shown.

**Resolution**: Check the debug log. Resuming a workflow from an earlier run can fail while setting up
its resources, for example if its session directory or the existing worktree it used was deleted.

### Workflows Missing or "Failed" After a Restart

**Symptoms**: Workflows from a previous run are gone, or show as `Failed`.

**Possible Causes**:

- Persistence is off: without `flags.session-persistence: true`, workflows only live as long as the
  process (always the case for `perles daemon`)
- `orchestration.session_storage.application_name` changed, so the workflows are stored under another
  name
- The workflow was archived with `a`
- A persisted session was `timed_out`, which loads as `Failed`

**Resolution**: Enable `session-persistence` and keep `application_name` stable. Session logs remain in
`orchestration.session_storage.base_dir` either way.

### Workflow Shows "Running" After a Crash

**Symptoms**: With `session-persistence`, a workflow shows `Running` after Perles was killed, but nothing
happens and `s` says `Workflow is already running`.

**Cause**: The stored state is still `running`, but no process is running the workflow.

**Resolution**: Press `x` to mark it paused, then `s` to resume it.

### Health Monitor False Positives

**Symptoms**: The Health column shows `💀`, or the coordinator receives
`[SYSTEM] Automatic System Health Check` messages while work is progressing.

**Possible Causes**:

- Workers are running long operations without producing output (only worker output counts as progress;
  the TUI's progress timeout is 2 minutes)
- The workflow is waiting on the user, so no events arrive

**Resolution**: The thresholds can't be changed in `config.yaml`. In the TUI, nudges stop after 3
attempts until worker output resets the count, and a stuck workflow stays `Running`: it is never failed
automatically. Pause (`x`) and resume (`s`) it to re-orient the coordinator, or message the coordinator
directly.

### Session Viewer or API Not Reachable

**Symptoms**: `o` opens a URL on port 0, or the API does not respond.

**Possible Causes**:

- `orchestration.api_port` is already in use, so the API server failed to start (debug log:
  `Failed to create API server`)
- The request is missing the `/api/v1` prefix
- The session was written under a different `session_storage.base_dir` than the one currently
  configured; the viewer rejects paths outside the current base dir

**Resolution**: Use a free port or `0`, and restart Perles.

---

## See Also

- [Orchestration](index.md) - Orchestration guide
- [Dashboard](../usage/dashboard.md) - Dashboard panes and keys
- [Workflow Templates](workflows.md) - Built-in and community workflows
- [Configuration Reference](../configuration/index.md) - Full configuration options
- [Control plane internals](https://github.com/zjrosen/perles/blob/main/internal/orchestration/controlplane/README.md) - Architecture and Go API, for contributors
