// Package app contains the root application model.
package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	zone "github.com/lrstanley/bubblezone"
	"go.opentelemetry.io/otel/trace"

	"github.com/zjrosen/perles/frontend"
	"github.com/zjrosen/perles/internal/config"
	"github.com/zjrosen/perles/internal/flags"
	appgit "github.com/zjrosen/perles/internal/git/application"
	infragit "github.com/zjrosen/perles/internal/git/infrastructure"
	"github.com/zjrosen/perles/internal/infrastructure/sqlite"
	"github.com/zjrosen/perles/internal/keys"
	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/mode"
	"github.com/zjrosen/perles/internal/mode/dashboard"
	"github.com/zjrosen/perles/internal/mode/kanban"
	"github.com/zjrosen/perles/internal/mode/search"
	"github.com/zjrosen/perles/internal/mode/shared"
	"github.com/zjrosen/perles/internal/orchestration/controlplane"
	"github.com/zjrosen/perles/internal/orchestration/controlplane/api"
	"github.com/zjrosen/perles/internal/orchestration/session"
	"github.com/zjrosen/perles/internal/orchestration/tracing"
	v2 "github.com/zjrosen/perles/internal/orchestration/v2"
	"github.com/zjrosen/perles/internal/orchestration/workflow"
	"github.com/zjrosen/perles/internal/pubsub"
	appreg "github.com/zjrosen/perles/internal/registry/application"
	domain "github.com/zjrosen/perles/internal/sessions/domain"
	"github.com/zjrosen/perles/internal/sound"
	taskpkg "github.com/zjrosen/perles/internal/task"

	"github.com/zjrosen/perles/internal/ui/shared/chatpanel"
	"github.com/zjrosen/perles/internal/ui/shared/diffviewer"
	"github.com/zjrosen/perles/internal/ui/shared/editor"
	"github.com/zjrosen/perles/internal/ui/shared/logoverlay"
	"github.com/zjrosen/perles/internal/ui/shared/quitmodal"
	"github.com/zjrosen/perles/internal/ui/shared/toaster"
	"github.com/zjrosen/perles/internal/ui/shared/vimtextarea"
	"github.com/zjrosen/perles/internal/ui/styles"
	"github.com/zjrosen/perles/internal/watcher"
)

// Model is the root application state.
type Model struct {
	// Mode management
	currentMode mode.AppMode
	kanban      kanban.Model
	search      search.Model
	dashboard   dashboard.Model

	// ControlPlane for multi-workflow management (lazy initialized on dashboard entry)
	controlPlane controlplane.ControlPlane

	// Shared services (passed to mode controllers)
	services mode.Services

	// Global state
	width  int
	height int

	// Centralized toaster - owned by app, not individual modes
	toaster toaster.Model

	debugMode    bool
	logOverlay   logoverlay.Model
	logListenCmd tea.Cmd

	// Diff viewer overlay
	diffViewer diffviewer.Model

	// Chat panel for Kanban/Search modes (excluded from orchestration)
	chatPanel        chatpanel.Model
	chatPanelFocused bool
	chatInfra        *v2.SimpleInfrastructure

	// Backend for cache flushing on DB changes
	backend taskpkg.Backend

	// Change events for auto-refresh (pubsub-based). watcherListener listens
	// to the backend's Changes() broker when the backend is a changeNotifier,
	// otherwise to the file watcher on Services().DBPath. watcherHandle is set
	// only when the app owns that file watcher.
	watcherHandle   *watcher.Watcher
	watcherCtx      context.Context
	watcherCancel   context.CancelFunc
	watcherListener *pubsub.ContinuousListener[watcher.WatcherEvent]

	// Quit confirmation modal (for chat panel Ctrl+C)
	quitModal quitmodal.Model

	// Workflow registry (shared between chat panel and orchestration mode)
	workflowRegistry *workflow.Registry

	// DDD registry service for epic-driven workflows (template listing, validation, epic_driven.md)
	registryService *appreg.RegistryService
	workflowCreator *appreg.WorkflowCreator // Creates epics and tasks in beads

	// API server for control plane (started when dashboard mode enters)
	apiServer     *api.Server
	apiServerPort int

	// SQLite database for session persistence (owned by app, closed on shutdown)
	db *sqlite.DB

	// Tracing provider for orchestration.tracing (nil when tracing is disabled).
	// Owned by app: created at startup, shut down in Close() to flush spans.
	tracingProvider *tracing.Provider

	// startupWarning is a non-fatal configuration problem detected during
	// NewWithConfig (e.g., an invalid theme). Shown as a warning toast on Init.
	startupWarning string

	// closer makes Close idempotent. NewWithConfig creates it, so the copies
	// Bubble Tea makes of the Model share it, as they share what Close
	// releases.
	closer *closeOnce
}

// closeOnce runs Model.Close's cleanup once and keeps its result.
type closeOnce struct {
	once sync.Once
	err  error
}

// changeNotifier is implemented by backends that detect data changes
// themselves instead of through a file watcher on Services().DBPath (the
// beads backends: the embedded-Dolt snapshot backend, which reports DBPath "",
// and the server-mode backend, which polls the database hash). The app
// listens to Changes() and handles its events like file-watcher events:
// DBChanged flushes the backend caches and reloads the active mode, and
// WatcherError is only logged. The backend owns the broker and closes it in
// Close; the app only cancels its subscription.
//
// The FlushCaches call that follows each DBChanged must not itself cause
// another change event, or the app and the backend would refresh each other
// forever. The snapshot backend publishes DBChanged only after installing new
// data, and its hash gate then drops the flush without a rebuild: the
// manifest hash still equals the installed snapshot's. The server-mode
// backend's flush only drops caches and never changes the database hash.
type changeNotifier interface {
	Changes() *pubsub.Broker[watcher.WatcherEvent]
}

// AppConfig holds all pre-constructed dependencies for the application.
// The caller (cmd/root.go) is responsible for creating the Backend via the
// factory function and passing it here. The app extracts all task-layer
// services from Backend.Services() and flushes caches via Backend.FlushCaches().
type AppConfig struct {
	Cfg             config.Config
	Backend         taskpkg.Backend // Fully-wired backend (beads, etc.)
	ConfigPath      string          // Path to config file (for saving columns)
	WorkDir         string
	DebugMode       bool
	RegistryService *appreg.RegistryService
}

