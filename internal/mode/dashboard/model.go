// Package dashboard implements the multi-workflow dashboard TUI mode.
//
// The dashboard provides a centralized view of all running workflows with:
//   - Resource summary bar showing workflow/worker/token counts
//   - Workflow list with status, priority, health, and resource usage
//   - Quick actions for starting, pausing, and stopping workflows
//   - Real-time updates via ControlPlane event subscription
package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	zone "github.com/lrstanley/bubblezone"

	"github.com/zjrosen/perles/internal/flags"
	"github.com/zjrosen/perles/internal/frontend"
	appgit "github.com/zjrosen/perles/internal/git/application"
	domaingit "github.com/zjrosen/perles/internal/git/domain"
	"github.com/zjrosen/perles/internal/keys"
	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/mode"
	"github.com/zjrosen/perles/internal/orchestration/controlplane"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/fabric"
	"github.com/zjrosen/perles/internal/orchestration/metrics"
	"github.com/zjrosen/perles/internal/orchestration/v2/processor"
	appreg "github.com/zjrosen/perles/internal/registry/application"
	"github.com/zjrosen/perles/internal/task"
	"github.com/zjrosen/perles/internal/ui/details"
	"github.com/zjrosen/perles/internal/ui/modals/commenteditor"
	"github.com/zjrosen/perles/internal/ui/modals/help"
	"github.com/zjrosen/perles/internal/ui/modals/issueeditor"
	"github.com/zjrosen/perles/internal/ui/shared/chatrender"
	"github.com/zjrosen/perles/internal/ui/shared/editor"
	"github.com/zjrosen/perles/internal/ui/shared/formmodal"
	"github.com/zjrosen/perles/internal/ui/shared/modal"
	"github.com/zjrosen/perles/internal/ui/shared/panes"
	"github.com/zjrosen/perles/internal/ui/shared/table"
	"github.com/zjrosen/perles/internal/ui/shared/toaster"
	"github.com/zjrosen/perles/internal/ui/shared/vimtextarea"
	"github.com/zjrosen/perles/internal/ui/tree"
)

// heartbeatRefreshInterval is how often to refresh the view for heartbeat display updates.
const heartbeatRefreshInterval = 5 * time.Second

// heartbeatTickMsg triggers a view refresh for heartbeat display.
type heartbeatTickMsg struct{}

// DashboardFocus represents which zone has focus in the dashboard.
type DashboardFocus int

const (
	// FocusTable indicates the workflow table has focus.
	FocusTable DashboardFocus = iota
	// FocusEpicView indicates the epic tree/details section has focus.
	FocusEpicView
	// FocusCoordinator indicates the coordinator chat panel has focus.
	FocusCoordinator
)

// EpicViewFocus represents which pane within the epic view has focus.
type EpicViewFocus int

const (
	// EpicFocusTree indicates the tree pane has focus.
	EpicFocusTree EpicViewFocus = iota
	// EpicFocusDetails indicates the details pane has focus.
	EpicFocusDetails
)

type dashboardPane int

const (
	dashboardPaneNone dashboardPane = iota
	dashboardPaneWorkflowTable
	dashboardPaneEpicTree
	dashboardPaneEpicDetails
	dashboardPaneCoordinatorContent
	dashboardPaneCoordinatorInput
)

// epicTreeLoadedMsg is sent when the epic tree data has been loaded.
type epicTreeLoadedMsg struct {
	Issues    []task.Issue
	RootID    string
	Direction tree.Direction // Direction the issues were fetched for (expand down/up)
	Err       error
}

// Model holds the dashboard mode state.
type Model struct {
	// ControlPlane provides workflow management and event subscription
	controlPlane controlplane.ControlPlane

	// Services contains shared dependencies
	services mode.Services

	// RegistryService provides template listing, validation, and access to epic_driven.md
	registryService *appreg.RegistryService

	// WorkflowCreator creates epics and tasks in beads from workflow DAGs
	workflowCreator *appreg.WorkflowCreator

	// Workflow state
	workflows         []*controlplane.WorkflowInstance
	selectedIndex     int
	tableScrollOffset int               // Persisted scroll offset for workflow table
	workflowTable     table.Model       // Shared table component for workflow list
	tableConfigCache  table.TableConfig // Cached table config to avoid recreating closures
	lastTableFocus    bool              // Track focus state to detect when config needs rebuild
	workflowList      WorkflowList      // Component for sorting/filtering state
	resourceSummary   ResourceSummary   // Component for resource bar

	// New workflow modal state (nil when not showing modal)
	newWorkflowModal *NewWorkflowModal

	// Help modal state
	showHelp  bool
	helpModal help.Model

	// Archive confirmation modal state
	archiveModal       *modal.Model            // nil when not showing
	archiveModalWfID   controlplane.WorkflowID // Workflow ID to archive on confirm
	archiveModalWfName string                  // Workflow name for display/toast

	// Rename modal state
	renameModal     *formmodal.Model        // nil when not showing
	renameModalWfID controlplane.WorkflowID // Workflow ID to rename on confirm

	// Issue editor modal state (nil when not showing)
	commentEditor *commenteditor.Model
	issueEditor   *issueeditor.Model
	editingIssue  *task.Issue // Original issue being edited (for change detection)

	// Filter state
	filter FilterState

	// Per-workflow UI state cache (kept for future detail view)
	workflowUIState map[controlplane.WorkflowID]*WorkflowUIState

	// Coordinator chat panel (shown on right side when toggled)
	coordinatorPanel     *CoordinatorPanel
	showCoordinatorPanel bool

	// Epic tree view state (always visible section below workflow table)
	epicTree         *tree.Model    // Tree component for epic task hierarchy
	epicDetails      details.Model  // Details component for selected issue
	hasEpicDetail    bool           // Whether epicDetails has valid content
	epicViewFocus    EpicViewFocus  // Which pane within epic view has focus
	lastLoadedEpicID string         // ID of the last loaded epic (for stale response detection)
	focus            DashboardFocus // Which zone has focus (table, epic, coordinator)
	maximizedPane    dashboardPane  // Fullscreen pane, or none for normal layout

	// Event subscription (global - all workflows)
	eventCh     <-chan controlplane.ControlPlaneEvent
	unsubscribe func()
	ctx         context.Context
	cancel      context.CancelFunc

	// Git worktree support
	gitExecutorFactory func(path string) appgit.GitExecutor
	workDir            string

	// API server port (for display in header)
	apiPort int

	// Debug mode enables command log tab in coordinator panel
	debugMode bool

	// Vim mode enables vim keybindings in text input areas
	vimMode bool

	// Observer enabled controls whether the observer tab is shown in coordinator panel
	observerEnabled bool

	// Dimensions
	width  int
	height int
}

// WorkflowTableRow wraps a workflow with its display index for table rendering.
type WorkflowTableRow struct {
	Index           int                            // 1-based row number
	Workflow        *controlplane.WorkflowInstance // The workflow data
	HasNotification bool                           // Whether this workflow has a pending notification
}

// Config holds configuration for creating a dashboard Model.
type Config struct {
	ControlPlane controlplane.ControlPlane
	Services     mode.Services
	// RegistryService provides template listing, validation, and access to epic_driven.md.
	// If nil, template listing returns empty options.
	RegistryService *appreg.RegistryService
	// WorkflowCreator creates epics and tasks in beads from workflow DAGs.
	// If nil, epic creation is skipped and workflow is created directly.
	WorkflowCreator *appreg.WorkflowCreator
	// GitExecutorFactory creates git executors for worktree operations.
	// If nil, worktree options are disabled in the new workflow modal.
	GitExecutorFactory func(path string) appgit.GitExecutor
	// WorkDir is the application root directory (where perles was invoked).
	// Used to create git executors for the current working directory.
	WorkDir string
	// APIPort is the port the HTTP API server is running on.
	// Shown in the dashboard header for external tool integration.
	APIPort int
	// DebugMode enables the command log tab in the coordinator panel.
	// When true, an additional tab showing command processing activity is displayed.
	DebugMode bool
	// VimMode enables vim keybindings in text input areas.
	// When true, the coordinator panel input uses vim mode.
	VimMode bool
	// ObserverEnabled enables the observer tab in the coordinator panel.
	// When true, an observer agent is spawned and its output is displayed in a dedicated tab.
	ObserverEnabled bool
}

// New creates a new dashboard mode model with the given configuration.
func New(cfg Config) Model {
	ctx, cancel := context.WithCancel(context.Background())

	m := Model{
		controlPlane:       cfg.ControlPlane,
		services:           cfg.Services,
		registryService:    cfg.RegistryService,
		workflowCreator:    cfg.WorkflowCreator,
		workflows:          make([]*controlplane.WorkflowInstance, 0),
		selectedIndex:      0,
		workflowList:       NewWorkflowList(),
		resourceSummary:    NewResourceSummary(),
		helpModal:          help.NewDashboard(),
		filter:             NewFilterState(),
		workflowUIState:    make(map[controlplane.WorkflowID]*WorkflowUIState),
		focus:              FocusTable,
		ctx:                ctx,
		cancel:             cancel,
		gitExecutorFactory: cfg.GitExecutorFactory,
		workDir:            cfg.WorkDir,
		apiPort:            cfg.APIPort,
		debugMode:          cfg.DebugMode,
		vimMode:            cfg.VimMode,
		observerEnabled:    cfg.ObserverEnabled,
	}

	// Initialize the workflow table with config
	m.tableConfigCache = m.createWorkflowTableConfig()
	m.lastTableFocus = m.focus == FocusTable
	m.workflowTable = table.New(m.tableConfigCache)

	return m
}

// Init returns initial commands for the mode.
// It subscribes to ControlPlane events and loads the initial workflow list.
func (m Model) Init() tea.Cmd {
	return tea.Batch(
		m.subscribeToEvents(),
		m.loadWorkflows(),
		m.startHeartbeatTick(),
	)
}

// startHeartbeatTick returns a command that triggers periodic view refreshes for heartbeat display.
func (m Model) startHeartbeatTick() tea.Cmd {
	return tea.Tick(heartbeatRefreshInterval, func(time.Time) tea.Msg {
		return heartbeatTickMsg{}
	})
}

