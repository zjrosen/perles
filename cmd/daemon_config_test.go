package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/config"
)

// The daemon validates the orchestration config like the TUI, so a negative turn limit is
// rejected in both.
func TestValidateDaemonConfig(t *testing.T) {
	valid := config.Defaults()
	require.NoError(t, validateDaemonConfig(&valid))

	for key, mutate := range map[string]func(*config.Config){
		"orchestration.turn_idle_timeout": func(c *config.Config) { c.Orchestration.TurnIdleTimeout = -time.Minute },
		"orchestration.turn_max_duration": func(c *config.Config) { c.Orchestration.TurnMaxDuration = -time.Minute },
	} {
		t.Run(key, func(t *testing.T) {
			c := config.Defaults()
			mutate(&c)
			err := validateDaemonConfig(&c)
			require.ErrorContains(t, err, "invalid orchestration configuration")
			require.ErrorContains(t, err, key)
		})
	}
}
