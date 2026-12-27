# CLI Reference

Every `perles` command and flag. Run `perles <command> --help` for the same
information in your terminal.

Running `perles` with no command opens the kanban board for the beads project
in the current directory (or the one given by `-b`, `BEADS_DIR` or `beads_dir`
in the [config](../configuration/index.md)). The flags under
[Global flags](#global-flags) work with every command.

A few things the tables below don't show:

- `-v` means different things on different commands. On `perles` it is
  `--version` and prints the version; on `perles update` it is `--version` and
  takes the release to install.
- `perles update` without `--version` does nothing when you already run the
  latest release, and points you to `brew upgrade perles` when perles was
  installed with Homebrew. It needs `curl` and `bash` on your `PATH`.
- `perles daemon` shuts down on `SIGINT` (`ctrl+c`), `SIGTERM` or `SIGHUP`, and
  stops the agent processes its workflows started. A second signal during the
  shutdown exits at once. See [Daemon and HTTP API](../orchestration/daemon.md).
- `perles completion <shell>` prints a shell completion script. Run
  `perles completion <shell> --help` for how to load it.

The rest of this page is generated from the command definitions by
`go test ./cmd/... -update`, so don't edit it by hand.

<!-- BEGIN GENERATED: go test ./cmd/... -update -->

## Commands

| Command | Description |
|---------|-------------|
| `perles` | A terminal ui for beads issue tracking |
| `perles completion` | Generate the autocompletion script for the specified shell |
| `perles completion bash` | Generate the autocompletion script for bash |
| `perles completion fish` | Generate the autocompletion script for fish |
| `perles completion powershell` | Generate the autocompletion script for powershell |
| `perles completion zsh` | Generate the autocompletion script for zsh |
| `perles daemon` | Run the control plane daemon |
| `perles help` | Help about any command |
| `perles init` | Initialize a perles config file in the current directory |
| `perles playground` | Interactive playground for testing UI components |
| `perles registry:list` | List all registered workflow types |
| `perles themes` | List available theme presets |
| `perles update` | Update perles to the latest version |
| `perles workflows` | List available workflow templates |

## Global flags

These flags work with every command.

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-c`, `--config` | string |  | config file (default: ~/.config/perles/config.yaml) |
| `-d`, `--debug` | bool | `false` | enable debug mode with logging (also: PERLES_DEBUG=1) |

## Command reference

### perles

A terminal ui for beads issue tracking

```text
perles [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-b`, `--beads-dir` | string |  | path to beads database directory |
| `-h`, `--help` | bool | `false` | help for perles |
| `--markdown-style` | string |  | markdown rendering style: "dark" (default) or "light" |
| `-p`, `--port` | int | `0` | API server port (0 = auto-assign, overrides config) |
| `-v`, `--version` | bool | `false` | version for perles |

### perles completion

Generate the autocompletion script for the specified shell

```text
perles completion [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for completion |

### perles completion bash

Generate the autocompletion script for bash

```text
perles completion bash
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for bash |
| `--no-descriptions` | bool | `false` | disable completion descriptions |

### perles completion fish

Generate the autocompletion script for fish

```text
perles completion fish [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for fish |
| `--no-descriptions` | bool | `false` | disable completion descriptions |

### perles completion powershell

Generate the autocompletion script for powershell

```text
perles completion powershell [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for powershell |
| `--no-descriptions` | bool | `false` | disable completion descriptions |

### perles completion zsh

Generate the autocompletion script for zsh

```text
perles completion zsh [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for zsh |
| `--no-descriptions` | bool | `false` | disable completion descriptions |

### perles daemon

Run the control plane daemon

```text
perles daemon [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for daemon |
| `-p`, `--port` | int | `0` | API server port (0 = auto-assign, overrides config) |

### perles help

Help about any command

```text
perles help [command] [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for help |

### perles init

Initialize a perles config file in the current directory

```text
perles init [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for init |

### perles playground

Interactive playground for testing UI components

```text
perles playground [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for playground |

### perles registry:list

List all registered workflow types

```text
perles registry:list [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for registry:list |
| `-l`, `--label` | stringArray | `[]` | Filter by label (can be repeated, e.g., --label lang:go) |
| `-n`, `--namespace` | string |  | Filter by registration namespace (e.g., workflow) |

### perles themes

List available theme presets

```text
perles themes [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for themes |

### perles update

Update perles to the latest version

```text
perles update [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for update |
| `-v`, `--version` | string |  | specific version to install (e.g., v1.0.0) |

### perles workflows

List available workflow templates

```text
perles workflows [flags]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-h`, `--help` | bool | `false` | help for workflows |
<!-- END GENERATED -->