// Update handles messages and returns updated model and commands.
func (m Model) Update(msg tea.Msg) (mode.Controller, tea.Cmd) {
	// Handle heartbeat tick regardless of modal state - this keeps the UI refreshing
	// for time-based displays (health, uptime) even when modals are open
	if _, ok := msg.(heartbeatTickMsg); ok {
		return m, m.startHeartbeatTick()
	}

	// If new workflow modal is open, delegate to modal
	if m.newWorkflowModal != nil {
		switch msg := msg.(type) {
		case CreateWorkflowMsg:
			m.newWorkflowModal = nil
			// Always start the workflow immediately after creation
			if msg.WorkflowID != "" {
				return m, tea.Batch(
					m.startWorkflow(msg.WorkflowID),
					m.loadWorkflows(),
				)
			}
			return m, m.loadWorkflows()

		case CancelNewWorkflowMsg:
			m.newWorkflowModal = nil
			return m, nil

		case tea.WindowSizeMsg:
			m.width = msg.Width
			m.height = msg.Height
			m.newWorkflowModal = m.newWorkflowModal.SetSize(msg.Width, msg.Height)
			return m, nil

		case controlplane.ControlPlaneEvent:
			// Handle control plane events even when modal is open to maintain event subscription.
			// This is critical: the listenForEvents() goroutine must be restarted after each event,
			// otherwise we stop receiving events entirely.
			return m.handleControlPlaneEvent(msg)

		case eventSubscriptionReadyMsg:
			// Handle event subscription setup even when modal is open.
			// The subscription is initiated by Init() and may complete after the modal opens.
			m.eventCh = msg.eventCh
			m.unsubscribe = msg.unsubscribe
			return m, m.listenForEvents()

		default:
			var cmd tea.Cmd
			m.newWorkflowModal, cmd = m.newWorkflowModal.Update(msg)
			return m, cmd
		}
	}

	// Handle archive confirmation modal when visible
	if m.archiveModal != nil {
		switch msg := msg.(type) {
		case modal.SubmitMsg:
			m.archiveModal = nil
			return m.doArchiveWorkflow()
		case modal.CancelMsg:
			m.archiveModal = nil
			m.archiveModalWfID = ""
			m.archiveModalWfName = ""
			return m, nil
		case tea.WindowSizeMsg:
			m.width = msg.Width
			m.height = msg.Height
			m.archiveModal.SetSize(msg.Width, msg.Height)
			return m, nil
		case controlplane.ControlPlaneEvent:
			// Handle control plane events even when modal is open to maintain event subscription.
			return m.handleControlPlaneEvent(msg)
		case eventSubscriptionReadyMsg:
			m.eventCh = msg.eventCh
			m.unsubscribe = msg.unsubscribe
			return m, m.listenForEvents()
		default:
			var cmd tea.Cmd
			*m.archiveModal, cmd = m.archiveModal.Update(msg)
			return m, cmd
		}
	}

	// Handle rename modal when visible
	if m.renameModal != nil {
		switch msg := msg.(type) {
		case formmodal.SubmitMsg:
			newName := strings.TrimSpace(msg.Values["name"].(string))
			if newName == "" {
				return m, func() tea.Msg {
					return mode.ShowToastMsg{
						Message: "Workflow name cannot be empty",
						Style:   toaster.StyleError,
					}
				}
			}
			if m.controlPlane == nil {
				return m, func() tea.Msg {
					return mode.ShowToastMsg{
						Message: "Control plane unavailable",
						Style:   toaster.StyleError,
					}
				}
			}
			if err := m.controlPlane.Registry().Update(m.renameModalWfID, func(wf *controlplane.WorkflowInstance) {
				wf.SetName(newName)
			}); err != nil {
				return m, func() tea.Msg {
					return mode.ShowToastMsg{
						Message: "Failed to rename workflow: " + err.Error(),
						Style:   toaster.StyleError,
					}
				}
			}
			m.renameModal = nil
			m.renameModalWfID = ""
			return m, tea.Batch(
				m.loadWorkflows(),
				func() tea.Msg {
					return mode.ShowToastMsg{
						Message: "Workflow renamed",
						Style:   toaster.StyleSuccess,
					}
				},
			)
		case formmodal.CancelMsg:
			m.renameModal = nil
			m.renameModalWfID = ""
			return m, nil
		case tea.WindowSizeMsg:
			m.width = msg.Width
			m.height = msg.Height
			*m.renameModal = m.renameModal.SetSize(msg.Width, msg.Height)
			return m, nil
		case controlplane.ControlPlaneEvent:
			// Handle control plane events even when modal is open to maintain event subscription.
			return m.handleControlPlaneEvent(msg)
		case eventSubscriptionReadyMsg:
			m.eventCh = msg.eventCh
			m.unsubscribe = msg.unsubscribe
			return m, m.listenForEvents()
		default:
			var cmd tea.Cmd
			*m.renameModal, cmd = m.renameModal.Update(msg)
			return m, cmd
		}
	}

	// Handle comment editor modal when visible
	if m.commentEditor != nil {
		switch msg := msg.(type) {
		case tea.KeyMsg:
			if key.Matches(msg, keys.Common.Help) {
				return m, nil
			}
		case commenteditor.SaveMsg:
			m.commentEditor = nil
			return m, m.addCommentCmd(msg.IssueID, msg.Author, msg.Text)
		case commenteditor.CancelMsg:
			m.commentEditor = nil
			return m, nil
		case tea.WindowSizeMsg:
			m.width = msg.Width
			m.height = msg.Height
			editor := m.commentEditor.SetSize(msg.Width, msg.Height)
			m.commentEditor = &editor
			return m, nil
		case controlplane.ControlPlaneEvent:
			return m.handleControlPlaneEvent(msg)
		case eventSubscriptionReadyMsg:
			m.eventCh = msg.eventCh
			m.unsubscribe = msg.unsubscribe
			return m, m.listenForEvents()
		case commentAddedMsg:
			return m.handleCommentAdded(msg)
		}
		var cmd tea.Cmd
		newEditor, cmd := m.commentEditor.Update(msg)
		m.commentEditor = &newEditor
		return m, cmd
	}

	// Handle issue editor modal when visible
	if m.issueEditor != nil {
		switch msg := msg.(type) {
		case tea.KeyMsg:
			// Block help key while editing to prevent confusing UI state
			if key.Matches(msg, keys.Common.Help) {
				return m, nil
			}
		case issueeditor.SaveMsg:
			m.issueEditor = nil
			opts := msg.BuildUpdateOptions(m.editingIssue)
			m.editingIssue = nil
			return m, m.saveIssueCmd(msg.IssueID, opts)
		case issueeditor.CancelMsg:
			m.issueEditor = nil
			m.editingIssue = nil // Clear on cancel too
			return m, nil
		case tea.WindowSizeMsg:
			m.width = msg.Width
			m.height = msg.Height
			editor := m.issueEditor.SetSize(msg.Width, msg.Height)
			m.issueEditor = &editor
			return m, nil
		case controlplane.ControlPlaneEvent:
			// Handle control plane events even when modal is open to maintain event subscription.
			return m.handleControlPlaneEvent(msg)
		case eventSubscriptionReadyMsg:
			m.eventCh = msg.eventCh
			m.unsubscribe = msg.unsubscribe
			return m, m.listenForEvents()
		case issueSavedMsg:
			return m.handleIssueSaved(msg)
		case commentAddedMsg:
			return m.handleCommentAdded(msg)
		}
		var cmd tea.Cmd
		newEditor, cmd := m.issueEditor.Update(msg)
		m.issueEditor = &newEditor
		return m, cmd
	}

	// Handle mouse events for zone clicks and scrolling
	if mouseMsg, ok := msg.(tea.MouseMsg); ok {
		return m.handleMouseMsg(mouseMsg)
	}

	// If coordinator panel is open and in insert mode, forward key events to it
	// This ensures typing in the chat input works correctly before focus cycling intercepts
	if m.showCoordinatorPanel && m.coordinatorPanel != nil && m.coordinatorPanel.IsFocused() && !m.coordinatorPanel.IsInputInNormalMode() {
		if keyMsg, ok := msg.(tea.KeyMsg); ok {
			// Ctrl+C shows quit modal (consistent with other modes)
			if key.Matches(keyMsg, keys.Dashboard.QuitConfirm) {
				return m, func() tea.Msg { return QuitMsg{} }
			}

			// Allow tab/shift+tab to pass through for focus cycling even in insert mode
			if key.Matches(keyMsg, keys.Dashboard.NextZone, keys.Dashboard.PrevZone) {
				// Fall through to handleKeyMsg for focus cycling
			} else {
				// Forward all other key events to panel (ESC will switch to normal mode via vimtextarea)
				var cmd tea.Cmd
				m.coordinatorPanel, cmd = m.coordinatorPanel.Update(msg)
				return m, cmd
			}
		}
	}

	// Dashboard view handling
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return m.handleKeyMsg(msg)

	case workflowsLoadedMsg:
		// Preserve selection by workflow ID when list is reloaded.
		// Workflows are sorted newest-first, so indices change when new workflows are created.
		// Without this, the panel silently switches to a different workflow.
		previouslySelectedID := controlplane.WorkflowID("")
		if m.SelectedWorkflow() != nil {
			previouslySelectedID = m.SelectedWorkflow().ID
		}

		m.workflows = msg.workflows
		m.workflowList = m.workflowList.SetWorkflows(m.workflows)
		m.resourceSummary = m.resourceSummary.Update(m.workflows)

		// Find the previously selected workflow's new index in the reordered list
		if previouslySelectedID != "" {
			for i, wf := range m.workflows {
				if wf.ID == previouslySelectedID {
					m.selectedIndex = i
					break
				}
			}
			// If not found (workflow was removed), clamp to valid range
			if m.selectedIndex >= len(m.workflows) {
				m.selectedIndex = max(0, len(m.workflows)-1)
			}
		}

		// Load cached state for initial selection if needed
		if len(m.workflows) > 0 {
			m.loadSelectedWorkflowState()
		}
		// Open coordinator panel by default if not already open
		if !m.showCoordinatorPanel && len(m.workflows) > 0 {
			m.openCoordinatorPanelForSelected()
		} else if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			if len(m.workflows) == 0 {
				// No workflows left - close the coordinator panel
				m.showCoordinatorPanel = false
				m.coordinatorPanel = nil
			} else {
				// Panel is already open - sync it with current selection
				// (workflow list may have been reordered after new workflow created)
				wf := m.SelectedWorkflow()
				if wf != nil {
					uiState := m.getOrCreateUIState(wf.ID)
					m.coordinatorPanel.SetWorkflow(wf.ID, uiState)
				}
			}
		}

		// Trigger epic tree load for the selected workflow
		cmd := m.triggerEpicTreeLoad()
		return m, cmd

	case eventSubscriptionReadyMsg:
		m.eventCh = msg.eventCh
		m.unsubscribe = msg.unsubscribe
		return m, m.listenForEvents()

	case controlplane.ControlPlaneEvent:
		return m.handleControlPlaneEvent(msg)

	case StartWorkflowFailedMsg:
		return m.handleStartWorkflowFailed(msg)

	case workflowArchivedMsg:
		// Reload workflows after archiving and show toast
		return m, tea.Batch(
			m.loadWorkflows(),
			func() tea.Msg {
				return mode.ShowToastMsg{
					Message: "📦 Archived: " + msg.name,
					Style:   toaster.StyleSuccess,
				}
			},
		)

	case issueSavedMsg:
		return m.handleIssueSaved(msg)

	case commentAddedMsg:
		return m.handleCommentAdded(msg)

	case CoordinatorPanelSubmitMsg:
		// Check for slash commands first
		if strings.HasPrefix(msg.Content, "/") {
			return m.handleSlashCommand(msg.WorkflowID, msg.Content)
		}
		// Route based on channel: DM goes directly to coordinator, otherwise fabric channel
		if msg.Channel == "dm" {
			return m, m.sendToCoordinator(msg.WorkflowID, msg.Content)
		}
		return m, m.sendToFabricChannel(msg.WorkflowID, msg.Channel, msg.Content, msg.ThreadID)

	case FabricThreadCreatedMsg:
		// Set the active thread for the channel in the coordinator panel
		if m.coordinatorPanel != nil && m.coordinatorPanel.workflowID == msg.WorkflowID {
			// Only set if the panel is showing the same channel
			if m.coordinatorPanel.ActiveChannel() == msg.Channel {
				m.coordinatorPanel.SetActiveThread(msg.ThreadID)
			}
		}
		return m, nil

	case LoadThreadsMsg:
		// Load threads for the thread picker
		return m, m.loadThreadsForChannel(msg.WorkflowID, msg.Channel)

	case ThreadsLoadedMsg:
		// Activate thread picker with loaded threads
		if m.coordinatorPanel != nil && m.coordinatorPanel.workflowID == msg.WorkflowID {
			// Only activate if still on the same channel
			if m.coordinatorPanel.ActiveChannel() == msg.Channel {
				if len(msg.Threads) == 0 {
					// No threads in this channel - show toast
					return m, func() tea.Msg {
						return mode.ShowToastMsg{
							Message: "No threads in #" + msg.Channel,
							Style:   toaster.StyleInfo,
						}
					}
				}
				m.coordinatorPanel.ActivateThreadPicker(msg.Threads)
			}
		}
		return m, nil

	case vimtextarea.SubmitMsg:
		// Forward to coordinator panel if open
		if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			var cmd tea.Cmd
			m.coordinatorPanel, cmd = m.coordinatorPanel.Update(msg)
			return m, cmd
		}
		return m, nil

	case editor.FinishedMsg:
		// Forward to coordinator panel - the vimtextarea returns tea.EnableMouseCellMotion
		if m.coordinatorPanel != nil {
			var cmd tea.Cmd
			m.coordinatorPanel, cmd = m.coordinatorPanel.Update(msg)
			return m, cmd
		}
		return m, nil

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		// Update coordinator panel size if visible
		if m.coordinatorPanel != nil {
			m.coordinatorPanel.SetSize(CoordinatorPanelWidth, m.height)
		}
		return m, nil

	case epicTreeLoadedMsg:
		return m.handleEpicTreeLoaded(msg)

	case editor.ExecMsg:
		// Forward to coordinator panel to execute external editor
		if m.coordinatorPanel != nil {
			var cmd tea.Cmd
			m.coordinatorPanel, cmd = m.coordinatorPanel.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	return m, nil
}

