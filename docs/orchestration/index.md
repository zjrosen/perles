# Orchestration

!!! warning "Cost and permissions"
    Orchestration spawns multiple headless AI agents. If you care about cost, use it carefully. Every headless agent runs with **full permissions**.

Orchestration is a multi-agent control plane, run from the dashboard, that launches workflows where a single coordinator agent manages spawning, replacing, and retiring headless worker agents through built-in MCP tools. The coordinator delegates sub-tasks to multiple workers so you don't have to manually manage sessions.

- **Coordinator**: A single headless agent that receives workflow instructions and manages the session
- **Workers**: Multiple headless agents that execute specific sub-tasks (coding, testing, reviewing, documenting)
- **Observer** (optional, off by default): A passive headless agent that watches the other agents' messages and answers your questions about the workflow (see [Observer](#observer))

![Control Plane](../assets/control-plane.png)

---

## Getting Started

1. Open Perles in your project directory
2. Press `ctrl+o` in Kanban mode to open the orchestration dashboard (configurable via `ui.keybindings.dashboard`)
3. Press `n` to open the New Workflow dialog, select a template, and fill in any required fields

A typical coding workflow spans multiple workflow sessions:

1. **Research Proposal** -- Generate a proposal document
2. **Research to Tasks** -- Break down the proposal into beads epics and tasks
3. **Cook** -- Work through the entire epic's tasks with code review

---

## Configuration

The default settings use Claude Code. Customize them in your config file: `.perles/config.yaml` in the project directory takes precedence over `~/.config/perles/config.yaml` (see [Configuration](../configuration/index.md) for the full lookup order). If no config file exists anywhere, launching `perles` in a beads project writes a default `.perles/config.yaml`.

```yaml
orchestration:
  coordinator_client: "claude"  # Options: claude, amp, codex, gemini, opencode, cursor
  worker_client: "claude"       # Options: claude, amp, codex, gemini, opencode, cursor
  # observer_enabled: true      # Add an observer to each workflow (default: false)
  # observer_client: "claude"   # Same options; default claude, whatever the other two use

  # Provider-specific settings
  claude:
    model: "claude-opus-5-5"    # Default; aliases opus, sonnet, haiku also work
  amp:
    model: "opus"               # Options: opus, sonnet
    mode: "smart"               # Options: free, rush, smart
  codex:
    model: "gpt-6-sol"          # Default; e.g. gpt-6-luna (any Codex model ID is passed through)
  gemini:
    model: "gemini-3.8-flash"   # Default; e.g. gemini-3.1-pro-preview
  opencode:
    model: "anthropic/claude-opus-5-5"  # Default
  cursor:
    model: ""                   # Empty = Cursor's default model
```

Each provider runs its own command-line tool, which must be installed and signed in on the machine running perles. [AI Providers](providers.md) covers each one: its CLI, sign-in, config keys, default model, MCP delivery and limitations.

