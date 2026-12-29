package gemini

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func TestFormatMCPServers_EmptyMeansNoSettingsFile(t *testing.T) {
	dir := t.TempDir()
	cfg, err := configFromClient(client.Config{WorkDir: dir, Prompt: "p"})
	require.NoError(t, err)
	require.Empty(t, cfg.MCPConfig)
	allowed, err := setupMCPConfig(cfg)
	require.NoError(t, err)
	require.Nil(t, allowed)
	_, err = os.Stat(filepath.Join(dir, ".gemini"))
	require.True(t, os.IsNotExist(err), ".gemini must not be created without MCP servers")
}

func TestFormatMCPServers_MultipleServersWithHeaders(t *testing.T) {
	got, err := formatMCPServers([]client.MCPServer{
		{Name: "b", URL: "http://localhost:1/b", Headers: map[string]string{"X-Token": "t"}},
		{Name: "a", URL: "http://localhost:1/a"},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{"a":{"httpUrl":"http://localhost:1/a"},
		"b":{"httpUrl":"http://localhost:1/b","headers":{"X-Token":"t"}}}}`, got)
}

func workerConfig(t *testing.T, dir, workerID string) client.Config {
	t.Helper()
	return client.Config{WorkDir: dir, Prompt: "p", MCPServers: []client.MCPServer{
		{Name: client.WorkerServerName, URL: "http://localhost:1/worker/" + workerID}}}
}

func TestFormatMCPServers_WorkerURLWithoutID(t *testing.T) {
	_, err := formatMCPServers([]client.MCPServer{{Name: client.WorkerServerName, URL: "http://localhost:1/mcp"}})
	require.ErrorContains(t, err, "gemini: worker MCP server URL")
}

// Two workers spawned in one work directory each keep an entry with their own URL, and
// neither is allowed to connect to the other's.
func TestSpawn_WorkersInOneWorkDir_KeepTheirOwnServer(t *testing.T) {
	installFakeGemini(t)
	dir := t.TempDir()
	for _, id := range []string{"worker-1", "worker-2"} {
		proc, err := NewClient().Spawn(context.Background(), workerConfig(t, dir, id))
		require.NoError(t, err)
		args := proc.(*Process).Cmd().Args
		i := slices.Index(args, "--allowed-mcp-server-names")
		require.Positive(t, i)
		require.Equal(t, "perles-"+id, args[i+1])
		cancelAndWait(t, proc)
	}

	data, err := os.ReadFile(filepath.Join(dir, ".gemini", "settings.json"))
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{
		"perles-worker-1":{"httpUrl":"http://localhost:1/worker/worker-1"},
		"perles-worker-2":{"httpUrl":"http://localhost:1/worker/worker-2"}}}`, string(data))
}

// The user's own servers stay available, unless their settings exclude them.
func TestSetupMCPConfig_AllowsUserServers(t *testing.T) {
	for name, tc := range map[string]struct {
		workspace, user string
		want            []string
	}{
		"both files": {
			workspace: `{"mcpServers":{"ws":{},"perles-worker-2":{},"perles-orchestrator":{}}}`,
			user:      `{"mcpServers":{"home":{},"ws":{}}}`,
			want:      []string{"home", "perles-worker-1", "ws"},
		},
		"excluded": {
			workspace: `{"mcpServers":{"ws":{}}}`,
			user:      `{"mcpServers":{"home":{}},"mcp":{"excluded":["ws"]}}`,
			want:      []string{"home", "perles-worker-1"},
		},
		"allowed": {
			workspace: `{"mcpServers":{"ws":{}},"mcp":{"allowed":["ws"]}}`,
			user:      `{"mcpServers":{"home":{}}}`,
			want:      []string{"perles-worker-1", "ws"},
		},
		"unreadable user settings": {
			workspace: `{"mcpServers":{"ws":{}}}`,
			user:      `{ // comment` + "\n" + `"mcpServers":{"home":{}}}`,
			want:      []string{"perles-worker-1", "ws"},
		},
		"empty workspace file": {want: []string{"perles-worker-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			t.Setenv("GEMINI_CLI_HOME", home)
			for d, content := range map[string]string{dir: tc.workspace, home: tc.user} {
				require.NoError(t, os.MkdirAll(filepath.Join(d, ".gemini"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(d, ".gemini", "settings.json"), []byte(content), 0o600))
			}
			cfg, err := configFromClient(workerConfig(t, dir, "worker-1"))
			require.NoError(t, err)
			got, err := setupMCPConfig(cfg)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