// View renders the dashboard UI.
func (m Model) View() string {
	// Get the base dashboard view
	dashboardView := m.renderView()

	// Issue editor modal overlay (checked before help modal)
	// Note: issueeditor.Overlay() delegates to formmodal.Overlay() which
	// calls zone.Scan() internally, so no manual zone.Scan() wrapping needed.
	if m.commentEditor != nil {
		return m.commentEditor.Overlay(dashboardView)
	}

	if m.issueEditor != nil {
		return m.issueEditor.Overlay(dashboardView)
	}

	// If help modal is showing, render it as an overlay
	if m.showHelp {
		return zone.Scan(m.helpModal.Overlay(dashboardView))
	}

	// If rename modal is showing, render it as an overlay
	// Note: formmodal already calls zone.Scan() internally, so we don't scan here
	if m.renameModal != nil {
		return m.renameModal.Overlay(dashboardView)
	}

	// If archive confirmation modal is showing, render it as an overlay
	if m.archiveModal != nil {
		return zone.Scan(m.archiveModal.Overlay(dashboardView))
	}

	// If new workflow modal is open, render it as an overlay
	// Note: formmodal already calls zone.Scan() internally, so we don't scan here
	if m.newWorkflowModal != nil {
		return m.newWorkflowModal.Overlay(dashboardView)
	}

	return zone.Scan(dashboardView)
}

// SetSize handles terminal resize events.
func (m Model) SetSize(width, height int) mode.Controller {
	m.width = width
	m.height = height
	return m.resizeForCurrentDimensions()
}

func (m Model) resizeForCurrentDimensions() Model {
	if m.newWorkflowModal != nil {
		m.newWorkflowModal = m.newWorkflowModal.SetSize(m.width, m.height)
	}
	m.helpModal = m.helpModal.SetSize(m.width, m.height)
	if m.commentEditor != nil {
		editor := m.commentEditor.SetSize(m.width, m.height)
		m.commentEditor = &editor
	}
	if m.issueEditor != nil {
		editor := m.issueEditor.SetSize(m.width, m.height)
		m.issueEditor = &editor
	}

	// Recalculate tree and details dimensions
	if m.epicTree != nil {
		if m.maximizedPane == dashboardPaneEpicTree {
			m.epicTree.SetSize(max(m.width-2, 1), max(m.height-2, 1))
			return m
		}
		if m.maximizedPane == dashboardPaneEpicDetails {
			if m.hasEpicDetail {
				m.epicDetails = m.epicDetails.SetSize(max(m.width-2, 1), max(m.height-2, 1))
			}
			return m
		}

		// Calculate available height for epic section (same logic as renderView)
		contentHeight := m.contentHeight()

		// 55%/45% split (table/epic)
		minTableHeight := minWorkflowTableRows + 3 // header/borders
		tableHeight := max(contentHeight*55/100, minTableHeight)
		epicSectionHeight := contentHeight - tableHeight

		if epicSectionHeight >= 5 {
			// Calculate widths accounting for coordinator panel
			epicWidth := m.width
			if m.showCoordinatorPanel && m.coordinatorPanel != nil {
				epicWidth = m.width - CoordinatorPanelWidth
			}

			// Calculate tree/details layout
			layout := calculateEpicTreeLayout(epicWidth)

			// Set tree size
			m.epicTree.SetSize(layout.treeWidth-2, epicSectionHeight-2)

			// Set details size if available
			if m.hasEpicDetail {
				m.epicDetails = m.epicDetails.SetSize(layout.detailsWidth-2, epicSectionHeight-2)
			}
		}
	}

	return m
}

func (m Model) hasMaximizedPane() bool {
	return m.maximizedPane != dashboardPaneNone
}

func (m Model) footerHeight() int {
	if len(m.workflows) > 0 && !m.hasMaximizedPane() {
		return 3
	}
	return 0
}

func (m Model) contentHeight() int {
	return max(m.height-m.footerHeight(), 5)
}

func (m Model) headerAction(pane dashboardPane) panes.HeaderAction {
	label := "[+]"
	if m.maximizedPane == pane {
		label = "[-]"
	}

	zoneID := ""
	switch pane {
	case dashboardPaneWorkflowTable:
		zoneID = zoneWorkflowAction
	case dashboardPaneEpicTree:
		zoneID = zoneEpicTreeAction
	case dashboardPaneEpicDetails:
		zoneID = zoneEpicDetailsAction
	case dashboardPaneCoordinatorContent:
		zoneID = zoneCoordinatorContentAction
	case dashboardPaneCoordinatorInput:
		zoneID = zoneCoordinatorInputAction
	}

	return panes.HeaderAction{Label: label, ZoneID: zoneID}
}

func (m Model) toggleMaximizedPane(pane dashboardPane) Model {
	if (pane == dashboardPaneCoordinatorContent || pane == dashboardPaneCoordinatorInput) &&
		(!m.showCoordinatorPanel || m.coordinatorPanel == nil) {
		return m
	}

	if m.maximizedPane == pane {
		m.maximizedPane = dashboardPaneNone
	} else {
		m.maximizedPane = pane
	}

	switch pane {
	case dashboardPaneWorkflowTable:
		m.focus = FocusTable
	case dashboardPaneEpicTree:
		m.focus = FocusEpicView
		m.epicViewFocus = EpicFocusTree
	case dashboardPaneEpicDetails:
		m.focus = FocusEpicView
		m.epicViewFocus = EpicFocusDetails
	case dashboardPaneCoordinatorContent, dashboardPaneCoordinatorInput:
		m.focus = FocusCoordinator
	}

	m.updateComponentFocusStates()
	m.tableConfigCache = m.createWorkflowTableConfig()
	return m.resizeForCurrentDimensions()
}

// Cleanup releases resources when exiting the dashboard mode.
func (m *Model) Cleanup() {
	// Clean up global subscription
	if m.unsubscribe != nil {
		m.unsubscribe()
	}
	if m.cancel != nil {
		m.cancel()
	}
}

// IsInitialized returns true if the dashboard has been initialized with a control plane.
func (m Model) IsInitialized() bool {
	return m.controlPlane != nil
}

// RefreshWorkflows returns a command to reload the workflow list.
// Used when re-entering dashboard mode to ensure the list is current.
func (m Model) RefreshWorkflows() tea.Cmd {
	return m.loadWorkflows()
}

// === Internal message types ===

// QuitMsg requests returning to kanban mode from the dashboard.
type QuitMsg struct{}

// StartWorkflowFailedMsg is sent when a workflow fails to start.
type StartWorkflowFailedMsg struct {
	WorkflowID controlplane.WorkflowID
	Err        error
}

// workflowsLoadedMsg contains loaded workflow list.
type workflowsLoadedMsg struct {
	workflows []*controlplane.WorkflowInstance
	err       error
}

// === Command generators ===

// eventSubscriptionReadyMsg indicates the event subscription is ready.
type eventSubscriptionReadyMsg struct {
	eventCh     <-chan controlplane.ControlPlaneEvent
	unsubscribe func()
}

// subscribeToEvents returns a command that subscribes to ControlPlane events.
func (m Model) subscribeToEvents() tea.Cmd {
	return func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}
		eventCh, unsubscribe := m.controlPlane.Subscribe(m.ctx)
		return eventSubscriptionReadyMsg{eventCh: eventCh, unsubscribe: unsubscribe}
	}
}

