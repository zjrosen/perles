# Dashboard

The Dashboard is where you run and watch [orchestration](../orchestration/index.md) workflows: a table of workflows, the epic tree behind the selected workflow, and a coordinator panel for chatting with its agents.

Press `ctrl+o` in Kanban to open it (configurable via `ui.keybindings.dashboard`). `q` returns to Kanban, and the workflows keep running.

![Dashboard](../assets/control-plane.png)

Press `?` in the Dashboard for a summary of its keys; the [keybindings reference](../reference/keybindings.md) lists the same summary.

---

## Focus Zones

The Dashboard has up to four focus zones, visited in this order: the workflow table, the epic tree, the epic details pane, then the coordinator panel (when it is open). These keys move between zones from any zone, including while you type in the coordinator input. While the filter input is active or a dialog is open, the filter or dialog gets the keys instead:

| Key | Action |
|-----|--------|
| `tab` / `ctrl+n` | Next focus zone. In the coordinator panel, `tab` cycles the message channel instead (see [Chat Input](#chat-input)) |
| `shift+tab` / `ctrl+p` | Previous focus zone |

---

## Workflow Table

Every launched workflow appears in the table with its status, name, epic ID, working directory, worker count, health (time since the last heartbeat), uptime, and start time. The epic ID, working directory, and start time columns are hidden when the table is narrow, for example while the coordinator panel is open.

- A 🔔 marks a workflow whose coordinator asked for your attention (with `notify_user`), or one that failed and left uncommitted changes in its worktree. For a failure, a toast also names the worktree's path, and the coordinator panel keeps it. Pressing `enter` on it, or clicking it, clears the bell.
- A 🔒 marks a workflow owned by another Perles process. The Dashboard refuses to start, pause, resume, rename, or archive it.

### Workflow Table Keys

With the workflow table focused:

| Key | Action |
|-----|--------|
| `j` / `↓` | Move down one workflow |
| `k` / `↑` | Move up one workflow |
| `g` / `G` | Go to the first / last workflow |
| `/` | Filter workflows by typing (`enter` keeps the filter, `esc` clears it) |
| `esc` | Clear the filter; with no filter set, return to Kanban |
| `s` | Start the selected pending workflow, or resume it if paused |
| `x` | Pause the selected running workflow, which stops its processes (resume it with `s`) |
| `n` / `N` | Open the [New Workflow dialog](#new-workflow-dialog) |
| `r` | Rename the selected workflow |
| `a` | Archive the selected workflow, after a confirmation. Requires `flags.session-persistence`, and the workflow must not be running |
| `o` | Open the selected workflow's session in the [web session viewer](../orchestration/index.md#web-session-viewer-api). If no browser opens, a toast shows the URL |
| `enter` | Open the coordinator panel for the selected workflow (if closed) and focus it; clears its 🔔 |
| `ctrl+w` | Toggle the coordinator panel |
| `ctrl+k` / `ctrl+j` | Previous / next tab in the coordinator panel |
| `?` | Toggle help |
| `q` / `ctrl+c` | Return to Kanban |

There is no stop key. Running workflows are stopped when Perles exits.

---

## New Workflow Dialog

Press `n` (or `N`) in the workflow table to open the New Workflow dialog. A workflow starts as soon as you create it.

![New Workflow](../assets/new-workflow.png)

- **Template** (required): the workflow to run. The list holds the built-in templates, any community workflows you enabled, and your own [custom workflows](../orchestration/custom-workflows.md). See [Workflows](../orchestration/workflows.md).
- **Name** (optional): defaults to the template's key, such as `cook`.
- **Template fields**: any arguments the selected template declares, such as the epic ID for an epic-driven workflow like Cook.
- **Git Worktree** (optional, only in a git repository with at least one branch): **No Worktree** (the default), **Existing Worktree** (then **Select Worktree**), or **New Worktree** (then a required **Base Branch** and an optional **Branch Name**, generated if left empty). See [Git Worktrees](../orchestration/index.md#git-worktrees).

---

## Epic Tree and Details

Every workflow is backed by a beads epic, shown below the workflow table whenever there is room. Epic-driven workflows such as Cook use an existing epic; the others create one. The left pane is the epic's tree, and the right pane shows the details of the selected issue.

### Epic Tree Keys

With the tree pane focused:

| Key | Action |
|-----|--------|
| `j` / `k` or `↓` / `↑` | Move in the tree |
| `enter` | Refocus the tree on the selected issue |
| `d` | Toggle direction (down: children and the issues it blocks; up: parent and blockers) |
| `m` | Toggle mode (deps / children) |
| `y` | Copy the issue ID |
| `l` / `→` | Focus the details pane |
| `ctrl+e` | Edit the selected issue |

With the details pane focused:

| Key | Action |
|-----|--------|
| `j` / `k` / `g` / `G` | Scroll |
| `h` / `←` | Focus the tree pane |
| `y` | Copy the issue description |
| `c` | Add a comment |
| `ctrl+e` | Edit the selected issue |

In either pane:

| Key | Action |
|-----|--------|
| `?` | Toggle help |
| `ctrl+w` | Toggle the coordinator panel |
| `q` / `ctrl+c` / `esc` | Return to Kanban |

---

## Coordinator Panel

The coordinator panel opens on its own for the selected workflow when the workflow list loads with at least one workflow, and it opens again on the next reload after you close it. You can also open it with `ctrl+w` or `enter` on a workflow. The coordinator is the headless agent that plans and delegates the work; you talk to it, or to the shared channels, through the chat input at the bottom of the panel.

### Tabs

| Tab | Shows |
|-----|-------|
| `Coord` | The coordinator chat |
| `Obs` | The [observer](../orchestration/index.md#observer)'s output, when `orchestration.observer_enabled` is set |
| `Msgs` | The message log: every channel message between the agents. Workers post there when they finish a turn, which prompts the coordinator to act. A worker that ends its turn without such a post is reminded to send one |
| `CmdLog` | The orchestration command log (debug mode only) |
| `W1`, `W2`, … | One tab per spawned worker, with that worker's output |

Switch tabs with `ctrl+k` / `ctrl+j` or by clicking them. The pane border shows the active tab's context usage, such as `27k/1000k` (bottom right), and the number of queued messages when there are any, such as `[2 queued]` (bottom left).

Each agent tab carries a status indicator:

| Icon | Meaning |
|------|---------|
| `●` (blue) | Working: processing a turn |
| `○` (green) | Ready: waiting for input |
| `○` (muted) | Pending or starting |
| `⏸` | Paused: the workflow is paused |
| `⚠` (yellow) | Stopped: needs attention |
| `✗` (red) | Retired or failed |

### Chat Input

The label in the bottom-right corner of the input shows where your message goes:

- **`DM: Coordinator`** sends it directly to the coordinator.
- **`#general`**, **`#tasks`**, **`#planning`** (and **`#observer`** when the observer is enabled) post it to that channel.

`tab` cycles the target. Switching to a channel also shows the `Msgs` tab, and switching back to `DM: Coordinator` shows the `Coord` tab.

Type `@` to mention `@coordinator`, `@worker-N`, `@observer` (when enabled) or `@here` (everyone); in a channel, the mentioned agents are notified.

Sending a message in a channel starts a thread and makes it the active thread, so your next messages in that channel reply to it. The active thread is shown top right as `↩ <id>`. Press `ctrl+t` to pick another thread, and `esc` on an empty input to leave the thread so your next message starts a new one.

With `ui.vim_mode` enabled, the input is a vim editor and shows its current mode (bottom left).

### Coordinator Panel Keys

With the coordinator panel focused:

| Key | Action |
|-----|--------|
| `enter` | Send the message |
| `alt+enter` | Insert a newline |
| `tab` | Cycle the target (`DM: Coordinator` → `#general` → `#tasks` → `#planning`, plus `#observer` when enabled) |
| `@` | Mention autocomplete |
| `ctrl+t` | Thread picker (channels only, not the DM) |
| `esc` | With an active thread and an empty input, leave the thread (this does not switch to normal mode); otherwise, with `vim_mode`, switch to normal mode |
| `ctrl+g` | Edit the message in your `$VISUAL` or `$EDITOR` (falls back to `vi`) |
| `ctrl+k` / `ctrl+j` | Previous / next tab |
| `ctrl+n` / `ctrl+p` / `shift+tab` | Move focus out of the panel |
| `ctrl+c` | Return to Kanban |

`ctrl+w` does not close the panel while you type in the input (without `vim_mode`, or in insert mode). Move focus out of the panel first, or with `vim_mode` press `esc` to switch to normal mode.

In vim normal mode (`vim_mode`, after `esc`), other keys move the cursor as in vim, plus:

| Key | Action |
|-----|--------|
| `ctrl+w` | Close the panel |
| `?` | Toggle help |
| `q` / `ctrl+c` | Return to Kanban |

### Slash Commands

Type these in the chat input to control the workflow's processes directly:

| Command | Action |
|---------|--------|
| `/spawn` | Spawn a new worker |
| `/stop <process-id> [--force]` | Stop a process gracefully (`--force` kills it immediately, even mid-commit) |
| `/retire <worker-id> [reason]` | Retire a worker gracefully (not the coordinator; use `/replace coordinator`) |
| `/replace <process-id> [reason]` | Replace a worker, the coordinator (`/replace coordinator`), or the observer with a fresh process |

A stopped process loses its current task and queued messages but keeps its session, so a message you send it starts it again. Fabric notifications and system notices sent to a stopped or paused process wait in its queue instead of waking it; a paused workflow gets them when it resumes. A retired process is gone for good.

Unknown slash commands are sent to the coordinator as plain text. A command with a missing argument shows its usage in a warning.

---

## Mouse

- Click a workflow row to select it (this also clears its 🔔), and click the table, the epic tree, an issue in the tree, or the details pane to focus it.
- Click a coordinator panel tab to switch to it, and click the chat input to focus it.
- Click the `[+]` in a pane's border to maximize the pane, and `[-]` to restore the layout. This works for the workflow table, the epic tree, the epic details, and the coordinator panel's content and input.
