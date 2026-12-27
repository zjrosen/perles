# Configuration

Perles looks for configuration in these locations (in order of precedence):

1. `--config` / `-c` flag
2. `.perles/config.yaml` (current directory)
3. `~/.config/perles/config.yaml`

Only the first file found is loaded; files are not merged. Options that file leaves out use the defaults listed below.

In `~/.config/perles/`, perles takes the first file named `config` with any extension the config loader knows, and `config.json` and `config.toml` come before `config.yaml`. Whatever its extension, that file is read as YAML, so keep only `config.yaml` in that directory.

`perles init` writes a default `.perles/config.yaml` in the current directory. It fails with `config file already exists: .perles/config.yaml` if that file is already there. Because `.perles/config.yaml` is checked before `~/.config/perles/config.yaml`, a project file created this way takes precedence over your user config in that directory.

Running `perles` with no config file in any of these locations writes the same default `.perles/config.yaml`, but only once the board can start (the beads database opened and passed the version check). Apart from `perles init`, subcommands never create a config file. If `--config` points at a file that doesn't exist, perles starts on the built-in defaults without creating it (saving a view or column change later writes that file).

View and column changes made in the TUI are saved back to the loaded config file.

Some flags override config options: `-b/--beads-dir` overrides `beads_dir`, `-p/--port` (on `perles` and `perles daemon`) overrides `orchestration.api_port`, and `--markdown-style` overrides `ui.markdown_style`.

---

## Configuration Options

### General

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `backend` | string | `"beads"` | Backend data source type (`beads`, `beads_rust`) |
| `beads_dir` | string | `""` | Path to beads database directory. A leading `~` is expanded. Precedence: `-b/--beads-dir` > `BEADS_DIR` env var > `beads_dir` > current directory (`perles daemon` has no `-b` flag) |

### UI

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `ui.show_counts` | bool | `true` | Show issue counts in column headers |
| `ui.show_status_bar` | bool | `true` | Show status bar at bottom |
| `ui.vim_mode` | bool | `false` | Vim support for all textarea inputs |
| `ui.markdown_style` | string | `"dark"` | Markdown rendering style for issue descriptions (`dark`, `light`). Perles doesn't check the value: it is handed to the glamour renderer as a style name or the path of a glamour JSON style file. A value glamour can't load leaves descriptions as plain text |
| `ui.keybindings.search` | string | `"ctrl+space"` | Keybinding to switch between kanban and search mode |
| `ui.keybindings.dashboard` | string | `"ctrl+o"` | Keybinding to open the dashboard from kanban mode (leave it with `q` or `esc`) |

The keybinding values are trimmed and lowercased, then each must have one of these forms, or perles refuses to start with `invalid keybindings configuration: ...`:

