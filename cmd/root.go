package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/zjrosen/perles/communityworkflows"
	"github.com/zjrosen/perles/internal/app"
	beadsdomain "github.com/zjrosen/perles/internal/beads/domain"
	"github.com/zjrosen/perles/internal/config"
	"github.com/zjrosen/perles/internal/keys"
	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/proctree"
	"github.com/zjrosen/perles/internal/paths"
	appreg "github.com/zjrosen/perles/internal/registry/application"
	"github.com/zjrosen/perles/internal/task"
	"github.com/zjrosen/perles/internal/templates"
	"github.com/zjrosen/perles/internal/ui/nobeads"
	"github.com/zjrosen/perles/internal/ui/outdated"
	"github.com/zjrosen/perles/internal/ui/serverdown"
	"github.com/zjrosen/perles/internal/ui/unsupported"
)

func init() {
	// Force lipgloss/termenv to query terminal background color BEFORE
	// any Bubble Tea program starts. This prevents the terminal's OSC 11
	// response from racing with Bubble Tea's input loop and appearing as
	// garbage text in input fields.
	//
	// See: https://github.com/charmbracelet/bubbletea/issues/1036
	_ = lipgloss.HasDarkBackground()
}

var (
	version         = "dev"
	cfgFile         string
	cfg             config.Config
	debugFlag       bool
	apiPortFlag     int
	registryService *appreg.RegistryService
)

var rootCmd = &cobra.Command{
	Use:     "perles",
	Short:   "A terminal ui for beads issue tracking",
	Long:    `A terminal user interface for viewing and managing beads issues in a kanban-style board with BQL support.`,
	Version: version,
	RunE:    runApp,
	// Flags and arguments are parsed by now, so an error from here on is not a
	// usage mistake and is printed without the usage text.
	PersistentPreRun: func(cmd *cobra.Command, _ []string) {
		cmd.SilenceUsage = true
	},
}

func init() {
	cobra.OnInitialize(initConfig)

	rootCmd.PersistentFlags().StringVarP(&cfgFile, "config", "c", "",
		"config file (default: ~/.config/perles/config.yaml)")
	rootCmd.Flags().StringP("beads-dir", "b", "",
		"path to beads database directory")
	rootCmd.Flags().StringP("markdown-style", "", "",
		"markdown rendering style: \"dark\" (default) or \"light\"")
	rootCmd.PersistentFlags().BoolVarP(&debugFlag, "debug", "d", false,
		"enable debug mode with logging (also: PERLES_DEBUG=1)")
	rootCmd.Flags().IntVarP(&apiPortFlag, "port", "p", 0,
		"API server port (0 = auto-assign, overrides config)")

	bindConfigFlags()
}

// defaultConfigPath is where `perles init` and the first TUI launch write the
// default config template.
const defaultConfigPath = ".perles/config.yaml"

// configNotFound records that initConfig found no config file anywhere.
// The root TUI command uses it to write a default config on first launch.
var configNotFound bool

// bindConfigFlags binds root command flags to their viper config keys.
func bindConfigFlags() {
	_ = viper.BindPFlag("beads_dir", rootCmd.Flags().Lookup("beads-dir"))
	_ = viper.BindPFlag("ui.markdown_style", rootCmd.Flags().Lookup("markdown-style"))
}

