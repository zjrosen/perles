# Keybindings Reference

Every key the help overlay (`?`) shows, mode by mode, with the same sections
the overlay uses. A row lists every key that triggers the action, so it can
show more keys than the overlay does: `h` / `left` / `l` / `right` where the
overlay shows `h/l`.

These are the default keys. Only the mode-switch keys (`ui.keybindings.search`
and `ui.keybindings.dashboard`) can be changed, and in Kanban and Search you
can bind your own [user-defined actions](../configuration/index.md#user-defined-actions)
to `0`-`9` (`ui.actions`); the overlay lists those after its last column.

The usage pages explain what each key does in context:
[Kanban](../usage/kanban.md#keybindings), [Search](../usage/search.md#keybindings),
[Dependency Explorer](../usage/dependency-explorer.md#keybindings),
[Dashboard](../usage/dashboard.md) and the [AI chat panel](../usage/index.md#ai-chat-panel).

<!-- BEGIN GENERATED: go test ./internal/keys/... -update -->

## Kanban

### Actions

| Key | Action |
|-----|--------|
| `enter` | open tree view |
| `r` | refresh issues |
| `y` | copy issue ID |
| `n` | new issue |
| `a` | add column |
| `e` | edit column |
| `d` | delete column |
| `ctrl+h` | move column left |
| `ctrl+l` | move column right |
| `m` | toggle tree mode |
| `ctrl+e` | edit issue |
| `ctrl+d` | delete issue |
| `ctrl+g` | git diff |

### Views

| Key | Action |
|-----|--------|
| `ctrl+j` / `ctrl+n` | next view |
| `ctrl+k` / `ctrl+p` | previous view |
| `ctrl+v` | view menu |
| `/` | search column |

### Navigation

| Key | Action |
|-----|--------|
| `h` / `left` / `l` / `right` | left/right |
| `j` / `down` / `k` / `up` | up/down |
| `ctrl+space` | search mode |
| `ctrl+w` | toggle chat panel |
| `tab` | switch chat/board focus |
| `ctrl+j` | next chat tab |
| `ctrl+k` | prev chat tab |
| `ctrl+]` | cycle chat tabs |
| `ctrl+t` | workflows tab |
| `ctrl+n` | next chat session |
| `ctrl+p` | prev chat session |
| `ctrl+o` | dashboard |

### General

| Key | Action |
|-----|--------|
| `?` | toggle help |
| `w` | toggle status bar |
| `q` / `ctrl+c` | quit |

## Search

### Navigation

| Key | Action |
|-----|--------|
| `h` / `left` | focus results |
| `l` / `right` | focus details |
| `k` / `up` | move up |
| `j` / `down` | move down |
| `/` | focus search |
| `esc` | exit to kanban |

### Actions

| Key | Action |
|-----|--------|
| `enter` | open tree view |
| `y` | copy issue ID |
| `ctrl+s` | save to view |
| `ctrl+e` | edit issue |
| `ctrl+d` | delete issue |
| `c` | add comment (details) |
| `ctrl+g` | git diff |

### General

| Key | Action |
|-----|--------|
| `ctrl+space` | switch mode |
| `?` | toggle help |
| `q` | quit |

## Dependency Explorer

### Navigation

| Key | Action |
|-----|--------|
| `j` / `down` | move cursor down |
| `k` / `up` | move cursor up |
| `l` / `right` / `tab` | focus details panel |
| `h` / `left` | focus tree panel |

### Tree Actions

| Key | Action |
|-----|--------|
| `enter` | refocus on node |
| `u` | go back (prev root) |
| `U` | go to original root |
| `d` | toggle direction |
| `m` | toggle mode (deps/children) |
| `y` | copy issue ID |
| `ctrl+s` | save to view |
| `ctrl+e` | edit issue |
| `ctrl+d` | delete issue |
| `c` | add comment (details) |
| `ctrl+g` | git diff |

### General

| Key | Action |
|-----|--------|
| `/` | switch to list mode |
| `ctrl+space` | switch mode |
| `esc` | return to kanban |
| `?` | toggle this help |
| `q` | quit |

## Dashboard

### Navigation

| Key | Action |
|-----|--------|
| `k` / `up` | move up |
| `j` / `down` | move down |
| `g` | go to first |
| `G` | go to last |
| `tab` / `ctrl+n` | next focus zone |
| `shift+tab` / `ctrl+p` | previous focus zone |
| `/` | filter workflows |
| `esc` | clear filter / kanban |

### Workflow Actions

| Key | Action |
|-----|--------|
| `s` | start/resume workflow |
| `x` | pause workflow |
| `n` / `N` | new workflow |
| `r` | rename workflow |
| `a` | archive (session-persistence) |
| `o` | open in browser |
| `?` | toggle help |
| `q` / `ctrl+c` | back to kanban |

### Coordinator

| Key | Action |
|-----|--------|
| `enter` | focus coordinator |
| `ctrl+w` | toggle coordinator |
| `ctrl+k` | previous tab |
| `ctrl+j` | next tab |
| `tab` | cycle channel |
| `ctrl+t` | thread picker |

### Epic Tree

| Key | Action |
|-----|--------|
| `ctrl+e` | edit issue |
| `c` | add comment (details) |
| `y` | copy ID/description |
| `h` / `left` / `l` / `right` | tree ↔ details |
| `enter` | refocus on node |
| `d` | toggle direction |
| `m` | toggle mode |
<!-- END GENERATED -->