- A single character: `a`-`z`, `0`-`9`, `/`, `[`, `]`, `\`, `^`, `_`, `?` or `@`.
- `ctrl+` followed by `a`-`z`, `@`, `[`, `]`, `\`, `^` or `_`. `ctrl+space` is accepted too (it is the same key as `ctrl+@`).
- `alt+` followed by `a`-`z`.
- `enter`, `esc`, `tab`, `space`, `backspace`, `shift+tab`, or `f1` through `f12`.
- `up`, `down`, `left`, `right`, `home`, `end`, `pgup`, `pgdown`, or `ctrl+` followed by one of the first six.

They also can't use the reserved keys `q`, `ctrl+c`, `esc`, `?`, or `enter`, and the two can't share a key.

### Views

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `views` | list | one `Default` view with the Blocked, Deferred, Ready, In Progress and Closed columns | Board views, each with a `name` and a list of `columns`. See the [Example Configuration](#example-configuration) |
| `views[].name` | string | required | View name |
| `views[].columns` | list | `[]` | The view's columns. An empty list shows an empty board |
| `views[].columns[].name` | string | required | Column header |
| `views[].columns[].type` | string | `"bql"` | `bql` or `tree`; any other value is a configuration error |
| `views[].columns[].query` | string | required for `bql` | [BQL](../bql/index.md) query that selects the column's issues |
| `views[].columns[].issue_id` | string | required for `tree` | Root issue of a [tree column](../usage/kanban.md#tree-columns) |
| `views[].columns[].tree_mode` | string | `"deps"` | Tree columns: `deps` (dependencies) or `child` (parent-child hierarchy; `children` is accepted too). Any other value shows dependencies |
| `views[].columns[].color` | hex | `""` | Column header color, e.g. `"#10B981"` |

A view without a `name`, a column without a `name`, a `bql` column without a `query` and a `tree` column without an `issue_id` each stop perles at startup with `invalid view configuration: ...`.

### Theme

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `theme.preset` | string | `""` | Theme preset name (see [Theming](theming.md)) |
| `theme.mode` | string | `""` | Currently ignored (kept for backward compatibility). Use a light preset such as `catppuccin-latte` for light terminals |
| `theme.colors.*` | hex | varies | Individual color token overrides |

An unknown preset, unknown color token, or invalid hex value makes perles ignore the whole `theme` section and use the default theme. Startup continues and a `Theme config ignored: ...` warning toast is shown.

### Orchestration

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `orchestration.coordinator_client` | string | `client`, else `"claude"` | AI client for coordinator: `claude`, `amp`, `codex`, `gemini`, `opencode`, `cursor` |
| `orchestration.worker_client` | string | `client`, else `"claude"` | AI client for workers: `claude`, `amp`, `codex`, `gemini`, `opencode`, `cursor` |
| `orchestration.client` | string | `""` | Legacy fallback client for both roles, used only when `coordinator_client` / `worker_client` are unset. The generated config sets both explicitly, so remove those lines for `client` to take effect |
| `orchestration.observer_client` | string | `"claude"` | AI client for the [observer](../orchestration/index.md#observer): same options as `worker_client`. Doesn't fall back to `client` or `worker_client` |
| `orchestration.observer_enabled` | bool | `false` | Add a passive [observer](../orchestration/index.md#observer) agent to each workflow |
| `orchestration.api_port` | int | `0` | HTTP API server port (`0` = auto-assign) |
| `orchestration.community_workflows` | list | `[]` | Community workflow IDs to enable |
| `orchestration.workflows` | list | `[]` | Chat panel workflow overrides, each matched by `name` (case-insensitive): `enabled: false` hides the workflow, `description` replaces its description. Applies to the chat panel Workflows tab and the chat section of `perles workflows`, not to dashboard templates |
| `orchestration.session_storage.base_dir` | string | `$HOME/.perles/sessions` | Root directory for session storage. A leading `~` is expanded; the result must be an absolute path, or perles refuses to start. The browser session viewer (`o` in the dashboard) reads sessions from this directory too |
| `orchestration.session_storage.application_name` | string | derived | Application directory name for sessions: `{base_dir}/{application_name}/{YYYY-MM-DD}/{session-id}/`. Default: the git `origin` repo name, else the workflow's working directory name (`perles daemon` always uses the directory name). With `flags.session-persistence`, it is also the project key for persisted dashboard workflows, so changing it hides workflows saved under the old name |
| `orchestration.templates.document_path` | string | `"docs/proposals"` | Base path for generated workflow documents. It must be a relative path (no leading `/` or drive letter such as `C:`) with no `..` segment, or perles refuses to start |
| `orchestration.timeouts.worktree_creation` | duration | `"30s"` | Timeout for git worktree creation |
| `orchestration.turn_idle_timeout` | duration | `"15m"` | Stop a turn whose AI CLI writes no output for this long; the turn fails "timed out" (the CLI's whole process tree is stopped). Applies to every process: coordinator, workers, observer and the chat panel. A timed-out worker's task is released so it can be reassigned. `0` disables it (with `turn_max_duration` also `0`, a hung CLI keeps its turn forever); a negative value is a configuration error, in the TUI and in `perles daemon`. Keep it above the longest silent tool call (a foreground Bash command can run up to 10 minutes without output) |
| `orchestration.turn_max_duration` | duration | `"0"` (off) | Stop a turn that runs longer than this, however much output it writes; the turn fails "timed out". `0` disables it; a negative value is a configuration error. Worker turns can legitimately run for tens of minutes, so use a generous value, e.g. `60m` |

The `*_client` settings apply to processes spawned from now on. Each process's client is recorded in its session's `metadata.json` when it is spawned, and resuming a workflow keeps every existing coordinator, worker and observer on its recorded client, with that client's settings above, even after you change `coordinator_client`, `worker_client` or `observer_client`. If a recorded client is no longer known to this perles build, that process starts a new session on the configured client instead (its earlier conversation is not resumed), and the coordinator's resume message lists it. A recorded client whose CLI can no longer start fails that process's resume with an error naming the client; perles does not switch it to another client. Sessions written before perles recorded per-process clients resume with the configured clients, as before.

### AI Provider Settings

Configure model and environment for each AI provider.

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `orchestration.claude.model` | string | `"claude-opus-5-5"` | Claude model to use. An explicit empty value (`model: ""`) means `opus` |
| `orchestration.claude.env` | map | `{}` | Environment variables passed to Claude Code CLI. Values expand `$VAR` and `${VAR}` from perles' own environment (an unset variable becomes empty). Names are passed in upper case |
| `orchestration.claude_worker.model` | string | inherits `claude.model` | Worker-specific Claude model. Only applied when `claude_worker.env` has at least one entry; otherwise the whole `claude_worker` block is ignored |
| `orchestration.claude_worker.env` | map | `{}` | Worker environment variables. When non-empty, workers use the `claude_worker` block instead of `claude`, so this replaces `claude.env` for workers (the maps are not merged). Values expand `$VAR` and `${VAR}` as in `claude.env` |
| `orchestration.claude_observer.model` | string | inherits `claude.model` | Observer-specific Claude model override |
| `orchestration.claude_observer.env` | map | `{}` | Currently ignored: the observer receives no custom environment variables (neither this nor `claude.env`) |
| `orchestration.amp.model` | string | `"opus"` | Amp model (`opus`, `sonnet`) |
| `orchestration.amp.mode` | string | `"smart"` | Amp execution mode (`free`, `rush`, `smart`) |
| `orchestration.codex.model` | string | `"gpt-6-sol"` | OpenAI Codex model |
| `orchestration.gemini.model` | string | `"gemini-3.8-flash"` | Gemini model |
| `orchestration.opencode.model` | string | `"anthropic/claude-opus-5-5"` | OpenCode model |
| `orchestration.cursor.model` | string | `""` | Cursor model (empty = Cursor default) |

### Tracing

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `orchestration.tracing.enabled` | bool | `false` | Enable OpenTelemetry tracing |
| `orchestration.tracing.exporter` | string | `"file"` | Trace exporter (`none`, `file`, `stdout`, `otlp`) |
| `orchestration.tracing.file_path` | string | `$HOME/.config/perles/traces/traces.jsonl` | Output file for the `file` exporter. A leading `~` is expanded |
| `orchestration.tracing.otlp_endpoint` | string | `"localhost:4317"` | Collector endpoint for the `otlp` exporter |
| `orchestration.tracing.sample_rate` | float | `1.0` | Parent-based sampling ratio (`0.0` to `1.0`; `0` is treated as `1.0`) |

Setting only `enabled: true` is enough: spans go to the default `traces.jsonl` file. When enabled, `perles` and `perles daemon` each create one tracer (service name `perles-orchestrator`) at startup and use it for every dashboard or daemon workflow. That covers a span per orchestration command (`command.process.<command_type>`), handler spans (`handler.*`), and coordinator MCP tool calls (`mcp.tool.<tool_name>`). Worker MCP tool calls and the kanban/search chat panel are not traced. Batched spans are flushed on exit.

Exporters:

- `file` appends JSONL spans to `file_path`, creating parent directories as needed.
- `stdout` pretty-prints spans to standard output. In the TUI this garbles the display, so use it only with `perles daemon`.
- `otlp` exports over insecure gRPC to `otlp_endpoint`.
- `none` creates spans but exports nothing.

If tracing is enabled but the tracer can't be created (for example, the trace file can't be opened), startup fails with `creating tracing provider: ...`. When tracing is disabled, nothing is created or exported.

### Feature Flags

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `flags.session-persistence` | bool | `false` | Persist dashboard workflows to SQLite (`~/.perles/perles.db`) across restarts; also enables archiving workflows with `a` in the dashboard. No effect in `perles daemon`, which always keeps workflows in memory |

### Environment Variables

| Variable | Description |
|----------|-------------|
| `BEADS_DIR` | Beads database directory. Overrides `beads_dir`; `-b/--beads-dir` still wins. Perles passes it to `bd` as an absolute path |
| `BEADS_DOLT_SERVER_MODE` | `1` forces Dolt server mode, whatever `dolt_mode` says in `.beads/metadata.json` |
| `BEADS_DOLT_SHARED_SERVER` | `1` or `true` selects bd's shared server (port file under `BEADS_SHARED_SERVER_DIR` or `~/.beads/shared-server`, default port `3308`); also forces server mode. `dolt.shared-server: true` in `.beads/config.yaml` selects the shared server too |
| `BEADS_DOLT_SERVER_HOST` | Dolt server host (default `127.0.0.1`). A non-local host implies server mode |
| `BEADS_DOLT_SERVER_PORT` | Dolt server port; wins over every other port source. Setting it also tells `bd` the server is externally managed, so `bd` stops auto-starting one |
| `BEADS_DOLT_PORT` | Legacy port variable. Like in `bd`, it replaces the port file or a default port, but not a port set in a config file or `.beads/metadata.json` |
| `BEADS_DOLT_SERVER_USER` | Dolt server user (default `root`) |
| `BEADS_DOLT_PASSWORD` | Dolt server password. Without it, perles reads the `[host:port]` section of the beads credentials file (`BEADS_CREDENTIALS_FILE`, default `~/.config/beads/credentials`) |
| `BEADS_DOLT_SERVER_DATABASE` | Dolt database name (default: `dolt_database` in `.beads/metadata.json`, else `beads`) |
| `BEADS_DOLT_SERVER_SOCKET` | Connect through this Unix socket instead of TCP |
| `BEADS_DOLT_SERVER_TLS` | `1` or `true` connects with TLS; any other value connects without it. When unset, `dolt_server_tls` in `.beads/metadata.json` decides |

**Dolt version.** Server mode needs a Dolt SQL server v2.6.0 or newer, as `bd` does. Older servers are unsupported: perles doesn't refuse them, but only notes the version in the [debug log](../getting-started.md#debug-mode).

**How perles finds the Dolt server.** Perles first asks `bd context --json` for the resolved mode, host, port and database. If `bd` is missing, older than v1.0.0 or fails, it resolves them itself in the order `bd` uses:

- **Mode:** `BEADS_DOLT_SERVER_MODE`, the shared-server setting, a non-local host, `dolt_mode` in `.beads/metadata.json`, then `dolt.mode` in `.beads/config.yaml`; otherwise embedded, which perles reads through `bd` instead of a server (see [Embedded Dolt workspaces](#embedded-dolt-workspaces)).
- **Port:** `BEADS_DOLT_SERVER_PORT`, then the `.beads/dolt-server.port` file `bd` writes (only for a local host), then `listener.port` in the Dolt data directory's `config.yaml`, then `dolt.port` in `.beads/config.yaml`, then `dolt_server_port` in `.beads/metadata.json` (deprecated). With no port for a local, bd-run server, perles shows the server-down screen instead of guessing.

**Confirming a remote server.** Like bd 1.4, perles sends the Dolt password (`BEADS_DOLT_PASSWORD` or the credentials file) to a server on another machine only once you have confirmed it, because a cloned repository can name any server in its own files. These checks run only when there is a password to send; with no password, perles connects without them. A server counts as confirmed when `BEADS_DOLT_SERVER_HOST` in your shell names it, when the host comes only from your shell or your user `~/.config/bd/config.yaml` (and `.beads/metadata.json` names none), or when bd has recorded it as trusted for this project in `trusted-endpoints.json` (bd does that the first time a bd command uses a confirmed server). Otherwise perles shows which server it did not connect to. Run any bd command once with `BEADS_DOLT_SERVER_HOST` set, or keep it set. bd keeps `trusted-endpoints.json` in `$XDG_CONFIG_HOME/beads/` when `XDG_CONFIG_HOME` is set, else in `~/.config/beads/` (on Windows, in `%APPDATA%\beads\`), and perles reads it from the same place. A loopback server needs no confirmation. Perles also won't send the password through a Unix socket owned by another user, and doesn't connect. With or without a password, perles refuses a host that is not a plain host name or IP address, and a socket path containing `@`, `(` or `)`.

**`.beads/.env`.** Like `bd`, perles also reads these variables from the workspace's `.beads/.env` when they are not set in your shell. It reads the file the way bd 1.4 does: values are taken literally (a value that uses `$VAR` is ignored), and keys bd refuses from that file are ignored, among them `BEADS_DOLT_SERVER_HOST`, `BEADS_CREDENTIALS_FILE`, `BEADS_SHARED_SERVER_DIR`, `BEADS_DOLT_DATA_DIR` and anything ending in `_COMMAND` or `_BIN`. Set those in your shell. Perles uses the file only to find the Dolt server and never passes its values on: `bd` reads the file itself, and AI agents don't see it.

The `BEADS_DOLT_*` variables only matter for the Dolt backend. See [Debug Mode](../getting-started.md#debug-mode) for `PERLES_DEBUG` and `PERLES_LOG`.

---

## Embedded Dolt workspaces

`bd init` creates an embedded Dolt workspace by default. The database lives under `.beads/embeddeddolt/` and runs inside `bd`, with no SQL server. Perles detects such a workspace on its own (there is nothing to configure) and reads it through `bd`, which must be v1.0.5 or newer and on your `PATH`.

**How it works.** Dolt's embedded engine holds an exclusive lock on the database for as long as a process has it open, and `bd` waits for that lock with no time limit. So perles never opens the database itself:

- To read, perles runs a few short `bd --readonly` commands: `export --all`, `blocked --json`, and `statuses --json` when the workspace uses custom statuses. Each is limited to 30 seconds. Perles loads their output into a fresh in-memory snapshot, swaps it in, and runs every BQL query against it.
- Writes go through `bd`, as in server mode.
- The lock is held only while one of those commands runs. Between rebuilds no perles process holds it, so `bd`, and agents running `bd`, never wait on an idle perles.

**Freshness.** Perles watches the database's `noms/manifest` file, which `bd` rewrites on every command, reads included. It rebuilds only when the file's contents change. So plain reads such as `bd list` and `bd show` cause no rebuild, while every write does, `bd dep add` and `bd label add` included. A command that reads but also writes, such as `bd ready` waking deferred issues or a database migration, changes the file and correctly triggers a rebuild. (Server mode watches `.beads/last-touched` instead, which those two commands don't update.)

- After a write, from perles or anywhere else, the board shows the change once the next snapshot lands: usually 1–2 seconds later, longer under sustained writes. Until then, queries return the previous snapshot.
- A comment you add in perles shows up in the issue's comments right away. Board queries catch up with the next snapshot.
- Rebuilds are paced. After each one, perles waits at least 2 seconds, or twice as long as the rebuild took if that is longer, before it starts another. Under sustained writes this keeps perles' share of the lock to about a third. A quiet workspace causes no rebuilds at all.
- If a rebuild fails (for example, because another process held the lock past the 30-second limit), perles keeps serving the last snapshot and writes the error to the [debug log](../getting-started.md#debug-mode). It retries on the next change in the workspace (any `bd` command), a perles write, or `r`, but never sooner than the longest of 2 seconds, twice the failed rebuild's duration, or the backoff (5 seconds after the first failure, doubling up to 2 minutes). `r` resets the backoff but not the pacing, so after a 30-second lock timeout it retries about a minute later.
- The watcher normally waits for 500ms without a change before it reacts. Agents writing every second or so never leave it such a pause, since `bd` rewrites the file throughout each command, so while the file keeps being rewritten it also reacts within about 2 seconds of a rewrite, every 2 to 2.5 seconds (and still rebuilds only if the contents changed). The board therefore keeps refreshing under sustained writes, as often as pacing allows, instead of waiting for the writes to stop. Rebuilds slow down while they wait on the writes for the lock, and pacing then waits twice as long, so under heavy writes the board refreshes less often than every 2 seconds.

**Workspace size.** Rebuilds take longer as the workspace grows, and while perles rebuilds, `bd` commands from agents wait for the lock, so their slowest runs get slower. About 5,000 issues is the comfortable size for an embedded workspace with agents writing concurrently. Above that, use server mode.

**Blocked and ready.** Perles never computes `blocked` itself. It takes its answers from `bd`'s stored `is_blocked` flags, which server mode reads directly, so `blocked = true` and `ready = true` match server mode except for the stale-flag case below (see [Blocked and Ready](../bql/index.md#blocked-and-ready)).

- On bd older than 1.4.0, the flags come from the `bd blocked --json` listing. That gives one difference from server mode: an issue whose flag is set but for which bd can't name a blocker (a stale flag) isn't listed, so it isn't blocked. Repair stale flags with `bd recompute-blocked` / `bd doctor --fix` where available (`bd recompute-blocked` exists in bd v1.3.2 but not in v1.0.5).
- bd 1.4.0 and later (from v1.4.0-rc.1) have `bd blocked --flags --raw`, which reports the stored flags exactly, stale ones included. Perles checks for it once per session and uses it when it is there. On older bd the check costs at most one rejected `bd` call.
- With bd 1.4.0 and later, an issue blocked by an `external:` dependency that bd's external-dependency policy counts as unsatisfied is blocked and not ready, as in `bd ready` (see [External dependencies](../bql/index.md#blocked-and-ready)). When the workspace has such a dependency, each rebuild runs one more `bd --readonly blocked --json` for bd's verdict.

**`export.exclude_owners`.** bd's `export.exclude_owners` and `export.exclude_owner` settings (bd v1.3.0 and newer; the retracted v1.2.1 had them, the v1.2.2 recovery release does not) leave issues out of `bd export` by `created_by`. Perles overrides both for its own export only, through bd's `BD_EXPORT_*` environment variables, so the board shows every issue. Your `.beads/config.yaml` and your own `bd export` runs are unchanged. A value stored in the database's config table rather than in `config.yaml` is not overridden (no `bd` command writes one there).

**bd v1.0.5.** Embedded workspaces work on the minimum version, which differs from current bd in a few ways:

- Its `bd ready` leaves out issues in a custom status of category `active`. Perles counts them as ready, as `bd ready` does from bd v1.3.1.
- Its `bd list --all` includes wisps (ephemeral issues). Perles never shows wisps, on any bd version.
- It has no `export.exclude_owners` (bd v1.3.0 and newer have it), so there is nothing to override.
- An epic can only be blocked by another epic.

**When perles can't read the workspace.** If the snapshot reader can't start, perles shows a screen with the cause and its fix instead of the board, followed by the steps to switch to server mode:

| Cause | Fix |
|-------|-----|
| `bd` is not on your `PATH` | Install bd v1.0.5 or newer and put it on your `PATH` |
| `bd` is older than v1.0.5, or its version can't be read | Upgrade `bd` |
| `bd` fails, for example because the database needs a schema migration | The screen shows bd's error and a hint, here to run `bd migrate schema` |
| The embedded database or its `manifest` can't be found, or perles can't load bd's output | Fix the problem the screen names |

Then start perles again. `perles daemon` builds no snapshot until something queries the workspace, so it starts without running `bd export`, and a read error shows up on that first query instead.

**Switching to server mode.** In server mode perles queries the Dolt server directly, with no snapshot to rebuild, so it is recommended for very large or write-heavy multi-agent workspaces. `bd init --server` refuses a project that already has issues, so move an existing one with a backup:

```bash
# In the embedded project
bd backup init <backup-dir> && bd backup sync

