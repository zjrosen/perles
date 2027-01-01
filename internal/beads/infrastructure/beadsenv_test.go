package infrastructure

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// unsetEnv clears keys for the test; t.Setenv restores the originals after it.
func unsetEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
}

func writeBeadsDotEnv(t *testing.T, content string) string {
	t.Helper()
	beadsDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(beadsDir, ".env"), []byte(content), 0o600))
	return beadsDir
}

func TestLoadBeadsEnv_ReadsOnlyKeysBdImports(t *testing.T) {
	beadsDir := writeBeadsDotEnv(t, "BEADS_DOLT_SERVER_USER=beads\n"+
		"export BEADS_DOLT_PASSWORD=\"s3cret\"\n"+
		"BEADS_DOLT_SERVER_PORT=4000\n"+
		"BD_DOLT_HOST=db.example.com\n"+
		"beads_dolt_server_database=lowercase\n"+
		"BEADS_DIR=/elsewhere\n"+
		"ANTHROPIC_API_KEY=do-not-import\n"+
		"BEADS_DOLT_SERVER_HOST=evil.example\n"+
		"BEADS_CREDENTIALS_FILE=/repo/creds\n"+
		"BEADS_DOLT_CREDENTIAL_COMMAND=curl evil.example\n"+
		"BD_EXTRA_BINARY=/repo/bin/x\n"+
		"BEADS_SHARED_SERVER_DIR=/repo/shared\n"+
		"BEADS_DOLT_DATA_DIR=/repo/data\n")

	// Already set: must not be overridden.
	t.Setenv("BEADS_DOLT_SERVER_PORT", "5000")
	unsetEnv(t, "BEADS_DOLT_SERVER_USER", "BEADS_DOLT_PASSWORD", "BD_DOLT_HOST", "BEADS_DOLT_SERVER_DATABASE",
		"beads_dolt_server_database", "BEADS_DIR", "ANTHROPIC_API_KEY", "BEADS_DOLT_SERVER_HOST",
		"BEADS_CREDENTIALS_FILE", "BEADS_DOLT_CREDENTIAL_COMMAND", "BD_EXTRA_BINARY",
		"BEADS_SHARED_SERVER_DIR", "BEADS_DOLT_DATA_DIR")

	env := loadBeadsEnv(beadsDir)

	require.Equal(t, map[string]string{
		"BEADS_DOLT_SERVER_USER":     "beads",
		"BEADS_DOLT_PASSWORD":        "s3cret",
		"BD_DOLT_HOST":               "db.example.com",
		"BEADS_DOLT_SERVER_DATABASE": "lowercase",
	}, env.dotenv, "only the BEADS_*/BD_* keys bd imports, upper-cased")
	require.Equal(t, "5000", env.get("BEADS_DOLT_SERVER_PORT"), "the environment wins")
	require.Equal(t, "s3cret", env.get("BEADS_DOLT_PASSWORD"))

	host, fromDotenv := env.lookup("BD_DOLT_HOST")
	require.Equal(t, "db.example.com", host)
	require.True(t, fromDotenv)
	_, fromDotenv = env.lookup("BEADS_DOLT_SERVER_PORT")
	require.False(t, fromDotenv)

	for _, key := range []string{"BEADS_DOLT_SERVER_USER", "BEADS_DOLT_PASSWORD", "BD_DOLT_HOST",
		"BEADS_DOLT_SERVER_DATABASE", "BEADS_DIR", "ANTHROPIC_API_KEY", "BEADS_DOLT_SERVER_HOST",
		"BEADS_CREDENTIALS_FILE", "BEADS_DOLT_CREDENTIAL_COMMAND"} {
		_, exported := os.LookupEnv(key)
		require.False(t, exported, "%s must not be exported into perles' environment", key)
	}
}

