// Package main is the entry point for the perles TUI application.
package main

import (
	"fmt"
	"os"

	"github.com/zjrosen/perles/cmd"
	"github.com/zjrosen/perles/internal/orchestration/proctree"
)

// Build information injected via ldflags at build time.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	// First, before anything starts: a perles run from another perles's agent
	// shell must not carry (and be reclaimed for) that perles's owner marker.
	if err := proctree.DetachFromOwner(); err != nil {
		fmt.Fprintln(os.Stderr, "perles: warning:", err)
	}
	versionString := fmt.Sprintf("%s (commit: %s, built: %s)", version, commit, date)
	cmd.SetVersion(versionString)
	if err := cmd.Execute(); err != nil {
		os.Exit(1)
	}
}
