# Getting Started

## Requirements

- A [beads](https://github.com/gastownhall/beads) project (a `.beads/` directory). beads_rust projects also work if you set `backend: beads_rust` in your [config](configuration/index.md); perles doesn't detect beads_rust on its own.
- Beads v1.0.0 or newer. To upgrade an older database, upgrade `bd`, back up `.beads` (from bd 1.4 the migration is one-way), then run `bd migrate schema` and `bd migrate`. This minimum doesn't apply to beads_rust. For multi-agent orchestration, bd v1.3.2 or newer is recommended.
- The `bd` CLI on your `PATH`, which perles uses to create and update issues and to read embedded Dolt workspaces. With `backend: beads_rust`, perles needs `br` on your `PATH` instead (it writes through `br` and reads `.beads/beads.db` directly); without it, perles exits with `br CLI not found in PATH`.
- Beads in one of these Dolt modes:
    - Embedded Dolt, the `bd init` default, needs bd v1.0.5 or newer. Perles reads it through `bd`, so the board catches up about 1–2 seconds after a write. See [Backends › Embedded Dolt](getting-started/backends.md#embedded-dolt) for how it works and its limits.
    - Dolt server mode (`bd init --server`) with the server running (`bd dolt start`), on Dolt 2.6.0 or newer. Server mode is recommended for very large (over about 5,000 issues) or write-heavy multi-agent workspaces. To move an existing embedded project to it (optional), run `bd backup init <dir>` and `bd backup sync`, then in a new directory `bd init --server` and `bd backup restore --force <dir>`.
- Proxied-server and HTTP (`bd connect`) workspaces aren't supported yet; `bd migrate from-proxied-server-to-server` switches a proxied-server workspace to server mode.
- Go 1.27+ (only for `go install` or building from source; `make install` also needs Node.js/npm)

Instead of the board, perles shows a screen that explains the problem and the fix when (see [Troubleshooting › Startup screens](getting-started/troubleshooting.md#startup-screens) for each one):

- There's no `.beads/` directory ("No .beads directory found").
- The beads database is older than v1.0.0.
- The workspace uses a mode perles can't read: proxied-server, HTTP (`bd connect`), historical SQLite, or a storage backend other than Dolt.
- Perles refuses the Dolt server's address (see [Confirming a remote server](getting-started/backends.md#confirming-a-remote-server)).
- Perles can't read an embedded workspace through `bd`: `bd` is missing, older than v1.0.5 or failing, or the embedded database can't be found or loaded.
- The Dolt server isn't running or can't be reached.

---

## Installation

=== "Homebrew"

    ```bash
    brew tap zjrosen/perles
    brew install perles
    ```

=== "Install script"

    ```bash
    curl -sSL https://raw.githubusercontent.com/zjrosen/perles/main/install.sh | bash
    ```

    The script installs to `~/.local/bin` by default and warns if that directory isn't on your `PATH`. Set `INSTALL_DIR` to install somewhere else (the script falls back to `sudo` if it can't write there), or `VERSION` to install a specific release:

    ```bash
    curl -sSL https://raw.githubusercontent.com/zjrosen/perles/main/install.sh | INSTALL_DIR=/usr/local/bin VERSION=vX.Y.Z bash
    ```

    To upgrade later, run `perles update`. It re-runs the install script, so set `INSTALL_DIR` again if you used a custom location (for example `INSTALL_DIR=/usr/local/bin perles update`). Homebrew users should run `brew upgrade perles`.

=== "Go install"

    Requires Go 1.27+:

    ```bash
    go install github.com/zjrosen/perles@latest
    ```

=== "Build from source"

    ```bash
    git clone https://github.com/zjrosen/perles.git
    cd perles
    make install
    ```

    Requires Go 1.27+ and Node.js/npm (version in `.nvmrc`), because `make install` rebuilds the embedded web session viewer first. The built viewer is committed in `frontend/dist`, so without Node you can run `go install -trimpath .` instead (or `make build-go` to build `./perles` in the repo).

=== "Binary downloads"

    Pre-built binaries for Linux and macOS (Intel and Apple Silicon) are available on the [Releases](https://github.com/zjrosen/perles/releases) page.

    1. Download the archive for your platform
    2. Extract: `tar -xzf perles_*.tar.gz`
    3. Move to PATH: `sudo mv perles /usr/local/bin/`
    4. Verify: `perles --version`

---

## Quick Start

Run `perles` in a directory containing a `.beads/` folder (see [Requirements](#requirements)):

```bash
cd your-project
perles
```

You'll see the default kanban board with five columns: **Blocked**, **Deferred**, **Ready**, **In Progress**, and **Closed**.

If no config file exists yet (no `--config`, no `./.perles/config.yaml` and no `~/.config/perles/config.yaml`), perles writes the default config to `.perles/config.yaml` in the current directory the first time the board opens, and saves column and view changes there. To use one config for all projects instead, create `~/.config/perles/config.yaml` before your first run. See [Configuration](configuration/index.md).

---

## CLI Reference

### Flags

| Flag | Short | Description |
|------|-------|-------------|
| `--beads-dir` | `-b` | Path to beads database directory |
| `--config` | `-c` | Path to config file |
| `--port` | `-p` | Port for the control plane API and web session viewer, which start when you first open the Dashboard (0 = auto-assign; overrides `orchestration.api_port`) |
| `--markdown-style` | | Markdown rendering style: `dark` (default) or `light` (overrides `ui.markdown_style`) |
| `--version` | `-v` | Print version |
| `--help` | `-h` | Print help |
| `--debug` | `-d` | Enable developer/debug mode |

Every subcommand accepts `--config` and `--debug`, though only `perles` and `perles daemon` act on `--debug` (for example `perles daemon -d`). `--beads-dir`, `--port`, `--markdown-style` and `--version` apply only to `perles` itself; some subcommands have their own flags, such as `perles daemon --port` and `perles update --version`.

The beads directory is resolved from `-b`, then the `BEADS_DIR` environment variable, then `beads_dir` in your config, then the current directory. `perles daemon` has no `-b` flag, so use `BEADS_DIR` or `beads_dir` with it.

### Commands

| Command | Description |
|---------|-------------|
| `perles` | Launch the TUI application |
| `perles init` | Create `.perles/config.yaml` in the current directory with default settings (fails if the file already exists) |
| `perles themes` | List available theme presets |
| `perles workflows` | List the workflows offered by the Dashboard's New Workflow dialog and the chat panel's Workflows tab |
| `perles registry:list` | Print workflow registrations as JSON; filter with `-n`/`--namespace` and `-l`/`--label` (repeatable, all labels must match) |
| `perles daemon` | Run the control plane HTTP API and web session viewer without the TUI (`-p`/`--port` overrides `orchestration.api_port`; 0 = auto-assign) |
| `perles update` | Update to the latest release via the install script. If you're already on the latest release it prints "Already on the latest version" and does nothing. `-v`/`--version vX.Y.Z` installs a specific release. For a Homebrew install it only tells you to run `brew upgrade perles` |
| `perles playground` | Interactive playground for UI components and theme tokens (vimtextarea, modals, pickers, tables, etc.) |
| `perles completion <shell>` | Generate a shell completion script (`bash`, `zsh`, `fish`, `powershell`) |
| `perles help [command]` | Show help for perles or for a command (same as `--help`) |

---

## Common Keybindings

Press `?` in any mode for the keys available there. The keys shared by Kanban and Search, such as `ctrl+space` (switch modes), `ctrl+o` (open the [Dashboard](usage/dashboard.md)) and `ctrl+w` (AI chat panel), are listed in [Usage › Common Keybindings](usage/index.md#common-keybindings).

---

## Debug Mode

Debug mode provides logging and debugging tools for troubleshooting.

```bash
# Via flag (-d or --debug)
perles -d

# Via environment variable
PERLES_DEBUG=1 perles

# With custom log path
PERLES_LOG=/tmp/perles.log perles --debug
```

- **Log file**: Output written to `debug.log` (or custom path via `PERLES_LOG`)
- **Log overlay**: Press `ctrl+x` to view logs in-app
- **Lifecycle logging**: Startup and shutdown events are logged

See [Troubleshooting](getting-started/troubleshooting.md#debug-mode) for the log overlay keys and the startup screens.

When reporting bugs, include the `debug.log` file:

1. Run perles with `--debug`
2. Reproduce the issue
3. Attach `debug.log` to your bug report