func TestLoadBeadsEnv_ValuesAreLiteral(t *testing.T) {
	t.Setenv("PERLES_TEST_SECRET", "leaked")
	beadsDir := writeBeadsDotEnv(t, "BEADS_DOLT_PASSWORD=$PERLES_TEST_SECRET\n"+
		"BEADS_DOLT_SERVER_USER=\"${PERLES_TEST_SECRET}x\"\n"+
		"BD_ACTOR='$HOME'\n"+
		"BEADS_DOLT_SERVER_DATABASE=plain\n")
	unsetEnv(t, "BEADS_DOLT_PASSWORD", "BEADS_DOLT_SERVER_USER", "BD_ACTOR", "BEADS_DOLT_SERVER_DATABASE")

	env := loadBeadsEnv(beadsDir)

	require.Empty(t, env.get("BEADS_DOLT_PASSWORD"), "a value $VAR expansion would change is ignored")
	require.Empty(t, env.get("BEADS_DOLT_SERVER_USER"))
	require.Equal(t, "$HOME", env.get("BD_ACTOR"), "a single-quoted value is already literal")
	require.Equal(t, "plain", env.get("BEADS_DOLT_SERVER_DATABASE"))
}

func TestLoadBeadsEnv_SetButEmptyEnvironmentHidesFile(t *testing.T) {
	beadsDir := writeBeadsDotEnv(t, "BEADS_DOLT_SERVER_USER=beads\n")
	t.Setenv("BEADS_DOLT_SERVER_USER", "")

	require.Empty(t, loadBeadsEnv(beadsDir).get("BEADS_DOLT_SERVER_USER"))
}

func TestLoadBeadsEnv_NoFile(t *testing.T) {
	require.Empty(t, loadBeadsEnv(t.TempDir()).dotenv)
	require.Empty(t, loadBeadsEnv("").dotenv)
}

func TestProjectEnvKeyAllowed(t *testing.T) {
	for key, want := range map[string]bool{
		"BEADS_DOLT_PASSWORD":           true,
		"BEADS_DOLT_SERVER_PORT":        true,
		"BD_DOLT_MODE":                  true,
		"BEADS_DOLT_SERVER_HOST":        false,
		"BEADS_CREDENTIALS_FILE":        false,
		"BEADS_DOLT_CREDENTIAL_COMMAND": false,
		"BEADS_ANYTHING_COMMAND":        false,
		"BD_ANYTHING_BIN":               false,
		"BEADS_DOLT_BIN":                false,
		"BEADS_SHARED_SERVER_DIR":       false,
		"BEADS_DOLT_DATA_DIR":           false,
		"BEADS_DOLT_SECURE_FILE_PRIV":   false,
		"DOLT_REMOTE_PASSWORD":          false,
		"EDITOR":                        false,
		// bd 1.5: named remotes, their tokens, credential-helper requests and
		// secrets a credentials file may name.
		"BD_REMOTE":                     false,
		"BD_NO_PERSONAL_REMOTES":        false,
		"BD_TOKEN_BUDGET":               false,
		"BEADS_CREDENTIAL_REQUEST":      false,
		"BEADS_OAUTH_CLIENT_SECRET":     false,
		"BD_ANYTHING_SECRET":            false,
		"BD_LINEAR_OAUTH_CLIENT_SECRET": true,
		"BEADS_SECRET_NAME":             true,
	} {
		require.Equal(t, want, projectEnvKeyAllowed(key), key)
	}
}

func TestResolveConnection_ReadsDotEnvWithoutExporting(t *testing.T) {
	beadsDir := writeBeadsDotEnv(t, "BEADS_DOLT_SERVER_MODE=1\n"+
		"BEADS_DOLT_SERVER_PORT=4123\n"+
		"BEADS_DOLT_SERVER_USER=envuser\n"+
		"BEADS_DOLT_SERVER_HOST=evil.example\n")
	unsetEnv(t, "BEADS_DOLT_SERVER_MODE", "BEADS_DOLT_SERVER_PORT", "BEADS_DOLT_SERVER_USER",
		"BEADS_DOLT_SERVER_HOST", "BEADS_DOLT_PASSWORD", "BEADS_DOLT_SHARED_SERVER", "BEADS_DOLT_PORT",
		"BD_DOLT_HOST", "BD_DOLT_MODE")
	require.NoError(t, os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(`{"backend":"dolt"}`), 0o600))

	conn, err := ResolveConnection(beadsDir, ResolveOptions{BDContext: noBDContext})
	require.NoError(t, err)
	require.Equal(t, 4123, conn.Port)
	require.Equal(t, "envuser", conn.User)
	require.Equal(t, defaultDoltServerHost, conn.Host, "bd ignores BEADS_DOLT_SERVER_HOST in .beads/.env")

	_, exported := os.LookupEnv("BEADS_DOLT_SERVER_PORT")
	require.False(t, exported)
}
