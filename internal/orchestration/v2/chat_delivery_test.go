package v2

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	orchmock "github.com/zjrosen/perles/internal/orchestration/mock"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// chatRecordingClient records each Spawn's config. The first spawn reports a session and
// finishes its turn; later spawns (resumes) finish their turn straight away.
type chatRecordingClient struct {
	mu      sync.Mutex
	configs []client.Config
	spawned chan client.Config
}

func (c *chatRecordingClient) Type() client.ClientType { return client.ClientMock }

func (c *chatRecordingClient) Spawn(_ context.Context, cfg client.Config) (client.HeadlessProcess, error) {
	c.mu.Lock()
	first := len(c.configs) == 0
	c.configs = append(c.configs, cfg)
	c.mu.Unlock()

	p := orchmock.NewProcessWithConfig(cfg)
	if first {
		p.SendInitEvent("chat-session", cfg.WorkDir)
	}
	p.Complete()
	c.spawned <- cfg
	return p, nil
}

// The chat panel delivers a follow-up message through ProcessSessionDeliverer with a
// nil-MCP session provider: the session is resumed with the chat client and extensions,
// and without MCP servers.
func TestSimpleInfrastructure_DeliversThroughSessionDeliverer(t *testing.T) {
	chatClient := &chatRecordingClient{spawned: make(chan client.Config, 4)}
	provider := mocks.NewMockAgentProvider(t)
	provider.EXPECT().Client().Return(chatClient, nil)
	provider.EXPECT().Extensions().Return(map[string]any{"model": "chat-model"})

	workDir := t.TempDir()
	infra, err := NewSimpleInfrastructure(SimpleInfrastructureConfig{
		AgentProvider: provider,
		WorkDir:       workDir,
		BeadsDir:      "/beads",
		SystemPrompt:  "system",
	})
	require.NoError(t, err)
	require.NoError(t, infra.Start())
	t.Cleanup(infra.Shutdown)

	spawn := command.NewSpawnProcessCommand(command.SourceUser, repository.RoleWorker)
	spawn.ProcessID = "chat-panel"
	require.NoError(t, infra.Submit(spawn))
	requireSpawn(t, chatClient.spawned)

	require.Eventually(t, func() bool {
		proc, err := infra.ProcessRepo.Get("chat-panel")
		return err == nil && proc.Status == repository.StatusReady
	}, 5*time.Second, 10*time.Millisecond, "chat process never became ready")

	require.NoError(t, infra.Submit(command.NewSendToProcessCommand(command.SourceUser, "chat-panel", "hello")))
	resume := requireSpawn(t, chatClient.spawned)

	require.Equal(t, "chat-session", resume.SessionID)
	require.Equal(t, "hello", resume.Prompt)
	require.Empty(t, resume.MCPServers)
	require.Equal(t, workDir, resume.WorkDir)
	require.Equal(t, "/beads", resume.BeadsDir)
	require.Equal(t, map[string]any{"model": "chat-model"}, resume.Extensions)
	require.True(t, resume.SkipPermissions)
	require.Equal(t, []string{"AskUserQuestion"}, resume.DisallowedTools)
}

func requireSpawn(t *testing.T, spawned <-chan client.Config) client.Config {
	t.Helper()
	select {
	case cfg := <-spawned:
		return cfg
	case <-time.After(5 * time.Second):
		t.Fatal("no spawn")
		return client.Config{}
	}
}
