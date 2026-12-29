# AI Providers

Perles runs each orchestration agent (coordinator, worker, observer) as a headless command-line AI tool. Six providers are supported: `claude`, `amp`, `codex`, `gemini`, `opencode` and `cursor`. This page describes, for each one, the CLI it runs, how it is signed in, its config keys and default model, how perles hands it the MCP tools, and what it can't do.

## Configuration

Pick a provider per role with `orchestration.coordinator_client`, `orchestration.worker_client` and `orchestration.observer_client` (the observer runs only when `observer_enabled: true`). You can mix providers, for example `cursor` for the coordinator and `claude` for workers:

```yaml
orchestration:
  coordinator_client: cursor
  worker_client: claude
  observer_enabled: true       # optional, defaults to false
  observer_client: cursor      # optional, defaults to claude
  cursor:
    model: composer-1           # any model Cursor supports
```

Each provider has its own settings block under `orchestration` (`claude`, `amp`, `codex`, `gemini`, `opencode`, `cursor`, plus `claude_worker` and `claude_observer`). The full key reference, with types and defaults, is [AI Provider Settings](../configuration/index.md#ai-provider-settings).

### What every provider has in common

- **Finding the CLI.** Perles checks the provider's known install locations listed below, in order, and then your `PATH` (on Windows the binary name gets a `.exe` suffix). If the CLI isn't found, the agent fails to start with an error listing every path checked.
- **Signing in.** Perles doesn't sign the CLI in for you. Install it and sign in with its own login (or API key) on the machine that runs perles before you start a workflow.
- **Full permissions.** Every agent runs with its CLI's skip-permissions mode, so it never stops to ask for approval. See the cost and permissions warning on [Orchestration](index.md).
- **MCP tools.** Each agent reaches perles' MCP server over HTTP: the coordinator as `perles-orchestrator` (`/mcp`), a worker as `perles-worker` (`/worker/<id>`; Gemini and Cursor name it after the worker ID, e.g. `perles-worker-1`) and the observer as `perles-observer` (`/observer`). Each provider gets that server in its own format, described in its section.
- **System prompt.** Only Claude Code takes the system prompt as a separate flag (`--append-system-prompt`). Every other provider receives it in front of the prompt, separated by a blank line.
- **`BEADS_DIR`.** When perles has a beads directory, each agent gets it in `BEADS_DIR`, so `bd` commands the agent runs use the same workspace.

## Claude

| | |
|---|---|
| CLI binary | `claude` (Claude Code). Known locations: `~/.claude/local/claude`, `~/.claude/claude`, then `PATH` |
| Auth | Claude Code's own login. Variables such as an API key can be passed with `claude.env` (coordinator and workers only: the observer gets no custom environment variables) |
| Config keys | `claude.model`, `claude.env`; `claude_worker.model` and `claude_worker.env` for workers; `claude_observer.model` for the observer |
| Default model | `claude-opus-5-5` (aliases such as `opus`, `sonnet` and `haiku` also work) |
| MCP delivery | `--mcp-config` with a JSON document: `{"mcpServers":{"<name>":{"type":"http","url":"..."}}}` |
| Headless flags | `--print --output-format stream-json --verbose --dangerously-skip-permissions`; `--resume <session-id>` for follow-up messages |
| Limitations | None beyond the shared ones. Claude Code is the only provider that honors tool allow/deny lists (perles blocks `AskUserQuestion` in headless mode) |

`claude.env` values expand `$VAR` and `${VAR}` from perles' own environment. When `claude_worker.env` has at least one entry, workers use the `claude_worker` block instead of `claude` (the maps are not merged).

## Amp

| | |
|---|---|
| CLI binary | `amp`, found on `PATH` only |
| Auth | Amp's own login |
| Config keys | `amp.model`, `amp.mode` |
| Default model | `opus`. Set `amp.model: sonnet` to pass `--use-sonnet`; any other value uses Amp's default |
| Mode | `amp.mode` (`free`, `rush`, `smart`; default `smart`) is passed as `-m <mode>` |
| MCP delivery | `--mcp-config` with a JSON map of servers without the `mcpServers` wrapper: `{"<name>":{"url":"..."}}` |
| Headless flags | `--dangerously-allow-all --no-notifications --no-ide --stream-json -x`; follow-up messages use `threads continue <thread-id>` |
| Limitations | No tool allow/deny lists |

## Codex

| | |
|---|---|
| CLI binary | `codex` (OpenAI Codex CLI), found on `PATH` only |
| Auth | Codex's own login |
| Config keys | `codex.model` |
| Default model | `gpt-6-sol` (any Codex model ID is passed through, e.g. `gpt-6-luna`) |
| MCP delivery | One `-c` flag per server, in TOML: `-c mcp_servers.<name>={url="..."}` |
| Headless flags | `exec --json -m <model> -s danger-full-access -C <workdir>`; follow-up messages use `exec --json resume <session-id> --dangerously-bypass-approvals-and-sandbox` |
| Limitations | `codex exec resume` accepts no `-m`, `-s` or `-C`, so a resumed session can't change its model or work directory, and it gets `--dangerously-bypass-approvals-and-sandbox` instead of `-s`. No tool allow/deny lists |

## Gemini

| | |
|---|---|
| CLI binary | `gemini` (Gemini CLI, `npm install -g @google/gemini-cli`). Known locations: `~/.npm/bin/gemini`, `/opt/homebrew/bin/gemini`, `/usr/local/bin/gemini`, then `PATH` |
| Auth | Checked before every spawn, in order: the Google login Gemini CLI saves in `~/.gemini/oauth_creds.json` (under `GEMINI_CLI_HOME` when that is set), then `GEMINI_API_KEY`, then `GOOGLE_API_KEY`. With none of them the agent fails with `gemini: no authentication found` |
| Config keys | `gemini.model` |
| Default model | `gemini-3.8-flash` (set e.g. `gemini-3.1-pro-preview` to override) |
| MCP delivery | Merged into `{workDir}/.gemini/settings.json` as `{"mcpServers":{"<name>":{"httpUrl":"..."}}}` before each spawn. Each worker has its own entry, named `perles-<worker-id>` (e.g. `perles-worker-1`) |
| Headless flags | `-m <model> --allowed-mcp-server-names <names> --yolo --output-format stream-json`; follow-up messages add `--resume <session-id>` and pass the prompt with `-p` |
| Limitations | One shared `settings.json` per work directory: perles re-indents it with two spaces, and entries from earlier runs are never removed. MCP servers from Gemini extensions or system settings aren't available to agents (see below). No tool allow/deny lists |

With `GEMINI_FORCE_ENCRYPTED_FILE_STORAGE=true`, Gemini CLI keeps the Google login in the OS keychain or an encrypted file, which perles can't check, so it starts the agent and leaves a missing login for Gemini to report.

The `settings.json` merge works like [Cursor's](#how-the-current-solution-works): it keeps your other settings and servers with their values and in their order, holds an advisory lock (kept outside the work directory) for the whole read-merge-write, and replaces the file atomically. An empty file counts as no file. If the existing file isn't a JSON object (comments included), or its `mcpServers` isn't an object, perles leaves it alone and the agent fails to spawn; fix or delete the file.

Gemini connects to every server in the file, so perles passes `--allowed-mcp-server-names` with the agent's own server plus the servers you define in the workspace and user (`~/.gemini/settings.json`) settings, minus any that `mcp.allowed` or `mcp.excluded` rule out there. An agent therefore never gets the tools of the coordinator or of another worker. Names starting with `perles-` are reserved for perles' own servers. User settings that aren't plain JSON are skipped with a warning in the debug log.

## OpenCode

| | |
|---|---|
| CLI binary | `opencode`. Known locations: `~/.local/bin/opencode`, `/opt/homebrew/bin/opencode`, `/usr/local/bin/opencode`, then `PATH` |
| Auth | OpenCode's own provider login |
| Config keys | `opencode.model` |
| Default model | `anthropic/claude-opus-5-5` |
| MCP delivery | The `OPENCODE_CONFIG_CONTENT` environment variable: `{"mcp":{"<name>":{"type":"remote","url":"..."}},"permission":{"*":{"*":"allow"}}}`. Each process gets its own config, so nothing is written to disk |
| Headless flags | `run --format json --model <model>`; follow-up messages add `--session <session-id>` |
| Limitations | OpenCode has no skip-permissions flag, so the config above allows every permission instead. No tool allow/deny lists |

## Cursor

| | |
|---|---|
| CLI binary | `cursor-agent` (install from <https://cursor.com/install>). Known locations: `~/.local/bin/cursor-agent`, `/opt/homebrew/bin/cursor-agent` (Apple Silicon Mac), `/usr/local/bin/cursor-agent` (Intel Mac / Linux), then `PATH` |
| Auth | Cursor Agent's own login |
| Config keys | `cursor.model` |
| Default model | None: an empty `cursor.model` passes no `--model`, so Cursor uses its own default |
| MCP delivery | Merged into `{workDir}/.cursor/mcp.json` before each spawn (see [MCP configuration](#mcp-configuration-file-based)) |
| Limitations | No token or cost reporting, no tool filtering, and one shared MCP config file per work directory (see [Known limitations](#known-limitations)) |

### How It Works

#### Headless Mode

Cursor Agent runs in headless mode with structured JSON output:

```bash
cursor-agent --print --output-format stream-json --model <model> --force --approve-mcps "prompt"
```

Key flags:

- `--print`: non-interactive mode for automation
- `--output-format stream-json`: structured JSONL for parsing
- `--model`: model selection (e.g. `composer-1`), omitted when `cursor.model` is empty
- `--resume <id>`: resume an existing session
- `--force`: allow file modifications without confirmation
- `--approve-mcps`: auto-approve MCP servers (added automatically)

#### MCP Configuration (File-Based)

Cursor CLI does not accept `--mcp-config` as a command-line flag. It reads MCP server configuration from `.cursor/mcp.json` in its working directory.

Before spawning `cursor-agent`, Perles:

1. Generates the MCP config JSON pointing to the orchestration HTTP server
2. Writes it to `{workDir}/.cursor/mcp.json`
3. Merges with any existing user-defined servers in that file
4. Passes `--approve-mcps` so Cursor connects without interactive approval

The generated config looks like:

```json
{
  "mcpServers": {
    "perles-orchestrator": {
      "url": "http://localhost:<port>/mcp"
    }
  }
}
```

Workers and the observer get their own MCP entries pointing to role-specific endpoints. Each worker uses a unique server name (e.g., `perles-worker-1`, `perles-worker-2`) so multiple workers can coexist in the same file. The observer uses `perles-observer`.

#### System Prompt

Cursor does not support `--append-system-prompt`. The system prompt is prepended to the main prompt with a blank line separator, the same approach the other non-Claude providers use.

#### Session Resumption

Cursor supports session resumption via `--resume <session-id>`. The session ID is extracted from the `init` event in the stream-json output. Every follow-up message to an existing process (user input, inter-agent messages, health-check nudges) re-spawns `cursor-agent` with `--resume <session-id>`. Resuming a paused workflow continues the same sessions; for a workflow restored from disk, the session IDs saved in its session metadata are restored first.

Context-exhaustion recovery does not resume. An exhausted coordinator is replaced with a fresh session and a handoff prompt, and an exhausted observer is replaced with a fresh session that recovers from its notes file. An exhausted worker is marked failed so the coordinator can replace it.

### Known Limitations

#### No Token Usage Reporting

Cursor's stream-json output does not include token counts or cost data. The Tokens and Cost fields in the Perles session view show zero. This is a limitation of the Cursor CLI output format: assistant events lack `message.usage`, and result events lack `total_cost_usd` and `modelUsage`.

#### No Tool Filtering

Cursor CLI does not support `--allowed-tools` or `--disallowed-tools`. All tools available to the agent remain enabled. The `DisallowedTools` field in `client.Config` (used to block `AskUserQuestion` in headless mode) is silently ignored.

#### Shared MCP Config File

Claude and Amp pass MCP config via `--mcp-config`, Codex via `-c mcp_servers.*`, and OpenCode via the `OPENCODE_CONFIG_CONTENT` environment variable. Like Gemini (which writes `{workDir}/.gemini/settings.json`), Cursor reads MCP config only from a file in the working directory: `.cursor/mcp.json`. This creates a constraint: all processes in a workflow share the same working directory, so they share a single config file.

##### How the current solution works

Each process writes its MCP server entry to `{workDir}/.cursor/mcp.json` before spawning. The file uses unique server names per process:

- Coordinator: `perles-orchestrator` → `http://localhost:<port>/mcp`
- Worker 1: `perles-worker-1` → `http://localhost:<port>/worker/worker-1`
- Worker 2: `perles-worker-2` → `http://localhost:<port>/worker/worker-2`
- Observer: `perles-observer` → `http://localhost:<port>/observer`

Writes use a read-merge-write pattern: read any existing file, add/overwrite our entries, write back. Everything else in the file is kept: the user's other top-level keys (including nested objects and arrays) and MCP servers stay with their values and in their order, a perles entry already in the file is replaced in place, and new perles entries are appended to `mcpServers`. Repeating a write with the same entries leaves the file byte-identical. The file is replaced atomically (a temp file renamed over it; a symlinked `mcp.json` has its target replaced, and an existing file keeps its permissions). The whole read-merge-write holds an advisory lock (`flock` on Unix, `LockFileEx` on Windows), so two perles processes spawning in the same work directory don't drop each other's entries. The lock file is kept outside the work directory, so it never shows up in `git status`: it is `<user cache dir>/perles/locks/<sha256>.lock` (for example `~/Library/Caches/perles/locks/` on macOS or `~/.cache/perles/locks/` on Linux; `<temp dir>/perles/locks/` when there is no cache directory), named by the SHA-256 of the absolute path of `mcp.json` with symlinks resolved, so a symlinked work directory or `mcp.json` shares the lock of the real file. Perles leaves lock files in place, and a spawn that waits more than 10s for one fails with a `timed out ... waiting for lock file` error naming it. An empty or whitespace-only file counts as no file, and a leading UTF-8 BOM is dropped (the file is written back without it). Otherwise, if the existing file is not a JSON object, or its `mcpServers` is not an object, perles leaves it untouched and the process fails to spawn with a `parsing existing .cursor/mcp.json` error, as Gemini's `settings.json` merge does; fix or delete the file. A process's entry is rewritten before every spawn, including each `--resume`. Each `cursor-agent` process reads the file at startup and, because Perles passes `--approve-mcps`, connects to every server listed in it.

Perles does not enforce role separation, since the MCP endpoints don't check which process is calling. A Cursor worker can therefore use other workers' tools and, when the coordinator also runs on Cursor, coordinator tools via `perles-orchestrator` (likewise observer tools via `perles-observer` when the observer runs on Cursor). Only the prompts keep each agent on its own role's tools.

When running in **worktree mode**, the working directory is the workflow's git worktree (newly created or an existing one you selected), so `.cursor/mcp.json` is written there instead of the main project directory. Perles does not delete worktrees when a workflow ends, so the file stays until you remove the worktree yourself.

Workflows that run at the same time in the same directory (for example, two workflows started with **No Worktree**) also share the file. Their entries have the same names (`perles-orchestrator`, `perles-worker-1`, ...), so each workflow's writes overwrite the other's, and a Cursor process can end up connected to the other workflow's servers. Give each workflow its own worktree to keep the files separate.

Perles never deletes or git-ignores `.cursor/mcp.json`, and writes only add or update entries. Entries from earlier runs (for example a `perles-worker-5` left by a workflow that had more workers) are never removed, so later `cursor-agent` runs also try to connect to those dead servers. Add `.cursor/mcp.json` (or `.cursor/`) to your repo's `.gitignore` so it doesn't show up in `git status` or get committed by agents, and delete the file to clear stale entries. If your repo already tracks `.cursor/mcp.json`, Perles modifies that tracked file, so review diffs before committing.

##### Alternatives explored and rejected

**Per-process HOME directory override.** The idea: create a temporary directory per process, write `.cursor/mcp.json` there, and set `HOME` to the temp directory so cursor reads `~/.cursor/mcp.json` from the isolated location. The process's cwd would remain the real project directory, so file operations would work normally. This failed because cursor-agent's authentication is tied to the real home directory through a mechanism that doesn't follow symlinks or file copies: overriding HOME produces "Authentication required" errors. Even symlinking all files from the real `~/.cursor/` (except `mcp.json`) into the temp directory didn't help; auth appears to depend on the actual HOME path, likely via a platform-specific secret store.

**Per-worker working directories.** Give each worker its own subdirectory so each gets a separate `.cursor/mcp.json`. Rejected because cursor-agent needs the project root as its cwd to read and write code files. Subdirectories break file operations.

**CURSOR_API_KEY with HOME override.** Cursor supports a `CURSOR_API_KEY` environment variable as an alternative to interactive login. Combined with a per-process HOME, this would provide full isolation. Not pursued because it requires users to configure an API key, adding friction that other providers don't impose.