// NewWithConfig creates a new application model with the provided configuration.
// The Backend in AppConfig is fully wired by the caller; this method extracts
// task-layer services from it and owns the watcher/cache lifecycle.
//
// Returns an error if database initialization fails (fail-fast behavior).
func NewWithConfig(appCfg AppConfig) (Model, error) {
	cfg := appCfg.Cfg
	backend := appCfg.Backend
	backendSvc := backend.Services()
	dbPath := backendSvc.DBPath
	configPath := appCfg.ConfigPath
	workDir := appCfg.WorkDir
	debugMode := appCfg.DebugMode
	registryService := appCfg.RegistryService
	watcherCfg := backendSvc.WatcherConfig
	// Initialize SQLite database for session persistence (only if feature flag enabled)
	// Path is ~/.perles/perles.db (or perles-test.db when running tests)
	var db *sqlite.DB
	if cfg.Flags[flags.FlagSessionPersistence] {
		if sqliteDBPath := config.DefaultDatabasePath(); sqliteDBPath != "" {
			var err error
			db, err = sqlite.NewDB(sqliteDBPath)
			if err != nil {
				return Model{}, fmt.Errorf("database initialization failed: %w", err)
			}
		}
	}

	// Create tracing provider when orchestration.tracing.enabled is true.
	// nil when disabled, which keeps all tracing code paths as pass-throughs.
	tracingProvider, err := tracing.NewProviderFromSettings(cfg.Orchestration.Tracing)
	if err != nil {
		if db != nil {
			_ = db.Close()
		}
		return Model{}, fmt.Errorf("creating tracing provider: %w", err)
	}
	if tracingProvider != nil {
		log.Info(log.CatOrch, "Tracing enabled", "exporter", cfg.Orchestration.Tracing.Exporter)
	}

	// Initialize global zone manager for mouse click detection (bubblezone)
	zone.NewGlobal()

	// Listen for data changes: to the backend's own change events when it
	// publishes them, otherwise to a file watcher on the backend's DBPath.
	var (
		watcherHandle   *watcher.Watcher
		watcherCtx      context.Context
		watcherCancel   context.CancelFunc
		watcherListener *pubsub.ContinuousListener[watcher.WatcherEvent]
	)

	if notifier, ok := backend.(changeNotifier); ok {
		watcherCtx, watcherCancel = context.WithCancel(context.Background())
		watcherListener = pubsub.NewContinuousListener(watcherCtx, notifier.Changes())
		log.Debug(log.CatWatcher, "Listening to backend change events instead of a file watcher")
	} else if dbPath != "" {
		debounceDur := watcherCfg.DebounceDuration
		if debounceDur == 0 {
			debounceDur = 100 * time.Millisecond
		}
		w, err := watcher.New(watcher.Config{
			DBPath:        dbPath,
			DebounceDur:   debounceDur,
			RelevantFiles: watcherCfg.RelevantFiles,
		})
		if err == nil {
			if err := w.Start(); err == nil {
				watcherHandle = w
				watcherCtx, watcherCancel = context.WithCancel(context.Background())
				watcherListener = pubsub.NewContinuousListener(watcherCtx, w.Broker())
			} else {
				// Cleanup on start failure
				_ = w.Stop()
			}
		}
		// Silently ignore watcher init errors - app works fine without file watching
	}

	// Apply theme colors from config
	themeCfg := styles.ThemeConfig{
		Preset: cfg.Theme.Preset,
		Mode:   cfg.Theme.Mode,
		Colors: cfg.Theme.FlattenedColors(),
	}
	// ApplyTheme validates everything before applying anything, so a single invalid
	// preset, token, or color rejects the whole theme section. Keep startup
	// non-fatal: log the error, keep the default theme, and surface a warning toast.
	var startupWarning string
	if err := styles.ApplyTheme(themeCfg); err != nil {
		log.Warn(log.CatConfig, "Invalid theme configuration; theme section ignored, using default theme", "error", err)
		startupWarning = "Theme config ignored: " + err.Error()
	}

	flagService := flags.New(cfg.Flags)

	// Create shared services with session repository from SQLite database
	var sessionRepo domain.SessionRepository
	if db != nil {
		sessionRepo = db.SessionRepository()
	}

	services := mode.Services{
		TaskExecutor:      backendSvc.TaskExecutor,
		QueryExecutor:     backendSvc.QueryExecutor,
		QueryHelpers:      backendSvc.QueryHelpers,
		SyntaxHighlighter: backendSvc.SyntaxHighlighter,
		Capabilities:      backendSvc.Capabilities,
		Config:            &cfg,
		ConfigPath:        configPath,
		DBPath:            dbPath,
		WorkDir:           workDir,
		Clipboard:         shared.SystemClipboard{},
		Clock:             shared.RealClock{},
		Flags:             flagService,
		Sounds:            sound.NewSystemSoundService(cfg.Sound.Events),
		GitExecutorFactory: func(path string) appgit.GitExecutor {
			return infragit.NewRealExecutor(path)
		},
		SessionRepository: sessionRepo,
	}

	// Create log overlay and start listening if debug mode is enabled
	overlay := logoverlay.New()
	var logListenCmd tea.Cmd
	if debugMode {
		logListenCmd = overlay.StartListening()
	}

	// Create diff viewer with git executor factory for workDir
	// Uses factory pattern to enable worktree switching
	dv := diffviewer.NewWithGitExecutorFactory(
		func(path string) appgit.GitExecutor {
			return infragit.NewRealExecutor(path)
		},
		workDir,
	).SetClipboard(services.Clipboard)

	// Ensure user workflow directory exists and load workflow registry
	// Registry is shared between chat panel and orchestration mode
	_, _ = workflow.EnsureUserWorkflowDir() // Ignore errors, directory creation is best-effort
	workflowRegistry, err := workflow.NewRegistryWithConfig(cfg.Orchestration)
	if err != nil {
		log.Warn(log.CatMode, "Failed to load workflow registry", "error", err)
		// Continue without workflows - not a fatal error
	}

	// Create WorkflowCreator using the passed-in registryService
	workflowCreator := appreg.NewWorkflowCreator(registryService, backendSvc.TaskExecutor, cfg.Orchestration.Templates)

	// Create chat panel with config from services
	// Panel defaults to hidden (visible = false)
	chatPanelCfg := chatpanel.Config{
		ClientType:       string(cfg.Orchestration.CoordinatorClientType()),
		WorkDir:          workDir,
		SessionTimeout:   chatpanel.DefaultConfig().SessionTimeout,
		WorkflowRegistry: workflowRegistry,
		VimMode:          cfg.UI.VimMode,
		Clipboard:        services.Clipboard,
	}
	cp := chatpanel.New(chatPanelCfg)

	return Model{
		currentMode:      mode.ModeKanban,
		kanban:           kanban.New(services),
		search:           search.New(services),
		services:         services,
		backend:          backend,
		logOverlay:       overlay,
		debugMode:        debugMode,
		logListenCmd:     logListenCmd,
		diffViewer:       dv,
		chatPanel:        cp,
		watcherHandle:    watcherHandle,
		watcherCtx:       watcherCtx,
		watcherCancel:    watcherCancel,
		watcherListener:  watcherListener,
		workflowRegistry: workflowRegistry,
		registryService:  registryService,
		workflowCreator:  workflowCreator,
		quitModal: quitmodal.New(quitmodal.Config{
			Title:   "Exit Application?",
			Message: "Are you sure you want to quit?",
		}),
		db:              db,
		tracingProvider: tracingProvider,
		startupWarning:  startupWarning,
		closer:          &closeOnce{},
	}, nil
}

