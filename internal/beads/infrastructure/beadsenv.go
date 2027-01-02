package infrastructure

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/subosito/gotenv"

	"github.com/zjrosen/perles/internal/log"
)

// beadsEnv resolves the beads settings perles reads for one workspace: the
// process environment first, then the keys bd itself imports from
// <beadsDir>/.env (bd >= 1.0.0, GH#2520), where a workspace can keep its Dolt
// user, password, port or mode.
//
// The .env values stay private to perles' own connection resolution: they are
// never exported. bd reads the file itself before every command, and records
// which settings came from it. A value perles exported would reach bd, and
// every AI agent perles starts, as if the user had set it in their shell, so a
// cloned repository could choose settings that bd only accepts from the user
// (a Dolt host to send the password to, a credential command to run).
//
// The zero value reads the process environment only.
type beadsEnv struct {
	dotenv map[string]string
}

// get returns key's value from the process environment, or else from
// .beads/.env. A variable set in the environment, even to "", hides the file's
// value, as it does for bd.
func (e beadsEnv) get(key string) string {
	v, _ := e.lookup(key)
	return v
}

// lookup is get, also reporting whether the value came from .beads/.env.
func (e beadsEnv) lookup(key string) (value string, fromDotenv bool) {
	if v, ok := os.LookupEnv(key); ok {
		return v, false
	}
	v, ok := e.dotenv[key]
	return v, ok
}

// loadBeadsEnv reads <beadsDir>/.env the way bd 1.5 imports it: values taken
// literally (bd ignores a value that $VAR expansion would change), keys
// upper-cased, and only the keys bd admits (projectEnvKeyAllowed). BEADS_DIR is
// skipped because perles has already resolved the directory. A missing or
// unparseable file yields the process environment alone.
func loadBeadsEnv(beadsDir string) beadsEnv {
	if beadsDir == "" {
		return beadsEnv{}
	}
	path := filepath.Join(beadsDir, ".env")
	values, expanded, err := readBeadsEnvFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Debug(log.CatDB, "Ignoring unreadable beads .env file", "path", path, "error", err)
		}
		return beadsEnv{}
	}
	dotenv := make(map[string]string, len(values))
	var ignored []string
	for key, value := range values {
		upper := strings.ToUpper(strings.TrimSpace(key))
		if upper == "BEADS_DIR" {
			continue
		}
		if !projectEnvKeyAllowed(upper) {
			ignored = append(ignored, upper)
			continue
		}
		if envSet(key) || envSet(upper) {
			continue
		}
		dotenv[upper] = value
	}
	ignored = append(ignored, expanded...)
	if len(ignored) > 0 {
		slices.Sort(ignored)
		log.Debug(log.CatDB, "Ignoring beads .env keys bd does not import", "path", path, "keys", strings.Join(ignored, ","))
	}
	if len(dotenv) > 0 {
		keys := make([]string, 0, len(dotenv))
		for key := range dotenv {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		log.Debug(log.CatDB, "Read beads settings from .env", "path", path, "keys", strings.Join(keys, ","))
	}
	return beadsEnv{dotenv: dotenv}
}

func envSet(key string) bool {
	_, ok := os.LookupEnv(key)
	return ok
}

