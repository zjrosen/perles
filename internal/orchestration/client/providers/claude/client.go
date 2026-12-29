package claude

import (
	"context"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func init() {
	client.RegisterClient(client.ClientClaude, func() client.HeadlessClient {
		return NewClient()
	}, client.WithConfigKeys(
		client.ConfigKey{Path: client.ExtClaudeModel, Default: "claude-opus-5-5"},
		client.ConfigKey{Path: client.ExtClaudeEnv, Map: true},
		client.ConfigKey{Path: "claude_worker.model"},
		client.ConfigKey{Path: "claude_worker.env", Map: true},
		client.ConfigKey{Path: "claude_observer.model"},
		client.ConfigKey{Path: "claude_observer.env", Map: true},
	), client.WithExtensions(extensions))
}

// extensions applies the claude_worker and claude_observer blocks:
//   - a worker uses claude_worker instead of claude when it sets env, and
//     inherits claude.model when it sets no model;
//   - the observer uses claude_observer.model, else claude.model, and gets no
//     environment variables.
func extensions(role client.AgentProviderRole, settings client.Settings) map[string]any {
	model := settings.String(client.ExtClaudeModel)
	env := settings.StringMap(client.ExtClaudeEnv)
	switch role {
	case client.RoleObserver:
		if v := settings.String("claude_observer.model"); v != "" {
			model = v
		}
		env = nil
	case client.RoleWorker:
		if workerEnv := settings.StringMap("claude_worker.env"); len(workerEnv) > 0 {
			env = workerEnv
			if v := settings.String("claude_worker.model"); v != "" {
				model = v
			}
		}
	}

	ext := make(map[string]any)
	if model != "" {
		ext[client.ExtClaudeModel] = model
	}
	if len(env) > 0 {
		ext[client.ExtClaudeEnv] = env
	}
	return ext
}

// ClaudeClient implements client.HeadlessClient for Claude Code CLI.
type ClaudeClient struct{}

// NewClient creates a new ClaudeClient.
func NewClient() *ClaudeClient {
	return &ClaudeClient{}
}

// Type returns the client type identifier.
func (c *ClaudeClient) Type() client.ClientType {
	return client.ClientClaude
}

// Spawn creates and starts a headless Claude process.
// If cfg.SessionID is set, resumes an existing session.
// If cfg.SessionID is empty, creates a new session.
func (c *ClaudeClient) Spawn(ctx context.Context, cfg client.Config) (client.HeadlessProcess, error) {
	claudeCfg, err := configFromClient(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.SessionID != "" {
		return ResumeWithConfig(ctx, cfg.SessionID, claudeCfg)
	}
	return Spawn(ctx, claudeCfg)
}

// configFromClient converts a client.Config to a claude.Config.
func configFromClient(cfg client.Config) (Config, error) {
	mcpConfig, err := formatMCPServers(cfg.MCPServers)
	if err != nil {
		return Config{}, err
	}

	return Config{
		WorkDir:            cfg.WorkDir,
		BeadsDir:           cfg.BeadsDir,
		Prompt:             cfg.Prompt,
		SessionID:          cfg.SessionID,
		Model:              cfg.ClaudeModel(),
		AppendSystemPrompt: cfg.SystemPrompt,
		AllowedTools:       cfg.AllowedTools,
		DisallowedTools:    cfg.DisallowedTools,
		SkipPermissions:    cfg.SkipPermissions,
		Timeout:            cfg.Timeout,
		MCPConfig:          mcpConfig,
		Env:                cfg.ClaudeEnv(),
	}, nil
}

// Ensure ClaudeClient implements client.HeadlessClient at compile time.
var _ client.HeadlessClient = (*ClaudeClient)(nil)