// Init implements tea.Model interface.
// Defaults the application to Kanban mode and starts the watcher listener.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		m.kanban.Init(),
	}

	// Start watcher listener if available
	if m.watcherListener != nil {
		cmds = append(cmds, m.watcherListener.Listen())
	}

	if m.logListenCmd != nil {
		cmds = append(cmds, m.logListenCmd)
	}

	// Surface non-fatal startup configuration problems (e.g., invalid theme)
	if cmd := m.startupWarningCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

// startupWarningCmd returns a command that shows the startup warning as a toast,
// or nil when there is no warning.
func (m Model) startupWarningCmd() tea.Cmd {
	if m.startupWarning == "" {
		return nil
	}
	warning := m.startupWarning
	return func() tea.Msg {
		return mode.ShowToastMsg{
			Message: warning,
			Style:   toaster.StyleWarn,
		}
	}
}

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Handle quit modal first when visible (captures all input)
	if m.quitModal.IsVisible() {
		var cmd tea.Cmd
		var result quitmodal.Result
		m.quitModal, cmd, result = m.quitModal.Update(msg)
		switch result {
		case quitmodal.ResultQuit:
			return m, tea.Quit
		case quitmodal.ResultCancel:
			return m, nil
		}
		return m, cmd
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

		// Calculate main content width (reduced when chat panel is visible)
		mainWidth := msg.Width
		if m.chatPanel.Visible() && m.currentMode != mode.ModeDashboard {
			mainWidth = msg.Width - m.chatPanelWidth()
		}

		m.kanban = m.kanban.SetSize(mainWidth, msg.Height)
		m.search = m.search.SetSize(mainWidth, msg.Height)
		m.dashboard = m.dashboard.SetSize(msg.Width, msg.Height).(dashboard.Model)
		m.toaster = m.toaster.SetSize(msg.Width, msg.Height)
		m.logOverlay.SetSize(msg.Width, msg.Height)
		m.diffViewer = m.diffViewer.SetSize(msg.Width, msg.Height)
		m.chatPanel = m.chatPanel.SetSize(m.chatPanelWidth(), m.chatPanelHeight())
		m.quitModal.SetSize(msg.Width, msg.Height)

		// Auto-close chat panel if terminal resizes below minimum width
		if m.chatPanel.Visible() && msg.Width < MinChatPanelTerminalWidth {
			m.chatPanel.Cleanup()
			m.chatPanel = m.chatPanel.Toggle().Blur() // Set hidden and unfocused
			m.chatPanelFocused = false
			log.Info(log.CatMode, "Chat panel auto-closed due to terminal resize", "width", msg.Width)
			return m, func() tea.Msg {
				return mode.ShowToastMsg{
					Message: "Terminal too narrow for chat panel",
					Style:   toaster.StyleInfo,
				}
			}
		}

		return m, nil

	case tea.MouseMsg:
		// Route mouse events to log overlay when visible
		if m.logOverlay.Visible() {
			var cmd tea.Cmd
			m.logOverlay, cmd = m.logOverlay.Update(msg)
			return m, cmd
		}

		// Route mouse events to diff viewer when visible
		if m.diffViewer.Visible() {
			var cmd tea.Cmd
			m.diffViewer, cmd = m.diffViewer.Update(msg)
			return m, cmd
		}

		// Route mouse events to chat panel when visible
		if m.chatPanel.Visible() {
			var cmd tea.Cmd
			m.chatPanel, cmd = m.chatPanel.Update(msg)
			return m, cmd
		}

	case log.LogEvent:
		// Route to log overlay (handles accumulation and listening)
		var cmd tea.Cmd
		m.logOverlay, cmd = m.logOverlay.Update(msg)
		return m, cmd

	case controlplane.ControlPlaneEvent:
		// Forward ControlPlane events to dashboard even when not in dashboard mode.
		// This keeps the dashboard's cached UI state updated in the background.
		if m.dashboard.IsInitialized() && m.currentMode != mode.ModeDashboard {
			result, cmd := m.dashboard.Update(msg)
			m.dashboard = result.(dashboard.Model)
			return m, cmd
		}

	case tea.KeyMsg:
		if m.debugMode && key.Matches(msg, keys.Component.Close) {
			m.logOverlay.Toggle()
			return m, nil
		}

		// If the debug log overlay is visible it takes precedence for updates
		if m.logOverlay.Visible() {
			var cmd tea.Cmd
			m.logOverlay, cmd = m.logOverlay.Update(msg)

			return m, cmd
		}

		// Handle Ctrl+W to toggle chat panel (not in dashboard mode)
		// Dashboard mode has its own coordinator panel toggle
		if key.Matches(msg, keys.App.ToggleChatPanel) && m.currentMode != mode.ModeDashboard {
			return m.handleToggleChatPanel()
		}

		// Tab toggles focus between main view and chat panel when panel is visible
		if key.Matches(msg, keys.App.ChatFocus) && m.chatPanel.Visible() && m.currentMode != mode.ModeDashboard {
			if m.chatPanelFocused {
				m.chatPanel = m.chatPanel.Blur()
				m.chatPanelFocused = false
				m.kanban = m.kanban.SetBoardFocused(true)
			} else {
				m.chatPanel = m.chatPanel.Focus()
				m.chatPanelFocused = true
				m.kanban = m.kanban.SetBoardFocused(false)
			}
			return m, nil
		}

		// Chat panel focus routing - when focused, panel takes precedence for key events
		if m.chatPanelFocused && m.chatPanel.Visible() && m.currentMode != mode.ModeDashboard {
			var cmd tea.Cmd
			m.chatPanel, cmd = m.chatPanel.Update(msg)
			return m, cmd
		}

		// Diff viewer takes precedence when visible
		if m.diffViewer.Visible() {
			var cmd tea.Cmd
			m.diffViewer, cmd = m.diffViewer.Update(msg)
			return m, cmd
		}

		// Handle global mode switching between Kanban and Search
		// (Ctrl+Space, which is ctrl+@ in terminals)
		if key.Matches(msg, keys.Kanban.SwitchMode) {
			return m.switchMode()
		}

	case kanban.SwitchToSearchMsg:
		m.currentMode = mode.ModeSearch
		log.Info(log.CatMode, "Switching mode", "from", "kanban", "to", "search", "subMode", msg.SubMode, "query", msg.Query, "issue", msg.IssueID)

		// Calculate main content width based on chatpanel state and set size
		// BEFORE emitting EnterMsg so search has correct dimensions when processing
		mainWidth := m.width
		if m.chatPanel.Visible() {
			mainWidth = m.width - m.chatPanelWidth()
		}
		m.search = m.search.SetSize(mainWidth, m.height)

		return m, func() tea.Msg {
			return search.EnterMsg{SubMode: msg.SubMode, Query: msg.Query, IssueID: msg.IssueID}
		}

	case kanban.RequestRefreshMsg:
		m.flushQueryCaches("manual refresh")
		var cmd tea.Cmd
		m.kanban, cmd = m.kanban.HandleManualRefresh()
		return m, cmd

	case kanban.PostDeleteRefreshMsg:
		m.flushQueryCaches("post-delete kanban")
		var cmd tea.Cmd
		m.kanban, cmd = m.kanban.HandlePostDeleteRefresh()
		return m, cmd

	case kanban.PostCreateRefreshMsg:
		m.flushQueryCaches("post-create kanban")
		var cmd tea.Cmd
		m.kanban, cmd = m.kanban.HandlePostCreateRefresh(msg.Issue)
		return m, cmd

	case search.ExitToKanbanMsg:
		// Switch back to kanban mode from search
		log.Info(log.CatMode, "Switching mode", "from", "search", "to", "kanban")
		m.currentMode = mode.ModeKanban

		// Flush caches so kanban picks up any changes made while in search mode.
		m.flushQueryCaches("search to kanban")

		// Calculate main content width based on chatpanel state and set size
		// BEFORE RefreshFromConfig() so kanban has correct dimensions before layout recalculation
		mainWidth := m.width
		if m.chatPanel.Visible() {
			mainWidth = m.width - m.chatPanelWidth()
		}
		m.kanban = m.kanban.SetSize(mainWidth, m.height)

		// Rebuild kanban from config to reflect any column changes made in search mode
		var cmd tea.Cmd
		m.kanban, cmd = m.kanban.RefreshFromConfig()
		return m, cmd

	case kanban.SwitchToDashboardMsg:
		log.Info(log.CatMode, "Switching mode", "from", "kanban", "to", "dashboard")

		// Close chat panel if open to prevent "two AIs" confusion
		if m.chatPanel.Visible() {
			m.chatPanel.Cleanup()
			m.chatPanel = m.chatPanel.Toggle().Blur()
			m.chatPanelFocused = false
			log.Info(log.CatMode, "Chat panel closed on dashboard entry")
		}

		m.currentMode = mode.ModeDashboard

		// Lazy initialize ControlPlane if needed
		if m.controlPlane == nil {
			m.controlPlane = m.createControlPlane()
		}

		// Start API server if not already running
		if m.apiServer == nil && m.controlPlane != nil {
			// Use configured port, or 0 for auto-assignment
			port := m.services.Config.Orchestration.APIPort
			addr := fmt.Sprintf("localhost:%d", port)

			server, err := api.NewServer(api.ServerConfig{
				Addr:            addr,
				ControlPlane:    m.controlPlane,
				WorkflowCreator: m.workflowCreator,
				RegistryService: m.registryService,
				FrontendFS:      frontend.DistFS(),
				SessionBaseDir:  m.services.Config.Orchestration.SessionStorage.BaseDir,
			})
			if err != nil {
				log.Error(log.CatOrch, "Failed to create API server", "error", err)
			} else {
				m.apiServer = server
				m.apiServerPort = server.Port() // Get actual port (useful when port was 0)
				go func() {
					if err := m.apiServer.Start(); err != nil {
						log.Error(log.CatOrch, "API server error", "error", err)
					}
				}()
				log.Info(log.CatOrch, "API server started", "port", m.apiServerPort)
			}
		}

		// Reuse existing dashboard if initialized (preserves cached state), otherwise create new
		if m.dashboard.IsInitialized() {
			// Flush caches so the epic tree picks up any changes made while in kanban/search.
			m.flushQueryCaches("kanban to dashboard")
			m.dashboard = m.dashboard.SetSize(m.width, m.height).(dashboard.Model)
			// Refresh both the workflow list and the epic tree (if one is loaded).
			var dbCmd tea.Cmd
			m.dashboard, dbCmd = m.dashboard.HandleDBChanged()
			return m, tea.Batch(m.dashboard.RefreshWorkflows(), dbCmd)
		}

		// First time: create dashboard model
		m.dashboard = dashboard.New(dashboard.Config{
			ControlPlane:       m.controlPlane,
			Services:           m.services,
			RegistryService:    m.registryService,
			WorkflowCreator:    m.workflowCreator,
			GitExecutorFactory: m.services.GitExecutorFactory,
			WorkDir:            m.services.WorkDir,
			APIPort:            m.apiServerPort,
			DebugMode:          m.debugMode,
			VimMode:            m.services.Config.UI.VimMode,
			ObserverEnabled:    m.services.Config.Orchestration.IsObserverEnabled(),
		}).SetSize(m.width, m.height).(dashboard.Model)

		return m, m.dashboard.Init()

	case dashboard.QuitMsg:
		log.Info(log.CatMode, "Switching mode", "from", "dashboard", "to", "kanban")

		// Don't cleanup dashboard - keep event subscription alive so cache stays updated
		m.currentMode = mode.ModeKanban

		// Flush caches so kanban picks up any changes made while in dashboard mode.
		m.flushQueryCaches("dashboard to kanban")

		// Calculate main content width based on chatpanel state
		mainWidth := m.width
		if m.chatPanel.Visible() {
			mainWidth = m.width - m.chatPanelWidth()
		}
		m.kanban = m.kanban.SetSize(mainWidth, m.height)

		var cmd tea.Cmd
		m.kanban, cmd = m.kanban.RefreshFromConfig()
		return m, cmd

	case search.PostDeleteRefreshMsg:
		m.flushQueryCaches("post-delete search")
		var cmd tea.Cmd
		m.search, cmd = m.search.HandlePostDeleteRefresh(msg.ParentID, msg.WasTreeRoot)
		return m, cmd

	case search.SaveSearchAsColumnMsg:
		return m.handleSaveSearchAsColumn(msg)

	case search.SaveSearchToNewViewMsg:
		return m.handleSaveSearchToNewView(msg)

	case search.SaveTreeToNewViewMsg:
		return m.handleSaveTreeToNewView(msg)

	case search.SaveTreeAsColumnMsg:
		return m.handleSaveTreeAsColumn(msg)

	case pubsub.Event[watcher.WatcherEvent]:
		switch msg.Payload.Type {
		case watcher.DBChanged:
			m.flushQueryCaches("db change")
			log.Debug(log.CatMode, "DB changed, refreshing active mode", "mode", m.currentMode)
			var modeCmd tea.Cmd
			switch m.currentMode {
			case mode.ModeKanban:
				m.kanban, modeCmd = m.kanban.HandleDBChanged()
			case mode.ModeSearch:
				m.search, modeCmd = m.search.HandleDBChanged()
			case mode.ModeDashboard:
				m.dashboard, modeCmd = m.dashboard.HandleDBChanged()
			}
			return m, tea.Batch(modeCmd, m.watcherListener.Listen())

		case watcher.WatcherError:
			log.Warn(log.CatWatcher, "Watcher error received", "error", msg.Payload.Error)
			return m, m.watcherListener.Listen()
		}

		// Continue listening for unknown event types
		return m, m.watcherListener.Listen()

	// Forward vimtextarea.SubmitMsg to chatPanel for processing
	// This is emitted when user presses Enter in the chat input
	case vimtextarea.SubmitMsg:
		if m.chatPanelFocused && m.chatPanel.Visible() && m.currentMode != mode.ModeDashboard {
			var cmd tea.Cmd
			m.chatPanel, cmd = m.chatPanel.Update(msg)
			return m, cmd
		}
		// Fall through to mode handler (dashboard mode handles its own SubmitMsg)

	// Forward external editor messages to chatPanel
	// These are emitted by vimtextarea when user presses Ctrl+G to open $EDITOR
	case editor.FinishedMsg:
		if m.chatPanel.Visible() && m.currentMode != mode.ModeDashboard {
			var cmd tea.Cmd
			m.chatPanel, cmd = m.chatPanel.Update(msg)
			return m, cmd
		}

	// Forward chat panel pubsub events (from SimpleChatInfrastructure)
	// Always forward to chat panel to keep listener active (even when hidden).
	// This prevents the listener chain from breaking when the panel is toggled off.
	case pubsub.Event[any]:
		if m.chatPanel.HasInfrastructure() && m.currentMode != mode.ModeDashboard {
			var cmd tea.Cmd
			m.chatPanel, cmd = m.chatPanel.Update(msg)
			// Don't return - let mode also process if needed (though modes won't
			// receive chatPanel's events since they're from different brokers)
			if cmd != nil {
				return m, cmd
			}
		}
		// Fall through to mode handler

	// Forward spinner tick to chat panel for loading animation
	case chatpanel.SpinnerTickMsg:
		if m.chatPanel.Visible() && m.currentMode != mode.ModeDashboard {
			var cmd tea.Cmd
			m.chatPanel, cmd = m.chatPanel.Update(msg)
			return m, cmd
		}

	// Handle SendMessageMsg from chatPanel (user submitted a message)
	case chatpanel.SendMessageMsg:
		if m.chatInfra != nil && m.chatInfra.ProcessRegistry.Get(chatpanel.ChatPanelProcessID) != nil {
			sendCmd := m.chatPanel.SendMessage(msg.Content)
			if sendCmd != nil {
				return m, sendCmd
			}
		}
		return m, nil

	// Handle AssistantErrorMsg from chatPanel (infrastructure error)
	case chatpanel.AssistantErrorMsg:
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "Chat error: " + msg.Error.Error(),
				Style:   toaster.StyleError,
			}
		}

	// Handle RequestQuitMsg from chatPanel (user pressed Ctrl+C in normal mode)
	case chatpanel.RequestQuitMsg:
		m.quitModal.Show()
		return m, nil

	// Handle NewSessionRequestMsg from chatPanel (user pressed Ctrl+N)
	case chatpanel.NewSessionRequestMsg:
		return m.handleNewSessionRequest()

	// Handle RequestQuitMsg from kanban/search modes (user pressed Ctrl+C)
	case mode.RequestQuitMsg:
		m.quitModal.Show()
		return m, nil

	case mode.ShowToastMsg:
		m.toaster = m.toaster.Show(msg.Message, msg.Style)

		return m, toaster.ScheduleDismiss(3 * time.Second)

	case toaster.DismissMsg:
		m.toaster = m.toaster.Hide()

		return m, nil

	case logoverlay.CloseMsg:
		m.logOverlay.Hide()

		return m, nil

	case diffviewer.ShowDiffViewerMsg:
		var cmd tea.Cmd
		m.diffViewer, cmd = m.diffViewer.ShowAndLoad()
		m.diffViewer = m.diffViewer.SetSize(m.width, m.height)
		return m, cmd

	case diffviewer.HideDiffViewerMsg:
		m.diffViewer = m.diffViewer.Hide()
		return m, nil

	case diffviewer.CommitsLoadedMsg:
		var cmd tea.Cmd
		m.diffViewer, cmd = m.diffViewer.Update(msg)
		return m, cmd

	case diffviewer.WorkingDirDiffLoadedMsg:
		var cmd tea.Cmd
		m.diffViewer, cmd = m.diffViewer.Update(msg)
		return m, cmd

	case diffviewer.CommitFilesLoadedMsg:
		var cmd tea.Cmd
		m.diffViewer, cmd = m.diffViewer.Update(msg)
		return m, cmd

	case diffviewer.CommitPreviewLoadedMsg:
		var cmd tea.Cmd
		m.diffViewer, cmd = m.diffViewer.Update(msg)
		return m, cmd

	// Forward branch/worktree loaded messages to diffViewer
	case diffviewer.WorktreesLoadedMsg:
		var cmd tea.Cmd
		m.diffViewer, cmd = m.diffViewer.Update(msg)
		return m, cmd

	case diffviewer.BranchesLoadedMsg:
		var cmd tea.Cmd
		m.diffViewer, cmd = m.diffViewer.Update(msg)
		return m, cmd

	case diffviewer.CommitsForBranchLoadedMsg:
		var cmd tea.Cmd
		m.diffViewer, cmd = m.diffViewer.Update(msg)
		return m, cmd

	case diffviewer.HunkCopiedMsg:
		if msg.Err != nil {
			return m, func() tea.Msg {
				return mode.ShowToastMsg{Message: "Copy failed: " + msg.Err.Error(), Style: toaster.StyleError}
			}
		}
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: fmt.Sprintf("Copied %d lines", msg.LineCount), Style: toaster.StyleSuccess}
		}

	case diffviewer.ViewModeConstrainedMsg:
		// User tried to switch to side-by-side but terminal is too narrow
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: fmt.Sprintf("Terminal too narrow for side-by-side view (need %d cols, have %d)", msg.MinWidth, msg.CurrentWidth),
				Style:   toaster.StyleInfo,
			}
		}

	case editor.ExecMsg:
		// Forward to chatPanel - this triggers tea.ExecProcess for $EDITOR
		if m.chatPanel.Visible() && m.currentMode != mode.ModeDashboard {
			var cmd tea.Cmd
			m.chatPanel, cmd = m.chatPanel.Update(msg)
			return m, cmd
		}
	}

	// Delegate all messages to active mode controller
	switch m.currentMode {
	case mode.ModeKanban:
		var cmd tea.Cmd
		m.kanban, cmd = m.kanban.Update(msg)

		return m, cmd

	case mode.ModeSearch:
		var cmd tea.Cmd
		m.search, cmd = m.search.Update(msg)

		return m, cmd

	case mode.ModeDashboard:
		var cmd tea.Cmd
		controller, cmd := m.dashboard.Update(msg)
		m.dashboard = controller.(dashboard.Model)

		return m, cmd
	}

	return m, nil
}