// loadWorkflows returns a command that loads all workflows from ControlPlane.
func (m Model) loadWorkflows() tea.Cmd {
	return func() tea.Msg {
		if m.controlPlane == nil {
			return workflowsLoadedMsg{workflows: make([]*controlplane.WorkflowInstance, 0)}
		}
		workflows, err := m.controlPlane.List(context.Background(), controlplane.ListQuery{})
		return workflowsLoadedMsg{workflows: workflows, err: err}
	}
}

// listenForEvents returns a command that waits for the next ControlPlane event.
func (m Model) listenForEvents() tea.Cmd {
	if m.eventCh == nil {
		return nil
	}
	return func() tea.Msg {
		event, ok := <-m.eventCh
		if !ok {
			return nil
		}
		return event
	}
}

// === Event handlers ===

// handleKeyMsg handles keyboard input.
func (m Model) handleKeyMsg(msg tea.KeyMsg) (mode.Controller, tea.Cmd) {
	// If help modal is showing, handle help-specific keys
	if m.showHelp {
		if key.Matches(msg, keys.Dashboard.CloseHelp) {
			m.showHelp = false
		}
		return m, nil
	}

	// If filter is active, delegate to filter
	if m.filter.IsActive() {
		var cmd tea.Cmd
		m.filter, cmd = m.filter.Update(msg)
		// Reset selection when filter changes
		m.selectedIndex = 0
		return m, cmd
	}

	// Handle focus cycling keys (work regardless of current focus)
	// Exception: when coordinator is focused, Tab cycles channels instead of focus
	switch {
	case key.Matches(msg, keys.Dashboard.CycleChannel) && m.focus == FocusCoordinator && m.coordinatorPanel != nil:
		// Tab cycles channels when in coordinator panel
		m.coordinatorPanel.CycleChannel()
		return m, nil

	case key.Matches(msg, keys.Dashboard.NextZone): // tab, or ctrl+n (always)
		m.cycleFocusForward()
		return m, nil

	case key.Matches(msg, keys.Dashboard.PrevZone):
		m.cycleFocusBackward()
		return m, nil
	}

	// Dispatch based on current focus
	switch m.focus {
	case FocusTable:
		return m.handleTableKeys(msg)
	case FocusEpicView:
		return m.handleEpicTreeKeys(msg)
	case FocusCoordinator:
		return m.handleCoordinatorKeys(msg)
	}

	return m, nil
}

// handleTableKeys handles key events when the workflow table is focused.
func (m Model) handleTableKeys(msg tea.KeyMsg) (mode.Controller, tea.Cmd) {
	// Get filtered workflows for navigation bounds
	filteredWorkflows := m.getFilteredWorkflows()
	workflowCount := len(filteredWorkflows)

	switch {
	// Navigation
	case key.Matches(msg, keys.Dashboard.Down):
		if workflowCount > 0 && m.selectedIndex < workflowCount-1 {
			cmd := m.handleWorkflowSelectionChange(m.selectedIndex + 1)
			return m, cmd
		}
		return m, nil

	case key.Matches(msg, keys.Dashboard.Up):
		if m.selectedIndex > 0 {
			cmd := m.handleWorkflowSelectionChange(m.selectedIndex - 1)
			return m, cmd
		}
		return m, nil

	case key.Matches(msg, keys.Dashboard.GotoTop):
		cmd := m.handleWorkflowSelectionChange(0)
		return m, cmd

	case key.Matches(msg, keys.Dashboard.GotoBottom):
		if workflowCount > 0 {
			cmd := m.handleWorkflowSelectionChange(workflowCount - 1)
			return m, cmd
		}
		return m, nil

	case key.Matches(msg, keys.Dashboard.Rename):
		return m.renameSelectedWorkflow()

	// Filter
	case key.Matches(msg, keys.Dashboard.Filter):
		m.filter = m.filter.Activate()
		return m, m.filter.Init()

	case key.Matches(msg, keys.Dashboard.Back): // Clear filter, or quit if no filter
		if m.filter.HasFilter() {
			m.filter = m.filter.Clear()
			m.selectedIndex = 0
			return m, nil
		}
		return m, func() tea.Msg { return QuitMsg{} }

	// Help
	case key.Matches(msg, keys.Dashboard.Help):
		m.showHelp = !m.showHelp
		m.helpModal = m.helpModal.SetSize(m.width, m.height)
		return m, nil

	// Quick actions
	case key.Matches(msg, keys.Dashboard.Start): // Start or Resume workflow
		workflow := m.SelectedWorkflow()
		if workflow == nil {
			return m, nil
		}
		if workflow.CurrentState() == controlplane.WorkflowPaused {
			return m.resumeSelectedWorkflow()
		}
		return m.startSelectedWorkflow()

	case key.Matches(msg, keys.Dashboard.Stop): // Pause workflow
		return m.pauseSelectedWorkflow()

	case key.Matches(msg, keys.Dashboard.Archive): // Only when session persistence is enabled
		return m.archiveSelectedWorkflow()

	case key.Matches(msg, keys.Dashboard.OpenInBrowser):
		return m.openSessionInBrowser()

	case key.Matches(msg, keys.Dashboard.New): // New workflow (always starts immediately)
		return m.openNewWorkflowModal()

	case key.Matches(msg, keys.Dashboard.ToggleCoordinator):
		return m.toggleCoordinatorPanel()

	case key.Matches(msg, keys.Dashboard.PrevTab):
		if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			m.coordinatorPanel.PrevTab()
			return m, nil
		}
		return m, nil

	case key.Matches(msg, keys.Dashboard.NextTab):
		if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			m.coordinatorPanel.NextTab()
			return m, nil
		}
		return m, nil

	case key.Matches(msg, keys.Dashboard.FocusCoordinator): // For the selected workflow
		// Clear notification flag for the selected workflow
		if wf := m.SelectedWorkflow(); wf != nil {
			m.clearNotificationForWorkflow(wf.ID)
		}

		if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			m.focus = FocusCoordinator
			m.updateComponentFocusStates()
			return m, nil
		}
		// If panel not open, open it and focus
		m.openCoordinatorPanelForSelected()
		if m.coordinatorPanel != nil {
			m.focus = FocusCoordinator
			m.updateComponentFocusStates()
		}
		return m, nil

	case key.Matches(msg, keys.Dashboard.Quit):
		return m, func() tea.Msg { return QuitMsg{} }
	}

	return m, nil
}

// handleEpicTreeKeys handles key events when the epic tree/details section is focused.
// Dispatches to tree pane or details pane handler based on epicViewFocus.
func (m Model) handleEpicTreeKeys(msg tea.KeyMsg) (mode.Controller, tea.Cmd) {
	// Handle global keys that should work from epic view
	switch {
	case key.Matches(msg, keys.Dashboard.Help):
		m.showHelp = !m.showHelp
		m.helpModal = m.helpModal.SetSize(m.width, m.height)
		return m, nil

	case key.Matches(msg, keys.Dashboard.ToggleCoordinator):
		return m.toggleCoordinatorPanel()

	case key.Matches(msg, keys.Dashboard.Quit, keys.Dashboard.Back):
		return m, func() tea.Msg { return QuitMsg{} }
	}

	// Dispatch to pane-specific handler
	switch m.epicViewFocus {
	case EpicFocusTree:
		return m.handleEpicTreeKeysFocusTree(msg)
	case EpicFocusDetails:
		return m.handleEpicTreeKeysFocusDetails(msg)
	}

	return m, nil
}

// handleCoordinatorKeys handles key events when the coordinator panel is focused.
func (m Model) handleCoordinatorKeys(msg tea.KeyMsg) (mode.Controller, tea.Cmd) {
	// If the input is in normal mode, forward vim motion keys to the vimtextarea
	// so j/k/h/l etc. work as expected for cursor navigation
	if m.coordinatorPanel != nil && m.coordinatorPanel.IsInputInNormalMode() {
		switch {
		// Dashboard-level keys that should NOT be forwarded to vimtextarea
		case key.Matches(msg, keys.Dashboard.Help):
			m.showHelp = !m.showHelp
			m.helpModal = m.helpModal.SetSize(m.width, m.height)
			return m, nil

		case key.Matches(msg, keys.Dashboard.ToggleCoordinator): // Closes the panel
			m.showCoordinatorPanel = false
			m.coordinatorPanel = nil
			m.focus = FocusTable
			m.updateComponentFocusStates()
			return m, nil

		case key.Matches(msg, keys.Dashboard.PrevTab):
			m.coordinatorPanel.PrevTab()
			return m, nil

		case key.Matches(msg, keys.Dashboard.NextTab):
			m.coordinatorPanel.NextTab()
			return m, nil

		case key.Matches(msg, keys.Dashboard.Quit):
			return m, func() tea.Msg { return QuitMsg{} }

		default:
			// Forward all other keys to the vimtextarea for vim motions
			var cmd tea.Cmd
			m.coordinatorPanel, cmd = m.coordinatorPanel.Update(msg)
			return m, cmd
		}
	}

	switch {
	case key.Matches(msg, keys.Dashboard.Help):
		m.showHelp = !m.showHelp
		m.helpModal = m.helpModal.SetSize(m.width, m.height)
		return m, nil

	case key.Matches(msg, keys.Dashboard.ToggleCoordinator): // Closes the panel
		m.showCoordinatorPanel = false
		m.coordinatorPanel = nil
		m.focus = FocusTable
		m.updateComponentFocusStates()
		return m, nil

	case key.Matches(msg, keys.Dashboard.PrevTab):
		if m.coordinatorPanel != nil {
			m.coordinatorPanel.PrevTab()
			return m, nil
		}
		return m, nil

	case key.Matches(msg, keys.Dashboard.NextTab):
		if m.coordinatorPanel != nil {
			m.coordinatorPanel.NextTab()
			return m, nil
		}
		return m, nil

	case key.Matches(msg, keys.Dashboard.Quit, keys.Dashboard.Back):
		return m, func() tea.Msg { return QuitMsg{} }
	}

	return m, nil
}

