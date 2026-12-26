package amp_test

import (
	"testing"

	"github.com/charmbracelet/x/exp/golden"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/client/providers/amp"
	"github.com/zjrosen/perles/internal/orchestration/mcp"
)

// These goldens pin the exact MCP config bytes a amp process gets for each role:
// the --mcp-config argv value.
// Every case builds its input with mcpInputFor and asserts only the final output, so a
// change to how the MCP config is produced must leave testdata/TestMCPGolden* unchanged.
// Regenerate with: go test ./internal/orchestration/client/providers/amp/... -update

const (
	roleCoordinator = "coordinator"
	roleWorker      = "worker"
	roleObserver    = "observer"

	goldenPort     = 8467
	goldenWorkerID = "worker-7"
	// specialWorkerID holds characters that JSON escapes (", &, <, >), a space, a slash
	// and a non-ASCII letter.
	specialWorkerID = `worker-1 "q"&<x>/ü`
)

// mcpInputFor returns the client.Config a amp process with role and processID gets
// from an MCP server on port. Only this helper knows how the MCP config is produced.
func mcpInputFor(t *testing.T, role string, port int, processID string) client.Config {
	t.Helper()
	var mcpConfig string
	switch role {
	case roleCoordinator:
		out, err := mcp.GenerateCoordinatorConfigAmp(port)
		require.NoError(t, err)
		mcpConfig = out
	case roleWorker:
		out, err := mcp.GenerateWorkerConfigAmp(port, processID)
		require.NoError(t, err)
		mcpConfig = out
	case roleObserver:
		out, err := mcp.GenerateObserverConfigAmp(port)
		require.NoError(t, err)
		mcpConfig = out
	default:
		t.Fatalf("unknown role %q", role)
	}
	return client.Config{
		WorkDir:   "/golden/workdir",
		Prompt:    "golden prompt",
		MCPConfig: mcpConfig,
	}
}

// mcpOutput returns the --mcp-config argv value.
func mcpOutput(t *testing.T, cfg client.Config) []byte {
	t.Helper()
	args := amp.BuildArgs(amp.ConfigFromClient(cfg), false)
	value := flagValue(t, args, "--mcp-config")
	// A resumed thread (threads continue) passes the same flag value.
	resumeCfg := amp.ConfigFromClient(cfg)
	resumeCfg.ThreadID = "T-golden"
	require.Equal(t, value, flagValue(t, amp.BuildArgs(resumeCfg, true), "--mcp-config"))
	return []byte(value)
}

func TestMCPGolden(t *testing.T) {
	cases := []struct {
		name      string
		role      string
		processID string
	}{
		{name: "coordinator", role: roleCoordinator, processID: "coordinator"},
		{name: "worker", role: roleWorker, processID: goldenWorkerID},
		{name: "observer", role: roleObserver, processID: "observer"},
		{name: "worker_special_id", role: roleWorker, processID: specialWorkerID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			golden.RequireEqual(t, mcpOutput(t, mcpInputFor(t, tc.role, goldenPort, tc.processID)))
		})
	}
}

// flagValue returns the argument after the only occurrence of flag in args.
func flagValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	idx := -1
	for i, a := range args {
		if a == flag {
			require.Equal(t, -1, idx, "%s appears more than once in %q", flag, args)
			idx = i
		}
	}
	require.NotEqual(t, -1, idx, "%s missing from %q", flag, args)
	require.Less(t, idx+1, len(args), "%s has no value in %q", flag, args)
	return args[idx+1]
}