// switchMode toggles between Kanban and Search modes.
func (m Model) switchMode() (tea.Model, tea.Cmd) {
	// Calculate main content width based on chatpanel state
	mainWidth := m.width
	if m.chatPanel.Visible() {
		mainWidth = m.width - m.chatPanelWidth()
	}

	switch m.currentMode {
	case mode.ModeKanban:
		log.Info(log.CatMode, "Switching mode", "from", "kanban", "to", "search", "subMode", "list")
		m.currentMode = mode.ModeSearch
		m.search = m.search.SetSize(mainWidth, m.height)

		return m, func() tea.Msg {
			return search.EnterMsg{SubMode: mode.SubModeList, Query: ""}
		}
	case mode.ModeSearch:
		log.Info(log.CatMode, "Switching mode", "from", "search", "to", "kanban")
		m.currentMode = mode.ModeKanban
		m.kanban = m.kanban.SetSize(mainWidth, m.height)
		// Rebuild kanban from config to reflect any column changes made in search mode
		var cmd tea.Cmd
		m.kanban, cmd = m.kanban.RefreshFromConfig()
		return m, cmd
	}
	return m, nil
}

// flushQueryCaches flushes all backend caches so that subsequent queries
// hit the data store instead of returning stale results.
func (m Model) flushQueryCaches(reason string) {
	if m.backend != nil {
		if err := m.backend.FlushCaches(context.Background()); err != nil {
			log.Warn(log.CatCache, "Failed to flush backend caches", "reason", reason, "error", err)
		}
	}
}