// handleMouseMsg handles mouse input for zone clicks and scrolling.
func (m Model) handleMouseMsg(msg tea.MouseMsg) (mode.Controller, tea.Cmd) {
	// Only handle left-click release events for zone selection
	if msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionRelease {
		for zoneID, pane := range map[string]dashboardPane{
			zoneWorkflowAction:           dashboardPaneWorkflowTable,
			zoneEpicTreeAction:           dashboardPaneEpicTree,
			zoneEpicDetailsAction:        dashboardPaneEpicDetails,
			zoneCoordinatorContentAction: dashboardPaneCoordinatorContent,
			zoneCoordinatorInputAction:   dashboardPaneCoordinatorInput,
		} {
			if z := zone.Get(zoneID); z != nil && z.InBounds(msg) {
				return m.toggleMaximizedPane(pane), nil
			}
		}

		// Check workflow row zones
		filtered := m.getFilteredWorkflows()
		for i := range filtered {
			zoneID := makeWorkflowZoneID(i)
			if z := zone.Get(zoneID); z != nil && z.InBounds(msg) {
				m.focus = FocusTable
				m.updateComponentFocusStates()
				cmd := m.handleWorkflowSelectionChange(i)
				// Clear notification flag for the clicked workflow
				m.clearNotificationForWorkflow(filtered[i].ID)
				return m, cmd
			}
		}

		// Check workflow table zone (container click - focuses table)
		if z := zone.Get(zoneWorkflowTable); z != nil && z.InBounds(msg) {
			m.focus = FocusTable
			m.updateComponentFocusStates()
			return m, nil
		}

		// Check epic zone clicks
		// Check epic tree issue clicks first (more specific than tree container)
		if m.epicTree != nil {
			for _, issueID := range m.epicTree.VisibleIssueIDs() {
				zoneID := zoneEpicIssuePrefix + issueID
				if z := zone.Get(zoneID); z != nil && z.InBounds(msg) {
					m.epicTree.SelectByIssueID(issueID)
					m.updateEpicDetail()
					m.focus = FocusEpicView
					m.epicViewFocus = EpicFocusTree
					m.updateComponentFocusStates()
					return m, nil
				}
			}
		}

		// Check epic tree zone (container click - focuses tree pane)
		if z := zone.Get(zoneEpicTree); z != nil && z.InBounds(msg) {
			m.focus = FocusEpicView
			m.epicViewFocus = EpicFocusTree
			m.updateComponentFocusStates()
			return m, nil
		}

		// Check epic details zone
		if z := zone.Get(zoneEpicDetails); z != nil && z.InBounds(msg) {
			m.focus = FocusEpicView
			m.epicViewFocus = EpicFocusDetails
			m.updateComponentFocusStates()
			return m, nil
		}

		// Check tab zones (only if coordinator panel is open)
		if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			tabCount := m.coordinatorPanel.tabCount()
			for i := range tabCount {
				zoneID := makeTabZoneID(i)
				if z := zone.Get(zoneID); z != nil && z.InBounds(msg) {
					m.coordinatorPanel.activeTab = i
					return m, nil
				}
			}

			// Check chat input zone - clicking focuses the input and updates dashboard focus
			if z := zone.Get(zoneChatInput); z != nil && z.InBounds(msg) {
				m.focus = FocusCoordinator
				m.coordinatorPanel.Focus()
				m.updateComponentFocusStates()
				return m, nil
			}

			// Forward click events to coordinator panel for double-click detection
			var cmd tea.Cmd
			m.coordinatorPanel, cmd = m.coordinatorPanel.Update(msg)
			if cmd != nil {
				return m, cmd
			}
		}
	}

	// Forward mouse events to coordinator panel for text selection
	if m.showCoordinatorPanel && m.coordinatorPanel != nil {
		// Forward press, motion, and release for drag-to-select
		if msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress {
			m.coordinatorPanel, _ = m.coordinatorPanel.Update(msg)
		} else if msg.Action == tea.MouseActionMotion {
			m.coordinatorPanel, _ = m.coordinatorPanel.Update(msg)
		}
	}

	// Handle scroll events - route to the appropriate zone based on mouse position
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		// Check if scrolling in workflow table zone
		if z := zone.Get(zoneWorkflowTable); z != nil && z.InBounds(msg) {
			scrollAmount := 3 // Scroll 3 rows at a time
			filteredCount := len(m.getFilteredWorkflows())
			if msg.Button == tea.MouseButtonWheelUp {
				m.tableScrollOffset = max(0, m.tableScrollOffset-scrollAmount)
			} else {
				m.tableScrollOffset += scrollAmount
				// Clamp to prevent scrolling past the end
				// Max offset is roughly rows - visible_rows, but we don't know visible_rows
				// So clamp to rows-1 as a safe upper bound (will be further refined in render)
				maxOffset := max(0, filteredCount-1)
				m.tableScrollOffset = min(m.tableScrollOffset, maxOffset)
			}
			return m, nil
		}

		// Check if scrolling in epic details zone
		if z := zone.Get(zoneEpicDetails); z != nil && z.InBounds(msg) {
			if m.hasEpicDetail {
				var cmd tea.Cmd
				m.epicDetails, cmd = m.epicDetails.Update(msg)
				return m, cmd
			}
			return m, nil
		}

		// Forward scroll events to coordinator panel if scrolling in that area
		if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			var cmd tea.Cmd
			m.coordinatorPanel, cmd = m.coordinatorPanel.Update(msg)
			return m, cmd
		}
	}

	return m, nil
}

// toggleCoordinatorPanel toggles the coordinator chat panel for the selected workflow.
func (m Model) toggleCoordinatorPanel() (mode.Controller, tea.Cmd) {
	if m.showCoordinatorPanel {
		// Close the panel
		m.showCoordinatorPanel = false
		m.coordinatorPanel = nil
		if m.maximizedPane == dashboardPaneCoordinatorContent || m.maximizedPane == dashboardPaneCoordinatorInput {
			m.maximizedPane = dashboardPaneNone
		}
		m.tableConfigCache = m.createWorkflowTableConfig()
		return m.resizeForCurrentDimensions(), nil
	}

	m.openCoordinatorPanelForSelected()
	m.tableConfigCache = m.createWorkflowTableConfig()
	return m.resizeForCurrentDimensions(), nil
}

// openCoordinatorPanelForSelected opens the coordinator panel for the currently selected workflow.
func (m *Model) openCoordinatorPanelForSelected() {
	wf := m.SelectedWorkflow()
	if wf == nil {
		return
	}

	// Create new panel (pass debugMode for command log tab, vimMode for input, observerEnabled, clipboard for copy)
	panel := NewCoordinatorPanel(m.debugMode, m.vimMode, m.observerEnabled, m.services.Clipboard)
	panel.SetSize(CoordinatorPanelWidth, m.height)

	// Load cached state for this workflow (ensures state exists)
	uiState := m.getOrCreateUIState(wf.ID)
	panel.SetWorkflow(wf.ID, uiState)

	m.coordinatorPanel = panel
	m.showCoordinatorPanel = true
}

// getFilteredWorkflows returns workflows after applying the current filter.
func (m Model) getFilteredWorkflows() []*controlplane.WorkflowInstance {
	return m.filter.FilterWorkflows(m.workflows)
}

// handleControlPlaneEvent handles events from the ControlPlane subscription.
// It updates the cached WorkflowUIState for any workflow that sends events,
// regardless of whether that workflow is currently selected.
func (m Model) handleControlPlaneEvent(event controlplane.ControlPlaneEvent) (mode.Controller, tea.Cmd) {
	// Handle EventWorkflowFailed: proactively clean up state for failed workflows, unless
	// the user has to be told about uncommitted changes left in the worktree
	var notice tea.Cmd
	if event.Type == controlplane.EventWorkflowFailed && event.WorkflowID != "" {
		if payload, ok := event.Payload.(controlplane.WorkflowFailedPayload); ok && payload.UncommittedWorktree != "" {
			notice = m.noteUncommittedWorktree(event, payload.UncommittedWorktree)
		} else {
			delete(m.workflowUIState, event.WorkflowID)
		}
	}

	// Refresh workflow list on any lifecycle event
	if event.Type.IsLifecycleEvent() {
		return m, tea.Batch(
			m.loadWorkflows(),
			m.listenForEvents(),
			notice,
		)
	}

	// Update cached UI state for this workflow (even if not currently selected)
	if event.WorkflowID != "" {
		m.updateCachedUIState(event)

		// If coordinator panel is showing for this workflow, update it with new state
		if m.showCoordinatorPanel && m.coordinatorPanel != nil && m.coordinatorPanel.workflowID == event.WorkflowID {
			// updateCachedUIState already called getOrCreateUIState, so state exists
			uiState := m.getOrCreateUIState(event.WorkflowID)
			m.coordinatorPanel.SetWorkflow(event.WorkflowID, uiState)
		}
	}

	// For other events, just continue listening
	return m, m.listenForEvents()
}

// noteUncommittedWorktree tells the user that a failed workflow left uncommitted changes in
// its worktree: it returns a toast command, and because a toast is gone after seconds, it also
// sets the row's notification bell and adds the path to the coordinator conversation.
func (m *Model) noteUncommittedWorktree(event controlplane.ControlPlaneEvent, path string) tea.Cmd {
	uiState := m.getOrCreateUIState(event.WorkflowID)
	uiState.markProcessesStopped()
	uiState.HasNotification = true
	uiState.CoordinatorMessages = append(uiState.CoordinatorMessages, chatrender.Message{
		Role:      "system",
		Content:   "Workflow failed. Its worktree has uncommitted changes and was left in place: " + path,
		Timestamp: event.Timestamp,
	})
	uiState.LastUpdated = event.Timestamp // a zero time would make it the first to be evicted

	if m.showCoordinatorPanel && m.coordinatorPanel != nil && m.coordinatorPanel.workflowID == event.WorkflowID {
		m.coordinatorPanel.SetWorkflow(event.WorkflowID, uiState)
	}

	name := event.WorkflowName
	if name == "" {
		name = string(event.WorkflowID)
	}
	return func() tea.Msg {
		return mode.ShowToastMsg{
			Message: fmt.Sprintf("%s failed. Uncommitted changes left in %s", name, path),
			Style:   toaster.StyleWarn,
		}
	}
}

// handleStartWorkflowFailed handles errors when starting a workflow fails.
// It converts worktree-specific errors to user-friendly messages.
func (m Model) handleStartWorkflowFailed(msg StartWorkflowFailedMsg) (mode.Controller, tea.Cmd) {
	errMsg := msg.Err.Error()

	// Check for worktree-specific errors and provide user-friendly messages
	switch {
	case errors.Is(msg.Err, controlplane.ErrUncommittedChanges):
		errMsg = "Worktree has uncommitted changes. Commit or discard changes first."
	case errors.Is(msg.Err, domaingit.ErrBranchAlreadyCheckedOut):
		errMsg = "Branch is already checked out in another worktree."
	case errors.Is(msg.Err, domaingit.ErrPathAlreadyExists):
		errMsg = "Worktree path already exists. Try a different branch name."
	}

	// Return a toast message to show the error
	return m, func() tea.Msg {
		return mode.ShowToastMsg{
			Message: errMsg,
			Style:   toaster.StyleError,
		}
	}
}