// setConfigDefaults registers a viper default for every config key that
// config.Defaults() gives a non-zero value. cfg is unmarshalled from zero
// values, so any key without a viper default silently becomes its zero value
// when the config file omits it.
//
// orchestration.client, coordinator_client and worker_client intentionally have
// no viper default: the CoordinatorClientType/WorkerClientType resolvers fall
// back role-specific key > legacy client > "claude", and a default on the
// role-specific keys would always shadow the legacy client key.
//
// views has no default either: Config.GetViews falls back to DefaultViews().
func setConfigDefaults() {
	defaults := config.Defaults()
	viper.SetDefault("backend", defaults.Backend)

	// UI defaults
	viper.SetDefault("ui.show_counts", defaults.UI.ShowCounts)
	viper.SetDefault("ui.show_status_bar", defaults.UI.ShowStatusBar)
	viper.SetDefault("ui.markdown_style", defaults.UI.MarkdownStyle)
	viper.SetDefault("theme.preset", defaults.Theme.Preset)

	// Keybinding defaults
	viper.SetDefault("ui.keybindings.search", defaults.UI.Keybindings.Search)
	viper.SetDefault("ui.keybindings.dashboard", defaults.UI.Keybindings.Dashboard)

	// Orchestration defaults
	orch := defaults.Orchestration
	viper.SetDefault("orchestration.claude.model", orch.Claude.Model)
	viper.SetDefault("orchestration.amp.model", orch.Amp.Model)
	viper.SetDefault("orchestration.amp.mode", orch.Amp.Mode)
	viper.SetDefault("orchestration.codex.model", orch.Codex.Model)
	viper.SetDefault("orchestration.gemini.model", orch.Gemini.Model)
	viper.SetDefault("orchestration.session_storage.base_dir", orch.SessionStorage.BaseDir)
	viper.SetDefault("orchestration.timeouts.worktree_creation", orch.Timeouts.WorktreeCreation)
	viper.SetDefault("orchestration.turn_idle_timeout", orch.TurnIdleTimeout)
	viper.SetDefault("orchestration.turn_max_duration", orch.TurnMaxDuration)

	// Tracing defaults (tracing stays disabled unless enabled: true is set)
	viper.SetDefault("orchestration.tracing.exporter", orch.Tracing.Exporter)
	viper.SetDefault("orchestration.tracing.file_path", orch.Tracing.FilePath)
	viper.SetDefault("orchestration.tracing.otlp_endpoint", orch.Tracing.OTLPEndpoint)
	viper.SetDefault("orchestration.tracing.sample_rate", orch.Tracing.SampleRate)

	// Sound defaults
	viper.SetDefault("sound.events", defaults.Sound.Events)
}

func initConfig() {
	setConfigDefaults()

	if cfgFile != "" {
		viper.SetConfigFile(cfgFile)
	} else {
		// Config lookup order:
		// 1. .perles/config.yaml (current directory)
		// 2. ~/.config/perles/config.yaml (user config)
		if _, err := os.Stat(defaultConfigPath); err == nil {
			viper.SetConfigFile(defaultConfigPath)
		} else {
			home, _ := os.UserHomeDir()
			viper.AddConfigPath(filepath.Join(home, ".config", "perles"))
			viper.SetConfigName("config")
			viper.SetConfigType("yaml")
		}
	}

	configNotFound = false
	if err := viper.ReadInConfig(); err != nil {
		// No config file found anywhere. Continue with defaults; the root TUI
		// command writes a default config once the board can start (see
		// writeDefaultConfigIfMissing). Other commands, notably `perles init`,
		// must not create one.
		if _, ok := errors.AsType[viper.ConfigFileNotFoundError](err); ok {
			configNotFound = true
		}
	} else {
		log.Info(log.CatConfig, "Config loaded", "path", viper.ConfigFileUsed())
	}

	unmarshalConfig()
}

// unmarshalConfig decodes viper's settings into cfg and expands a leading "~"
// in path fields, so every later validation and consumer sees absolute paths.
func unmarshalConfig() {
	cfg = config.Config{}
	_ = viper.Unmarshal(&cfg)
	cfg.ExpandPaths()
}

// writeDefaultConfigIfMissing writes the default config template to
// .perles/config.yaml and reloads cfg from it when initConfig found no config
// file anywhere. It reports whether cfg was reloaded. Only the root TUI command
// calls this, so subcommands (notably `perles init`) never auto-create a config
// file. If the write fails, perles continues with defaults.
func writeDefaultConfigIfMissing() bool {
	if !configNotFound {
		return false
	}
	if err := config.WriteDefaultConfig(defaultConfigPath); err != nil {
		return false
	}
	viper.SetConfigFile(defaultConfigPath)
	if err := viper.ReadInConfig(); err != nil {
		return false
	}
	configNotFound = false
	log.Info(log.CatConfig, "Config loaded", "path", defaultConfigPath)
	unmarshalConfig()
	return true
}

// newRegistryService builds the workflow registry service used by the
// dashboard's New Workflow dialog: built-in templates (templates.RegistryFS()),
// community workflows enabled in orchestration.community_workflows
// (communityworkflows.RegistryFS()), and user workflows from
// ~/.perles/workflows/*/template.yaml.
func newRegistryService(orch config.OrchestrationConfig) (*appreg.RegistryService, error) {
	var communitySource *appreg.CommunitySource
	if len(orch.CommunityWorkflows) > 0 {
		communitySource = &appreg.CommunitySource{
			FS:         communityworkflows.RegistryFS(),
			EnabledIDs: orch.CommunityWorkflows,
		}
	}

	return appreg.NewRegistryService(
		templates.RegistryFS(),
		communitySource,
		appreg.UserRegistryBaseDir(),
	)
}