// handleSaveSearchAsColumn processes a save-search-as-column request.
func (m Model) handleSaveSearchAsColumn(msg search.SaveSearchAsColumnMsg) (tea.Model, tea.Cmd) {
	// Create new column config
	newCol := config.ColumnConfig{
		Name:  msg.ColumnName,
		Query: msg.Query,
		Color: msg.Color,
	}

	// Add column to each selected view
	for _, viewIdx := range msg.ViewIndices {
		// Persist to YAML
		err := config.InsertColumnInView(
			m.services.ConfigPath,
			viewIdx,
			0, // Insert at beginning
			newCol,
			m.services.Config.Views,
		)
		if err != nil {
			// Log error, continue with other views
			continue
		}

		// Update in-memory config
		cols := m.services.Config.Views[viewIdx].Columns
		cols = append([]config.ColumnConfig{newCol}, cols...)
		m.services.Config.SetColumnsForView(viewIdx, cols)
	}

	// Refresh kanban if we switch back to it (will pick up new columns)
	return m, nil
}

// handleSaveSearchToNewView processes a request to create a new view from search.
func (m Model) handleSaveSearchToNewView(msg search.SaveSearchToNewViewMsg) (tea.Model, tea.Cmd) {
	// Create the column config
	col := config.ColumnConfig{
		Name:  msg.ColumnName,
		Query: msg.Query,
		Color: msg.Color,
	}

	// Create the view config
	newView := config.ViewConfig{
		Name:    msg.ViewName,
		Columns: []config.ColumnConfig{col},
	}

	// Persist to YAML
	err := config.AddView(m.services.ConfigPath, newView, m.services.Config.Views)
	if err != nil {
		// Error already shown in search mode toast, just return
		return m, nil
	}

	// Update in-memory config
	m.services.Config.Views = append(m.services.Config.Views, newView)

	return m, nil
}