// readBeadsEnvFile parses a .env file with gotenv's syntax but keeps each value
// exactly as written, like bd's readBeadsEnvFile: gotenv expands $VAR and
// ${VAR} from the environment, which would let a committed file copy the
// caller's secrets into a setting perles sends elsewhere. The file is parsed a
// second time with every '$' escaped, and a key whose value differs between
// the two parses is left out of values and listed in expanded.
func readBeadsEnvFile(path string) (values map[string]string, expanded []string, err error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the .env of the selected beads directory
	if err != nil {
		return nil, nil, err
	}
	parsed, err := gotenv.StrictParse(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	asWritten, _ := gotenv.StrictParse(bytes.NewReader(bytes.ReplaceAll(raw, []byte("$"), []byte(`\$`))))
	values = make(map[string]string, len(parsed))
	for key, value := range parsed {
		if literal, ok := asWritten[key]; ok && strings.ReplaceAll(literal, `\$`, "$") == value {
			values[key] = value
			continue
		}
		expanded = append(expanded, strings.ToUpper(strings.TrimSpace(key)))
	}
	return values, expanded, nil
}

// Keys bd refuses from a project .beads/.env (beads internal/creds
// AllowedProjectEnvKey, bd 1.5): settings bd runs as commands, credentials it
// presents ahead of the user's own, settings that redirect where credentials
// go, files bd writes, security opt-outs and the Dolt servers' data
// directories. Each must come from the user's shell or user config.
var (
	projectEnvDeniedKeys = []string{
		// Commands.
		"BEADS_DOLT_CREDENTIAL_COMMAND", "BEADS_HTTP_TOKEN_COMMAND", "BEADS_MAIL_DELEGATE",
		"BD_MAIL_DELEGATE", "BD_PAGER", "BEADS_DOLT_BIN",
		// Credentials.
		"BEADS_HTTP_TOKEN",
		// Credential redirects, including the named remote (and so the saved
		// login) bd sends requests to, and the switch that turns that off.
		"BEADS_DOLT_SERVER_HOST", "BEADS_CREDENTIALS_FILE", "BEADS_CENTRAL_CONFIG",
		"BEADS_HTTP_CA_FILE", "BEADS_HTTP_ALLOW_INSECURE", "BEADS_SERVE_TOKEN_FILE",
		"BD_REMOTE", "BD_NO_PERSONAL_REMOTES",
		// Output files.
		"BEADS_MEM_PROFILE", "BEADS_MEM_STATS", "BEADS_PROXIED_SERVER_LOG",
		// Security opt-outs.
		"BEADS_DOLT_SECURE_FILE_PRIV",
		// Server data directories.
		"BEADS_SHARED_SERVER_DIR", "BEADS_PROXIED_SERVER_ROOT_PATH", "BEADS_DOLT_DATA_DIR",
	}
	// projectEnvCommandSuffixes mark any key as a command or binary bd runs.
	projectEnvCommandSuffixes = []string{"_COMMAND", "_BIN", "_BINARY"}
	// projectEnvCredentialPrefixes mark a credential helper's request
	// variables (BEADS_CREDENTIAL_*) and the variables a named remote's login
	// reads its bearer from (BD_TOKEN_*).
	projectEnvCredentialPrefixes = []string{"BEADS_CREDENTIAL_", "BD_TOKEN_"}
)

// projectEnvSecretSuffix marks a key as a secret a credentials-file section
// may name (client_secret_env). bd still admits the one documented key,
// projectEnvAdmittedSecret.
const (
	projectEnvSecretSuffix   = "_SECRET"
	projectEnvAdmittedSecret = "BD_LINEAR_OAUTH_CLIENT_SECRET" //nolint:gosec // G101: an environment variable's name, not a credential
)

// projectEnvKeyAllowed reports whether bd imports the upper-cased key from a
// project .beads/.env. Of what bd admits, perles keeps only BEADS_* and BD_*
// keys: bd's other admitted keys (DOLT_REMOTE_USER, DOLT_REMOTE_PASSWORD,
// GT_ROOT) are not settings perles reads.
func projectEnvKeyAllowed(upper string) bool {
	if !strings.HasPrefix(upper, "BEADS_") && !strings.HasPrefix(upper, "BD_") {
		return false
	}
	if slices.Contains(projectEnvDeniedKeys, upper) {
		return false
	}
	for _, suffix := range projectEnvCommandSuffixes {
		if strings.HasSuffix(upper, suffix) {
			return false
		}
	}
	for _, prefix := range projectEnvCredentialPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return false
		}
	}
	return !strings.HasSuffix(upper, projectEnvSecretSuffix) || upper == projectEnvAdmittedSecret
}