func initServices() {
	var err error
	registryService, err = newRegistryService(cfg.Orchestration)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error initializing registry service:", err)
		os.Exit(1)
	}
}

func runApp(cmd *cobra.Command, args []string) error {
	// Initialize logging if debug mode enabled (via flag or env var)
	debug := os.Getenv("PERLES_DEBUG") != "" || debugFlag
	if debug {
		logPath := os.Getenv("PERLES_LOG")
		if logPath == "" {
			logPath = "debug.log"
		}

		cleanup, err := log.InitWithTeaLog(logPath, "perles")
		if err != nil {
			return fmt.Errorf("initializing logging: %w", err)
		}
		defer cleanup()

		// Log application startup
		log.Info(log.CatConfig, "Perles starting", "version", version, "debug", true, "logPath", logPath)
	}

	// Initialize registry service after logging so debug output is captured
	initServices()

	if err := config.ValidateViews(cfg.Views); err != nil {
		return fmt.Errorf("invalid view configuration: %w", err)
	}

	if err := config.ValidateOrchestration(cfg.Orchestration); err != nil {
		return fmt.Errorf("invalid orchestration configuration: %w", err)
	}

	if err := config.ValidateSound(cfg.Sound); err != nil {
		return fmt.Errorf("invalid sound configuration: %w", err)
	}

	// Apply --port flag override (takes precedence over config)
	if apiPortFlag != 0 {
		cfg.Orchestration.APIPort = apiPortFlag
	}

	// Validate keybindings before applying
	if err := config.ValidateKeybindings(cfg.UI.Keybindings); err != nil {
		return fmt.Errorf("invalid keybindings configuration: %w", err)
	}

	// Validate user-defined actions
	if err := config.ValidateActions(cfg.UI.Actions); err != nil {
		return fmt.Errorf("invalid actions configuration: %w", err)
	}

	// Apply keybinding overrides from config
	keys.ApplyConfig(cfg.UI.Keybindings.Search, cfg.UI.Keybindings.Dashboard)

	// Working directory is always the current directory (where perles was invoked)
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting current directory: %w", err)
	}

	// Resolution priority for beads directory:
	// 1. -b flag (explicitly provided on command line)
	// 2. BEADS_DIR environment variable
	// 3. beads_dir config file setting
	// 4. Current working directory
	var dbPath string
	if cmd.Flags().Changed("beads-dir") {
		// -b flag explicitly provided on command line
		dbPath, _ = cmd.Flags().GetString("beads-dir")
	} else if envDir := os.Getenv("BEADS_DIR"); envDir != "" {
		// BEADS_DIR environment variable
		dbPath = envDir
	} else if cfg.BeadsDir != "" {
		// beads_dir from config file
		dbPath = cfg.BeadsDir
	} else {
		// Default to working directory
		dbPath = workDir
	}

	// Resolve full .beads path (handles redirect for worktrees, normalizes input)
	cfg.ResolvedBeadsDir = paths.ResolveBeadsDir(dbPath)
	log.Info(log.CatConfig, "resolved beads dir", "path", cfg.ResolvedBeadsDir)

	backend, err := newBackend(&cfg, workDir)
	if err != nil {
		screen, ok := backendErrorScreen(err)
		if !ok {
			return fmt.Errorf("opening the beads project: %w", err)
		}
		return runStartupScreen(screen)
	}
	defer func() { _ = backend.Close() }()

	// Verify the backend data store is compatible with this version of perles
	if err := backend.CheckCompatibility(); err != nil {
		if screen, ok := unsupportedWorkspaceScreen(err); ok {
			return runStartupScreen(screen)
		}
		if versionErr, ok := errors.AsType[*task.VersionIncompatibleError](err); ok {
			log.Debug(log.CatBeads, "Version incompatible", "current", versionErr.Current, "required", versionErr.Required)
			return runStartupScreen(outdated.New(versionErr.Current, versionErr.Required))
		}
		return fmt.Errorf("compatibility check: %w", err)
	}

	// First launch with no config file anywhere: write the default template to
	// .perles/config.yaml and load it. This waits until the board can actually
	// start, so launching perles outside a beads project (whose screen suggests
	// running `perles init`) does not leave a config file behind.
	resolvedBeadsDir := cfg.ResolvedBeadsDir
	if writeDefaultConfigIfMissing() {
		// Reloading rebuilt cfg from the new file; restore runtime-resolved values.
		cfg.ResolvedBeadsDir = resolvedBeadsDir
		if apiPortFlag != 0 {
			cfg.Orchestration.APIPort = apiPortFlag
		}
	}

	// Store the config file path for saving column changes
	configFilePath := viper.ConfigFileUsed()
	if configFilePath == "" {
		// No config file was loaded, default to .perles/config.yaml
		configFilePath = defaultConfigPath
	}

	// Pass config to app with the fully-wired backend
	model, err := app.NewWithConfig(app.AppConfig{
		Cfg:             cfg,
		Backend:         backend,
		ConfigPath:      configFilePath,
		WorkDir:         workDir,
		DebugMode:       debug,
		RegistryService: registryService,
	})
	if err != nil {
		return fmt.Errorf("initializing application: %w", err)
	}
	p := tea.NewProgram(
		&model,
		tea.WithAltScreen(),
		tea.WithMouseAllMotion(),
	)

	// SIGHUP (terminal closed) or SIGTERM: quit through the normal exit path
	// below, which stops the workflows and then every agent tree. A second
	// signal force-exits; restore the terminal first so it isn't left raw.
	stopExitWatch := proctree.NotifyExit(func(os.Signal) { p.Quit() }, func() {
		if err := p.ReleaseTerminal(); err != nil {
			log.Error(log.CatConfig, "Restoring the terminal before a forced exit", "error", err)
		}
	})
	defer stopExitWatch()
	defer stopAgentTrees()

	finalModel, err := p.Run()

	// Log shutdown (only in debug mode - log is initialized)
	if debug {
		if err != nil {
			log.Error(log.CatConfig, "Perles shutting down with error", "error", err)
		} else {
			log.Info(log.CatConfig, "Perles shutting down")
		}
	}

	// Clean up watcher resources using the final model state (which has controlPlane if dashboard was used)
	appModel := finalModel.(app.Model)
	if closeErr := appModel.Close(); closeErr != nil && err == nil {
		if debug {
			log.Error(log.CatConfig, "Error during cleanup", "error", closeErr)
		}
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("running program: %w", err)
	}
	return nil
}