// updateCachedUIState updates the cached WorkflowUIState based on the incoming event.
// This ensures state accumulates even when not viewing a workflow's detail panes.
func (m *Model) updateCachedUIState(event controlplane.ControlPlaneEvent) {
	// Get or create UI state for the event's workflow
	uiState := m.getOrCreateUIState(event.WorkflowID)

	// Update the appropriate fields based on event type
	switch event.Type {
	case controlplane.EventCoordinatorSpawned:
		// Coordinator started - set initial status to Ready
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			uiState.CoordinatorStatus = payload.Status
			uiState.CoordinatorQueueCount = payload.QueueCount
		}

	case controlplane.EventCoordinatorOutput:
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			// Handle Ready/Working state transitions
			switch payload.Type {
			case events.ProcessReady:
				uiState.CoordinatorStatus = events.ProcessStatusReady
			case events.ProcessWorking:
				uiState.CoordinatorStatus = events.ProcessStatusWorking
			case events.ProcessOutput:
				// Output events - append message to chat
				m.appendCoordinatorMessageToCache(uiState, payload)
			case events.ProcessTokenUsage:
				// Token usage events - update metrics only if token data is present.
				// Skip cost-only events (TokensUsed=0) to avoid wiping token display.
				if payload.Metrics != nil && payload.Metrics.TokensUsed > 0 {
					uiState.CoordinatorMetrics = payload.Metrics
				}
			case events.ProcessQueueChanged:
				// Queue changed events - update queue count
				uiState.CoordinatorQueueCount = payload.QueueCount
			default:
				// For other event types, use the Status field if present
				if payload.Status != "" {
					uiState.CoordinatorStatus = payload.Status
				}
				// Still append output if present
				if payload.Output != "" {
					m.appendCoordinatorMessageToCache(uiState, payload)
				}
			}
		}

	case controlplane.EventCoordinatorIncoming:
		// Message delivered to coordinator - use sender from event
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			if payload.Message != "" {
				ts := payload.Timestamp
				uiState.CoordinatorMessages = append(uiState.CoordinatorMessages, chatrender.Message{
					Role:      payload.Sender,
					Content:   payload.Message,
					Timestamp: ts,
				})
			}
		}

	case controlplane.EventObserverSpawned:
		// Observer started - set initial status to Ready
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			uiState.ObserverStatus = payload.Status
			uiState.ObserverQueueCount = payload.QueueCount
		}

	case controlplane.EventObserverOutput:
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			// Handle Ready/Working state transitions
			switch payload.Type {
			case events.ProcessReady:
				uiState.ObserverStatus = events.ProcessStatusReady
			case events.ProcessWorking:
				uiState.ObserverStatus = events.ProcessStatusWorking
			case events.ProcessOutput:
				// Output events - append message to chat
				m.appendObserverMessageToCache(uiState, payload)
			case events.ProcessTokenUsage:
				// Token usage events - update metrics only if token data is present.
				// Skip cost-only events (TokensUsed=0) to avoid wiping token display.
				if payload.Metrics != nil && payload.Metrics.TokensUsed > 0 {
					uiState.ObserverMetrics = payload.Metrics
				}
			case events.ProcessQueueChanged:
				// Queue changed events - update queue count
				uiState.ObserverQueueCount = payload.QueueCount
			default:
				// For other event types, use the Status field if present
				if payload.Status != "" {
					uiState.ObserverStatus = payload.Status
				}
				// Still append output if present
				if payload.Output != "" {
					m.appendObserverMessageToCache(uiState, payload)
				}
			}
		}

	case controlplane.EventWorkerOutput:
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			workerID := payload.ProcessID
			// Ensure worker exists in cache; late events for a retired worker are ignored
			if !m.addWorkerToCache(uiState, workerID) {
				break
			}
			// Update worker status based on event type
			switch payload.Type {
			case events.ProcessReady:
				uiState.WorkerStatus[workerID] = events.ProcessStatusReady
			case events.ProcessWorking:
				uiState.WorkerStatus[workerID] = events.ProcessStatusWorking
			case events.ProcessOutput:
				// Output events - append message to chat
				m.appendWorkerMessageToCache(uiState, payload)
			case events.ProcessTokenUsage:
				// Token usage events - update metrics only if token data is present.
				// Skip cost-only events (TokensUsed=0) to avoid wiping token display.
				if payload.Metrics != nil && payload.Metrics.TokensUsed > 0 {
					if uiState.WorkerMetrics == nil {
						uiState.WorkerMetrics = make(map[string]*metrics.TokenMetrics)
					}
					uiState.WorkerMetrics[workerID] = payload.Metrics
				}
			case events.ProcessQueueChanged:
				// Queue changed events - update queue count
				uiState.WorkerQueueCounts[workerID] = payload.QueueCount
			default:
				// For other event types, use the Status field if present
				if payload.Status != "" {
					uiState.WorkerStatus[workerID] = payload.Status
				}
				// Still append output if present
				if payload.Output != "" {
					m.appendWorkerMessageToCache(uiState, payload)
				}
			}
			// Update phase if present
			if payload.Phase != nil {
				uiState.WorkerPhases[workerID] = *payload.Phase
			}
		}

	case controlplane.EventWorkerSpawned:
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			m.addWorkerToCache(uiState, payload.ProcessID)
		}

	case controlplane.EventWorkerRetired:
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			m.removeWorkerFromCache(uiState, payload.ProcessID)
		}

	case controlplane.EventWorkerIncoming:
		// Message delivered to worker (from coordinator) - add as coordinator message
		if payload, ok := event.Payload.(events.ProcessEvent); ok {
			workerID := payload.ProcessID
			if payload.Message != "" {
				// Ensure worker exists in cache; late messages to a retired worker are ignored
				if !m.addWorkerToCache(uiState, workerID) {
					break
				}
				messages := uiState.WorkerMessages[workerID]
				messages = append(messages, chatrender.Message{
					Role:    "coordinator",
					Content: payload.Message,
				})
				uiState.WorkerMessages[workerID] = messages
			}
		}

	case controlplane.EventFabricPosted:
		// Filter to only store message.posted and reply.posted events.
		// These are the only event types with user-visible content (Thread.Content).
		// Other fabric events (subscribed, acked, channel.created) are control signals
		// without content and would clutter the message pane.
		if fabricEvent, ok := event.Payload.(fabric.Event); ok {
			if fabricEvent.Type == fabric.EventMessagePosted ||
				fabricEvent.Type == fabric.EventReplyPosted {
				uiState.FabricEvents = append(uiState.FabricEvents, fabricEvent)
				// FIFO eviction to bound memory usage in long-running sessions.
				// 500 events is chosen to provide sufficient history while limiting
				// memory growth to approximately 500KB per workflow (assuming ~1KB/event).
				if len(uiState.FabricEvents) > maxFabricEvents {
					uiState.FabricEvents = uiState.FabricEvents[1:]
				}
			}
		}

	case controlplane.EventUserNotification:
		// Set notification flag to highlight this workflow row
		uiState.HasNotification = true

	case controlplane.EventCommandLog:
		// Command log events for debug mode display
		if payload, ok := event.Payload.(processor.CommandLogEvent); ok {
			errorStr := ""
			if payload.Error != nil {
				errorStr = payload.Error.Error()
			}
			entry := CommandLogEntry{
				Timestamp:   payload.Timestamp,
				CommandType: payload.CommandType,
				CommandID:   payload.CommandID,
				Source:      payload.Source,
				Success:     payload.Success,
				Error:       errorStr,
				Duration:    payload.Duration,
				TraceID:     payload.TraceID,
			}
			uiState.CommandLogEntries = append(uiState.CommandLogEntries, entry)

			// Apply max entry bounds checking (FIFO eviction)
			if len(uiState.CommandLogEntries) > maxCommandLogEntries {
				uiState.CommandLogEntries = uiState.CommandLogEntries[1:]
			}
		}
	}

	// Update timestamp (handle nil Clock for tests)
	if m.services.Clock != nil {
		uiState.LastUpdated = m.services.Clock.Now()
	}
}

// appendCoordinatorMessageToCache appends a coordinator message to the cached UI state.
func (m *Model) appendCoordinatorMessageToCache(state *WorkflowUIState, payload events.ProcessEvent) {
	// Skip empty output (status change signals without actual content)
	if payload.Output == "" {
		return
	}

	isToolCall := strings.HasPrefix(payload.Output, "🔧")

	// Handle streaming deltas by appending to the last message if same role
	if payload.Delta && len(state.CoordinatorMessages) > 0 {
		lastIdx := len(state.CoordinatorMessages) - 1
		lastMsg := &state.CoordinatorMessages[lastIdx]
		if lastMsg.Role == "assistant" && !lastMsg.IsToolCall {
			lastMsg.Content += payload.Output
			return
		}
	}

	ts := payload.Timestamp
	state.CoordinatorMessages = append(state.CoordinatorMessages, chatrender.Message{
		Role:       "assistant",
		Content:    payload.Output,
		IsToolCall: isToolCall,
		Timestamp:  ts,
	})
}

// appendObserverMessageToCache appends an observer message to the cached UI state.
func (m *Model) appendObserverMessageToCache(state *WorkflowUIState, payload events.ProcessEvent) {
	// Skip empty output (status change signals without actual content)
	if payload.Output == "" {
		return
	}

	isToolCall := strings.HasPrefix(payload.Output, "🔧")

	// Handle streaming deltas by appending to the last message if same role
	if payload.Delta && len(state.ObserverMessages) > 0 {
		lastIdx := len(state.ObserverMessages) - 1
		lastMsg := &state.ObserverMessages[lastIdx]
		if lastMsg.Role == "assistant" && !lastMsg.IsToolCall {
			lastMsg.Content += payload.Output
			return
		}
	}

	ts := payload.Timestamp
	state.ObserverMessages = append(state.ObserverMessages, chatrender.Message{
		Role:       "assistant",
		Content:    payload.Output,
		IsToolCall: isToolCall,
		Timestamp:  ts,
	})
}

// appendWorkerMessageToCache appends a worker message to the cached UI state.
func (m *Model) appendWorkerMessageToCache(state *WorkflowUIState, payload events.ProcessEvent) {
	// Skip empty output (status change signals without actual content)
	if payload.Output == "" {
		return
	}

	workerID := payload.ProcessID
	isToolCall := strings.HasPrefix(payload.Output, "🔧")
	messages := state.WorkerMessages[workerID]

	// Handle streaming deltas by appending to the last message if same role
	if payload.Delta && len(messages) > 0 {
		lastIdx := len(messages) - 1
		lastMsg := messages[lastIdx]
		if lastMsg.Role == "assistant" && !lastMsg.IsToolCall {
			messages[lastIdx].Content += payload.Output
			state.WorkerMessages[workerID] = messages
			return
		}
	}

	ts := payload.Timestamp
	messages = append(messages, chatrender.Message{
		Role:       "assistant",
		Content:    payload.Output,
		IsToolCall: isToolCall,
		Timestamp:  ts,
	})
	state.WorkerMessages[workerID] = messages
}

