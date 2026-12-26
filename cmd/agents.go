package cmd

import (
	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/proctree"
)

// stopAgentTrees is the last step of a perles or daemon exit: it stops every
// agent CLI tree still running (SIGTERM, then SIGKILL after the grace period),
// including those of a workflow whose stop was refused or that the shutdown
// timed out on, and the chat panel's. Agents run in their own process groups,
// so nothing else would end them once perles is gone.
func stopAgentTrees() {
	if err := proctree.StopAll(proctree.DefaultGracePeriod); err != nil {
		log.Error(log.CatOrch, "Error stopping agent processes", "error", err)
	}
}
