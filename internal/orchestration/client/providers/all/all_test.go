package all

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// TestAll_RegistersEveryProvider fails when a provider package beside this one
// is not imported here. Its directory name is its client type.
func TestAll_RegistersEveryProvider(t *testing.T) {
	entries, err := os.ReadDir("..")
	require.NoError(t, err)
	var want []client.ClientType
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "all" {
			want = append(want, client.ClientType(entry.Name()))
		}
	}
	require.NotEmpty(t, want)
	require.Equal(t, want, client.RegisteredClients())
}

// TestAll_ConfigKeyPaths: a provider's keys are "<block>.<key>" in blocks named
// after it, so that providers cannot collide with each other.
func TestAll_ConfigKeyPaths(t *testing.T) {
	for _, k := range client.ConfigKeys() {
		require.Equal(t, 1, strings.Count(k.Path, "."), k.Path)
		block, _, _ := strings.Cut(k.Path, ".")
		owner, _, _ := strings.Cut(block, "_")
		require.True(t, client.IsRegistered(client.ClientType(owner)), k.Path)
	}
}