| Provider (`*_client` value) | Details |
|---|---|
| `claude` | [Claude](providers.md#claude) |
| `amp` | [Amp](providers.md#amp) |
| `codex` | [Codex](providers.md#codex) |
| `gemini` | [Gemini](providers.md#gemini) |
| `opencode` | [OpenCode](providers.md#opencode) |
| `cursor` | [Cursor](providers.md#cursor) |

---

## Git Worktrees

Any workflow supports working inside a git worktree. In the New Workflow dialog, the **Git Worktree** field offers **No Worktree** (the default), **Existing Worktree** (pick a worktree you already created), or **New Worktree** (choose a base branch and an optional branch name, auto-generated if left empty). Worktrees are primarily useful when running multiple "Cook" workflows on different epics in parallel.

Research and planning workflows typically don't need worktrees since they don't change code.

![New Workflow](../assets/new-workflow.png)

### Worktree Safety

!!! warning "Uncommitted changes"

    Perles doesn't throw away uncommitted work in a worktree:

    - **Stopping a workflow** whose worktree has uncommitted changes is refused with "please commit, stash, or force stop to discard changes", unless the stop is forced. This includes the automatic stop when perles exits, so the workflow's worktree is left in place for you to commit or discard.
    - **A failed workflow** is never refused for uncommitted changes. It stops, and its worktree is left in place with the changes. The dashboard shows a toast with the worktree's path, marks the workflow with a 🔔 and adds the path to its coordinator panel.
    - **Stopping or replacing a worker** is never refused. If the shared working directory has uncommitted changes afterwards, perles shows a warning on the worker's tab and tells the coordinator. When the worker was implementing a task, the warning calls the changes its possible partial edits and asks the coordinator to check `git status` before reassigning that task. For any other worker, such as a reviewer, it is only a note that the worktree has uncommitted changes.
    - **Removal:** perles removes a worktree only if it created it (**New Worktree**) and the workflow then fails to start. A worktree you picked with **Existing Worktree** is never removed.

---

## Layout

The dashboard shows a table of workflows, the epic tree and details of the selected workflow, and a coordinator panel with a tab for the coordinator, the message log, the observer (when enabled) and each worker.

### Worker Phases

Workers track a workflow phase. Phases are internal workflow state and are not shown in the TUI; the coordinator reads them with the `query_worker_state` MCP tool.

| Phase | Meaning |
|-------|---------|
| `idle` | Ready for assignment |
| `implementing` | Implementing a task |
| `awaiting_review` | Implementation done, waiting for a reviewer |
| `reviewing` | Reviewing another worker's code |
| `addressing_feedback` | Fixing issues from a review denial |
| `committing` | Committing changes |

### Observer

Set `orchestration.observer_enabled: true` and restart Perles to add an observer to each workflow. It follows every channel and keeps notes in the session directory (`observer/observer_notes.md`). It can't assign tasks or control other agents, and it only posts in `#observer`. Ask it for a status summary there instead of interrupting the coordinator. Its output is in the `Obs` tab.

The observer runs on `observer_client`, not on the worker's client. With Claude, set `orchestration.claude_observer.model` to give it a cheaper model. Every batch of channel messages wakes it for another turn, so it adds to the cost of a workflow.

---

## Keybindings

See [Usage › Dashboard](../usage/dashboard.md) for the Dashboard keys.

---

## Slash Commands

See [Usage › Dashboard › Slash Commands](../usage/dashboard.md#slash-commands).

---

## MCP Tools

Agents control a workflow through MCP tools that perles serves. Each role gets its own set. You don't call these tools yourself, but their names show up in agent output and in the session's `mcp_requests.jsonl`, and [custom workflow](custom-workflows.md) templates refer to them by name.

### Coordinator Tools

| Tool | Who can call it | What it does for you |
|------|-----------------|----------------------|
| `spawn_worker` | Coordinator | Starts a new idle worker and returns its ID |
| `assign_task` | Coordinator | Sends a beads task (fetched with `bd`) to a ready worker, with optional extra instructions |
| `replace_worker` | Coordinator | Retires a worker, for example one that is out of context or stuck, and spawns a fresh replacement |
| `retire_worker` | Coordinator | Retires a worker for good |
| `stop_worker` | Coordinator | Stops a worker process, gracefully by default or forcefully. The worker becomes Stopped and keeps its session, so a new message starts it again; its queued messages are dropped and its task is released |
| `query_worker_state` | Coordinator | Lists the workers with their status, phase and current task, so the coordinator doesn't double-assign work |
| `assign_task_review` | Coordinator | Asks a different, ready worker to review a finished implementation |
| `assign_review_feedback` | Coordinator | Sends a denied review's feedback back to the implementer to fix |
| `approve_commit` | Coordinator | Tells the implementer to commit after an approved review |
| `get_task_status` | Coordinator | Reads a task's current status from beads |
| `mark_task_complete` | Coordinator | Marks a task completed in beads |
| `mark_task_failed` | Coordinator | Marks a task blocked or failed in beads |
| `generate_accountability_summary` | Coordinator | Asks a worker to merge every worker's accountability summary into the session's `accountability_summary.md` |
| `signal_workflow_complete` | Coordinator | Ends the workflow with a status (`success`, `partial` or `aborted`) and a summary |
| `notify_user` | Coordinator | Asks for your attention at a human checkpoint: plays a sound, shows the message, and marks the workflow with 🔔 |

### Worker Tools

| Tool | Who can call it | What it does for you |
|------|-----------------|----------------------|
| `report_implementation_complete` | Workers | Reports that the assigned task is implemented and ready for review |
| `report_review_verdict` | Workers | Reports a review verdict, `APPROVED` or `DENIED` |
| `post_accountability_summary` | Workers | Saves the worker's summary of a committed task (commits, issues found and closed, verification) to its `accountability_summary.md` |

### Fabric Messaging Tools

Fabric is the channel and thread messaging behind the `Msgs` tab and the `#general`, `#tasks`, `#planning` and `#observer` channels. All three roles share these tools, with the limits shown:

| Tool | Who can call it | What it does for you |
|------|-----------------|----------------------|
| `fabric_join` | Workers only | Announces that the worker is ready for a task, so it receives `@here` mentions |
| `fabric_inbox` | Coordinator, workers, observer | Lists the agent's unread messages by channel |
| `fabric_send` | Coordinator, workers; observer in `#observer` only | Posts a new message to a channel, notifying anyone it `@mentions` |
| `fabric_reply` | Coordinator, workers; observer in `#observer` threads only | Replies in an existing thread |
| `fabric_ack` | Coordinator, workers, observer | Marks messages as read |
| `fabric_subscribe` | Coordinator, workers, observer | Subscribes to a channel, for every message, mentions only, or none |
| `fabric_unsubscribe` | Coordinator, workers | Unsubscribes from a channel |
| `fabric_attach` | Coordinator, workers, observer | Attaches a file, such as a diff or log, to a message or channel (by reference, not copied) |
| `fabric_history` | Coordinator, workers, observer | Reads a channel's message history |
| `fabric_read_thread` | Coordinator, workers, observer | Reads a thread with all its replies and attachments |
| `fabric_react` | Coordinator, workers, observer | Adds or removes an emoji reaction on a message |

The [observer](#observer) gets only fabric tools, so it can read everything but can't assign or control work.

---

## Session Storage

Session data is stored in `~/.perles/sessions/` by default (set `orchestration.session_storage.base_dir` to change it). Each project gets its own directory, named from `orchestration.session_storage.application_name` if set, otherwise the git `origin` repository name, otherwise the working directory name (`perles daemon` skips the git lookup). See [Configuration](../configuration/index.md).

```text
~/.perles/sessions/
├── sessions.json                        # Global session index
└── {application-name}/
    ├── sessions.json                    # Per-application index
    └── 2026-01-12/
        └── {session-uuid}/
            ├── metadata.json            # Session metadata and status
            ├── coordinator/
            │   ├── messages.jsonl       # Coordinator chat messages
            │   └── raw.jsonl            # Raw provider output
            ├── workers/
            │   └── {worker-id}/         # Created when the worker's output is first written
            │       ├── messages.jsonl
            │       ├── raw.jsonl
            │       └── accountability_summary.md  # Written by the worker after committing
            ├── observer/
            │   ├── messages.jsonl
            │   └── observer_notes.md    # The observer's notes
            ├── fabric.jsonl             # Channel messages
            ├── messages.jsonl           # Inter-agent message log
            ├── mcp_requests.jsonl       # MCP tool calls and responses
            ├── commands.jsonl           # Commands processed by the orchestrator
            ├── accountability_summary.md  # Merged worker summaries, when generated
            └── summary.md               # Written when the session ends
```

---

## Web Session Viewer & API

The first time you open the dashboard, Perles starts a local HTTP server on `localhost`. It uses the port from `perles -p/--port`, else `orchestration.api_port`; `0` (the default) picks a free port.

- The web session viewer is served at `/`. Press `o` on a workflow in the dashboard to open its session in your browser. If no browser can be opened, a toast shows the URL instead.
- The workflow REST API is served under `/api/v1`: `GET /templates`, `GET /workflows`, `POST /workflows`, `GET /workflows/{id}`, `POST /workflows/{id}/start` (also `/pause` and `/resume`), `GET /health`, and Server-Sent Events streams at `GET /events` and `GET /workflows/{id}/events`. See [HTTP API](daemon.md#http-api) for request and response details.
- `perles daemon [-p <port>]` runs the same API and viewer without the TUI.

The viewer reads sessions from `orchestration.session_storage.base_dir` (default `~/.perles/sessions`).