// addWorkerToCache ensures a worker is in the cached UI state, adding it as Ready if it is
// new. It reports whether the worker is live: a retired worker is never added back (Retired
// is terminal and worker IDs are not reused), so callers must skip events for it.
func (m *Model) addWorkerToCache(state *WorkflowUIState, workerID string) bool {
	if state.WorkerStatus[workerID] == events.ProcessStatusRetired {
		return false
	}
	if !slices.Contains(state.WorkerIDs, workerID) {
		state.WorkerIDs = append(state.WorkerIDs, workerID)
		state.WorkerStatus[workerID] = events.ProcessStatusReady
	}
	return true
}

// removeWorkerFromCache marks a worker as retired in the cached UI state.
func (m *Model) removeWorkerFromCache(state *WorkflowUIState, workerID string) {
	state.WorkerStatus[workerID] = events.ProcessStatusRetired

	// Remove from worker IDs list
	newIDs := make([]string, 0, len(state.WorkerIDs))
	for _, id := range state.WorkerIDs {
		if id != workerID {
			newIDs = append(newIDs, id)
		}
	}
	state.WorkerIDs = newIDs
}

// === Action handlers ===

// startSelectedWorkflow starts the currently selected workflow.
func (m Model) startSelectedWorkflow() (mode.Controller, tea.Cmd) {
	wf := m.SelectedWorkflow()
	if wf == nil {
		return m, nil
	}
	// Check if workflow is locked by another process
	if wf.Snapshot().IsLocked {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "🔒 Workflow is owned by another Perles process",
				Style:   toaster.StyleWarn,
			}
		}
	}
	if wf.CurrentState() != controlplane.WorkflowPending {
		// Show warning toast for already running/paused workflows
		var msg string
		switch wf.CurrentState() {
		case controlplane.WorkflowRunning:
			msg = "Workflow is already running"
		case controlplane.WorkflowPaused:
			msg = "Workflow is paused. Press 's' again to resume."
		default:
			msg = "Cannot start workflow in current state"
		}
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: msg, Style: toaster.StyleWarn}
		}
	}

	return m, m.startWorkflow(wf.ID)
}

// resumeSelectedWorkflow resumes a paused workflow.
func (m Model) resumeSelectedWorkflow() (mode.Controller, tea.Cmd) {
	workflow := m.SelectedWorkflow()
	if workflow == nil {
		return m, nil
	}
	// Check if workflow is locked by another process
	if workflow.Snapshot().IsLocked {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "🔒 Workflow is owned by another Perles process",
				Style:   toaster.StyleWarn,
			}
		}
	}
	if workflow.CurrentState() != controlplane.WorkflowPaused {
		return m, nil // Can only resume paused workflows
	}

	return m, func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}
		_ = m.controlPlane.Resume(context.Background(), workflow.ID)
		// Workflow state change will be received via event subscription
		return nil
	}
}

// pauseSelectedWorkflow pauses the currently selected workflow.
func (m Model) pauseSelectedWorkflow() (mode.Controller, tea.Cmd) {
	workflow := m.SelectedWorkflow()
	if workflow == nil {
		return m, nil
	}
	// Check if workflow is locked by another process
	if workflow.Snapshot().IsLocked {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "🔒 Workflow is owned by another Perles process",
				Style:   toaster.StyleWarn,
			}
		}
	}
	if !workflow.IsRunning() {
		// Show warning toast for already paused/pending workflows
		var msg string
		switch workflow.CurrentState() {
		case controlplane.WorkflowPaused:
			msg = "Workflow is already paused"
		case controlplane.WorkflowPending:
			msg = "Workflow hasn't started yet. Press 's' to start."
		default:
			msg = "Cannot pause workflow in current state"
		}
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: msg, Style: toaster.StyleWarn}
		}
	}

	return m, func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}
		_ = m.controlPlane.Pause(context.Background(), workflow.ID)
		// Workflow state change will be received via event subscription
		return nil
	}
}

// archiveSelectedWorkflow shows the archive confirmation modal after validating the workflow.
// This is only available when session persistence is enabled.
func (m Model) archiveSelectedWorkflow() (mode.Controller, tea.Cmd) {
	// Check if session persistence is enabled
	if m.services.Flags == nil || !m.services.Flags.Enabled(flags.FlagSessionPersistence) {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "Archive requires session persistence feature flag",
				Style:   toaster.StyleWarn,
			}
		}
	}

	workflow := m.SelectedWorkflow()
	if workflow == nil {
		return m, nil
	}

	// Check if workflow is locked by another process
	if workflow.Snapshot().IsLocked {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "🔒 Workflow is owned by another Perles process",
				Style:   toaster.StyleWarn,
			}
		}
	}

	// Cannot archive running workflows
	if workflow.IsRunning() {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "Cannot archive running workflow. Pause or stop it first.",
				Style:   toaster.StyleWarn,
			}
		}
	}

	// Show confirmation modal
	name := workflow.Snapshot().Name
	m.archiveModalWfID = workflow.ID
	m.archiveModalWfName = name
	archiveModal := modal.New(modal.Config{
		Title:          "Archive Workflow",
		Message:        "Archive this workflow?\n\n\"" + name + "\"",
		ConfirmVariant: modal.ButtonDanger,
		ConfirmText:    "Archive",
	})
	archiveModal.SetSize(m.width, m.height)
	m.archiveModal = &archiveModal
	return m, nil
}

// openSessionInBrowser opens the session viewer in the default browser.
// URL format: http://localhost:<port>/?path=<url-encoded-session-path>
// Falls back to displaying the URL in a toast if browser launch fails.
func (m Model) openSessionInBrowser() (mode.Controller, tea.Cmd) {
	workflow := m.SelectedWorkflow()
	if workflow == nil {
		return m, nil
	}

	// Need the session path to open the viewer
	sessionDir := workflow.Snapshot().SessionDir
	if sessionDir == "" {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "No session directory available",
				Style:   toaster.StyleError,
			}
		}
	}

	// Build the session viewer URL with URL-encoded path
	encodedPath := url.QueryEscape(sessionDir)
	viewerURL := fmt.Sprintf("http://localhost:%d/?path=%s", m.apiPort, encodedPath)

	// Attempt to open the browser
	if err := frontend.OpenBrowser(viewerURL); err != nil {
		log.Warn(log.CatUI, "Could not open browser", "error", err)
		// Fallback: show the URL so user can copy/paste it
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: fmt.Sprintf("Open: %s", viewerURL),
				Style:   toaster.StyleInfo,
			}
		}
	}

	return m, func() tea.Msg {
		return mode.ShowToastMsg{
			Message: "Opening session in browser...",
			Style:   toaster.StyleInfo,
		}
	}
}

// renameSelectedWorkflow shows the rename modal after validating the workflow.
func (m Model) renameSelectedWorkflow() (mode.Controller, tea.Cmd) {
	workflow := m.SelectedWorkflow()
	if workflow == nil {
		return nil, nil
	}

	// Check if workflow is locked by another process
	if workflow.Snapshot().IsLocked {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "🔒 Workflow is owned by another Perles process",
				Style:   toaster.StyleWarn,
			}
		}
	}

	// Show rename modal
	m.renameModalWfID = workflow.ID
	renameModal := formmodal.New(formmodal.FormConfig{
		Title: "Rename Workflow",
		Fields: []formmodal.FieldConfig{
			{Key: "name", Label: "Name", Type: formmodal.FieldTypeText, InitialValue: workflow.Snapshot().Name},
		},
	}).SetSize(m.width, m.height)
	m.renameModal = &renameModal
	return m, renameModal.Init()
}

// doArchiveWorkflow performs the actual archive operation after user confirms.
func (m Model) doArchiveWorkflow() (mode.Controller, tea.Cmd) {
	workflowID := m.archiveModalWfID
	workflowName := m.archiveModalWfName

	// Clear modal state
	m.archiveModalWfID = ""
	m.archiveModalWfName = ""

	return m, func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}
		if err := m.controlPlane.Archive(context.Background(), workflowID); err != nil {
			return mode.ShowToastMsg{
				Message: "Failed to archive workflow: " + err.Error(),
				Style:   toaster.StyleError,
			}
		}
		// Reload workflows to reflect the change
		return workflowArchivedMsg{name: workflowName}
	}
}

// workflowArchivedMsg is sent when a workflow has been successfully archived.
type workflowArchivedMsg struct {
	name string
}

// issueSavedMsg signals completion of a consolidated issue save.
type issueSavedMsg struct {
	issueID string
	opts    task.UpdateOptions
	err     error
}

// commentAddedMsg signals completion of an add comment operation.
type commentAddedMsg struct {
	issueID    string
	issue      *task.Issue
	comments   []task.Comment
	err        error
	refreshErr error
}

// SelectedWorkflow returns the currently selected workflow, or nil if none.
// This uses the filtered workflow list when a filter is active.
func (m Model) SelectedWorkflow() *controlplane.WorkflowInstance {
	filtered := m.getFilteredWorkflows()
	if len(filtered) == 0 || m.selectedIndex >= len(filtered) {
		return nil
	}
	return filtered[m.selectedIndex]
}

// Workflows returns the current list of workflows.
func (m Model) Workflows() []*controlplane.WorkflowInstance {
	return m.workflows
}

// openNewWorkflowModal opens the new workflow creation modal.
func (m Model) openNewWorkflowModal() (mode.Controller, tea.Cmd) {
	// Create a GitExecutor if we have a factory and workDir
	var gitExec appgit.GitExecutor
	if m.gitExecutorFactory != nil && m.workDir != "" {
		gitExec = m.gitExecutorFactory(m.workDir)
	}
	m.newWorkflowModal = NewNewWorkflowModal(
		m.registryService,
		m.controlPlane,
		gitExec,
		m.workflowCreator,
		m.services.QueryExecutor, // BQL executor for epic search fields
		m.vimMode,
		m.workDir,
	).SetSize(m.width, m.height)
	return m, m.newWorkflowModal.Init()
}

// startWorkflow starts a workflow by ID.
func (m Model) startWorkflow(id controlplane.WorkflowID) tea.Cmd {
	return func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}
		err := m.controlPlane.Start(context.Background(), id)
		if err != nil {
			return StartWorkflowFailedMsg{WorkflowID: id, Err: err}
		}
		return nil
	}
}

// saveIssueCmd creates a command to save all changed fields via a single UpdateIssue call.
func (m Model) saveIssueCmd(issueID string, opts task.UpdateOptions) tea.Cmd {
	return func() tea.Msg {
		err := m.services.TaskExecutor.UpdateIssue(issueID, opts)
		return issueSavedMsg{issueID: issueID, opts: opts, err: err}
	}
}