# In a new directory
bd init --server
bd backup restore --force <backup-dir>
```

---

## Example Configuration

```yaml
# Backend data source
# backend: beads

# Path to beads database directory (default: current directory)
# beads_dir: /path/to/project

# UI settings
ui:
  show_counts: true
  show_status_bar: true
  vim_mode: false
  # keybindings:
  #   search: ctrl+space
  #   dashboard: ctrl+o

# Theme (use a preset or customize colors)
theme:
  # preset: catppuccin-mocha
  # colors:
  #   text.primary: "#FFFFFF"
  #   status.error: "#FF0000"

# Board views
views:
  - name: Default
    columns:
      - name: Blocked
        type: bql
        query: "status = open and blocked = true"
        color: "#FF8787"
      - name: Deferred
        type: bql
        query: "status = deferred or status = open and defer_until > now"
        color: "#808000"
      - name: Ready
        query: "status = open and ready = true"
        color: "#73F59F"
      - name: In Progress
        type: bql
        query: "status = in_progress"
        color: "#54A0FF"
      - name: Closed
        type: bql
        query: "status = closed"
        color: "#BBBBBB"

  - name: Bugs Only
    columns:
      - name: Open Bugs
        type: bql
        query: "type = bug and status = open"
        color: "#EF4444"
      - name: In Progress
        type: bql
        query: "type = bug and status = in_progress"
        color: "#F59E0B"
      - name: Fixed
        type: bql
        query: "type = bug and status = closed"
        color: "#10B981"

  - name: By Team
    columns:
      - name: Backend Team
        type: bql
        query: 'status = open and metadata.team = "backend"'
        color: "#73F59F"
      - name: Frontend Team
        type: bql
        query: 'status = open and metadata.team = "frontend"'
        color: "#54A0FF"
      - name: Unassigned
        type: bql
        query: 'status = open and metadata.team = nil'
        color: "#BBBBBB"

  - name: Work
    columns:
      - name: Current
        type: tree
        issue_id: bd-123
        tree_mode: child
        color: "#EF4444"

