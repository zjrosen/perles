package opencode_test

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/exp/golden"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/client/providers/opencode"
	"github.com/zjrosen/perles/internal/orchestration/mcp"
)

// These goldens pin the exact MCP config bytes a opencode process gets for each role:
// the OPENCODE_CONFIG_CONTENT environment entry.
// Every case builds its input with mcpInputFor and asserts only the final output, so a
// change to how the MCP config is produced must leave testdata/TestMCPGolden* unchanged.
// Regenerate with: go test ./internal/orchestration/client/providers/opencode/... -update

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

// mcpInputFor returns the client.Config a opencode process with role and processID gets
// from an MCP server on port. Only this helper knows how the MCP config is produced.
func mcpInputFor(t *testing.T, role string, port int, processID string) client.Config {
	t.Helper()
	var mcpConfig string
	switch role {
	case roleCoordinator:
		out, err := mcp.GenerateCoordinatorConfigOpenCode(port)
		require.NoError(t, err)
		mcpConfig = out
	case roleWorker:
		out, err := mcp.GenerateWorkerConfigOpenCode(port, processID)
		require.NoError(t, err)
		mcpConfig = out
	case roleObserver:
		out, err := mcp.GenerateObserverConfigOpenCode(port)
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

// mcpOutput returns the OPENCODE_CONFIG_CONTENT environment entry.
func mcpOutput(t *testing.T, cfg client.Config) []byte {
	t.Helper()
	const prefix = "OPENCODE_CONFIG_CONTENT="
	var found []string
	for _, kv := range opencode.BuildEnv(opencode.ConfigFromClient(cfg)) {
		if strings.HasPrefix(kv, prefix) {
			found = append(found, kv)
		}
	}
	require.Len(t, found, 1, "exactly one %s entry", prefix)
	return []byte(found[0])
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