// handleSaveTreeToNewView creates a new view with a tree column.
func (m Model) handleSaveTreeToNewView(msg search.SaveTreeToNewViewMsg) (tea.Model, tea.Cmd) {
	// Create tree column config
	col := config.ColumnConfig{
		Name:     msg.ColumnName,
		Type:     "tree",
		IssueID:  msg.IssueID,
		TreeMode: msg.TreeMode,
		Color:    msg.Color,
	}

	// Create the view config
	newView := config.ViewConfig{
		Name:    msg.ViewName,
		Columns: []config.ColumnConfig{col},
	}

	// Persist to YAML
	err := config.AddView(m.services.ConfigPath, newView, m.services.Config.Views)
	if err != nil {
		// Error already shown in search mode toast, just return
		return m, nil
	}

	// Update in-memory config
	m.services.Config.Views = append(m.services.Config.Views, newView)

	return m, nil
}

// handleSaveTreeAsColumn adds a tree column to existing views.
func (m Model) handleSaveTreeAsColumn(msg search.SaveTreeAsColumnMsg) (tea.Model, tea.Cmd) {
	// Create tree column config
	col := config.ColumnConfig{
		Name:     msg.ColumnName,
		Type:     "tree",
		IssueID:  msg.IssueID,
		TreeMode: msg.TreeMode,
		Color:    msg.Color,
	}

	// Add column to each selected view
	for _, viewIdx := range msg.ViewIndices {
		// Persist to YAML
		err := config.InsertColumnInView(
			m.services.ConfigPath,
			viewIdx,
			0, // Insert at beginning
			col,
			m.services.Config.Views,
		)
		if err != nil {
			// Log error, continue with other views
			continue
		}

		// Update in-memory config
		cols := m.services.Config.Views[viewIdx].Columns
		cols = append([]config.ColumnConfig{col}, cols...)
		m.services.Config.SetColumnsForView(viewIdx, cols)
	}

	// Refresh kanban if we switch back to it (will pick up new columns)
	return m, nil
}

// chatPanelWidth returns the fixed width for the chat panel.
func (m Model) chatPanelWidth() int {
	return 50
}

// chatPanelHeight returns the height for the chat panel.
// Accounts for status bar when in Kanban mode with status bar visible.
func (m Model) chatPanelHeight() int {
	height := m.height
	// In Kanban mode, account for status bar if visible
	if m.currentMode == mode.ModeKanban && m.kanban.ShowStatusBar() {
		height-- // Status bar takes 1 line
	}
	return height
}

// MinChatPanelTerminalWidth is the minimum terminal width required to open the chat panel.
const MinChatPanelTerminalWidth = 100