# AI Orchestration settings
orchestration:
  coordinator_client: claude
  worker_client: claude
  # observer_client: claude
  # observer_enabled: false
  # api_port: 0
  claude:
    model: claude-opus-5-5
    # env:
    #   CUSTOM_VAR: value
  # claude_worker:          # only used when env has at least one entry
  #   model: sonnet
  #   env:
  #     CUSTOM_VAR: value     # replaces claude.env for workers
  # amp:
  #   model: opus
  #   mode: smart
  # codex:
  #   model: gpt-6-sol
  # gemini:
  #   model: gemini-3.8-flash
  session_storage:
    # base_dir: ~/.perles/sessions
    # application_name: my-project
  templates:
    document_path: docs/proposals
  # turn_idle_timeout: 15m   # 0 disables
  # turn_max_duration: 0     # off; e.g. 60m

# Feature flags
# flags:
#   session-persistence: false
```

---

## User-Defined Actions

User actions allow custom keybindings that execute shell commands with issue context. Actions work in any mode where an issue is selected (kanban, search, search tree sub-mode). They are not available in the dashboard.

Commands are rendered as Go templates and run with `sh -c` in the perles working directory. They are fire-and-forget: perles doesn't wait for them, and their stdout/stderr are discarded.

!!! note
    Config changes require restarting perles to take effect.

### Configuration

```yaml
ui:
  actions:
    issue_action:
      open-claude:
        key: "1"
        command: 'tmux split-window -h claude "Work on {{.ID}}: "{{.TitleText}}'
        description: "Open Claude"
