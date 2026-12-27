# Perles

A terminal UI for [beads](https://github.com/gastownhall/beads) issue tracking powered by a custom **BQL (Beads Query Language)**. Search issues with boolean logic, filter by dates, traverse dependency trees, and build custom kanban views without leaving your terminal.

<p align="center">
  <img src="./docs/assets/board.png" width="1440" alt="kanban board">
</p>
<p align="center">
  <img src="./docs/assets/search.png" width="1440" alt="bql search">
</p>

## Documentation

Full documentation is available at **[zjrosen.github.io/perles](https://zjrosen.github.io/perles/)**.

## Quick Start

### Install Script

```bash
curl -sSL https://raw.githubusercontent.com/zjrosen/perles/main/install.sh | bash
```

### Homebrew (macOS/Linux)

```bash
brew tap zjrosen/perles
brew install perles
```

## Usage

Run `perles` in any directory containing a `.beads/` folder:

```bash
cd your-project
perles
```

## Requirements

A [beads](https://github.com/gastownhall/beads) (`bd`, embedded Dolt or Dolt server mode) or beads_rust (`br`) project with a `.beads/` directory, with its CLI on your `PATH`. See [Backends](https://zjrosen.github.io/perles/getting-started/backends/) for the versions and setup each one needs.

## License

MIT
