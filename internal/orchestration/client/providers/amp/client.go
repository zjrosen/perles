package amp

import (
	"context"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func init() {
	client.RegisterClient(client.ClientAmp, func() client.HeadlessClient {
		return NewClient()
	}, client.WithConfigKeys(
		client.ConfigKey{Path: client.ExtAmpModel, Default: "opus"},
		client.ConfigKey{Path: ExtAmpMode, Default: "smart", Allowed: []string{"free", "rush", "smart"}},
	))
}

// AmpClient implements client.HeadlessClient for Amp CLI.
type AmpClient struct{}

// NewClient creates a new AmpClient.
func NewClient() *AmpClient {
	return &AmpClient{}
}

// Type returns the client type identifier.
func (c *AmpClient) Type() client.ClientType {
	return client.ClientAmp
}

// Spawn creates and starts a headless Amp process.
// If cfg.SessionID is set, resumes an existing thread.
// If cfg.SessionID is empty, creates a new thread.
func (c *AmpClient) Spawn(ctx context.Context, cfg client.Config) (client.HeadlessProcess, error) {
	ampCfg, err := configFromClient(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.SessionID != "" {
		return Resume(ctx, cfg.SessionID, ampCfg)
	}
	return Spawn(ctx, ampCfg)
}

// Ensure AmpClient implements client.HeadlessClient at compile time.
var _ client.HeadlessClient = (*AmpClient)(nil)