// addCommentCmd adds a comment and reloads comments for UI updates.
func (m Model) addCommentCmd(issueID, author, text string) tea.Cmd {
	return func() tea.Msg {
		if err := m.services.TaskExecutor.AddComment(issueID, author, text); err != nil {
			return commentAddedMsg{issueID: issueID, err: err}
		}
		issue, err := m.services.TaskExecutor.ShowIssue(issueID)
		if err != nil {
			return commentAddedMsg{issueID: issueID, refreshErr: err}
		}
		comments, err := m.services.TaskExecutor.GetComments(issueID)
		if err != nil {
			return commentAddedMsg{issueID: issueID, issue: issue, refreshErr: err}
		}
		return commentAddedMsg{issueID: issueID, issue: issue, comments: comments}
	}
}

// handleIssueSaved processes the result of a consolidated issue save.
func (m Model) handleIssueSaved(msg issueSavedMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Save failed: " + msg.err.Error(), Style: toaster.StyleError}
		}
	}

	// Update the epic details panel to reflect saved changes
	if m.hasEpicDetail {
		if msg.opts.Priority != nil {
			m.epicDetails = m.epicDetails.UpdatePriority(*msg.opts.Priority)
		}
		if msg.opts.Status != nil {
			m.epicDetails = m.epicDetails.UpdateStatus(*msg.opts.Status)
		}
		if msg.opts.Labels != nil {
			m.epicDetails = m.epicDetails.UpdateLabels(*msg.opts.Labels)
		}
	}

	return m, loadEpicTree(m.lastLoadedEpicID, m.epicTreeDirection(), m.services.QueryExecutor)
}

// handleCommentAdded refreshes the selected epic issue after a successful comment creation.
func (m Model) handleCommentAdded(msg commentAddedMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Comment failed: " + msg.err.Error(), Style: toaster.StyleError}
		}
	}

	var refreshed task.Issue
	ok := false
	if msg.issue != nil {
		refreshed = *msg.issue
		ok = true
	} else if m.hasEpicDetail && m.epicDetails.IssueID() == msg.issueID {
		refreshed = m.epicDetails.Issue()
		ok = true
	} else if m.epicTree != nil && m.epicTree.SelectByIssueID(msg.issueID) {
		if node := m.epicTree.SelectedNode(); node != nil {
			refreshed = node.Issue
			ok = true
		}
	}

	if ok {
		if msg.refreshErr == nil {
			refreshed.Comments = msg.comments
			refreshed.CommentCount = len(msg.comments)
		} else if msg.issue == nil {
			refreshed.CommentCount++
		}
		m.replaceEpicIssue(refreshed)
	}

	if msg.refreshErr != nil && !ok {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{
				Message: "Comment added, but refresh failed: " + msg.refreshErr.Error(),
				Style:   toaster.StyleWarn,
			}
		}
	}

	return m, func() tea.Msg {
		return mode.ShowToastMsg{Message: "Comment added", Style: toaster.StyleSuccess}
	}
}

func (m *Model) replaceEpicIssue(issue task.Issue) {
	if m.epicTree != nil {
		selectedID := ""
		if node := m.epicTree.SelectedNode(); node != nil {
			selectedID = node.Issue.ID
		}
		if m.epicTree.SelectByIssueID(issue.ID) {
			if node := m.epicTree.SelectedNode(); node != nil {
				node.Issue = issue
			}
			if selectedID != "" && selectedID != issue.ID {
				m.epicTree.SelectByIssueID(selectedID)
			}
		}
	}

	if m.hasEpicDetail && m.epicDetails.IssueID() == issue.ID {
		m.epicDetails = m.epicDetails.ReplaceIssue(issue)
	}
}

// InNewWorkflowModal returns true if the new workflow modal is showing.
func (m Model) InNewWorkflowModal() bool {
	return m.newWorkflowModal != nil
}

// NewWorkflowModalRef returns the current new workflow modal, or nil if not showing.
func (m Model) NewWorkflowModalRef() *NewWorkflowModal {
	return m.newWorkflowModal
}

// === UI State Management ===

// loadSelectedWorkflowState loads cached state for the selected workflow.
// This is called when workflows are loaded to ensure the UI state cache is populated.
func (m *Model) loadSelectedWorkflowState() {
	workflow := m.SelectedWorkflow()
	if workflow == nil {
		return
	}

	// Load cached state
	_ = m.getOrCreateUIState(workflow.ID)
}

// handleWorkflowSelectionChange handles workflow selection changes during navigation.
// It updates the selected index, loads cached state for the new selection, and
// triggers epic tree loading if conditions are met.
// Returns a tea.Cmd for any async operations (e.g., debounced epic tree load).
// All workflow events are received via the global subscription and cached automatically.
func (m *Model) handleWorkflowSelectionChange(newIndex int) tea.Cmd {
	// Don't do anything if selection isn't actually changing
	if newIndex == m.selectedIndex {
		return nil
	}

	// Save state for the current workflow before switching
	if currentWf := m.SelectedWorkflow(); currentWf != nil {
		// Save epic tree state
		m.saveEpicTreeState(string(currentWf.ID))

		// Save scroll positions if coordinator panel is open
		if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			if uiState, exists := m.workflowUIState[currentWf.ID]; exists {
				m.coordinatorPanel.SaveScrollPositions(uiState)
			}
		}
	}

	// Update selection
	m.selectedIndex = newIndex

	// Close issue editor if open when switching workflows (prevents stale issue references)
	m.commentEditor = nil
	m.issueEditor = nil

	// Load cached state for the new selection
	m.loadSelectedWorkflowState()

	// Update coordinator panel if open
	if m.showCoordinatorPanel && m.coordinatorPanel != nil {
		wf := m.SelectedWorkflow()
		if wf != nil {
			// Use getOrCreateUIState to ensure we have valid state (loadSelectedWorkflowState already called above)
			uiState := m.getOrCreateUIState(wf.ID)
			m.coordinatorPanel.SetWorkflow(wf.ID, uiState)
		}
	}

	// Trigger epic tree load if conditions are met (has epicID, different epic)
	return m.triggerEpicTreeLoad()
}

// clearNotificationForWorkflow clears the notification flag for a workflow.
// Called when user interacts with a workflow row (Enter key or mouse click).
func (m *Model) clearNotificationForWorkflow(workflowID controlplane.WorkflowID) {
	if uiState, exists := m.workflowUIState[workflowID]; exists {
		uiState.HasNotification = false
	}
}

// getOrCreateUIState returns the cached UI state for a workflow, creating if needed.
func (m *Model) getOrCreateUIState(workflowID controlplane.WorkflowID) *WorkflowUIState {
	if state, exists := m.workflowUIState[workflowID]; exists {
		return state
	}
	state := NewWorkflowUIState()
	m.workflowUIState[workflowID] = state
	// Evict oldest entries if we exceed the cache limit
	m.evictOldestUIState()
	return state
}

// evictOldestUIState removes the oldest non-running, non-selected workflow from the cache
// when the cache exceeds maxCachedWorkflows.
func (m *Model) evictOldestUIState() {
	if len(m.workflowUIState) <= maxCachedWorkflows {
		return
	}

	selected := m.SelectedWorkflow()
	var oldestID controlplane.WorkflowID
	var oldestTime *WorkflowUIState

	for id, state := range m.workflowUIState {
		// Don't evict running workflows or currently selected
		if m.isWorkflowRunning(id) {
			continue
		}
		if selected != nil && selected.ID == id {
			continue
		}
		if oldestTime == nil || state.LastUpdated.Before(oldestTime.LastUpdated) {
			oldestID = id
			oldestTime = state
		}
	}

	if oldestID != "" {
		delete(m.workflowUIState, oldestID)
	}
}

// isWorkflowRunning returns true if the workflow with the given ID is currently running.
func (m *Model) isWorkflowRunning(id controlplane.WorkflowID) bool {
	for _, wf := range m.workflows {
		if wf.ID == id {
			return wf.IsRunning()
		}
	}
	return false
}

// === DB Change Handling ===

// HandleDBChanged processes database change notifications from the app.
// This is called by app.go when the centralized watcher detects changes.
// It triggers a tree refresh if an epic is loaded.
func (m Model) HandleDBChanged() (Model, tea.Cmd) {
	// Skip if no epic is loaded
	if m.lastLoadedEpicID == "" {
		return m, nil
	}

	// Trigger a tree refresh by loading the epic tree again
	return m, loadEpicTree(m.lastLoadedEpicID, m.epicTreeDirection(), m.services.QueryExecutor)
}

// === Focus Management ===

// cycleFocusForward cycles focus to the next zone and updates component focus states.
// Order: Table → EpicTree → EpicDetails → Coordinator → Table
func (m *Model) cycleFocusForward() {
	switch m.focus {
	case FocusTable:
		m.focus = FocusEpicView
		m.epicViewFocus = EpicFocusTree
	case FocusEpicView:
		if m.epicViewFocus == EpicFocusTree {
			// Tree → Details
			m.epicViewFocus = EpicFocusDetails
		} else {
			// Details → Coordinator (or Table if no coordinator)
			if m.showCoordinatorPanel && m.coordinatorPanel != nil {
				m.focus = FocusCoordinator
			} else {
				m.focus = FocusTable
			}
		}
	case FocusCoordinator:
		m.focus = FocusTable
	}
	m.updateComponentFocusStates()
}

// cycleFocusBackward cycles focus to the previous zone and updates component focus states.
// Order: Table ← EpicTree ← EpicDetails ← Coordinator ← Table
func (m *Model) cycleFocusBackward() {
	switch m.focus {
	case FocusTable:
		// Table → Coordinator (or Details if no coordinator)
		if m.showCoordinatorPanel && m.coordinatorPanel != nil {
			m.focus = FocusCoordinator
		} else {
			m.focus = FocusEpicView
			m.epicViewFocus = EpicFocusDetails
		}
	case FocusEpicView:
		if m.epicViewFocus == EpicFocusDetails {
			// Details → Tree
			m.epicViewFocus = EpicFocusTree
		} else {
			// Tree → Table
			m.focus = FocusTable
		}
	case FocusCoordinator:
		m.focus = FocusEpicView
		m.epicViewFocus = EpicFocusDetails
	}
	m.updateComponentFocusStates()
}

// updateComponentFocusStates updates the focus state of sub-components based on m.focus.
// This ensures the coordinator panel and table config cache reflect the current focus correctly.
func (m *Model) updateComponentFocusStates() {
	if m.coordinatorPanel != nil {
		if m.focus == FocusCoordinator {
			m.coordinatorPanel.Focus()
		} else {
			m.coordinatorPanel.Blur()
		}
	}

	// Update table config cache when focus changes (affects border styling)
	currentFocus := m.focus == FocusTable
	if m.lastTableFocus != currentFocus {
		m.tableConfigCache = m.createWorkflowTableConfig()
		m.lastTableFocus = currentFocus
	}
}
