package cmd

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/config"
	"github.com/zjrosen/perles/internal/orchestration/client"
)

// exampleClient stands in for a new provider package.
type exampleClient struct{ spawned *client.Config }

var errExampleSpawned = errors.New("example client spawned")

func (c exampleClient) Type() client.ClientType { return "example" }

func (c exampleClient) Spawn(_ context.Context, cfg client.Config) (client.HeadlessProcess, error) {
	*c.spawned = cfg
	return nil, errExampleSpawned
}

// TestNewProvider_NeedsOnlyRegisterClient takes a provider that perles does not
// know from the config file to Spawn, with one RegisterClient call and no other
// change.
func TestNewProvider_NeedsOnlyRegisterClient(t *testing.T) {
	isolateConfig(t)
	const yaml = "orchestration:\n  worker_client: example\n  example:\n    model: small\n    env:\n      token: abc\n"

	loadConfigFile(t, yaml)
	require.ErrorContains(t, config.ValidateOrchestration(cfg.Orchestration), "orchestration.worker_client must be one of")

	var spawned client.Config
	client.RegisterClient("example", func() client.HeadlessClient { return exampleClient{&spawned} },
		client.WithConfigKeys(
			client.ConfigKey{Path: "example.model"},
			client.ConfigKey{Path: "example.mode", Default: "fast", Allowed: []string{"fast", "slow"}},
			client.ConfigKey{Path: "example.env", Map: true},
		))

	loadConfigFile(t, yaml)
	require.NoError(t, config.ValidateOrchestration(cfg.Orchestration))

	provider := cfg.Orchestration.AgentProviders().Worker()
	c, err := provider.Client()
	require.NoError(t, err)
	_, err = c.Spawn(t.Context(), client.Config{Extensions: provider.Extensions()})
	require.ErrorIs(t, err, errExampleSpawned)
	require.Equal(t, map[string]any{
		"example.model": "small",
		"example.mode":  "fast", // the registered default
		"example.env":   map[string]string{"token": "abc"},
	}, spawned.Extensions)

	loadConfigFile(t, "orchestration:\n  example:\n    mode: warp\n")
	require.EqualError(t, config.ValidateOrchestration(cfg.Orchestration),
		`orchestration.example.mode must be one of ["fast" "slow"], got "warp"`)
}
