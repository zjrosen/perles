# BQL Reference

BQL (Beads Query Language) is the query language used throughout Perles to filter and organize issues. It powers column definitions, search mode, and dependency exploration.

## Basic Syntax

```text
field operator value [and|or field operator value ...] [expand ...] [order by ...]
```

The `expand` and `order by` clauses are optional. When both are used, `expand` must come first. BQL has no comment syntax.

Keywords are case-insensitive, so `AND`, `ORDER BY` and `EXPAND DOWN` work like `and`, `order by` and `expand down`. Field names are case-sensitive: `Status = open` fails with an unknown-field error.

---

## Example Queries

Critical bugs:

```bql
type = bug and priority = P0
```

Ready work, excluding backlog:

```bql
status = open and ready = true and label not in (backlog)
```

Recently updated high-priority items:

```bql
priority <= P1 and updated >= -24h order by updated desc
```

Search by title:

```bql
title ~ authentication or title ~ login
```

Epics with all their descendants:

```bql
type = epic expand down depth *
```

---

## Fields

| Field | Description | Example Values |
|-------|-------------|----------------|
| `status` | Issue status | `open`, `in_progress`, `blocked`, `deferred`, `closed`, `pinned`, `hooked`, or a custom status |
| `type` | Issue type | `bug`, `feature`, `task`, `epic`, `chore`, `decision`, `spike`, `story`, `milestone`, `message`, `molecule`, `gate`, `event`, or a custom type |
| `priority` | Priority level | `P0`, `P1`, `P2`, `P3`, `P4` (or `0`-`4`) |
| `blocked` | Blocked by open work (see [Blocked and Ready](#blocked-and-ready)) | `true`, `false` |
| `ready` | Ready to work on, as `bd ready` (see [Blocked and Ready](#blocked-and-ready)) | `true`, `false` |
| `pinned` | Is pinned | `true`, `false` |
| `is_template` | Is a template | `true`, `false` |
| `label` | Issue labels | any label string |
| `title` | Issue title | any text (use `~` for contains) |
| `description` | Issue description | any text (use `~` for contains) |
| `design` | Design notes | any text (use `~` for contains) |
| `acceptance_criteria` | Acceptance criteria (not available with `backend: beads_rust`) | any text (use `~` for contains) |
| `notes` | Issue notes | any text (use `~` for contains) |
| `close_reason` | Reason given when the issue was closed (not available with `backend: beads_rust`) | any text (use `~` for contains) |
| `id` | Issue ID | e.g., `bd-123` |
| `assignee` | Assigned user | username |
| `owner` | Issue owner | username |
| `sender` | Issue sender | username |
| `created_by` | Issue creator | username |
| `mol_type` | Molecule type (not available with `backend: beads_rust`) | string |
| `created` | Creation date | `today`, `yesterday`, `-7d`, `-3m` |
| `updated` | Last update | `today`, `-24h` |
| `started` | When work started (not available with `backend: beads_rust`) | `today`, `-7d` |
| `closed` | When the issue was closed (not available with `backend: beads_rust`) | `today`, `-7d` |
| `due` | Due date (not available with `backend: beads_rust`) | `now`, `today` |
| `defer_until` | Deferred-until date | `now`, `today`, `-7d` |

`status` and `type` accept any name, so custom statuses and types configured with `bd config set status.custom` / `types.custom` (for example `type = convoy`) can be queried. A missing `assignee`, `owner`, `close_reason` or `acceptance_criteria` compares as an empty string, so `owner = ""` finds issues without an owner.

Older beads databases may lack some columns (for example `started` arrived around bd v1.0.1). A query that uses such a field fails with `field "started" is not available in this beads database (upgrade beads)`.

The `backend` option is described in [Configuration](../configuration/index.md#general).

### Blocked and Ready

BQL follows bd's own definitions. `blocked = true` matches the issues `bd blocked` lists: on current beads databases that is bd's maintained `is_blocked` flag (which includes issues blocked through a blocked parent), excluding closed and pinned issues. A flag on an issue with no `blocks`, `parent-child`, `conditional-blocks` or `waits-for` dependency is stale (bd never sets it there) and is ignored, as `bd ready` from bd 1.4.0 ignores it, so such an issue is not blocked and can be ready. On older Dolt databases without that flag it means an issue that is not closed, pinned or in a custom `done`/`frozen` status and has a `blocks` dependency on an issue that is not in one of those statuses either.

`ready = true` matches `bd ready`: status `open` (or a custom status with category `active`, which `bd ready` counts from bd v1.3.1), not blocked, not pinned, not ephemeral, not deferred into the future, no deferred parent (one with status `deferred`, which plain `bd defer` sets without a date, or deferred into the future; perles hides the children of a parent deferred without a date with every bd, and `bd ready` will too once a release includes beads #8346, which is on beads main but not in bd 1.4.2), and not one of bd's internal types (`gate`, `molecule`, `message`, `merge-request`, `rig`, `agent`, `role`). With `backend: beads_rust`, `ready` means open, unblocked and not deferred into the future, and `blocked` means having a `blocks` dependency on an open, in-progress, blocked or deferred issue.

**External dependencies.** With bd 1.4.0 and later, BQL also applies bd's external-dependency policy: an issue with a `blocks`, `conditional-blocks` or `waits-for` dependency on an `external:<project>:<capability>` ref is blocked, and not ready, until that project has closed an issue labelled `provides:<capability>`. It is not closed, pinned or reached through a parent: the policy blocks the issue itself, not its children. A project not listed under `external_projects` in `.beads/config.yaml` never satisfies the ref. Whether a capability has shipped is only known by reading the other project, so perles asks `bd blocked --json` for the verdict, only when the workspace has such a dependency; in server mode the answer is kept until the next change to the workspace or `r`. With bd older than 1.4.0 these dependencies block nothing, as in bd. In an embedded Dolt workspace, perles takes the flags from `bd`, which matches server mode except for stale flags on bd older than 1.4.0; see [Backends › Embedded Dolt](../getting-started/backends.md#blocked-and-ready) for the details.

### Metadata Fields

Issues can have custom metadata stored as JSON key-value pairs. Use the `metadata.<key>` syntax to filter by metadata:

| Field | Description | Example Values |
|-------|-------------|----------------|
| `metadata.<key>` | Custom metadata field | any string value, or `nil` |

- **Values must be strings or `nil`.** Quote values that would otherwise parse as a priority, number, boolean, or date, e.g. `metadata.level = "P1"`, `metadata.points = "5"`, `metadata.flaky = "true"`. Unquoted words such as `metadata.team = backend` are strings.
- **Values compare as text.** Strings compare without their JSON quotes. Numbers compare as their JSON text, so `{"points": 5}` and `{"points": "5"}` both match `metadata.points = "5"`. Booleans compare as `true` or `false` (not `1`), and a JSON `null` compares as `null`. Dolt-backed databases normalize numbers first (`1.0` compares as `1`, `1e3` as `1000`), while beads_rust (SQLite) compares them exactly as stored.
- `=` and `!=` are case-sensitive. `~` and `!~` are case-insensitive substring matches.
- `!=` and `!~` only match issues that have the key. Issues without the key are left out.
- `in` / `not in` are not supported on metadata fields. Combine conditions with `or` instead.
- Metadata fields are not available with `backend: beads_rust`. Any `metadata.*` query fails there.

#### Metadata Operators

| Operator | Description | Example |
|----------|-------------|---------|
| `=` | Equals metadata value | `metadata.team = "backend"` |
| `!=` | Not equals metadata value (key must exist) | `metadata.team != "frontend"` |
| `~` | Contains pattern (case-insensitive) | `metadata.component ~ auth` |
| `!~` | Not contains pattern (key must exist) | `metadata.team !~ infra` |
| `= nil` | Key does not exist | `metadata.team = nil` |
| `!= nil` | Key exists (including a key set to JSON `null`) | `metadata.team != nil` |

`~ nil` and `!~ nil` are also accepted. Both mean "key does not exist", like `= nil`.

#### Metadata Examples

Filter by metadata value:

```bql
metadata.team = "backend"
```

Combined with other filters:

```bql
type = task and metadata.team = "backend"
```

Find issues without a specific key:

```bql
metadata.sprint = nil
```

Find issues with a specific key:

```bql
metadata.component != nil
```

Pattern matching in metadata values:

```bql
metadata.component ~ auth
```

Critical bugs, plus any issue owned by the security team (`and` binds tighter than `or`):

```bql
type = bug and metadata.severity = "critical" or metadata.team = "security"
```

#### Dotted and Slashed Keys

Like bd, BQL treats everything after `metadata.` as one literal top-level key. `metadata.jira.sprint` matches the key `jira.sprint`, as written by `bd update --set-metadata jira.sprint=Q1-2026` (`{"jira.sprint": "Q1-2026"}`), and `metadata.jira/sprint` matches the key `jira/sprint`:

```bql
metadata.jira.sprint = "Q1-2026" and metadata.jira/epic = "auth"
```

Dots do not reach into nested JSON objects, so `{"jira": {"sprint": "Q1-2026"}}` is not matched by `metadata.jira.sprint` (only `metadata.jira != nil` finds it). Keys follow bd's rules: they must start with a letter or `_` and may contain only letters, digits, `_`, `.` and `/`, so a key like `story-points` cannot be queried.

---

## Operators

| Operator | Description | Example |
|----------|-------------|---------|
| `=` | Equals | `status = open` |
| `!=` | Not equals | `type != chore` |
| `<` | Less than | `priority < P2` |
| `>` | Greater than | `priority > P3` |
| `<=` | Less or equal | `priority <= P1` |
| `>=` | Greater or equal | `created >= -7d` |
| `~` | Contains (case-insensitive) | `title ~ auth` |
| `!~` | Not contains (case-insensitive) | `title !~ test` |
| `in` | In list | `status in (open, in_progress)` |
| `not in` | Not in list | `label not in (backlog)` |

Unquoted values can use any letters, not just ASCII ones (`title ~ größe`, `label = fête`), plus digits and the characters `_ - : . / @ # +` (`label = area:auth/api`). Quote a value that holds spaces or other punctuation, or that starts with a digit or `-` but is not a number or a date offset such as `-7d` (`label = "2026-q1"`). On text fields, unquoted numbers, `true`/`false`, priorities and date words are plain text (`title ~ 2026`, `title ~ today`, `label = p1`). Values can be quoted with `"` or `'`. Quoted strings have no escape sequences, so a value cannot contain its own quote character: use the other quote (`title ~ "it's"`).

`~` and `!~` match a substring anywhere in the value. `%` and `_` in the search text act as SQL `LIKE` wildcards (any run of characters, and any single character). With `backend: beads_rust` (SQLite), `~` and `!~` ignore case only for ASCII letters.

Operators are checked against the field type, so a query such as `status ~ open` fails validation. The supported combinations are:

- `<`, `>`, `<=`, `>=`: `priority` and date fields (`created`, `updated`, `started`, `closed`, `due`, `defer_until`) only.
- `~`, `!~`: text fields (`title`, `description`, `design`, `acceptance_criteria`, `notes`, `close_reason`, `label`, `id`, `assignee`, `owner`, `sender`, `created_by`, `mol_type`) and metadata fields.
- `status`, `type`: `=`, `!=`, `in`, `not in`, with any name (numbers, `true`/`false` and `nil` are rejected).
- Boolean fields (`blocked`, `ready`, `pinned`, `is_template`): `=` and `!=` only. `!=` currently behaves like `=` on these fields (`blocked != true` returns blocked issues), so write `blocked = false` or `not blocked = true` instead.
- `in` / `not in` are not valid on boolean or date fields.

---

## Boolean Logic

Combine conditions with `and`, `or`, `not`, and parentheses.

Precedence is `not`, then `and`, then `or`. `not` applies only to the single condition (or parenthesized group) that follows it, and `a and b or c` is evaluated as `(a and b) or c`. Use parentheses to override.

Both conditions must match (`and`):

```bql
status = open and priority = P0
```

Either condition matches (`or`):

```bql
type = bug or type = feature
```

Negate a condition (`not`):

```bql
not blocked = true
```

Group with parentheses:

```bql
(type = bug or type = feature) and priority <= P1
```

---

## Date Filters

BQL supports relative dates and named dates:

| Value | Meaning | Example |
|-------|---------|---------|
| `-Nd` | N days ago, from the start of that day | `created >= -7d` |
| `-Nh` | N hours ago | `updated >= -24h` |
| `-Nm` | N months ago, from the start of that day (`m` means months, not minutes) | `created >= -3m` |
| `now` | The current date and time | `defer_until > now` |
| `today` | The start of today | `created >= today` |
| `yesterday` | The start of yesterday | `created >= yesterday` |

Relative offsets must be negative. Future offsets and absolute dates are not supported: `+7d`, `2026-01-01` and `"2026-01-01"` are rejected, and a bare `7d` is compared as the literal text `7d`, which silently matches the wrong issues. To compare against the present, use `now` or `today`, e.g. `defer_until > now`.

Each value is a single point in time, so compare with `>=`, `>`, `<`, or `<=`. `created = today` does not mean "created today"; use `created >= today`.

Times are in UTC, the time zone bd stores timestamps in, so `today` starts at midnight UTC.

---

## Sorting

Sort results with `order by`.

Open issues, highest priority (P0) first:

```bql
status = open order by priority
```

Multiple fields with direction:

```bql
type = bug order by priority asc, created desc
```

- Direction defaults to `asc`.
- Without `order by`, results are sorted by `updated desc` (most recently updated first).
- `label`, `blocked`, and `ready` cannot be used in `order by`. The query fails at run time.
- `metadata.*` fields cannot be used in `order by`. The query fails validation.
- With `expand`, `order by` sorts only the issues matched by the filter. Expanded issues follow them, most recently updated first.

---

## Expand

The `expand` keyword includes related issues in results, allowing you to see complete issue hierarchies and dependency chains. Expanded issues are added whatever the filter says, so `type = epic and status = open expand down` can include closed children.

```text
<filter> expand <direction> [depth <n>]
```

### Directions

Expansion follows every dependency, whatever its type.

| Direction | Description |
|-----------|-------------|
| `up` | Issues this issue depends on: its parent, blockers, discovered-from origins, and any other dependency type (e.g. `related`) |
| `down` | Issues that depend on this issue: its children, blocked issues, discovered issues, and any other dependency type |
| `all` | Both directions combined |

### Depth Control

| Depth | Description |
|-------|-------------|
| `depth 1` | Direct relationships only (default) |
| `depth 2-10` | Include relationships up to N levels deep |
| `depth *` | Unlimited depth (follows all relationships, up to 100 levels) |

### Expand Examples

Each epic and the issues that directly depend on it (its children, issues it blocks, etc.):

```bql
type = epic expand down
```

Each epic and all its descendants (unlimited depth):

```bql
type = epic expand down depth *
```

An issue and its direct dependencies (parent, blockers, etc.). Use `depth *` for the full chain:

```bql
id = bd-123 expand up
```

An issue and every issue connected to it, in both directions:

```bql
id = bd-123 expand all depth *
```

All epics and every issue connected to them:

```bql
type = epic expand all depth *
```
