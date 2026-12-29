# Contributing to Perles

Thank you for your interest in contributing to Perles! This document provides guidelines for contributing to the project.

## Getting Started

1. Fork the repository
2. Clone your fork: `git clone https://github.com/YOUR_USERNAME/perles.git`
3. Create a branch: `git checkout -b feature/your-feature`
4. Make your changes
5. Run tests and lint: `make test` and `make lint`
6. Commit with a descriptive message
7. Push and create a Pull Request

## Development Setup

### Prerequisites

- Go 1.27+
- Node.js and npm, used by `make build` and `make install` to build the embedded web frontend (release builds use the version in `.nvmrc`; CI uses the current LTS). `make build-go` skips this step and uses the committed `frontend/dist/`.
- golangci-lint v2 for `make lint` (CI runs the latest version)
- A beads or beads_rust project for testing (a directory containing `.beads/`), with the `bd` (or `br`) CLI on your `PATH`. beads projects need beads v1.0.0+. Embedded Dolt (the `bd init` default) works with bd v1.0.5+, and perles reads it through `bd`; Dolt server mode (`bd init --server`, then start the server with `bd dolt start`) is the other option. Select beads_rust with `backend: beads_rust` in the config. See the [README requirements](README.md#requirements) for details.

### Building

```bash
make build        # Build the frontend (npm) and the binary
make build-go     # Go-only build (uses the committed frontend/dist/)
make test         # Run tests
make test-v       # Verbose tests
make test-update  # Update golden files
make lint         # Run golangci-lint (CI fails on lint errors)
make mocks        # Regenerate mocks in internal/mocks/ (requires mockery)
make docs         # Preview the documentation site at http://127.0.0.1:8001 (see Writing docs)
make docs-check   # Strict docs build plus the docs checks (the PR docs gate)
```

## Project Structure

```text
perles/
├── main.go                 # Entry point
├── cmd/                    # Cobra CLI commands (root, init, daemon, workflows, themes, ...)
├── internal/
│   ├── app/                # Root application model
│   ├── beads/              # beads backend (Dolt connection + client, embedded-Dolt snapshot backend, bd CLI executor)
│   │   └── bql/            # BQL lexer, parser, validator and executor
│   ├── beadsrust/          # beads_rust backend
│   ├── task/               # Backend-agnostic issue types and interfaces
│   ├── config/             # Configuration handling
│   ├── keys/               # Keybinding definitions
│   ├── mode/               # Mode controllers (kanban, search, dashboard, playground)
│   ├── orchestration/      # Multi-agent AI orchestration (providers, v2 processor, control plane, MCP)
│   ├── registry/           # Workflow registration registry (domain and application layers)
│   ├── templates/          # Embedded built-in workflow templates
│   ├── frontend/           # HTTP handlers for the web session viewer
│   ├── pubsub/             # Generic pub/sub event broker
│   ├── watcher/            # File watcher for auto-refresh
│   └── ui/                 # UI components
│       ├── board/          # Kanban board and column components
│       ├── coleditor/      # Column editor modal
│       ├── details/        # Issue detail view
│       ├── tree/           # Dependency tree view
│       ├── modals/         # Help overlay, issue editor, comment editor
│       ├── shared/         # Reusable components (modal, picker, colorpicker, toaster, formmodal, vimtextarea, chatpanel, ...)
│       ├── styles/         # Theme system and shared lip gloss styles
│       └── nobeads/, outdated/, unsupported/, serverdown/  # Screens shown when the board can't start
├── communityworkflows/     # Embedded community workflow templates
├── frontend/               # React session viewer (built into frontend/dist/ and embedded in the binary)
├── docs/                   # Documentation site sources
└── Makefile
```

See [AGENTS.md](AGENTS.md) for a more detailed tour of the codebase.

## Code Style

- Follow standard Go formatting (`gofmt`)
- Use meaningful variable and function names
- Keep functions focused and under 50 lines when possible
- Add comments for exported functions
- Write tests for new functionality

## Testing

### Running Tests

```bash
make test              # All tests
make test-update       # Update golden files
```

### Real-bd Tests (Opt-in)

Two test suites run the `bd` on your `PATH` against throwaway embedded Dolt workspaces created under your home directory and removed afterwards. They never touch the repository's `.beads/`. `make test` and CI skip them; opt in with an environment variable:

```bash
# Snapshot backend parity with bd's own answers (blocked, ready, wisps, exclude_owners, comments)
PERLES_BD_INTEGRATION=1 go test ./internal/beads/adapter/ -run Integration -v

# Lock contention benchmark: 5,000 issues, external bd updates while perles rebuilds (a minute or two)
PERLES_BD_CONTENTION=1 go test ./internal/beads/adapter/ -run Contention -count=1 -v
```

Both skip, with a logged reason, under `-short`, without `bd` on `PATH`, with bd older than v1.0.5, or when bd refuses the throwaway workspace's location as unsafe; a `bd --version` they cannot parse fails them. Some checks skip on older bd too (a release candidate counts as older than its release): the `export.exclude_owners` and `bd schema` checks need bd v1.3.0+ (v1.2.2 re-released the v1.1.2 code without them), and the exact `bd blocked --flags --raw` path needs bd v1.4.0-rc.1 or later (older versions use the `bd blocked --json` listing). The contention benchmark also needs `lsof` for its lock checks, and skips only those without it.

### Cursor Integration Tests (Opt-in)

Optional integration tests exercise the real Cursor Agent CLI. They are build-tagged, so `make test` and CI never run them, and they skip automatically when `cursor-agent` is not installed or not configured:

```bash
go test -tags=cursor_integration ./internal/orchestration/client/providers/cursor
```

They use the `composer-1` model, and are meant for local development with Cursor installed.

### Golden Tests

We use [teatest](https://github.com/charmbracelet/x/tree/main/exp/teatest) for TUI snapshot testing. These tests compare rendered output against golden files stored in `testdata/` directories.

If you intentionally change UI output:

1. Run `make test` to see failures
2. Review the diff to ensure changes are intentional
3. Run `make test-update` to update golden files
4. Commit the updated golden files with your changes

`make test-update` runs `go test -update` over the packages listed in the Makefile's `test-update` target. If you add golden tests to a package that isn't listed, add it there (or run `go test ./path/to/pkg/... -update`).

## Writing Docs

The user documentation is the [zensical](https://zensical.org/) site built from `docs/` and published to [zjrosen.github.io/perles](https://zjrosen.github.io/perles/). `docs/proposals/` is excluded from the build.

### Building and checking

- `make docs` serves the site locally at `http://127.0.0.1:8001`. It runs the zensical pinned in `requirements-docs.txt` (through `uv` when it is installed, otherwise after a `pip install` into the current Python).
- `make docs-check` is the PR gate, and CI's `docs` job runs it too. Run it before you push a docs change. It runs, in order:
    1. `scripts/docs-check/self-test`: each check below passes and fails on its fixtures in `scripts/docs-check/testdata/`, so a check can't silently become a no-op.
    2. `zensical build --clean --strict`: every link and `#anchor` between pages resolves. Problems are only warnings without `--strict`.
    3. `check_redirects.py`: each `redirect_maps` source page is gone from `docs/`, its target exists, and the build wrote the redirect stub.
    4. `check_external_links.py`: links from `README.md`, `AGENTS.md`, `CONTRIBUTING.md`, `ORCHESTRATION.md` and `internal/orchestration/controlplane/README.md` into the site land on a built page, and each `#fragment` matches an `id` in the built HTML. Strict can't see these, since the files live outside `docs/`.
    5. `check_bare_fences.py`: every opening code fence under `docs/` has a language. Its allowlist (`scripts/docs-check/bare-fence-allowlist.txt`) is empty; give a new fence a language instead of adding an entry.
- The checks are stdlib Python 3.11+ with no network access. Don't add link checkers that go online.
- The generated block of `docs/reference/cli.md`, between its `BEGIN GENERATED` and `END GENERATED` markers, is the golden output of `cmd/docs_cli_test.go`. Don't edit it by hand: after adding or changing a command or flag, run `go test ./cmd/... -update`.
- The generated block of `docs/reference/keybindings.md` is the golden output of `internal/keys/docs_reference_test.go`, rendered from the help overlay groups in `internal/keys/help.go`. Don't edit it by hand: after changing a binding or a help group, run `go test ./internal/keys/... -update`.
- Some tests read the docs (every `bql` example in `docs/bql/index.md` and `docs/usage/search.md` must parse), so run `make test` after a docs change too.
- Upgrade zensical (the pin in `requirements-docs.txt`) in its own PR, with no content changes, so a rendering change is easy to spot.

### Pages, navigation and links

- The nav lives in `zensical.toml`. Every nav array has one entry per line, and a change adds or removes only its own lines, so parallel PRs don't conflict.
- One H1 per page, matching its nav title.
- Never reword a heading that other pages, the README or contributor docs link to. If a heading has to move to another page, leave a heading with the same text on the old page, with a one-line pointer to the new location, so old `#anchor` links still land somewhere useful.
- Add a redirect only when a page's output URL changes (a moved or renamed page). Add it to the `redirect_maps` table, which stays the last table in `zensical.toml`, with no `#fragment` in the target (an old deep link keeps its own fragment). Delete the old page in the same commit.
- Each fact has one owning page. Link to it rather than repeating it.

### Style

- **Keys.** Lower case in backticks, the way the help overlay prints them: `ctrl+o`, `enter`, `esc`, `tab`, `shift+tab`, `ctrl+space`. Write a sequence as `d` `d`.
- **Code blocks.** Always give a language: `bash` for commands, `yaml` for config, `bql` for queries (with no `#` comments), `toml`, `json`, `go` (contributor pages only) and `text` for output.
- **Admonitions.** `!!! warning` for cost, data loss and safety (AI cost, agent permissions, uncommitted changes in worktrees). `!!! note` for caveats. `??? info "..."` (collapsible) for internals most users don't need, such as snapshot rebuild pacing or lock behavior.
- **Tables and lists.** Tables for references (`Key | Action`, `Option | Type | Default | Description`), numbered lists for procedures, and content tabs (`=== "Homebrew"`) for alternatives such as install methods.
- **Behavior.** Docs describe the intended behavior. If the code doesn't do what the docs should say, file a bug in bd rather than documenting the bug.

### Terminology

- **Dashboard** is the mode, and **orchestration** is the system. Never write "orchestration mode".
- A **workflow** is one run, and a **workflow template** is its definition. **Dashboard workflows** and **chat panel workflows** are the two kinds of template.
- The process roles are **coordinator**, **worker** and **observer**.
- The backends are **embedded Dolt**, **Dolt server mode** and **beads_rust**.
- "Perles" in prose, `perles` for the command.

### Leave out of user pages

- bd issue IDs. They belong in commit messages and PR descriptions.
- Go type and function names, unless the user types or sees them.
- Machine-specific benchmarks.
- "Edit `internal/...`" advice, and other contributor material. That goes in `AGENTS.md`, this file or an in-tree README.

### Who owns what

| Artifact | Owns |
|---|---|
| The site (`docs/`) | Everything a user or operator needs; the single source of truth for user-facing behavior |
| `docs/index.md` (Home) | The pitch, the feature tour and links into the site. Requirements detail lives on Getting Started and Backends |
| `README.md` | The pitch, a screenshot, install, a one-line requirement and a link to the site |
| `AGENTS.md` (`CLAUDE.md` is a symlink to it) | The contributor source of truth: architecture, conventions, commands, internals. Where it repeats a user fact, it links to the site page |
| `CONTRIBUTING.md` | The contribution and docs workflow (this section) and the opt-in integration tests |
| In-tree READMEs (such as `internal/orchestration/controlplane/README.md`) | Design docs and internals. They link to the site with absolute URLs |
| The in-app help overlay (`internal/ui/modals/help/`) | A short, context-specific key list. Change it together with the page that owns the keys |

Pages and the README are checked against the code, not against each other.

### Screenshots and video

- PNG, taken at a terminal size of 120x35 with the default theme, at most 500 KB each. Some older screenshots are larger; replace them within the budget when you retake them.
- Name new files `docs/assets/<page>-<subject>.png`, and give every image alt text.
- Use video only where motion is the point.
- Delete a replaced or no longer referenced asset in the same PR. Every file in `docs/assets/` should be referenced from `docs/` or `README.md`.
- Never print an image file's contents in a terminal or a tool. Inspect images with `ls -l`, `file` or `sips -g pixelWidth -g pixelHeight`.
- Keep the paths of `board.png` and `search.png`; `README.md` uses them.

### Manual checks

- Review a new or moved page in the rendered site (`make docs`), especially admonitions, content tabs and tables.
- For a change to backend behavior or the backend pages, walk through it on a real workspace (a fresh embedded Dolt workspace from `bd init`, and a Dolt server workspace from `bd init --server` and `bd dolt start`), and record the `bd` and Dolt versions you used in the PR description.

## Pull Request Process

1. Document new features in the relevant page under `docs/` (published to [zjrosen.github.io/perles](https://zjrosen.github.io/perles/); preview locally with `make docs`). Update README.md only for install or quick-start changes.
2. Add tests for new functionality
3. Ensure tests and lint pass (`make test` and `make lint`)
4. Update documentation as needed
5. Request review from maintainers

## Reporting Issues

- Use GitHub Issues for bug reports and feature requests
- Include perles version (`perles --version`)
- Include your task backend and its version (`bd --version` or `br --version`)
- Include Go version (`go version`) if you built from source
- For orchestration bugs, include the AI provider (claude, amp, codex, cursor, gemini, or opencode)
- Provide steps to reproduce bugs
- Attach relevant lines from a debug log if you can (`perles -d` writes `debug.log` in the current directory)
- Include relevant configuration if applicable

## Questions?

If you have questions about contributing, feel free to open a discussion or issue on GitHub.
