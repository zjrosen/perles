# Backends

Perles reads issues from one of three backends:

| Backend | Select it with | Reads | Writes |
|---------|----------------|-------|--------|
| [Embedded Dolt](#embedded-dolt) | Nothing: the `bd init` default, detected on its own | Through `bd` (bd v1.0.5 or newer) | `bd` |
| [Dolt server mode](#dolt-server-mode) | Nothing: detected the way `bd` detects it | Straight from the Dolt SQL server (Dolt 2.6.0 or newer) | `bd` |
| [beads_rust](#beads_rust) | `backend: beads_rust` in your perles [config](../configuration/index.md) | Straight from `.beads/beads.db` | `br` |

The first two are beads (`bd`) workspaces, and need a beads database at v1.0.0 or newer. With the default `backend: beads`, perles decides between embedded and server mode the same way `bd` does (see [How perles finds the Dolt server](#how-perles-finds-the-dolt-server)). Perles never detects beads_rust on its own.

Some beads workspaces aren't supported: proxied-server and HTTP (`bd connect`) workspaces, the historical SQLite backend (removed in bd v0.58) and any storage backend other than Dolt. Perles shows a screen that explains this instead of the board. `bd migrate from-proxied-server-to-server` switches a proxied-server workspace to server mode.

---

## Embedded Dolt

`bd init` creates an embedded Dolt workspace by default. The database lives under `.beads/embeddeddolt/` and runs inside `bd`, with no SQL server. Perles detects such a workspace on its own (there is nothing to configure) and reads it through `bd`, which must be v1.0.5 or newer and on your `PATH`.

Perles never opens the embedded database itself. It runs a few short read-only `bd` commands, loads their output into an in-memory snapshot, and runs every query against that snapshot. Writes go through `bd`, as in server mode. Between rebuilds perles holds no lock on the database, so `bd`, and agents running `bd`, never wait on an idle perles.

??? info "How snapshot reads work"

    Dolt's embedded engine holds an exclusive lock on the database for as long as a process has it open, and `bd` waits for that lock with no time limit. So perles never opens the database itself:

    - To read, perles runs `bd --readonly export --all`, `bd --readonly blocked --json` (`blocked --flags --raw --json` on bd 1.4.0 and later), and `bd --readonly statuses --json` when the workspace uses custom statuses. Each is limited to 30 seconds. Perles loads their output into a fresh in-memory snapshot, swaps it in, and runs every BQL query against it.
    - The lock is held only while one of those commands runs.
    - `perles` builds the first snapshot before the board starts. `perles daemon` builds no snapshot until something queries the workspace, so it starts without running `bd export`, and a read error shows up on that first query instead.

### Freshness

- After a write, from perles or anywhere else, the board shows the change once the next snapshot lands: usually 1–2 seconds later, longer under sustained writes. Until then, queries return the previous snapshot.
- A comment you add in perles shows up in the issue's comments right away. Board queries catch up with the next snapshot.
- Plain reads such as `bd list` and `bd show` cause no rebuild, while every write does, `bd dep add` and `bd label add` included. A quiet workspace causes no rebuilds at all.
- `r` rebuilds right away (within the pacing below) if anything has changed, and resets the retry backoff.

??? info "Rebuild pacing and retries"

    Perles watches the database's `noms/manifest` file, which `bd` rewrites on every command, reads included. It rebuilds only when the file's contents change. A command that reads but also writes, such as `bd ready` waking deferred issues or a database migration, changes the file and correctly triggers a rebuild. (Server mode watches `.beads/last-touched` instead, which `bd dep add` and `bd label add` don't update.)

    - Rebuilds are paced. After each one, perles waits at least 2 seconds, or twice as long as the rebuild took if that is longer, before it starts another. Under sustained writes this keeps perles' share of the lock to about a third.
    - If a rebuild fails (for example, because another process held the lock past the 30-second limit), perles keeps serving the last snapshot and writes the error to the [debug log](index.md#debug-mode). It retries on the next change in the workspace (any `bd` command), a perles write, or `r`, but never sooner than the longest of 2 seconds, twice the failed rebuild's duration, or the backoff (5 seconds after the first failure, doubling up to 2 minutes). `r` resets the backoff but not the pacing, so after a 30-second lock timeout it retries about a minute later.
    - The watcher normally waits for 500ms without a change before it reacts. Agents writing every second or so never leave it such a pause, since `bd` rewrites the file throughout each command, so while the file keeps being rewritten it also reacts within about 2 seconds of a rewrite, every 2 to 2.5 seconds (and still rebuilds only if the contents changed). The board therefore keeps refreshing under sustained writes, as often as pacing allows, instead of waiting for the writes to stop. Rebuilds slow down while they wait on the writes for the lock, and pacing then waits twice as long, so under heavy writes the board refreshes less often than every 2 seconds.

### Workspace size

Rebuilds take longer as the workspace grows, and while perles rebuilds, `bd` commands from agents wait for the lock, so their slowest runs get slower. About 5,000 issues is the comfortable size for an embedded workspace with agents writing concurrently. Above that, use [server mode](#dolt-server-mode).

### Blocked and ready

Perles never computes `blocked` itself. It takes its answers from `bd`'s stored `is_blocked` flags, which server mode reads directly, so `blocked = true` and `ready = true` match server mode except for the stale-flag case below (see [Blocked and Ready](../bql/index.md#blocked-and-ready)).

- On bd older than 1.4.0, the flags come from the `bd blocked --json` listing. That gives one difference from server mode: an issue whose flag is set but for which bd can't name a blocker (a stale flag) isn't listed, so it isn't blocked. Repair stale flags with `bd recompute-blocked` / `bd doctor --fix` where available (`bd recompute-blocked` exists in bd v1.3.2 but not in v1.0.5).
- bd 1.4.0 and later (from v1.4.0-rc.1) have `bd blocked --flags --raw`, which reports the stored flags exactly, stale ones included. Perles checks for it once per session and uses it when it is there. On older bd the check costs at most one rejected `bd` call.
- With bd 1.4.0 and later, an issue blocked by an `external:` dependency that bd's external-dependency policy counts as unsatisfied is blocked and not ready, as in `bd ready` (see [External dependencies](../bql/index.md#blocked-and-ready)). When the workspace has such a dependency, each rebuild runs one more `bd --readonly blocked --json` for bd's verdict.

### `export.exclude_owners`

bd's `export.exclude_owners` and `export.exclude_owner` settings (bd v1.3.0 and newer; the retracted v1.2.1 had them, the v1.2.2 recovery release does not) leave issues out of `bd export` by `created_by`. Perles overrides both for its own export only, through bd's `BD_EXPORT_*` environment variables, so the board shows every issue. Your `.beads/config.yaml` and your own `bd export` runs are unchanged. A value stored in the database's config table rather than in `config.yaml` is not overridden (no `bd` command writes one there).

### bd v1.0.5

Embedded workspaces work on the minimum version, which differs from current bd in a few ways:

- Its `bd ready` leaves out issues in a custom status of category `active`. Perles counts them as ready, as `bd ready` does from bd v1.3.1.
- Its `bd list --all` includes wisps (ephemeral issues). Perles never shows wisps, on any bd version.
- It has no `export.exclude_owners` (bd v1.3.0 and newer have it), so there is nothing to override.
- An epic can only be blocked by another epic.

### When perles can't read the workspace

If the snapshot reader can't start, perles shows a screen with the cause and its fix instead of the board, followed by the steps to switch to server mode:

| Cause | Fix |
|-------|-----|
| `bd` is not on your `PATH` | Install bd v1.0.5 or newer and put it on your `PATH` |
| `bd` is older than v1.0.5, or its version can't be read | Upgrade `bd` |
| `bd` fails, for example because the database needs a schema migration | The screen shows bd's error and a hint, here to run `bd migrate schema` |
| The embedded database or its `manifest` can't be found, or perles can't load bd's output | Fix the problem the screen names |

Then start perles again.

### Switching to server mode

In server mode perles queries the Dolt server directly, with no snapshot to rebuild, so it is recommended for very large or write-heavy multi-agent workspaces. `bd init --server` refuses a project that already has issues, so move an existing one with a backup:

```bash
# In the embedded project
bd backup init <backup-dir> && bd backup sync

# In a new directory
bd init --server
bd backup restore --force <backup-dir>
```

---

## Dolt server mode

In server mode the beads database lives in a Dolt SQL server, and perles queries it directly. Writes still go through `bd`.

```bash
bd init --server
bd dolt start    # starts a bd-managed server for this workspace
perles
```

- The server must be running when perles starts. If perles can't reach it, it shows a screen with the address it tried instead of the board.
- Server mode needs a Dolt SQL server v2.6.0 or newer, as `bd` does. Older servers are unsupported: perles doesn't refuse them, but only notes the version in the [debug log](index.md#debug-mode).
- The board refreshes within about a second of any change to the database. Perles checks the database's content hash (`dolt_hashof_db()`) every second, so it also sees writes made by other clients of the same server. If the server refuses that query, perles watches `.beads/last-touched` instead, which `bd dep`, `bd label`, `bd reopen` and `bd delete` don't touch: press `r` after those.

Perles reads the connection settings (host, port, user, password, database, socket, TLS) from the same `BEADS_DOLT_*` environment variables and files as `bd`. The variables are listed in [Configuration › Environment Variables](../configuration/index.md#environment-variables).

### How perles finds the Dolt server

Perles first asks `bd context --json` for the resolved mode, host, port and database. If `bd` is missing, older than v1.0.0 or fails, it resolves them itself in the order `bd` uses:

- **Mode:** `BEADS_DOLT_SERVER_MODE`, the shared-server setting, a non-local host, `dolt_mode` in `.beads/metadata.json`, then `dolt.mode` in `.beads/config.yaml`; otherwise embedded, which perles reads through `bd` instead of a server (see [Embedded Dolt](#embedded-dolt)).
- **Port:** `BEADS_DOLT_SERVER_PORT`, then the `.beads/dolt-server.port` file `bd` writes (only for a local host), then `listener.port` in the Dolt data directory's `config.yaml`, then `dolt.port` in `.beads/config.yaml`, then `dolt_server_port` in `.beads/metadata.json` (deprecated). With no port for a local, bd-run server, perles shows the server-down screen instead of guessing.

The socket, TLS setting, user and password always come from bd's environment variables and files, since `bd context` doesn't report them.

### Confirming a remote server

Like bd 1.4, perles sends the Dolt password (`BEADS_DOLT_PASSWORD` or the credentials file) to a server on another machine only once you have confirmed it, because a cloned repository can name any server in its own files. These checks run only when there is a password to send; with no password, perles connects without them.

A server counts as confirmed when:

- `BEADS_DOLT_SERVER_HOST` in your shell names it,
- the host comes only from your shell or your user `~/.config/bd/config.yaml` (and `.beads/metadata.json` names none), or
- bd has recorded it as trusted for this project in `trusted-endpoints.json` (bd does that the first time a bd command uses a confirmed server).

Otherwise perles shows which server it did not connect to. Run any bd command once with `BEADS_DOLT_SERVER_HOST` set, or keep it set. A loopback server needs no confirmation.

bd keeps `trusted-endpoints.json` in `$XDG_CONFIG_HOME/beads/` when `XDG_CONFIG_HOME` is set, else in `~/.config/beads/` (on Windows, in `%APPDATA%\beads\`), and perles reads it from the same place. Perles also won't send the password through a Unix socket owned by another user, and doesn't connect. With or without a password, perles refuses a host that is not a plain host name or IP address, and a socket path containing `@`, `(` or `)`.

### `.beads/.env`

Like `bd`, perles also reads the connection variables from the workspace's `.beads/.env` when they are not set in your shell. It reads the file the way bd 1.5 does:

- Values are taken literally: a value that uses `$VAR` is ignored.
- Keys bd refuses from that file are ignored, among them `BEADS_DOLT_SERVER_HOST`, `BEADS_CREDENTIALS_FILE`, `BEADS_SHARED_SERVER_DIR`, `BEADS_DOLT_DATA_DIR`, `BD_REMOTE`, anything starting with `BEADS_CREDENTIAL_` or `BD_TOKEN_`, and anything ending in `_COMMAND`, `_BIN` or `_SECRET`. Set those in your shell.

Perles uses the file only to find the Dolt server and never passes its values on: `bd` reads the file itself, and AI agents don't see it.

---

## beads_rust

To use a beads_rust (`br`) project, set the backend in your perles config (`.perles/config.yaml` or `~/.config/perles/config.yaml`):

```yaml
backend: beads_rust
```

- Perles reads issues straight from `.beads/beads.db` and writes through `br`, which must be on your `PATH`. Without it, perles exits with `br CLI not found in PATH`.
- The beads v1.0.0 minimum doesn't apply, and perles doesn't need `bd`.
- The board refreshes when `beads.db` or `beads.db-wal` changes.
- A few BQL fields aren't available, among them `mol_type`, `acceptance_criteria`, `close_reason`, `started`, `closed`, `due` and every `metadata.*` field. `owner` is available. See the [BQL fields](../bql/index.md#fields) for the full list, and how `ready` and `blocked` differ.
