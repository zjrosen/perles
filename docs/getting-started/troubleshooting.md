# Troubleshooting

This page covers debug mode, the screens perles shows instead of the board, the errors perles prints when it exits at startup, `bd` refusals and workflow warnings. A short FAQ follows.

---

## Debug mode

Start perles with `-d` (or `PERLES_DEBUG=1`) to write a debug log. [Getting Started › Debug Mode](index.md#debug-mode) has the commands.

- The log goes to `debug.log` in the directory you started perles from, or to the path in `PERLES_LOG`. Perles appends to the file and never truncates it.
- `perles daemon -d` writes the same log.
- The log records what perles resolved at startup (the beads directory, the backend, the Dolt connection or the embedded snapshot reader) and the details behind many error toasts.

### Log overlay

In debug mode, press `ctrl+x` to open the log overlay on top of the current mode. Without debug mode, `ctrl+x` does nothing.

![Log overlay](../assets/debug-logs-overlay.png)

| Key | Action |
|-----|--------|
| `d` | Show debug messages and above (the default) |
| `i` | Show info messages and above |
| `w` | Show warnings and errors |
| `e` | Show errors only |
| `c` | Clear the overlay (the log file is unchanged) |
| `j` / `k` or `↓` / `↑` | Scroll down / up |
| `g` / `G` | Go to the top / bottom |
| `ctrl+x` or `esc` | Close the overlay |

The startup screens below aren't part of the board, so the overlay isn't available on them. Read `debug.log` instead: each screen logs why it was shown.

---

## Startup screens

When perles can't open the board, it shows a full-screen explanation instead, headed "Oh no! Looks like there's a break in the chain!". Press `q` or `esc` to quit, fix the problem, then start perles again. [Backends](backends.md) explains how perles reads each kind of workspace.

### No .beads directory found

The screen says "No .beads directory found in the current directory." Perles shows it when the beads directory doesn't exist, or it holds none of the files `bd` recognizes as a workspace: `metadata.json`, `config.yaml`, or a Dolt data directory (`embeddeddolt/` or `dolt/`).

To fix it:

- Run perles from the project directory (the one that contains `.beads/`), or point perles at it with `-b`/`--beads-dir`, the `BEADS_DIR` environment variable or `beads_dir` in your config. They are checked in that order, so a `BEADS_DIR` left set in your shell wins over `beads_dir`.

### Outdated beads database

The screen says "Your beads database version (…) is older than required version (1.0.0)." Perles shows it for a server-mode database older than beads v1.0.0, or one whose version it can't read (shown as `unknown`).

Upgrade `bd`, back up `.beads` (`bd backup sync`; from bd 1.4 the migration is one-way), then update the database:

```bash
bd migrate schema
bd migrate
```

If `bd` says an explicit migration is required, follow the [cross-era upgrade guide](https://github.com/gastownhall/beads/blob/main/docs/getting-started/upgrading.md#cross-era-upgrades) in the beads docs.

### Dolt server unreachable

The screen says "Could not connect to the Dolt server at" and the address perles tried, then the connection error. For example, with a stopped bd-managed server:

```text
Could not connect to the Dolt server at 127.0.0.1.
no Dolt server port found (.beads/dolt-server.port is missing)

Start the server for this project with:

bd dolt start
```

- For a server that `bd` runs for this project, run `bd dolt start` in the project, then start perles again.
- For a server someone else runs, or one on another machine, make sure it is running and reachable from here. If it moved, check the `BEADS_DOLT_SERVER_*` variables and `.beads/metadata.json`.

[How perles finds the Dolt server](backends.md#how-perles-finds-the-dolt-server) lists where the host and port come from, and [Environment Variables](../configuration/index.md#environment-variables) lists the connection variables.

### Unsupported workspace

These screens name a workspace perles can't read, or one it refused to connect to, and say what to run instead.

#### Embedded Dolt: bd not found

"Perles reads this embedded Dolt project through bd, but can't find bd:" followed by bd's error with the command that failed, for example `bd export failed: bd CLI not found on PATH`.

Install bd v1.0.5 or newer, put it on your `PATH` and start perles again.

#### Embedded Dolt: bd too old

"Perles reads this embedded Dolt project through bd, but can't use this bd:" followed by `embedded workspaces need bd >= 1.0.5 (found …)`. The text says `could not read the bd version` instead when `bd context` failed or reported no version.

Install or upgrade bd to v1.0.5 or newer. If your bd is already new enough, run `bd context --json` in the project to see why it fails.

#### Embedded Dolt: bd failed

"Perles reads this embedded Dolt project through bd, but bd failed:" followed by bd's error, which starts with the bd command, for example `bd export failed:`. For a failure perles recognizes, perles puts a hint before bd's own text, in the form `bd <command> failed: <hint> — <bd's text>`, for example for a database that needs `bd migrate schema` (see [bd error hints](#bd-error-hints)).

Fix the problem the screen names and start perles again. A `timed out after 30s` error usually means another process held the database lock; retry once it finishes.

#### Embedded Dolt: workspace can't be opened

"Perles reads this embedded Dolt project through bd, but can't open it:" followed by the error, for example when the embedded database under `.beads/embeddeddolt/` or its `manifest` can't be found.

Fix the problem the screen names and start perles again.

All four embedded screens then offer moving the project to Dolt server mode, which perles reads directly. [Backends › When perles can't read the workspace](backends.md#when-perles-cant-read-the-workspace) summarizes the causes and [Switching to server mode](backends.md#switching-to-server-mode) has the steps.

#### Proxied-server mode

"This project uses Dolt proxied-server mode, which perles can't read yet." Switch the project to server mode:

```bash
bd dolt stop
bd migrate from-proxied-server-to-server
```

The migration is experimental in bd. It rewrites `dolt_mode` in the committed `.beads/metadata.json`, so other clones switch when they pull.

#### HTTP backend (bd connect)

"This project is attached to a remote bd serve over HTTP (bd connect)." Run perles in the workspace that `bd serve` is serving, or detach this one and restore its previous backend with `bd connect --clear`.

#### Historical SQLite

"This project still keeps its beads in SQLite." Beads moved to Dolt in v0.58, and current `bd` refuses such a workspace until it is migrated. Keep `.beads` unchanged and follow the sealed SQLite bridge in the beads [cross-era upgrade guide](https://github.com/gastownhall/beads/blob/main/docs/getting-started/upgrading.md#cross-era-upgrades). Perles can read the project once it is on Dolt.

#### Unknown storage backend

"This project uses the "…" storage backend, which perles can't read." The `backend` in `.beads/metadata.json` (or the backend `bd context` reports) is neither Dolt nor one of the kinds above. Check that value, or see the beads [upgrade guide](https://github.com/gastownhall/beads/blob/main/docs/getting-started/upgrading.md).

#### Dolt server not confirmed

"Perles did not connect to this project's Dolt server:" followed by the reason. Perles refused a server on another machine that only the project's files name, because it would have sent the Dolt password there, or a host or socket that isn't a plain address.

Check where the server is set (`.beads/metadata.json`, `.beads/config.yaml`). If it is the one you mean, name it in your shell and start perles again:

```bash
export BEADS_DOLT_SERVER_HOST=<host>
```

A `bd` command run with it set also records the server as trusted for the project. See [Confirming a remote server](backends.md#confirming-a-remote-server).

Two reasons concern the Unix socket in `BEADS_DOLT_SERVER_SOCKET`, and naming the host doesn't fix them:

- `unix socket "…" is owned by uid …, not current uid …`: perles won't send the password through another user's socket. Use a socket that your user owns.
- `stat unix socket "…": …`: perles couldn't check who owns the socket. Fix the path or its permissions.

---

## Startup errors

Some problems stop perles before any screen, with an `Error:` line on the terminal:

| Error | Fix |
|-------|-----|
| `invalid view configuration: …` | Fix the named view or column under `views:` in your [config](../configuration/index.md) |
| `invalid orchestration configuration: …` | Fix the named key under `orchestration:` |
| `invalid keybindings configuration: …` | Fix `ui.keybindings` (see [Configuration](../configuration/index.md)) |
| `invalid actions configuration: …` | Fix the named action under `ui.actions` (see [User-Defined Actions](../configuration/index.md#user-defined-actions)) |
| `invalid sound configuration: …` | Fix the `override_sounds` path: a `.wav` file of 1MB or less under `~/.perles/sounds/` (see [Sound Configuration](../configuration/index.md#sound-configuration)) |
| `opening the beads project: unknown backend: …` | Set `backend:` in your config to `beads` (the default) or `beads_rust` |
| `opening the beads project: beads_rust backend: database … not found` | `backend: beads_rust` needs `.beads/beads.db`. Run `br init`, or remove `backend:` if this is a beads (`bd`) project |
| `opening the beads project: …` | Fix the problem the message names, such as an unreadable `.beads/metadata.json` |
| `compatibility check: br CLI not found in PATH: …` | With `backend: beads_rust`, install `br` and put it on your `PATH` |

An invalid `theme` section doesn't stop perles: it starts with the default theme and shows a "Theme config ignored: …" toast.

---

## bd error hints

Perles writes through `bd`, which can refuse a write. The refusal shows up as an error toast, such as `Save failed:`, `Create failed:`, `Delete failed:` or `Comment failed:`, followed by `bd <command> failed:` and bd's own text. For the refusals below perles puts a hint first, in the form `bd <command> failed: <hint> — <bd's text>`. The same hints appear on the [bd failed](#embedded-dolt-bd-failed) screen when `bd` refuses to read an embedded workspace.

| Hint | What to do |
|------|------------|
| `` beads database needs a one-way schema migration: back up .beads, then run `bd migrate schema` `` | Back up `.beads`, then run `bd migrate schema` |
| `` beads database needs a schema migration, and only one clone of its Dolt remote may run it: run `bd migrate schema` in a terminal and follow the steps bd prints for this clone `` | The database syncs with a Dolt remote, so a plain `bd migrate schema` doesn't migrate it. Run it anyway: bd then prints the step for this clone. One clone migrates with `bd migrate schema --force` and publishes with `bd dolt push`; every other clone, and a clone behind its remote, runs `bd dolt pull` instead. See the beads [upgrade guide](https://github.com/gastownhall/beads/blob/main/docs/getting-started/upgrading.md) |
| `` beads database needs a one-way schema migration, and every client of its Dolt server shares it: upgrade bd on each client, then run `bd migrate schema` once `` | Upgrade `bd` everywhere that uses the shared server, then run `bd migrate schema` from one workspace |
| `bd is older than the beads database: upgrade bd` | Upgrade `bd` |
| `workspace is frozen for a migration: retry once it finishes` | Wait for the migration to finish, then retry |
| `Dolt ≥ 2.6.0 required: upgrade dolt (and restart the Dolt server)` | Upgrade Dolt, then restart the server (`bd dolt stop`, `bd dolt start` for a bd-managed one) |
| `nothing selects server mode for this workspace's .beads/dolt server data: set dolt.mode: server in .beads/config.yaml (or BEADS_DOLT_SERVER_MODE=1)` | Select server mode as the hint says |
| `bd may be waiting on a workspace lock or migrating the database; retry shortly` (after `timed out after …`) | Retry once the other `bd` command finishes |

Other refusals, such as closing an issue that still has open children, show bd's text as it is.

Warnings that `bd` prints on every command are left out of the toast, so that the refusal comes first. These are its warning about a Dolt server started without `secure_file_priv` by an older bd, and its `beads: ignoring …` notices about settings it didn't use. Run any `bd` command in a terminal to see them. The `secure_file_priv` warning goes away once you restart the server: `bd dolt stop && bd dolt start`.

When you save notes that `bd` won't overwrite, perles retries with `--force` if nobody changed them since you opened the issue. If someone did, the save fails with "notes were changed by someone else since this issue was opened; reopen it to see the latest notes, then save again".

---

## Workflows

- **A Dashboard workflow doesn't show up**, or agents call a tool that doesn't exist: search `debug.log` for `skipping invalid workflow` or `workflow template names unknown tools`. [Custom Workflows › Troubleshooting](../orchestration/custom-workflows.md#troubleshooting) explains both.
- **A community workflow doesn't show up:** search `debug.log` for `enabled community workflow not found`, which lists the available IDs. Check the name in `orchestration.community_workflows` (see [Community Workflows](../orchestration/workflows.md#community-workflows)).
- **A workflow is stuck, or the session viewer doesn't load:** see [Daemon and HTTP API › Troubleshooting](../orchestration/daemon.md#troubleshooting).

---

## Upgrading beads

Some screens point to the upgrade guide in the beads repository: the [beads upgrade guide](https://github.com/gastownhall/beads/blob/main/docs/getting-started/upgrading.md). Its [cross-era upgrades](https://github.com/gastownhall/beads/blob/main/docs/getting-started/upgrading.md#cross-era-upgrades) section covers historical SQLite and server-mode workspaces.

---

## FAQ

**The board doesn't show a change I just made.**
In an embedded workspace the board catches up with the next snapshot, usually 1–2 seconds after a write (see [Freshness](backends.md#freshness)). In server mode, `bd dep add` and `bd label add` don't trigger a refresh; press `r`.

**`ctrl+x` does nothing.**
The log overlay exists only in debug mode. Start perles with `-d`.

**Where is `debug.log`?**
In the directory you started perles from, unless `PERLES_LOG` names another path.

**Perles created `.perles/config.yaml` in my project.**
On the first run with no config file anywhere, perles writes the default config there. To share one config across projects, create `~/.config/perles/config.yaml` first (see [Quick Start](index.md#quick-start)).

**Which `bd` and Dolt versions do I need?**
bd v1.0.5 or newer for embedded workspaces, a beads database at v1.0.0 or newer, and Dolt 2.6.0 or newer for server mode. See [Backends](backends.md).

**What should I attach to a bug report?**
Your perles version (`perles --version`), your `bd version`, and the `debug.log` from a run with `-d` that reproduces the problem.