// handleToggleChatPanel handles Ctrl+W to toggle the chat panel.
// If opening and terminal is too narrow, shows a toast instead.
// When toggling, also transfers focus to/from the panel.
// On first open, lazily creates SimpleChatInfrastructure and spawns the assistant.
func (m Model) handleToggleChatPanel() (tea.Model, tea.Cmd) {
	// If panel is currently hidden, we're trying to open it
	if !m.chatPanel.Visible() {
		// Check minimum width requirement
		if m.width < MinChatPanelTerminalWidth {
			return m, func() tea.Msg {
				return mode.ShowToastMsg{
					Message: fmt.Sprintf("Terminal too narrow for chat panel (need %d cols, have %d)", MinChatPanelTerminalWidth, m.width),
					Style:   toaster.StyleInfo,
				}
			}
		}

		var cmds []tea.Cmd

		// Lazily create infrastructure on first open
		if m.chatInfra == nil {

			// Get AgentProvider from config (includes model settings from user config)
			provider := m.services.Config.Orchestration.AgentProviders().Coordinator()

			// Create v2 SimpleInfrastructure with AgentProvider
			infra, err := v2.NewSimpleInfrastructure(v2.SimpleInfrastructureConfig{
				AgentProvider: provider,
				WorkDir:       m.chatPanel.Config().WorkDir,
				BeadsDir:      m.services.Config.ResolvedBeadsDir,
				SystemPrompt:  chatpanel.BuildAssistantSystemPrompt(),
				InitialPrompt: chatpanel.BuildAssistantInitialPrompt(),
				TurnTimeouts:  m.services.Config.Orchestration.TurnTimeouts(),
			})
			if err != nil {
				log.Warn(log.CatMode, "Failed to create chat infrastructure", "error", err)
				return m, func() tea.Msg {
					return mode.ShowToastMsg{
						Message: "Failed to create chat infrastructure: " + err.Error(),
						Style:   toaster.StyleError,
					}
				}
			}

			if err := infra.Start(); err != nil {
				log.Warn(log.CatMode, "Failed to start chat infrastructure", "error", err)
				return m, func() tea.Msg {
					return mode.ShowToastMsg{
						Message: "Failed to start chat assistant",
						Style:   toaster.StyleError,
					}
				}
			}
			m.chatInfra = infra
			m.chatPanel = m.chatPanel.SetInfrastructure(infra)
			cmds = append(cmds, m.chatPanel.InitListener())
			log.Info(log.CatMode, "Chat infrastructure created and started")
		}

		// Open panel and focus it
		m.chatPanel = m.chatPanel.Toggle().Focus()
		m.chatPanelFocused = true
		m.kanban = m.kanban.SetBoardFocused(false)

		// Resize the current mode to account for chat panel width
		mainWidth := m.width - m.chatPanelWidth()
		switch m.currentMode {
		case mode.ModeKanban:
			m.kanban = m.kanban.SetSize(mainWidth, m.height)
		case mode.ModeSearch:
			m.search = m.search.SetSize(mainWidth, m.height)
		}

		// Spawn assistant if not already spawned
		if m.chatInfra != nil && m.chatInfra.ProcessRegistry.Get(chatpanel.ChatPanelProcessID) == nil {
			var spawnCmd tea.Cmd
			m.chatPanel, spawnCmd = m.chatPanel.SpawnAssistant()
			if spawnCmd != nil {
				cmds = append(cmds, spawnCmd)
			}
			log.Info(log.CatMode, "Spawning chat assistant")
		} else {
			// Process exists but session may still be Pending - restart spinner if needed
			if spinnerCmd := m.chatPanel.StartSpinner(); spinnerCmd != nil {
				cmds = append(cmds, spinnerCmd)
			}
		}

		return m, tea.Batch(cmds...)
	}

	// Panel is visible, close it and unfocus
	m.chatPanel = m.chatPanel.Toggle().Blur()
	m.chatPanelFocused = false
	m.kanban = m.kanban.SetBoardFocused(true)

	// Resize the current mode back to full terminal width
	// This ensures the main content area expands to fill the space
	switch m.currentMode {
	case mode.ModeKanban:
		m.kanban = m.kanban.SetSize(m.width, m.height)
	case mode.ModeSearch:
		m.search = m.search.SetSize(m.width, m.height)
	}

	return m, nil
}

// handleNewSessionRequest handles Ctrl+N from the chat panel to create a new session.
// It generates a new session ID, creates the session in the chat panel,
// spawns a process for it, and returns a NewSessionCreatedMsg on success.
func (m Model) handleNewSessionRequest() (tea.Model, tea.Cmd) {
	// Require infrastructure to be set up
	if m.chatInfra == nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "Chat panel not initialized",
				Style:   toaster.StyleError,
			}
		}
	}

	// Generate sequential session ID
	sessionID := m.chatPanel.NextSessionID()

	// Create the session in the chat panel
	var session *chatpanel.SessionData
	m.chatPanel, session = m.chatPanel.CreateSession(sessionID)

	// Use session ID as process ID for simplicity
	processID := sessionID

	// Update session's process ID and reverse lookup
	session.ProcessID = processID
	m.chatPanel = m.chatPanel.SetSessionProcessID(sessionID, processID)

	// Spawn process for the new session
	var spawnCmd tea.Cmd
	m.chatPanel, spawnCmd = m.chatPanel.SpawnAssistantForSession(processID)

	log.Info(log.CatMode, "Created new chat session", "sessionID", sessionID, "processID", processID)

	// Return spawn command batched with NewSessionCreatedMsg
	return m, tea.Batch(
		spawnCmd,
		func() tea.Msg {
			return chatpanel.NewSessionCreatedMsg{SessionID: sessionID}
		},
	)
}

// View implements tea.Model.
func (m Model) View() string {
	// Determine if chat panel should be shown (excluded from dashboard mode which has its own coordinator panel)
	showChatPanel := m.chatPanel.Visible() && m.currentMode != mode.ModeDashboard

	var view string
	switch m.currentMode {
	case mode.ModeSearch:
		view = m.search.View()
	case mode.ModeDashboard:
		view = m.dashboard.View()
	default:
		view = m.kanban.View()
	}

	// Compose main content with chat panel when visible
	if showChatPanel {
		panelWidth := m.chatPanelWidth()
		// Calculate chat panel's screen position (right of main content)
		// Main content width is total width minus chat panel width
		mainContentWidth := m.width - panelWidth
		m.chatPanel = m.chatPanel.SetSize(panelWidth, m.chatPanelHeight())
		m.chatPanel = m.chatPanel.SetScreenPosition(mainContentWidth, 0)
		// Join views, then zone.Scan() to register zones with correct screen coordinates
		view = zone.Scan(lipgloss.JoinHorizontal(lipgloss.Top, view, m.chatPanel.View()))
	}

	// Overlay toaster on top of active mode's view
	if m.toaster.Visible() {
		view = m.toaster.Overlay(view, m.width, m.height)
	}

	// Overlay diff viewer when visible
	if m.diffViewer.Visible() {
		view = m.diffViewer.Overlay(view)
	}

	// Overlay log viewer on top (only in debug mode when visible)
	if m.debugMode && m.logOverlay.Visible() {
		view = m.logOverlay.Overlay(view)
	}

	// Overlay quit modal on top when visible
	if m.quitModal.IsVisible() {
		view = m.quitModal.Overlay(view)
	}

	return view
}

// closeKanban closes the kanban mode controller. It is (*kanban.Model).Close,
// which is a no-op today (it always returns nil); tests replace it to make it
// fail.
var closeKanban = (*kanban.Model).Close