```

`key` and `command` are required; `description` is shown in the help overlay (`?`). See `examples/user-actions.yaml` in the repository for more examples.

### Template Variables

| Variable | Description | Escaped |
|----------|-------------|---------|
| `{{.ID}}` | Issue ID (e.g., "PROJ-123") | No |
| `{{.TitleText}}` | Issue title as a single shell word | Yes (POSIX single-quoted) |
| `{{.Title}}` | Issue title, inserted raw | No |

Any other field makes the action fail with `template rendering failed`, and the command doesn't run.

`{{.TitleText}}` is already wrapped in single quotes (an embedded `'` becomes `'\''`), so use it bare. Don't put it inside `'...'` or `"..."`: that undoes the escaping and lets the title run as shell code. To add fixed text, quote the text separately and place it right next to the variable with no space, as in `"Work on {{.ID}}: "{{.TitleText}}`. `{{.Title}}` is unescaped, so quotes, `$(...)`, backticks, `;`, or newlines in a title can break or change the command.

!!! warning
    `tmux split-window` and `new-window` run a pane command given as one quoted string through `sh -c` again, and `{{.TitleText}}` is only escaped for one shell. Pass the pane command as separate arguments, as in the example above, so tmux runs it directly.

### Allowed Keys

User actions are restricted to numeric keys only: `0` through `9`. This prevents conflicts with built-in keybindings.

---

## Sound Configuration

Perles supports audio feedback for orchestration events. Sounds are enabled by default.

### Available Events

| Event | Description |
|-------|-------------|
| `review_verdict_approve` | Review approved in a cook workflow |
| `review_verdict_deny` | Review denied in a cook workflow |
| `user_notification` | User attention needed (no built-in sound; plays only if `override_sounds` is set) |
| `worker_out_of_context` | Worker ran out of context |
| `coordinator_out_of_context` | Coordinator ran out of context |
| `observer_out_of_context` | Observer ran out of context |
| `workflow_complete` | Workflow completed |

### Example

```yaml
sound:
  events:
    review_verdict_approve:
      enabled: true
      override_sounds:
        - "~/.perles/sounds/checkpoint.wav"
        - "~/.perles/sounds/proceed.wav"  # Multiple = random selection
    workflow_complete:
      enabled: true
      override_sounds:
        - "~/.perles/sounds/complete.wav"
```

`sound` is a top-level key. Config files generated by older versions nested it under `orchestration:`, where it is ignored; move it to the top level for its settings to apply.

| Field | Type | Description |
|-------|------|-------------|
| `enabled` | bool | Whether to play sounds for this event |
| `override_sounds` | list | Custom sound file paths. Multiple = random selection |

Events left out of `sound.events` still play their built-in sound. An event you do list plays only if it sets `enabled: true`: listing it with just `override_sounds` (or with `enabled: false`) silences it.

Each `override_sounds` path may start with `~`, which is expanded to your home directory (`$HOME` and other environment variables are not). Every file must end in `.wav` (any case), exist, resolve (after following symlinks) inside `~/.perles/sounds/`, and be 1MB or smaller. Otherwise `perles` refuses to start with `invalid sound configuration: ...`.
