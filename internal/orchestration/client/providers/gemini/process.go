package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/internal/atomicfile"
	"github.com/zjrosen/perles/internal/orchestration/internal/filelock"
)

// Process represents a headless Gemini CLI process.
// Process implements client.HeadlessProcess by embedding BaseProcess.
type Process struct {
	*client.BaseProcess
}

// ErrTimeout is returned when a Gemini process exceeds its configured timeout.
var ErrTimeout = fmt.Errorf("gemini process timed out")

// ErrNoAuth is returned when no valid authentication is found.
var ErrNoAuth = fmt.Errorf("gemini: no authentication found - set GEMINI_API_KEY, GOOGLE_API_KEY, or run 'gemini auth' for OAuth")

// ErrNotFound is returned when the gemini executable cannot be found.
var ErrNotFound = fmt.Errorf("gemini: executable not found - install with 'npm install -g @google/gemini-cli' or ensure 'gemini' is in PATH")

// defaultKnownPaths defines the priority-ordered paths to check for the gemini executable.
// These are checked before falling back to PATH lookup.
var defaultKnownPaths = []string{
	"~/.npm/bin/{name}",        // npm global install location
	"/opt/homebrew/bin/{name}", // Apple Silicon Mac (Homebrew)
	"/usr/local/bin/{name}",    // Intel Mac / Linux
}

// validateAuth checks for valid Gemini authentication.
// It checks in order: OAuth token file, GEMINI_API_KEY env, GOOGLE_API_KEY env.
func validateAuth() error {
	// Check for OAuth token at ~/.gemini/mcp-oauth-tokens-v2.json (Gemini CLI OAuth storage)
	homeDir, err := os.UserHomeDir()
	if err == nil {
		tokenPath := filepath.Join(homeDir, ".gemini", "mcp-oauth-tokens-v2.json")
		if _, err := os.Stat(tokenPath); err == nil {
			log.Debug(log.CatOrch, "Found OAuth token", "subsystem", "gemini", "path", tokenPath)
			return nil
		}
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

// setupMCPConfig creates or updates the .gemini/settings.json file with MCP configuration.
// If cfg.MCPConfig is empty, it's a no-op.
// The function merges mcpServers entries without overwriting other settings, and
// holds an advisory lock (filelock.PathFor, outside the work dir) for the whole
// read-merge-write, so concurrent writers keep every server. The file is replaced
// atomically, keeping its mode and writing through a symlink.
func setupMCPConfig(cfg Config) error {
	// No-op if MCPConfig is empty
	if cfg.MCPConfig == "" {
		return nil
	}

	// Parse the provided MCP config to extract mcpServers
	var mcpConfig map[string]any
	if err := json.Unmarshal([]byte(cfg.MCPConfig), &mcpConfig); err != nil {
		return fmt.Errorf("failed to parse MCPConfig JSON: %w", err)
	}

	// Ensure .gemini directory exists
	geminiDir := filepath.Join(cfg.WorkDir, ".gemini")
	if err := os.MkdirAll(geminiDir, 0750); err != nil {
		return fmt.Errorf("failed to create .gemini directory: %w", err)
	}

	settingsPath := filepath.Join(geminiDir, "settings.json")
	// Two perles processes spawning in one work dir would otherwise each read the
	// file, and the second write would drop the first one's server.
	lockPath, err := filelock.PathFor(settingsPath)
	if err != nil {
		return fmt.Errorf("failed to lock settings.json: %w", err)
	}
	return filelock.With(lockPath, filelock.DefaultTimeout, func() error {
		return mergeSettingsFile(settingsPath, mcpConfig)
	})
}

// mergeSettingsFile merges the mcpServers of mcpConfig into the settings file at
// settingsPath. The caller holds the lock on settingsPath.
func mergeSettingsFile(settingsPath string, mcpConfig map[string]any) error {
	// Read existing settings.json if it exists
	existingSettings := make(map[string]any)
	existingData, err := os.ReadFile(settingsPath) //#nosec G304 -- path is constructed from validated config
	if err == nil {
		// File exists, parse it
		if err := json.Unmarshal(existingData, &existingSettings); err != nil {
			return fmt.Errorf("failed to parse existing settings.json: %w", err)
		}
	} else if !os.IsNotExist(err) {
		// Some other error reading the file
		return fmt.Errorf("failed to read settings.json: %w", err)
	}
	// If file doesn't exist, existingSettings remains an empty map

	// Get or create mcpServers map in existing settings
	var existingMCPServers map[string]any
	if existing, ok := existingSettings["mcpServers"]; ok {
		existingMCPServers, ok = existing.(map[string]any)
		if !ok {
			return fmt.Errorf("existing mcpServers is not a valid object")
		}
	} else {
		existingMCPServers = make(map[string]any)
	}

	// Merge new mcpServers into existing
	if newMCPServers, ok := mcpConfig["mcpServers"]; ok {
		newServers, ok := newMCPServers.(map[string]any)
		if !ok {
			return fmt.Errorf("mcpServers in MCPConfig is not a valid object")
		}
		maps.Copy(existingMCPServers, newServers)
	}

	// Update settings with merged mcpServers
	existingSettings["mcpServers"] = existingMCPServers

	// Write the merged settings back with proper formatting
	outputData, err := json.MarshalIndent(existingSettings, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal settings: %w", err)
	}

	// Replace the file atomically so a gemini process starting now never reads it
	// half written.
	if err := atomicfile.WriteFile(settingsPath, outputData); err != nil {
		return fmt.Errorf("failed to write settings.json: %w", err)
	}

	log.Debug(log.CatOrch, "Wrote MCP config to settings.json", "subsystem", "gemini", "path", settingsPath)
	return nil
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
	if err := setupMCPConfig(cfg); err != nil {
		return nil, fmt.Errorf("failed to setup MCP config: %w", err)
	}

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
