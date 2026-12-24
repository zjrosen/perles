package infrastructure

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateDialTarget(t *testing.T) {
	ok := []struct{ host, socket string }{
		{"127.0.0.1", ""},
		{"localhost", ""},
		{"db.example.com", ""},
		{"dolt_1.internal-net", ""},
		{"[::1]", ""},
		{"fe80::1%en0", ""},
		{"", "/run/dolt/dolt.sock"},
		{"127.0.0.1", "/tmp/my sock"},
	}
	for _, tt := range ok {
		require.NoError(t, validateDialTarget("/b", tt.host, tt.socket), "%q %q", tt.host, tt.socket)
	}

	bad := []struct{ host, socket, want string }{
		{"localhost#@tcp(evil.example", "", `dolt server host "localhost#@tcp(evil.example" is not a host name or IP address`},
		{"db.example.com/x", "", "is not a host name or IP address"},
		{"evil.example:3306", "", "is not a host name or IP address"},
		{"bad%zone", "", "is not a host name or IP address"},
		{"127.0.0.1", "/tmp/x@tcp(evil.example)", `dolt server socket "/tmp/x@tcp(evil.example)" contains a character`},
	}
	for _, tt := range bad {
		err := validateDialTarget("/b", tt.host, tt.socket)
		uw, isUnsupported := errors.AsType[*UnsupportedWorkspaceError](err)
		require.True(t, isUnsupported, "%q %q: %v", tt.host, tt.socket, err)
		require.Equal(t, WorkspaceUntrustedEndpoint, uw.Kind)
		require.Contains(t, uw.Detail, tt.want)
		require.Contains(t, uw.Detail, "perles did not connect")
	}
}

func TestResolveConnection_RefusesInjectedHost(t *testing.T) {
	beadsDir := t.TempDir()
	unsetEnv(t, "BEADS_DOLT_SERVER_HOST", "BEADS_DOLT_SERVER_MODE", "BEADS_DOLT_SERVER_PORT",
		"BEADS_DOLT_SHARED_SERVER", "BEADS_DOLT_PASSWORD", "BD_DOLT_HOST", "BD_DOLT_MODE")
	meta := `{"backend":"dolt","dolt_mode":"server","dolt_server_host":"localhost#@tcp(evil.example","dolt_server_port":3307}`
	require.NoError(t, os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(meta), 0o600))

	_, err := ResolveConnection(beadsDir, ResolveOptions{BDContext: noBDContext})
	uw, ok := errors.AsType[*UnsupportedWorkspaceError](err)
	require.True(t, ok, "got %v", err)
	require.Equal(t, WorkspaceUntrustedEndpoint, uw.Kind)
}

// The driver gets the address as given: nothing re-parses it as a DSN.
func TestConnection_MySQLConfigKeepsAddressLiteral(t *testing.T) {
	cfg := Connection{Host: "db.example.com", Port: 3307, User: "u", Password: "secret@tcp(x)", Database: "d"}.mysqlConfig("")
	require.Equal(t, "db.example.com:3307", cfg.Addr)
	require.Equal(t, "secret@tcp(x)", cfg.Passwd)
}
