# Usage

Perles operates in multiple modes, each offering a different way to view and interact with your issues. Switch between them using keyboard shortcuts.

The key tables on these pages show the default keys. Only the mode-switch keys (`ui.keybindings.search` and `ui.keybindings.dashboard`) can be changed, and you can bind your own [user-defined actions](../configuration/index.md#user-defined-actions) to `0`-`9` (`ui.actions`). The [keybindings reference](../reference/keybindings.md) lists every key the help overlay (`?`) shows, mode by mode.

## Application Modes

| Mode | Access | Description |
|------|--------|-------------|
| **[Kanban](kanban.md)** | Default / `ctrl+space` | Organize issues in customizable board columns |
| **[Search](search.md)** | `ctrl+space` / `/` from kanban | Full-screen BQL search with live results |
| **[Dependency Explorer](dependency-explorer.md)** | `enter` on an issue in kanban or search results | Visualize issue relationships as trees |
| **[Dashboard](dashboard.md)** | `ctrl+o` from kanban | Multi-agent AI workflow management (orchestration) |

## Common Keybindings

These work in Kanban and Search modes. In Search, `ctrl+e`, `ctrl+g`, `?` and `q` only work once focus has left the search input (press `enter`, `tab` or `↓`).

| Key | Action |
|-----|--------|
| `ctrl+space` | Switch between Kanban and Search |
| `ctrl+o` | Open the Dashboard from Kanban |
| `ctrl+e` | Edit the selected issue (also in the Dashboard epic tree) |
| `ctrl+w` | Toggle the [AI chat panel](#ai-chat-panel) |
| `ctrl+g` | Open the git diff viewer (press `?` inside it for its keys, `esc` or `q` to close) |
| `?` | Toggle help overlay |
| `q` | Quit immediately |
| `ctrl+c` | Quit with confirmation (press `ctrl+c` again to quit, `esc` to cancel) |

In the Dashboard, `q`, `ctrl+c` and `esc` return to Kanban instead of quitting.

With the mouse, click the `[+]` in a pane's border (a Kanban column, a Search or Dependency Explorer pane, or a Dashboard pane) to maximize it, and click `[-]` to restore the layout.

## AI Chat Panel

Press `ctrl+w` in Kanban or Search to open an AI assistant chat panel beside the current view (the terminal must be at least 100 columns wide). It runs the coordinator agent configured by `orchestration.coordinator_client` (falling back to `orchestration.client`, then `claude`). While the panel is open, `tab` switches focus between the main view and the chat. With the chat focused:

| Key | Action |
|-----|--------|
| `ctrl+j` / `ctrl+k` | Next / previous tab (Chat, Sessions, Workflows) |
| `ctrl+]` | Next tab |
| `ctrl+t` | Jump to the Workflows tab; pick a workflow with `j`/`k` and press `enter` to run it |
| `ctrl+n` / `ctrl+p` | Next / previous chat session |
| `ctrl+c` | Quit with confirmation |

In the Sessions tab, the first row is **Create new session** and the rest are your chat sessions:

| Key | Action |
|-----|--------|
| `j` / `k` (or `↓` / `↑`) | Move through the list |
| `enter` | Create a new session (first row) or switch to the selected session and return to the Chat tab |
| `d` `d` | Retire the selected session (press `d` twice) |
| `esc` | Cancel a pending retire |

You can also click a tab name to switch to it. To add your own workflows to the Workflows tab, see [Chat Panel Workflows](../orchestration/custom-workflows.md#chat-panel-workflows).

The panel closes when you open the Dashboard, where `ctrl+w` toggles the coordinator chat instead.

## Editing Issues

Press `ctrl+e` on any selected issue to open the issue editor. This works in kanban, search, dependency explorer, and the Dashboard epic tree. From the editor you can change the title, priority, parent (an epic or a task; epics have no parent field), status, labels, description, and notes. When you create an issue with `n` in kanban, you also choose its type. Use `ctrl+g` on text fields to open your `$VISUAL` or `$EDITOR` (falls back to `vi`) for longer edits.

Press `ctrl+d` on a selected issue in kanban, search or the dependency explorer to delete it. A confirmation dialog opens first.

Press `c` in an issue's details panel (search, dependency explorer, Dashboard epic tree) to add a comment.

![Issue Editor](../assets/edit-issue.png)
