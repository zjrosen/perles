package gemini

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/client"
)

// Process represents a headless Gemini CLI process.
// Process implements client.HeadlessProcess by embedding BaseProcess.
type Process struct {
	*client.BaseProcess
}

// ErrTimeout is returned when a Gemini process exceeds its configured timeout.
var ErrTimeout = fmt.Errorf("gemini process timed out")

// ErrNoAuth is returned when no valid authentication is found.
var ErrNoAuth = fmt.Errorf("gemini: no authentication found - set GEMINI_API_KEY, GOOGLE_API_KEY, or run 'gemini' and sign in with Google")

// ErrNotFound is returned when the gemini executable cannot be found.
var ErrNotFound = fmt.Errorf("gemini: executable not found - install with 'npm install -g @google/gemini-cli' or ensure 'gemini' is in PATH")

// defaultKnownPaths defines the priority-ordered paths to check for the gemini executable.
// These are checked before falling back to PATH lookup.
var defaultKnownPaths = []string{
	"~/.npm/bin/{name}",        // npm global install location
	"/opt/homebrew/bin/{name}", // Apple Silicon Mac (Homebrew)
	"/usr/local/bin/{name}",    // Intel Mac / Linux
}

// forceEncryptedStorageEnv set to "true" makes Gemini CLI keep the Google login in the
// OS keychain (or an encrypted file) instead of oauth_creds.json.
const forceEncryptedStorageEnv = "GEMINI_FORCE_ENCRYPTED_FILE_STORAGE"

// geminiHome returns the directory Gemini CLI uses as home, which holds .gemini.
func geminiHome() (string, error) {
	if home := os.Getenv("GEMINI_CLI_HOME"); home != "" {
		return home, nil
	}
	return os.UserHomeDir()
}

// validateAuth checks for valid Gemini authentication.
// It checks in order: Google login, GEMINI_API_KEY env, GOOGLE_API_KEY env.
func validateAuth() error {
	// "Login with Google" is stored in ~/.gemini/oauth_creds.json. The mcp-oauth-tokens*
	// files next to it hold logins to MCP servers, which say nothing about Gemini's own.
	if homeDir, err := geminiHome(); err == nil {
		credsPath := filepath.Join(homeDir, ".gemini", "oauth_creds.json")
		if _, err := os.Stat(credsPath); err == nil {
			log.Debug(log.CatOrch, "Found Google login", "subsystem", "gemini", "path", credsPath)
			return nil
		}
	}
	if os.Getenv(forceEncryptedStorageEnv) == "true" {
		// The login can't be checked from here; Gemini reports a missing one itself.
		log.Debug(log.CatOrch, "Gemini login is in encrypted storage, not checked", "subsystem", "gemini")
		return nil
	}

	// Check for GEMINI_API_KEY environment variable
	if os.Getenv("GEMINI_API_KEY") != "" {
		log.Debug(log.CatOrch, "Found GEMINI_API_KEY", "subsystem", "gemini")
		return nil
	}

	// Check for GOOGLE_API_KEY environment variable
	if os.Getenv("GOOGLE_API_KEY") != "" {
		log.Debug(log.CatOrch, "Found GOOGLE_API_KEY", "subsystem", "gemini")
		return nil
	}

	return ErrNoAuth
}

// Spawn creates and starts a new headless Gemini process.
// Context is used for cancellation and timeout control.
func Spawn(ctx context.Context, cfg Config) (*Process, error) {
	return spawnProcess(ctx, cfg, false)
}

// Resume continues an existing Gemini session using --resume flag.
func Resume(ctx context.Context, sessionID string, cfg Config) (*Process, error) {
	cfg.SessionID = sessionID
	return spawnProcess(ctx, cfg, true)
}

// spawnProcess is the internal implementation for both Spawn and Resume.
// Uses SpawnBuilder for clean process lifecycle management.
//
// CRITICAL: Pre-spawn validation (validateAuth, setupMCPConfig) MUST execute
// BEFORE SpawnBuilder - these do filesystem writes and auth checks that must
// happen before process spawning begins.
func spawnProcess(ctx context.Context, cfg Config, _ bool) (*Process, error) {
	// PRE-SPAWN VALIDATION (stays in provider - BEFORE SpawnBuilder)
	if err := validateAuth(); err != nil {
		return nil, err
	}

	// PRE-SPAWN EXECUTABLE DISCOVERY (stays in provider)
	execPath, err := client.NewExecutableFinder("gemini",
		client.WithKnownPaths(defaultKnownPaths...),
	).Find()
	if err != nil {
		return nil, err
	}

	// PRE-SPAWN FILESYSTEM WRITES (stays in provider - BEFORE SpawnBuilder)
	// setupMCPConfig() writes to .gemini/settings.json
	allowed, err := setupMCPConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to setup MCP config: %w", err)
	}
	cfg.AllowedMCPServers = allowed

	args := buildArgs(cfg)
	parser := NewParser()

	// Build environment variables (BEADS_DIR if set)
	env := client.BuildEnvVars(client.Config{BeadsDir: cfg.BeadsDir})

	// SpawnBuilder handles spawn mechanics only - all pre-spawn validation
	// has already completed above
	base, err := client.NewSpawnBuilder(ctx).
		WithExecutable(execPath, args).
		WithWorkDir(cfg.WorkDir).
		WithSessionRef(cfg.SessionID).
		WithTimeout(cfg.Timeout).
		WithParser(parser).
		WithSessionExtractor(parser.ExtractSessionRef).
		WithStderrCapture(true).
		WithProviderName("gemini").
		WithEnv(env).
		Build()
	if err != nil {
		return nil, fmt.Errorf("gemini: %w", err)
	}

	return &Process{BaseProcess: base}, nil
}

// Ensure Process implements client.HeadlessProcess at compile time.
var _ client.HeadlessProcess = (*Process)(nil)