// Close releases resources held by the application. Every step runs even when
// an earlier one fails; the returned error joins the failures.
//
// Close is idempotent: the cleanup runs once for the Model and its copies, and
// later calls, on it or on a copy, return the first call's error. Call it on
// the final Model: the control plane and API server, started on the first
// dashboard entry, are known only to the copies made since.
func (m *Model) Close() error {
	if m.closer == nil { // a Model not built by NewWithConfig
		m.closer = &closeOnce{}
	}
	m.closer.once.Do(func() { m.closer.err = m.closeResources() })
	return m.closer.err
}

// closeResources runs Close's cleanup steps.
func (m *Model) closeResources() error {
	var errs []error

	m.logOverlay.StopListening()

	// Clean up chat panel infrastructure
	m.chatPanel.Cleanup()

	// Shutdown ControlPlane (stops all workflows, releases resources)
	// Must happen before closing DB since it may persist final state
	if m.controlPlane != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.controlPlane.Shutdown(ctx); err != nil {
			log.Error(log.CatOrch, "Error shutting down control plane", "error", err)
		}
	}

	// Close mode controllers
	if err := closeKanban(&m.kanban); err != nil {
		errs = append(errs, err)
	}

	// Cancel watcher subscription context (stops listener)
	if m.watcherCancel != nil {
		m.watcherCancel()
	}

	// Close watcher if we own it
	if m.watcherHandle != nil {
		if err := m.watcherHandle.Stop(); err != nil {
			errs = append(errs, err)
		}
	}

	// Stop API server if running
	if m.apiServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.apiServer.Stop(ctx); err != nil {
			log.Error(log.CatOrch, "Error stopping API server", "error", err)
		}
	}

	// Shutdown tracing provider last (after the control plane) so all spans are flushed
	if m.tracingProvider != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := m.tracingProvider.Shutdown(ctx); err != nil {
			log.Error(log.CatOrch, "Error shutting down tracing provider", "error", err)
		}
		cancel()
		m.tracingProvider = nil
	}

	// Close SQLite database connection
	if m.db != nil {
		if err := m.db.Close(); err != nil {
			log.Error(log.CatDB, "Error closing database", "error", err)
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// newSessionFactory creates the session factory for dashboard workflow sessions.
// orchestration.session_storage.application_name (when set) overrides the
// application name derived from the git remote / directory basename.
func (m *Model) newSessionFactory() *session.Factory {
	storage := m.services.Config.Orchestration.SessionStorage
	return session.NewFactory(session.FactoryConfig{
		BaseDir:         storage.BaseDir,
		ApplicationName: storage.ApplicationName,
		GitExecutor:     m.services.GitExecutorFactory(m.services.WorkDir),
	})
}

// createControlPlane creates a ControlPlane for the dashboard.
// Uses DurableRegistry for SQLite-backed persistence when database is available,
// falling back to in-memory registry when not.
func (m *Model) createControlPlane() controlplane.ControlPlane {
	eventBus := controlplane.NewCrossWorkflowEventBus()

	// Get orchestration config for agent providers
	orchConfig := m.services.Config.Orchestration

	// Create session factory for workflow session tracking
	sessionFactory := m.newSessionFactory()

	// Project name for the registry uses the same resolution as session paths
	// (configured application_name, then git remote, then directory basename)
	project := sessionFactory.ResolveApplicationName(m.services.WorkDir)

	// Use DurableRegistry when SQLite is available, else fall back to in-memory
	var registry controlplane.Registry
	if m.db != nil {
		registry = controlplane.NewDurableRegistry(project, m.db.SessionRepository())
		log.Debug(log.CatOrch, "Using DurableRegistry for workflow persistence",
			"project", project)
	} else {
		registry = controlplane.NewInMemoryRegistry()
		log.Debug(log.CatOrch, "Using in-memory registry (no SQLite database)")
	}

	// Tracer for distributed tracing (nil when orchestration.tracing is disabled)
	var tracer trace.Tracer
	if m.tracingProvider != nil {
		tracer = m.tracingProvider.Tracer()
	}

	// Create supervisor with full configuration
	supervisor, err := controlplane.NewSupervisor(controlplane.SupervisorConfig{
		AgentProviders:     orchConfig.AgentProviders(),
		WorkflowRegistry:   m.workflowRegistry,
		GitExecutorFactory: m.services.GitExecutorFactory,
		WorktreeTimeout:    orchConfig.Timeouts.WorktreeCreation,
		Flags:              m.services.Flags,
		SessionFactory:     sessionFactory,
		SoundService:       m.services.Sounds,
		BeadsDir:           m.services.Config.ResolvedBeadsDir,
		TaskExecutor:       m.services.TaskExecutor,
		Tracer:             tracer,
		TurnTimeouts:       orchConfig.TurnTimeouts(),
		ProviderFactory:    orchConfig.ProviderFor,
	})
	if err != nil {
		log.Error(log.CatMode, "Failed to create Supervisor", "error", err)
		return nil
	}

	// Create recovery executor for automatic recovery actions
	// It runs pause and fail through the control plane's own paths, so it shares the control
	// plane's registry, supervisor and event bus.
	recoveryExecutor, err := controlplane.NewRecoveryExecutor(controlplane.RecoveryExecutorConfig{
		Registry:   registry,
		Supervisor: supervisor,
		EventBus:   eventBus,
		OnHealthEvent: func(event controlplane.HealthEvent) {
			log.Debug(log.CatOrch, "Recovery event",
				"type", event.Type,
				"workflowID", event.WorkflowID,
				"action", event.RecoveryAction,
				"details", event.Details)
		},
	})
	if err != nil {
		log.Error(log.CatOrch, "Failed to create RecoveryExecutor", "error", err)
		return nil
	}

	// Create health monitor for workflow health tracking
	healthMonitor := controlplane.NewHealthMonitor(controlplane.HealthMonitorConfig{
		Policy: controlplane.HealthPolicy{
			HeartbeatTimeout:  2 * time.Minute,
			ProgressTimeout:   2 * time.Minute,
			MaxRecoveries:     3,
			RecoveryBackoff:   2 * time.Minute,
			EnableAutoNudge:   true,
			MaxNudges:         3,
			EnableAutoReplace: false,
			EnableAutoPause:   false,
		},
		EventBus:         eventBus.Broker(),
		RecoveryExecutor: recoveryExecutor,
		OnHealthEvent: func(event controlplane.HealthEvent) {
			log.Debug(log.CatOrch, "Health event",
				"type", event.Type,
				"workflowID", event.WorkflowID,
				"details", event.Details)
		},
	})

	// Start the health monitor in background
	go func() {
		if err := healthMonitor.Start(context.Background()); err != nil {
			log.Error(log.CatOrch, "Failed to start HealthMonitor", "error", err)
		}
	}()

	cp, err := controlplane.NewControlPlane(controlplane.ControlPlaneConfig{
		Registry:      registry,
		Supervisor:    supervisor,
		EventBus:      eventBus,
		HealthMonitor: healthMonitor,
	})
	if err != nil {
		log.Error(log.CatMode, "Failed to create ControlPlane", "error", err)
		return nil
	}

	return cp
}