// Execute runs the root command
func Execute() error {
	return rootCmd.Execute()
}

// SetVersion sets the version string (called from main with ldflags)
func SetVersion(v string) {
	version = v
	rootCmd.Version = v
}

// unsupportedWorkspaceScreen returns the unsupported-workspace screen when err
// wraps a *task.UnsupportedWorkspaceError, and logs its kind and detail. ok is
// false for any other error. Both startup checks use it: newBackend rejects a
// workspace it cannot open, and CheckCompatibility rejects one it opened but
// cannot read (an embedded Dolt workspace whose snapshot cannot be built).
func unsupportedWorkspaceScreen(err error) (screen unsupported.Model, ok bool) {
	unsupportedErr, ok := errors.AsType[*task.UnsupportedWorkspaceError](err)
	if !ok {
		return unsupported.Model{}, false
	}
	log.Info(log.CatBeads, "Unsupported beads workspace", "kind", string(unsupportedErr.Kind), "detail", unsupportedErr.Detail)
	return unsupported.New(unsupportedErr.Kind, unsupportedErr.Detail, beadsdomain.MinEmbeddedBeadsVersion), true
}

// backendErrorScreen returns the startup screen for an error opening the
// backend: an unsupported workspace, an unreachable server or a missing beads
// workspace. Any other error (an unknown backend, a missing beads_rust
// database, unreadable metadata) has no screen, and ok is false: the caller
// reports it, because it names its cause.
func backendErrorScreen(err error) (screen tea.Model, ok bool) {
	if screen, ok := unsupportedWorkspaceScreen(err); ok {
		return screen, true
	}
	if serverDown, ok := errors.AsType[*task.ServerDownError](err); ok {
		log.Info(log.CatBeads, "Backend server unreachable", "error", serverDown)
		reason := ""
		if serverDown.Err != nil {
			reason = serverDown.Err.Error()
		}
		return serverdown.NewUnreachable(serverDown.Address(), reason, serverDown.ManagedByBD), true
	}
	log.Info(log.CatBeads, "Backend unavailable", "error", err)
	if _, ok := errors.AsType[*task.WorkspaceNotFoundError](err); ok {
		return nobeads.New(), true
	}
	return nil, false
}

// runStartupScreen runs a full-screen view shown instead of the board when
// the backend cannot start (no beads workspace, an unsupported workspace, an
// unreachable server, or an outdated database) until the user quits.
func runStartupScreen(model tea.Model) error {
	p := tea.NewProgram(model, tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		return fmt.Errorf("running program: %w", err)
	}
	return nil
}
