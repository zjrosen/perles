# Orchestration

The orchestration documentation lives on the Perles documentation site:

- [Orchestration](https://zjrosen.github.io/perles/orchestration/): how multi-agent workflows work, the
  coordinator, workers and observer, MCP tools, and the configuration they use.
- [Dashboard](https://zjrosen.github.io/perles/usage/dashboard/): creating, starting, pausing and
  watching workflows, with every dashboard key.
- [Workflow Templates](https://zjrosen.github.io/perles/orchestration/workflows/) and
  [Custom Workflows](https://zjrosen.github.io/perles/orchestration/custom-workflows/).
- [Daemon and HTTP API](https://zjrosen.github.io/perles/orchestration/daemon/): `perles daemon`, workflow
  states, health monitoring, the HTTP API and troubleshooting.

> **Warning:** orchestration spawns several headless AI agents, which costs money, and every agent runs
> with full permissions in your project.

Contributors: the control plane's architecture and Go API are in
[internal/orchestration/controlplane/README.md](internal/orchestration/controlplane/README.md).
