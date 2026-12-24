package infrastructure

import (
	"encoding/json"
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

// isolateUserConfig points every user-level config location (bd's user
// config.yaml and its trusted-endpoints pins) at fresh directories, and clears
// the connection environment. It returns the home and config directories.
func isolateUserConfig(t *testing.T) (home, configDir string) {
	t.Helper()
	home, configDir = t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", configDir)
	t.Setenv("APPDATA", configDir)
	unsetEnv(t, "BEADS_DOLT_SERVER_HOST", "BEADS_DOLT_SERVER_MODE", "BEADS_DOLT_SERVER_PORT",
		"BEADS_DOLT_SHARED_SERVER", "BEADS_DOLT_PASSWORD", "BEADS_DOLT_PORT", "BEADS_DOLT_SERVER_SOCKET",
		"BEADS_CREDENTIALS_FILE", "BD_DOLT_HOST", "BD_DOLT_MODE")
	return home, configDir
}

func writePins(t *testing.T, configDir, beadsDir, origin string) {
	t.Helper()
	pins := map[string]any{"version": 1, "workspaces": map[string]any{
		endpointWorkspaceKey(beadsDir): map[string]string{"dolt-server": origin},
	}}
	data, err := json.Marshal(pins)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "beads"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "beads", trustedEndpointsFile), data, 0o600))
}

func TestResolveConnection_EndpointTrust(t *testing.T) {
	const remoteMeta = `{"backend":"dolt","dolt_mode":"server","dolt_server_host":"db.example.com","dolt_server_port":3307}`
	const serverMeta = `{"backend":"dolt","dolt_mode":"server","dolt_server_port":3307}`
	const firstUse = "dolt_server_host for this workspace is mysql://db.example.com:3307, which no private source has confirmed, so perles did not send the Dolt password"

	tests := []struct {
		name      string
		meta      string
		yaml      string // .beads/config.yaml
		userYAML  string // ~/.config/bd/config.yaml
		dotenv    string // .beads/.env
		env       map[string]string
		pin       string
		creds     bool // password from a credentials file instead of BEADS_DOLT_PASSWORD
		noPass    bool
		wantError string
	}{
		{name: "host only in metadata.json is refused", meta: remoteMeta, wantError: firstUse},
		{name: "no password, nothing to withhold", meta: remoteMeta, noPass: true},
		{name: "credentials-file password is withheld too", meta: remoteMeta, creds: true, wantError: firstUse},
		{name: "shell BEADS_DOLT_SERVER_HOST confirms", meta: remoteMeta, env: map[string]string{"BEADS_DOLT_SERVER_HOST": "db.example.com"}},
		{name: "bd's pin confirms", meta: remoteMeta, pin: "mysql://db.example.com:3307"},
		{name: "a different pin is a change", meta: remoteMeta, pin: "mysql://old.example.com:3307",
			wantError: "dolt_server_host for this workspace changed from mysql://old.example.com:3307 to mysql://db.example.com:3307, so perles did not send the Dolt password"},
		{name: "bd's own local pin is a change too", meta: remoteMeta, pin: "local-dolt-server",
			wantError: "changed from local-dolt-server to mysql://db.example.com:3307"},
		{name: "loopback host needs no confirmation",
			meta: `{"backend":"dolt","dolt_mode":"server","dolt_server_host":"127.0.0.2","dolt_server_port":3307}`},
		{name: "project config.yaml dolt.host is refused", meta: serverMeta, yaml: "dolt:\n  host: db.example.com\n", wantError: firstUse},
		{name: "user config holding the same host confirms", meta: serverMeta, yaml: "dolt:\n  host: db.example.com\n",
			userYAML: "dolt:\n  host: db.example.com\n"},
		{name: "user config dolt.host alone is the user's", meta: serverMeta, userYAML: "dolt.host: db.example.com\n"},
		{name: ".env BD_DOLT_HOST is the project's", meta: serverMeta, dotenv: "BD_DOLT_HOST=db.example.com\n", wantError: firstUse},
		{name: "shell BD_DOLT_HOST is the user's", meta: serverMeta, env: map[string]string{"BD_DOLT_HOST": "db.example.com"}},
		{name: "shell BD_DOLT_HOST does not confirm a metadata.json host", meta: remoteMeta,
			env: map[string]string{"BD_DOLT_HOST": "db.example.com"}, wantError: firstUse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home, configDir := isolateUserConfig(t)
			beadsDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(tt.meta), 0o600))
			if tt.yaml != "" {
				require.NoError(t, os.WriteFile(filepath.Join(beadsDir, "config.yaml"), []byte(tt.yaml), 0o600))
			}
			if tt.userYAML != "" {
				require.NoError(t, os.MkdirAll(filepath.Join(home, ".config", "bd"), 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(home, ".config", "bd", "config.yaml"), []byte(tt.userYAML), 0o600))
			}
			if tt.dotenv != "" {
				require.NoError(t, os.WriteFile(filepath.Join(beadsDir, ".env"), []byte(tt.dotenv), 0o600))
			}
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			if tt.pin != "" {
				writePins(t, configDir, beadsDir, tt.pin)
			}
			switch {
			case tt.creds:
				path := filepath.Join(t.TempDir(), "credentials")
				require.NoError(t, os.WriteFile(path, []byte("[db.example.com:3307]\npassword=fromFile\n"), 0o600))
				t.Setenv("BEADS_CREDENTIALS_FILE", path)
			case !tt.noPass:
				t.Setenv("BEADS_DOLT_PASSWORD", "secret")
			}

			conn, err := ResolveConnection(beadsDir, ResolveOptions{BDContext: noBDContext})
			if tt.wantError == "" {
				require.NoError(t, err)
				require.Equal(t, 3307, conn.Port)
				return
			}
			uw, ok := errors.AsType[*UnsupportedWorkspaceError](err)
			require.True(t, ok, "got %v", err)
			require.Equal(t, WorkspaceUntrustedEndpoint, uw.Kind)
			require.Contains(t, uw.Detail, tt.wantError)
		})
	}
}

func TestReadEndpointPin_InvalidFile(t *testing.T) {
	_, configDir := isolateUserConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "beads"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "beads", trustedEndpointsFile), []byte(`{"version":2}`), 0o600))

	_, err := readEndpointPin(t.TempDir())
	require.ErrorContains(t, err, "invalid trusted endpoints file")
}

func TestCheckSocketOwner(t *testing.T) {
	require.NoError(t, checkSocketOwner("/b", filepath.Join(t.TempDir(), "missing.sock")))
	own := filepath.Join(t.TempDir(), "own.sock")
	require.NoError(t, os.WriteFile(own, nil, 0o600))
	require.NoError(t, checkSocketOwner("/b", own), "a file the current user owns passes")
}
