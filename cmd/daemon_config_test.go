package cmd

import (
	"os"
	"path/filepath"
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

// The daemon rejects an override sound the TUI rejects, and accepts a ~ path under
// ~/.perles/sounds once ExpandPaths has run, as it has when the daemon starts.
func TestValidateDaemonConfig_OverrideSounds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sounds := filepath.Join(home, ".perles", "sounds")
	require.NoError(t, os.MkdirAll(sounds, 0o750))
	outside := filepath.Join(home, "outside.wav")
	for _, path := range []string{filepath.Join(sounds, "x.wav"), filepath.Join(sounds, "x.mp3"), outside} {
		require.NoError(t, os.WriteFile(path, []byte("sound"), 0o600))
	}

	for name, tc := range map[string]struct {
		path    string
		wantErr string // "" when valid
	}{
		"valid ~ path":        {path: "~/.perles/sounds/x.wav"},
		"not a .wav file":     {path: "~/.perles/sounds/x.mp3", wantErr: "only WAV format is supported"},
		"outside the sounds":  {path: outside, wantErr: "path must be under"},
		"file does not exist": {path: "~/.perles/sounds/missing.wav", wantErr: "file not found"},
	} {
		t.Run(name, func(t *testing.T) {
			c := config.Defaults()
			c.Sound.Events = map[string]config.SoundEventConfig{
				"workflow_complete": {Enabled: true, OverrideSounds: []string{tc.path}},
			}
			c.ExpandPaths()
			err := validateDaemonConfig(&c)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "invalid sound configuration")
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
