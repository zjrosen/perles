package dashboard

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	zone "github.com/lrstanley/bubblezone"

	"github.com/zjrosen/perles/internal/keys"
	"github.com/zjrosen/perles/internal/mode"
	"github.com/zjrosen/perles/internal/mode/shared"
	"github.com/zjrosen/perles/internal/orchestration/controlplane"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/fabric"
	fabricdomain "github.com/zjrosen/perles/internal/orchestration/fabric/domain"
	"github.com/zjrosen/perles/internal/orchestration/message"
	"github.com/zjrosen/perles/internal/orchestration/metrics"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/ui/shared/chatrender"
	"github.com/zjrosen/perles/internal/ui/shared/editor"
	"github.com/zjrosen/perles/internal/ui/shared/mention"
	"github.com/zjrosen/perles/internal/ui/shared/overlay"
	"github.com/zjrosen/perles/internal/ui/shared/panes"
	"github.com/zjrosen/perles/internal/ui/shared/selection"
	"github.com/zjrosen/perles/internal/ui/shared/threadpicker"
	"github.com/zjrosen/perles/internal/ui/shared/toaster"
	"github.com/zjrosen/perles/internal/ui/shared/vimtextarea"
	"github.com/zjrosen/perles/internal/ui/styles"
)

// Tab indices for the coordinator panel.
// Dynamic worker tabs start at TabFirstWorker and increment by worker order.
const (
	TabCoordinator = 0 // Coordinator chat
	TabObserver    = 1 // Observer chat
	TabMessages    = 2 // Message log
	TabFirstWorker = 3 // First dynamic worker tab (if any)
)

// CoordinatorPanel manages the coordinator chat panel for a workflow.
type CoordinatorPanel struct {
	// Input for sending messages to coordinator
	input vimtextarea.Model

	// Clipboard for copy operations
	clipboard shared.Clipboard

	// Currently selected workflow ID
	workflowID controlplane.WorkflowID

	// Tab state
	activeTab int // Current tab index

	// Coordinator state (uses VirtualSelectablePane for virtual scrolling with selection)
	coordinatorPane     *selection.VirtualSelectablePane
	coordinatorMessages []chatrender.Message
	coordinatorStatus   events.ProcessStatus
	coordinatorQueue    int

	// Observer state (uses VirtualSelectablePane for virtual scrolling with selection)
	observerPane     *selection.VirtualSelectablePane
	observerMessages []chatrender.Message
	observerStatus   events.ProcessStatus
	observerQueue    int

	// Message log state (uses SelectablePane for viewport + selection - NOT migrated yet)
	messagePane  *selection.SelectablePane
	fabricEvents []fabric.Event // Synced from WorkflowUIState

	// Worker state (dynamic tabs)
	workerIDs      []string                                    // Active worker IDs in display order
	workerPanes    map[string]*selection.VirtualSelectablePane // VirtualSelectablePane per worker
	workerMessages map[string][]chatrender.Message             // Messages per worker
	workerStatus   map[string]events.ProcessStatus             // Status per worker
	workerPhases   map[string]events.ProcessPhase              // Phase per worker
	workerQueues   map[string]int                              // Queue count per worker

	// Token metrics for display
	coordinatorMetrics *metrics.TokenMetrics
	observerMetrics    *metrics.TokenMetrics
	workerMetrics      map[string]*metrics.TokenMetrics

	// Command log state (for debug mode)
	commandLogViewport viewport.Model
	commandLogEntries  []CommandLogEntry
	commandLogDirty    bool
	debugMode          bool // When true, show command log tab

	// Observer tab visibility
	observerEnabled bool // When true, show observer tab

	// Focus state
	focused bool

	// Dimensions
	width  int
	height int

	// Optional header actions for the two bordered panes rendered by the panel.
	contentHeaderAction panes.HeaderAction
	inputHeaderAction   panes.HeaderAction

	// Screen position for mouse coordinate mapping
	screenXOffset int // X offset from left edge of terminal
	screenYOffset int // Y offset from top (where viewports start, after tab bar)

	// Pending scroll position restoration (applied after first render)
	// These are set by restoreScrollPositions and cleared after being applied
	pendingCoordinatorScrollOffset *int            // nil = no pending restore
	pendingObserverScrollOffset    *int            // nil = no pending restore
	pendingWorkerScrollOffsets     map[string]*int // nil value = no pending restore for that worker

	// Channel state for fabric messaging
	// Users can cycle through channels with Tab and messages are sent to the selected channel
	activeChannel int      // Current channel index (0=general, 1=tasks, 2=planning)
	channelSlugs  []string // Channel slugs in order

	// @mention autocomplete state
	mentionModel mention.Model

	// Thread picker state for selecting existing threads in a channel
	threadPickerModel threadpicker.Model

	// Thread state for fabric channels (per-channel)
	// Maps channel slug to active thread ID. When set, messages are sent as replies.
	activeThreadIDs map[string]string
}

// coordinatorTitleColor is the base color for coordinator title text.
// Uses the shared CoordinatorColor from chatrender for consistency across all chat UIs.
var coordinatorTitleColor = chatrender.CoordinatorColor

// observerTitleColor is the base color for observer title text.
var observerTitleColor = chatrender.ObserverColor

// workerTitleColor is the base color for worker title text.
var workerTitleColor = chatrender.WorkerColor

// Message pane styles (matches orchestration mode)
var (
	messageTimestampStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#666666", Dark: "#696969"})

	coordinatorSenderStyle = lipgloss.NewStyle().
				Foreground(chatrender.CoordinatorColor).
				Bold(true)

	observerSenderStyle = lipgloss.NewStyle().
				Foreground(chatrender.ObserverColor).
				Bold(true)

	workerSenderStyle = lipgloss.NewStyle().
				Foreground(chatrender.WorkerColor).
				Bold(true)

	userSenderStyle = lipgloss.NewStyle().
			Foreground(chatrender.UserColor).
			Bold(true)
)

// Command log pane styles (matches orchestration mode command_pane.go)
var (
	commandTimestampStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#666666", Dark: "#696969"})

	commandSourceStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#8888FF", Dark: "#9999FF"})

	commandTypeStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#CCCCCC", Dark: "#AAAAAA"})

	commandSuccessStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#43BF6D", Dark: "#43BF6D"})

	commandFailStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#FF6B6B", Dark: "#FF8787"})

	commandDurationStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#888888", Dark: "#777777"})

	commandIDStyle = lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#555555", Dark: "#666666"})

	commandTraceIDStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#777777", Dark: "#555555"})
)

// NewCoordinatorPanel creates a new coordinator panel.
// The panel starts unfocused - use Focus() to give it input focus.
// If debugMode is true, the command log tab is shown.
// If vimMode is true, vim keybindings are enabled in the input.
// If observerEnabled is true, the observer tab is shown.
// Clipboard is used for copy operations during text selection.
func NewCoordinatorPanel(debugMode, vimMode, observerEnabled bool, clipboard shared.Clipboard) *CoordinatorPanel {
	input := vimtextarea.New(vimtextarea.Config{
		VimEnabled:  vimMode,
		DefaultMode: vimtextarea.ModeInsert,
		Placeholder: "Message coordinator...",
		CharLimit:   0,
		MaxHeight:   4,
	})
	// Don't focus input by default - panel starts unfocused
	input.Blur()

	// Build channel slugs based on observer state
	channelSlugs := []string{"dm", fabricdomain.SlugGeneral, fabricdomain.SlugTasks, fabricdomain.SlugPlanning}
	if observerEnabled {
		channelSlugs = append(channelSlugs, fabricdomain.SlugObserver)
	}

	panel := &CoordinatorPanel{
		input:                      input,
		clipboard:                  clipboard,
		activeTab:                  TabCoordinator,
		coordinatorMessages:        make([]chatrender.Message, 0),
		observerMessages:           make([]chatrender.Message, 0),
		fabricEvents:               make([]fabric.Event, 0),
		workerIDs:                  make([]string, 0),
		workerPanes:                make(map[string]*selection.VirtualSelectablePane),
		workerMessages:             make(map[string][]chatrender.Message),
		workerStatus:               make(map[string]events.ProcessStatus),
		workerPhases:               make(map[string]events.ProcessPhase),
		workerQueues:               make(map[string]int),
		workerMetrics:              make(map[string]*metrics.TokenMetrics),
		commandLogViewport:         viewport.New(0, 0),
		commandLogEntries:          make([]CommandLogEntry, 0),
		commandLogDirty:            true,
		debugMode:                  debugMode,
		observerEnabled:            observerEnabled,
		focused:                    false,
		pendingWorkerScrollOffsets: make(map[string]*int),
		// Channel state: default to DM (direct message to coordinator), then fabric channels
		// Index 0 = DM, Index 1+ = fabric channels (+ observer if enabled)
		activeChannel: 0,
		channelSlugs:  channelSlugs,
		// @mention autocomplete
		mentionModel: mention.New(),
		// Thread picker for selecting existing threads
		threadPickerModel: threadpicker.New(),
		// Thread state (per-channel)
		activeThreadIDs: make(map[string]string),
	}

	// Initialize VirtualSelectablePane for coordinator
	panel.coordinatorPane = selection.NewVirtualSelectablePane(clipboard, panel.makeToastFunc())
	// Initialize VirtualSelectablePane for observer
	panel.observerPane = selection.NewVirtualSelectablePane(clipboard, panel.makeToastFunc())
	// Keep messagePane as SelectablePane for now (Messages tab not migrated in this phase)
	panel.messagePane = selection.NewPane(selection.PaneConfig{
		Clipboard: clipboard,
		MakeToast: panel.makeToastFunc(),
	})

	// Initialize mentionable processes (coordinator always available)
	panel.updateMentionProcesses()

	return panel
}

// makeToastFunc returns a toast factory function for SelectablePane.
func (p *CoordinatorPanel) makeToastFunc() selection.ToastFunc {
	return func(message string, isError bool) tea.Cmd {
		style := toaster.StyleSuccess
		if isError {
			style = toaster.StyleError
		}
		return func() tea.Msg {
			return mode.ShowToastMsg{Message: message, Style: style}
		}
	}
}

// SetSize updates the panel dimensions.
func (p *CoordinatorPanel) SetSize(width, height int) {
	p.width = width
	p.height = height
	// Update input size for proper soft-wrap calculation and scrolling
	// Width: panel width - 4 (2 for borders, 2 for padding)
	// Height: 4 lines (allows input to grow/scroll properly)
	p.input.SetSize(max(width-4, 1), 4)
}

// SetHeaderActions updates the maximize/restore controls for the panel panes.
func (p *CoordinatorPanel) SetHeaderActions(contentAction, inputAction panes.HeaderAction) {
	p.contentHeaderAction = contentAction
	p.inputHeaderAction = inputAction
}

// SetScreenXOffset sets the panel's X position on screen for mouse coordinate mapping.
func (p *CoordinatorPanel) SetScreenXOffset(offset int) {
	p.screenXOffset = offset
	// VirtualSelectablePane uses SetScreenPosition for coordinate mapping
	p.coordinatorPane.SetScreenPosition(offset, p.screenYOffset)
	p.observerPane.SetScreenPosition(offset, p.screenYOffset)
	// SelectablePane still uses separate methods
	p.messagePane.SetScreenXOffset(offset)
	for _, pane := range p.workerPanes {
		pane.SetScreenPosition(offset, p.screenYOffset)
	}
}

// SetScreenYOffset sets the panel's Y position on screen for mouse coordinate mapping.
func (p *CoordinatorPanel) SetScreenYOffset(offset int) {
	viewportY := offset
	p.screenYOffset = viewportY
	// VirtualSelectablePane uses SetScreenPosition for coordinate mapping
	p.coordinatorPane.SetScreenPosition(p.screenXOffset, viewportY)
	p.observerPane.SetScreenPosition(p.screenXOffset, viewportY)
	// SelectablePane still uses separate methods
	p.messagePane.SetScreenYOffset(viewportY)
	for _, pane := range p.workerPanes {
		pane.SetScreenPosition(p.screenXOffset, viewportY)
	}
}

// SetWorkflow updates the panel to show data for the given workflow.
// Syncs all state from WorkflowUIState including coordinator, messages, and workers.
func (p *CoordinatorPanel) SetWorkflow(workflowID controlplane.WorkflowID, state *WorkflowUIState) {
	workflowChanged := p.workflowID != workflowID
	p.workflowID = workflowID

	if state == nil {
		// Clear state for nil workflow
		p.coordinatorMessages = make([]chatrender.Message, 0)
		p.coordinatorStatus = events.ProcessStatusPending
		p.coordinatorQueue = 0
		p.coordinatorMetrics = nil
		p.observerMessages = make([]chatrender.Message, 0)
		p.observerStatus = events.ProcessStatusPending
		p.observerQueue = 0
		p.observerMetrics = nil
		p.fabricEvents = make([]fabric.Event, 0)
		p.workerIDs = make([]string, 0)
		clear(p.workerMetrics)
		return
	}

	// Sync coordinator state
	if workflowChanged || len(state.CoordinatorMessages) != len(p.coordinatorMessages) {
		p.coordinatorMessages = state.CoordinatorMessages
	}
	p.coordinatorStatus = state.CoordinatorStatus
	p.coordinatorQueue = state.CoordinatorQueueCount
	p.coordinatorMetrics = state.CoordinatorMetrics

	// Sync observer state
	if workflowChanged || len(state.ObserverMessages) != len(p.observerMessages) {
		p.observerMessages = state.ObserverMessages
	}
	p.observerStatus = state.ObserverStatus
	p.observerQueue = state.ObserverQueueCount
	p.observerMetrics = state.ObserverMetrics

	// Sync fabric events for message log
	if workflowChanged || len(state.FabricEvents) != len(p.fabricEvents) {
		p.fabricEvents = state.FabricEvents
	}

	// Sync worker state
	if workflowChanged || len(state.WorkerIDs) != len(p.workerIDs) {
		p.workerIDs = state.WorkerIDs
		// Initialize VirtualSelectablePanes for new workers
		for _, wid := range p.workerIDs {
			if _, exists := p.workerPanes[wid]; !exists {
				p.workerPanes[wid] = selection.NewVirtualSelectablePane(p.clipboard, p.makeToastFunc())
				p.workerPanes[wid].SetScreenPosition(p.screenXOffset, p.screenYOffset)
			}
		}
		// Update mentionable processes list
		p.updateMentionProcesses()
	}

	// Sync per-worker data
	for _, wid := range p.workerIDs {
		// Sync messages
		stateMessages := state.WorkerMessages[wid]
		if len(stateMessages) != len(p.workerMessages[wid]) {
			p.workerMessages[wid] = stateMessages
		}
		// Sync status and phase
		p.workerStatus[wid] = state.WorkerStatus[wid]
		p.workerPhases[wid] = state.WorkerPhases[wid]
		p.workerQueues[wid] = state.WorkerQueueCounts[wid]
	}

	// Sync worker metrics (clear first to avoid stale entries from previous workflow)
	clear(p.workerMetrics)
	if state.WorkerMetrics != nil {
		maps.Copy(p.workerMetrics, state.WorkerMetrics)
	}

	// Sync command log state (only relevant in debug mode)
	if p.debugMode {
		if workflowChanged || len(state.CommandLogEntries) != len(p.commandLogEntries) {
			p.commandLogEntries = state.CommandLogEntries
			p.commandLogDirty = true
		}
	}

	// If the active tab is a worker tab that no longer exists, reset to coordinator
	firstWorker := p.firstWorkerTabIndex()
	if p.activeTab >= firstWorker {
		workerIdx := p.activeTab - firstWorker
		if workerIdx >= len(p.workerIDs) {
			p.activeTab = TabCoordinator
		}
	}

	// Restore scroll positions for the new workflow (only when workflow changes)
	if workflowChanged && state != nil {
		p.restoreScrollPositions(state)
	}
}

// SaveScrollPositions saves the current scroll positions to the given WorkflowUIState.
// This should be called before switching to a different workflow to preserve scroll state.
func (p *CoordinatorPanel) SaveScrollPositions(state *WorkflowUIState) {
	if state == nil {
		return
	}

	// Save coordinator scroll offset
	state.CoordinatorScrollOffset = p.coordinatorPane.ScrollOffset()

	// Save observer scroll offset
	state.ObserverScrollOffset = p.observerPane.ScrollOffset()

	// Save worker scroll offsets
	if state.WorkerScrollOffsets == nil {
		state.WorkerScrollOffsets = make(map[string]int)
	}
	for workerID, pane := range p.workerPanes {
		state.WorkerScrollOffsets[workerID] = pane.ScrollOffset()
	}
}

// restoreScrollPositions restores scroll positions from the given WorkflowUIState.
// If this is the first time viewing a workflow (CoordinatorScrollOffset == 0 and no content),
// the scroll positions default to bottom, which is handled by VirtualSelectablePane's auto-scroll.
//
// IMPORTANT: This method sets "pending" scroll positions that are applied AFTER the next
// render (after SetMessages is called). This is necessary because SetMessages has its own
// auto-scroll logic that would override any scroll offset set before content is loaded.
func (p *CoordinatorPanel) restoreScrollPositions(state *WorkflowUIState) {
	if state == nil {
		return
	}

	// Check if this is a first-time view (never had scroll positions saved)
	// A workflow that has been viewed before will have either:
	// 1. Non-zero CoordinatorScrollOffset, OR
	// 2. Zero offset but content exists (user was at top)
	// First-time workflows: CoordinatorScrollOffset == 0 with no saved worker offsets
	isFirstTimeView := state.CoordinatorScrollOffset == 0 && len(state.WorkerScrollOffsets) == 0

	if isFirstTimeView {
		// First-time workflow view: scroll to bottom
		// VirtualSelectablePane defaults to bottom for new content via wasAtBottom,
		// so we don't need to set any pending offsets - let the default behavior work.
		p.pendingCoordinatorScrollOffset = nil
		p.pendingObserverScrollOffset = nil
		// Clear any pending worker offsets
		clear(p.pendingWorkerScrollOffsets)
	} else {
		// Returning to a previously viewed workflow: set pending scroll positions
		// These will be applied after the content is set in renderCoordinatorContent/renderWorkerContent
		offset := state.CoordinatorScrollOffset
		p.pendingCoordinatorScrollOffset = &offset

		// Set pending observer scroll offset
		obsOffset := state.ObserverScrollOffset
		p.pendingObserverScrollOffset = &obsOffset

		// Set pending worker scroll offsets
		if state.WorkerScrollOffsets != nil {
			for workerID, workerOffset := range state.WorkerScrollOffsets {
				wo := workerOffset // capture loop variable
				p.pendingWorkerScrollOffsets[workerID] = &wo
			}
		}
	}
}

// tabCount returns the total number of tabs (coordinator + [observer] + messages + [cmdlog] + workers).
// The observer tab is only included when observerEnabled is true.
func (p *CoordinatorPanel) tabCount() int {
	return p.firstWorkerTabIndex() + len(p.workerIDs)
}

// firstWorkerTabIndex returns the tab index where worker tabs start.
// This accounts for the optional observer tab and the optional command log tab in debug mode.
func (p *CoordinatorPanel) firstWorkerTabIndex() int {
	// Base index: Coordinator(0) + Messages(1 or 2 depending on observer)
	baseIndex := 2 // Coordinator + Messages
	if p.observerEnabled {
		baseIndex = 3 // Coordinator + Observer + Messages
	}
	if p.debugMode {
		baseIndex++ // Add CommandLog tab
	}
	return baseIndex
}

// messagesTabIndex returns the tab index for the Messages tab.
// This accounts for the optional observer tab.
func (p *CoordinatorPanel) messagesTabIndex() int {
	if p.observerEnabled {
		return TabMessages // 2 when observer enabled
	}
	return 1 // 1 when observer disabled (Coordinator(0), Messages(1))
}

// commandLogTabIndex returns the tab index for the CommandLog tab (debug mode only).
// This accounts for the optional observer tab.
func (p *CoordinatorPanel) commandLogTabIndex() int {
	return p.messagesTabIndex() + 1
}

// isObserverTab returns true if the given tab index is the Observer tab.
// Returns false if observer is disabled (no observer tab exists).
func (p *CoordinatorPanel) isObserverTab(tabIndex int) bool {
	return p.observerEnabled && tabIndex == TabObserver
}

// NextTab switches to the next tab.
func (p *CoordinatorPanel) NextTab() {
	p.activeTab = (p.activeTab + 1) % p.tabCount()
}

// PrevTab switches to the previous tab.
func (p *CoordinatorPanel) PrevTab() {
	count := p.tabCount()
	p.activeTab = (p.activeTab - 1 + count) % count
}

// ActiveTab returns the current active tab index.
func (p *CoordinatorPanel) ActiveTab() int {
	return p.activeTab
}

// ActiveChannel returns the current channel slug.
// Returns "dm" for direct message mode, or a fabric channel slug.
func (p *CoordinatorPanel) ActiveChannel() string {
	if p.activeChannel >= 0 && p.activeChannel < len(p.channelSlugs) {
		return p.channelSlugs[p.activeChannel]
	}
	return "dm" // Default to direct message
}

// IsDMMode returns true if the current channel is direct message mode.
func (p *CoordinatorPanel) IsDMMode() bool {
	return p.ActiveChannel() == "dm"
}

// CycleChannel cycles to the next channel (dm -> general -> tasks -> planning -> dm).
// Also syncs the active tab: DM -> Coord tab, fabric channels -> Msgs tab.
func (p *CoordinatorPanel) CycleChannel() {
	p.activeChannel = (p.activeChannel + 1) % len(p.channelSlugs)
	p.updatePlaceholder()

	// Sync tab to channel context
	if p.IsDMMode() {
		p.activeTab = TabCoordinator
	} else {
		p.activeTab = p.messagesTabIndex()
	}
}

// updatePlaceholder updates the input placeholder based on active channel.
func (p *CoordinatorPanel) updatePlaceholder() {
	channel := p.ActiveChannel()
	switch channel {
	case "dm":
		p.input.SetPlaceholder("Message coordinator...")
	case fabricdomain.SlugObserver:
		p.input.SetPlaceholder("Message observer...")
	default:
		p.input.SetPlaceholder("Message #" + channel + "...")
	}
}

// ActiveThreadID returns the active thread ID for the current channel.
// Returns empty string if no thread is active (messages will create new threads).
func (p *CoordinatorPanel) ActiveThreadID() string {
	channel := p.ActiveChannel()
	if channel == "dm" {
		return "" // DM mode has no threads
	}
	return p.activeThreadIDs[channel]
}

// SetActiveThread sets the active thread ID for the current channel.
func (p *CoordinatorPanel) SetActiveThread(threadID string) {
	channel := p.ActiveChannel()
	if channel == "dm" {
		return // DM mode has no threads
	}
	p.activeThreadIDs[channel] = threadID
}

// ClearActiveThread clears the active thread for the current channel.
func (p *CoordinatorPanel) ClearActiveThread() {
	channel := p.ActiveChannel()
	delete(p.activeThreadIDs, channel)
}

// formatThreadIndicator returns a short thread indicator for display.
// Returns empty string if no thread is active or in DM mode.
func (p *CoordinatorPanel) formatThreadIndicator() string {
	threadID := p.ActiveThreadID()
	if threadID == "" {
		return ""
	}
	// Show short hash (first 6 chars) with reply icon
	shortID := threadID
	if len(shortID) > 6 {
		shortID = shortID[:6]
	}
	return "↩ " + shortID
}

// ActivateThreadPicker activates the thread picker with the given threads.
// Called by Model when ThreadsLoadedMsg is received.
func (p *CoordinatorPanel) ActivateThreadPicker(threads []fabricdomain.Thread) {
	p.threadPickerModel = p.threadPickerModel.Activate(threads)
}

// IsThreadPickerActive returns true if the thread picker is currently showing.
func (p *CoordinatorPanel) IsThreadPickerActive() bool {
	return p.threadPickerModel.IsActive()
}

// updateMentionProcesses updates the list of mentionable processes.
func (p *CoordinatorPanel) updateMentionProcesses() {
	processes := make([]mention.Process, 0, 3+len(p.workerIDs))
	// @here broadcasts to all fabric participants
	processes = append(processes, mention.Process{ID: "here", Role: "Broadcast"})
	// Always include coordinator
	processes = append(processes, mention.Process{ID: repository.CoordinatorID, Role: "Coordinator"})
	// Include observer if enabled
	if p.observerEnabled {
		processes = append(processes, mention.Process{ID: repository.ObserverID, Role: "Observer"})
	}
	// Add all workers
	for _, wid := range p.workerIDs {
		processes = append(processes, mention.Process{ID: wid, Role: "Worker"})
	}
	p.mentionModel = p.mentionModel.SetProcesses(processes)
}

// Update handles messages for the coordinator panel.
func (p *CoordinatorPanel) Update(msg tea.Msg) (*CoordinatorPanel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		// Handle tab navigation keys (always, regardless of focus)
		switch {
		case key.Matches(msg, keys.Dashboard.PrevTab):
			p.PrevTab()
			return p, nil
		case key.Matches(msg, keys.Dashboard.NextTab):
			p.NextTab()
			return p, nil
		}

		// Handle input when focused
		if p.focused {
			// If thread picker is active, handle its keys first
			if p.threadPickerModel.IsActive() {
				model, consumed, selected := p.threadPickerModel.HandleKey(msg)
				p.threadPickerModel = model
				if selected != nil {
					// Set the selected thread as active for this channel
					channel := p.ActiveChannel()
					if channel != "dm" {
						p.activeThreadIDs[channel] = selected.ID
					}
					return p, nil
				}
				if consumed {
					return p, nil
				}
			}

			// If @mention autocomplete is active, handle its keys first
			if p.mentionModel.IsActive() {
				model, consumed, selected := p.mentionModel.HandleKey(msg)
				p.mentionModel = model
				if selected != nil {
					// Insert the selected mention into the input
					p.completeMention(selected.ID)
					return p, nil
				}
				if consumed {
					return p, nil
				}
			}

			// Handle Ctrl+t for thread picker (toggle - only for fabric channels, not DM)
			if key.Matches(msg, keys.Dashboard.ThreadPicker) && !p.mentionModel.IsActive() {
				// If picker is already open, close it
				if p.threadPickerModel.IsActive() {
					p.threadPickerModel = p.threadPickerModel.Deactivate()
					return p, nil
				}
				channel := p.ActiveChannel()
				if channel == "dm" {
					// Show hint that thread picker is only for fabric channels
					return p, func() tea.Msg {
						return mode.ShowToastMsg{
							Message: "Thread picker: switch to a channel first (Tab)",
							Style:   toaster.StyleInfo,
						}
					}
				}
				// Request thread loading from parent (Model handles the async load)
				return p, func() tea.Msg {
					return LoadThreadsMsg{
						WorkflowID: p.workflowID,
						Channel:    channel,
					}
				}
			}

			// Handle Tab for channel cycling (only when not in autocomplete)
			if key.Matches(msg, keys.Dashboard.CycleChannel) && !p.mentionModel.IsActive() && !p.threadPickerModel.IsActive() {
				p.CycleChannel()
				return p, nil
			}

			// Handle Esc to clear active thread (when in insert mode with empty input)
			// If input has content, Esc is handled by vimtextarea to switch to normal mode
			if key.Matches(msg, keys.Dashboard.ClearThread) && p.ActiveThreadID() != "" && p.input.Value() == "" {
				p.ClearActiveThread()
				return p, nil
			}

			// Forward all other keys to vimtextarea
			var cmd tea.Cmd
			prevContent := p.input.Value()
			p.input, cmd = p.input.Update(msg)
			newContent := p.input.Value()

			// Check for @mention triggers
			p.checkMentionTrigger(prevContent, newContent)

			return p, cmd
		}

	case tea.MouseMsg:
		// Handle text selection and scrolling for the active tab
		switch {
		case p.activeTab == TabCoordinator:
			if cmd := p.coordinatorPane.HandleMouse(msg); cmd != nil {
				return p, cmd
			}
		case p.isObserverTab(p.activeTab):
			if cmd := p.observerPane.HandleMouse(msg); cmd != nil {
				return p, cmd
			}
		case p.activeTab == p.messagesTabIndex():
			if cmd := p.messagePane.HandleMouse(msg); cmd != nil {
				return p, cmd
			}
		default:
			// Worker tab or command log tab
			firstWorker := p.firstWorkerTabIndex()
			workerIdx := p.activeTab - firstWorker
			if workerIdx >= 0 && workerIdx < len(p.workerIDs) {
				workerID := p.workerIDs[workerIdx]
				if pane, exists := p.workerPanes[workerID]; exists {
					if cmd := pane.HandleMouse(msg); cmd != nil {
						return p, cmd
					}
				}
			}
		}

	case vimtextarea.SubmitMsg:
		// Handle submit from input - parent will send the message
		content := strings.TrimSpace(msg.Content)
		if content != "" {
			p.input.Reset()
			p.mentionModel = p.mentionModel.Deactivate() // Clear any active autocomplete
			channel := p.ActiveChannel()
			threadID := p.ActiveThreadID() // Get active thread for reply
			return p, func() tea.Msg {
				return CoordinatorPanelSubmitMsg{
					WorkflowID: p.workflowID,
					Content:    content,
					Channel:    channel,
					ThreadID:   threadID,
				}
			}
		}

	case editor.FinishedMsg:
		// Forward to input - editor results come async after TUI resumes
		var cmd tea.Cmd
		p.input, cmd = p.input.Update(msg)
		return p, cmd

	case editor.ExecMsg:
		// Forward to input - this triggers tea.ExecProcess for $EDITOR
		var cmd tea.Cmd
		p.input, cmd = p.input.Update(msg)
		return p, cmd
	}

	return p, nil
}

// checkMentionTrigger checks if the user typed @ and activates autocomplete.
func (p *CoordinatorPanel) checkMentionTrigger(prevContent, newContent string) {
	// Find if @ was just typed
	if len(newContent) > len(prevContent) {
		// Check if a new @ was added
		atPos := strings.LastIndex(newContent, "@")
		if atPos >= 0 {
			// Check if this is a new @ (not present at same position in prev)
			if atPos >= len(prevContent) || prevContent[atPos] != '@' {
				// Activate autocomplete at this position
				p.mentionModel = p.mentionModel.Activate(atPos)
				return
			}
		}
	}

	// If autocomplete is active, update the query based on current content
	if p.mentionModel.IsActive() {
		// Find the @ and extract the query
		atPos := strings.LastIndex(newContent, "@")
		if atPos < 0 {
			// @ was deleted, deactivate
			p.mentionModel = p.mentionModel.Deactivate()
			return
		}

		// Extract query after @
		query := ""
		if atPos < len(newContent)-1 {
			query = newContent[atPos+1:]
		}

		// Check for space in query - if present, close autocomplete
		if strings.Contains(query, " ") {
			p.mentionModel = p.mentionModel.Deactivate()
			return
		}

		// Update the query
		var hasMatches bool
		p.mentionModel, hasMatches = p.mentionModel.UpdateQuery(query)
		if !hasMatches {
			p.mentionModel = p.mentionModel.Deactivate()
		}
	}
}

// completeMention replaces the partial @mention with the selected process ID.
func (p *CoordinatorPanel) completeMention(processID string) {
	content := p.input.Value()
	before, _, found := strings.CutLast(content, "@")
	if !found {
		return
	}

	// Replace @partial with @processID
	newContent := before + "@" + processID + " "
	p.input.SetValue(newContent)
	p.input.CursorToEnd()
}

// View renders the coordinator panel with tabs.
func (p *CoordinatorPanel) View() string {
	if p.width == 0 || p.height == 0 {
		return ""
	}

	// Calculate input height (6 lines: 3 content lines + 2 borders + 1 padding)
	inputHeight := 6
	contentHeight := p.height - inputHeight

	tabbedPane := p.renderContentPane(p.width, contentHeight)

	// Render input pane with zone mark for click detection
	inputView := zone.Mark(zoneChatInput, p.renderInputPane(p.width, inputHeight))

	// Build base view
	baseView := lipgloss.JoinVertical(lipgloss.Left, tabbedPane, inputView)

	// If thread picker is active, overlay it above the input (left-aligned)
	if p.threadPickerModel.IsActive() {
		pickerView := p.threadPickerModel.View(p.width - 4)
		if pickerView != "" {
			// Position picker just above the input area, left-aligned with 1 char padding
			return overlay.Place(overlay.Config{
				Width:    p.width,
				Height:   p.height,
				Position: overlay.BottomLeft,
				PadX:     1, // Align with input text (1 char from border)
				PadY:     inputHeight,
			}, pickerView, baseView)
		}
	}

	// If mention autocomplete is active, overlay it above the input (left-aligned)
	if p.mentionModel.IsActive() {
		autocompleteView := p.mentionModel.View(p.width - 4)
		if autocompleteView != "" {
			// Position autocomplete just above the input area, left-aligned with 1 char padding
			return overlay.Place(overlay.Config{
				Width:    p.width,
				Height:   p.height,
				Position: overlay.BottomLeft,
				PadX:     1, // Align with input text (1 char from border)
				PadY:     inputHeight,
			}, autocompleteView, baseView)
		}
	}

	return baseView
}

func (p *CoordinatorPanel) renderContentPane(width, height int) string {
	tabs := p.buildTabs(height)
	borderColor := p.getActiveBorderColor()
	bottomLeft := p.getActiveBottomIndicators()

	return panes.BorderedPane(panes.BorderConfig{
		Width:        width,
		Height:       height,
		Tabs:         tabs,
		ActiveTab:    p.activeTab,
		HeaderAction: p.contentHeaderAction,
		BorderColor:  borderColor,
		BottomLeft:   bottomLeft,
		BottomRight:  p.getActiveMetricsDisplay(),
	})
}

// buildTabs constructs the tab slice for the panel.
// Tab labels have colored status indicators but muted text for inactive tabs.
func (p *CoordinatorPanel) buildTabs(contentHeight int) []panes.Tab {
	tabs := make([]panes.Tab, 0, p.tabCount())

	// Muted style for inactive tab text
	mutedStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)

	// Tab 0: Coordinator with status indicator
	coordIndicator, coordIndicatorStyle := chatrender.StatusIndicator(p.coordinatorStatus)
	coordLabel := p.formatTabLabel(coordIndicator, coordIndicatorStyle, "Coord", p.activeTab == TabCoordinator, mutedStyle)
	tabs = append(tabs, panes.Tab{
		Label:   coordLabel,
		Content: p.renderCoordinatorContent(contentHeight),
		Color:   coordinatorTitleColor,
		ZoneID:  makeTabZoneID(TabCoordinator),
	})

	// Tab 1 (conditional): Observer with status indicator - only when observerEnabled
	if p.observerEnabled {
		obsIndicator, obsIndicatorStyle := chatrender.StatusIndicator(p.observerStatus)
		obsLabel := p.formatTabLabel(obsIndicator, obsIndicatorStyle, "Obs", p.activeTab == TabObserver, mutedStyle)
		tabs = append(tabs, panes.Tab{
			Label:   obsLabel,
			Content: p.renderObserverContent(contentHeight),
			Color:   observerTitleColor,
			ZoneID:  makeTabZoneID(TabObserver),
		})
	}

	// Messages tab (index depends on observer state)
	msgsTabIndex := p.messagesTabIndex()
	msgsLabel := "Msgs"
	if p.activeTab != msgsTabIndex {
		msgsLabel = mutedStyle.Render(msgsLabel)
	}
	tabs = append(tabs, panes.Tab{
		Label:   msgsLabel,
		Content: p.renderMessageLogContent(contentHeight),
		ZoneID:  makeTabZoneID(msgsTabIndex),
	})

	// Command Log tab (debug mode only, index depends on observer state)
	if p.debugMode {
		cmdLogTabIndex := p.commandLogTabIndex()
		cmdLogLabel := "CmdLog"
		if p.activeTab != cmdLogTabIndex {
			cmdLogLabel = mutedStyle.Render(cmdLogLabel)
		}
		tabs = append(tabs, panes.Tab{
			Label:   cmdLogLabel,
			Content: p.renderCommandLogContent(contentHeight),
			ZoneID:  makeTabZoneID(cmdLogTabIndex),
		})
	}

	// Dynamic worker tabs with status indicators
	firstWorker := p.firstWorkerTabIndex()
	for i, workerID := range p.workerIDs {
		tabIndex := firstWorker + i
		status := p.workerStatus[workerID]
		indicator, indicatorStyle := chatrender.StatusIndicator(status)
		label := p.formatTabLabel(indicator, indicatorStyle, p.formatWorkerTabLabel(workerID), p.activeTab == tabIndex, mutedStyle)
		tabs = append(tabs, panes.Tab{
			Label:   label,
			Content: p.renderWorkerContent(workerID, contentHeight),
			Color:   workerTitleColor,
			ZoneID:  makeTabZoneID(tabIndex),
		})
	}

	return tabs
}

// formatTabLabel builds a tab label with colored indicator and conditionally muted text.
// When active, both indicator and text use their natural colors.
// When inactive, indicator stays colored but text becomes muted.
func (p *CoordinatorPanel) formatTabLabel(indicator string, indicatorStyle lipgloss.Style, text string, isActive bool, mutedStyle lipgloss.Style) string {
	styledIndicator := indicatorStyle.Render(indicator)
	if isActive {
		return styledIndicator + " " + text
	}
	return styledIndicator + " " + mutedStyle.Render(text)
}

// formatWorkerTabLabel returns a short label for a worker tab.
func (p *CoordinatorPanel) formatWorkerTabLabel(workerID string) string {
	// Extract just the number from worker IDs like "worker-1"
	if suffix, found := strings.CutPrefix(workerID, "worker-"); found {
		return "W" + suffix
	}
	// Truncate long worker IDs
	if len(workerID) > 6 {
		return workerID[:6]
	}
	return workerID
}

// getActiveBorderColor returns the border color based on the active tab's status.
func (p *CoordinatorPanel) getActiveBorderColor() lipgloss.AdaptiveColor {
	switch {
	case p.activeTab == TabCoordinator:
		return chatrender.StatusBorderColor(p.coordinatorStatus)
	case p.isObserverTab(p.activeTab):
		return chatrender.StatusBorderColor(p.observerStatus)
	case p.activeTab == p.messagesTabIndex():
		return styles.BorderDefaultColor
	default:
		// Worker tab or command log tab
		firstWorker := p.firstWorkerTabIndex()
		workerIdx := p.activeTab - firstWorker
		if workerIdx >= 0 && workerIdx < len(p.workerIDs) {
			workerID := p.workerIDs[workerIdx]
			if status, ok := p.workerStatus[workerID]; ok {
				return chatrender.StatusBorderColor(status)
			}
		}
		return styles.BorderDefaultColor
	}
}

// getActiveBottomIndicators returns the bottom-left indicator for the active tab.
func (p *CoordinatorPanel) getActiveBottomIndicators() string {
	switch {
	case p.activeTab == TabCoordinator:
		return chatrender.FormatQueueCount(p.coordinatorQueue)
	case p.isObserverTab(p.activeTab):
		return chatrender.FormatQueueCount(p.observerQueue)
	case p.activeTab == p.messagesTabIndex():
		return ""
	default:
		// Worker tab or command log tab
		firstWorker := p.firstWorkerTabIndex()
		workerIdx := p.activeTab - firstWorker
		if workerIdx >= 0 && workerIdx < len(p.workerIDs) {
			workerID := p.workerIDs[workerIdx]
			queueCount := p.workerQueues[workerID]
			return chatrender.FormatQueueCount(queueCount)
		}
		return ""
	}
}

// getActiveMetricsDisplay returns the metrics display string for the active tab.
// Returns formatted token usage (e.g., "27k/1000k") for coordinator or worker tabs,
// or empty string for the message log tab or when no metrics are available.
func (p *CoordinatorPanel) getActiveMetricsDisplay() string {
	switch {
	case p.activeTab == TabCoordinator:
		return chatrender.FormatMetricsDisplay(p.coordinatorMetrics)
	case p.isObserverTab(p.activeTab):
		return chatrender.FormatMetricsDisplay(p.observerMetrics)
	case p.activeTab == p.messagesTabIndex():
		return "" // No metrics for message log
	default:
		// Worker tab or command log tab
		firstWorker := p.firstWorkerTabIndex()
		workerIdx := p.activeTab - firstWorker
		if workerIdx >= 0 && workerIdx < len(p.workerIDs) {
			workerID := p.workerIDs[workerIdx]
			return chatrender.FormatMetricsDisplay(p.workerMetrics[workerID])
		}
		return ""
	}
}

// renderCoordinatorContent renders the coordinator chat content for the viewport.
// Uses VirtualSelectablePane for O(visible) rendering instead of O(n).
func (p *CoordinatorPanel) renderCoordinatorContent(height int) string {
	vpWidth := max(p.width-2, 1)
	vpHeight := max(height-2, 1)

	// Set messages on the virtual pane (handles content conversion internally)
	p.coordinatorPane.SetMessages(p.coordinatorMessages, vpWidth, chatrender.RenderConfig{
		AgentLabel: "Coordinator",
		AgentColor: coordinatorTitleColor,
		UserLabel:  "User",
	})
	p.coordinatorPane.SetSize(vpWidth, vpHeight)

	// Apply pending scroll offset if set (from workflow switch)
	// This must happen AFTER SetMessages since SetMessages has auto-scroll logic
	if p.pendingCoordinatorScrollOffset != nil {
		p.coordinatorPane.SetScrollOffset(*p.pendingCoordinatorScrollOffset)
		p.pendingCoordinatorScrollOffset = nil // Clear after applying
	}

	return p.coordinatorPane.View()
}

// renderObserverContent renders the observer chat content for the viewport.
// Uses VirtualSelectablePane for O(visible) rendering instead of O(n).
func (p *CoordinatorPanel) renderObserverContent(height int) string {
	vpWidth := max(p.width-2, 1)
	vpHeight := max(height-2, 1)

	// Set messages on the virtual pane (handles content conversion internally)
	p.observerPane.SetMessages(p.observerMessages, vpWidth, chatrender.RenderConfig{
		AgentLabel: "Observer",
		AgentColor: observerTitleColor,
		UserLabel:  "User",
	})
	p.observerPane.SetSize(vpWidth, vpHeight)

	// Apply pending scroll offset if set (from workflow switch)
	// This must happen AFTER SetMessages since SetMessages has auto-scroll logic
	if p.pendingObserverScrollOffset != nil {
		p.observerPane.SetScrollOffset(*p.pendingObserverScrollOffset)
		p.pendingObserverScrollOffset = nil // Clear after applying
	}

	return p.observerPane.View()
}

// renderMessageLogContent renders the message log content for the viewport.
func (p *CoordinatorPanel) renderMessageLogContent(height int) string {
	vpWidth := max(p.width-2, 1)
	vpHeight := max(height-2, 1)

	// Get selection bounds from pane
	selStart, selEnd := p.messagePane.SelectionBounds()

	// Render content with selection highlighting
	content, plainLines := p.renderFabricEventsWithSelection(vpWidth, selStart, selEnd)

	// Pad both styled content and plain lines to keep them aligned
	content, plainLines, topPadding := padContentAndLinesToBottom(content, plainLines, vpHeight)

	// Update pane with content, plain lines, and padding offset for coordinate mapping
	p.messagePane.SetSize(vpWidth, vpHeight)
	p.messagePane.SetTopPadding(topPadding)
	p.messagePane.SetContent(content, plainLines, true)
	p.messagePane.ClearDirty()

	return p.messagePane.View()
}

// renderWorkerContent renders a worker's chat content for the viewport.
// Uses VirtualSelectablePane for O(visible) rendering instead of O(n).
func (p *CoordinatorPanel) renderWorkerContent(workerID string, height int) string {
	vpWidth := max(p.width-2, 1)
	vpHeight := max(height-2, 1)

	// Get or create pane for this worker
	pane, exists := p.workerPanes[workerID]
	if !exists {
		pane = selection.NewVirtualSelectablePane(p.clipboard, p.makeToastFunc())
		pane.SetScreenPosition(p.screenXOffset, p.screenYOffset)
		p.workerPanes[workerID] = pane
	}

	// Set messages on the virtual pane (handles content conversion internally)
	messages := p.workerMessages[workerID]
	pane.SetMessages(messages, vpWidth, chatrender.RenderConfig{
		AgentLabel:              "Worker",
		AgentColor:              workerTitleColor,
		UserLabel:               "User",
		ShowCoordinatorInWorker: true,
	})
	pane.SetSize(vpWidth, vpHeight)

	// Apply pending scroll offset if set (from workflow switch)
	// This must happen AFTER SetMessages since SetMessages has auto-scroll logic
	if pendingOffset, hasPending := p.pendingWorkerScrollOffsets[workerID]; hasPending && pendingOffset != nil {
		pane.SetScrollOffset(*pendingOffset)
		delete(p.pendingWorkerScrollOffsets, workerID) // Clear after applying
	}

	return pane.View()
}

// renderCommandLogContent renders the command log content for the viewport.
// This is shown in debug mode to display command processing activity.
func (p *CoordinatorPanel) renderCommandLogContent(height int) string {
	vpWidth := max(p.width-2, 1)
	vpHeight := max(height-2, 1)

	content := p.renderCommandLogEntries(vpWidth)
	content = padContentToBottom(content, vpHeight)

	// Update viewport
	wasAtBottom := p.commandLogViewport.AtBottom()
	p.commandLogViewport.Width = vpWidth
	p.commandLogViewport.Height = vpHeight
	p.commandLogViewport.SetContent(content)
	if wasAtBottom {
		p.commandLogViewport.GotoBottom()
	}

	p.commandLogDirty = false
	return p.commandLogViewport.View()
}

// renderCommandLogEntries renders the command log entries for the viewport.
// Format: "15:04:05 [source] command_type (id) ✓/✗ [traceID] (duration)"
func (p *CoordinatorPanel) renderCommandLogEntries(wrapWidth int) string {
	if len(p.commandLogEntries) == 0 {
		emptyStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)
		return emptyStyle.Render("No commands processed yet.")
	}

	var content strings.Builder

	// Display constants
	const (
		commandIDDisplayLength = 8
		traceIDDisplayLength   = 8
		maxErrorDisplayLength  = 200
	)

	for _, entry := range p.commandLogEntries {
		// Format timestamp
		timestamp := commandTimestampStyle.Render(entry.Timestamp.Format("15:04:05"))

		// Format source in brackets
		source := commandSourceStyle.Render("[" + string(entry.Source) + "]")

		// Format command type
		cmdType := commandTypeStyle.Render(string(entry.CommandType))

		// Format shortened command ID (last 8 chars)
		shortID := entry.CommandID
		if len(shortID) > commandIDDisplayLength {
			shortID = shortID[len(shortID)-commandIDDisplayLength:]
		}
		cmdID := commandIDStyle.Render("(" + shortID + ")")

		// Format status (success/failure)
		var status string
		if entry.Success {
			status = commandSuccessStyle.Render("✓")
		} else {
			// Truncate error message if too long
			errMsg := entry.Error
			if len(errMsg) > maxErrorDisplayLength {
				errMsg = errMsg[:maxErrorDisplayLength] + "..."
			}
			if errMsg != "" {
				status = commandFailStyle.Render("✗ " + errMsg)
			} else {
				status = commandFailStyle.Render("✗")
			}
		}

		// Format trace ID (abbreviated to first 8 chars, only show when present)
		var traceIDDisplay string
		if entry.TraceID != "" {
			shortTraceID := entry.TraceID
			if len(shortTraceID) > traceIDDisplayLength {
				shortTraceID = shortTraceID[:traceIDDisplayLength]
			}
			traceIDDisplay = " " + commandTraceIDStyle.Render("["+shortTraceID+"]")
		}

		// Format duration
		duration := commandDurationStyle.Render(fmt.Sprintf("(%s)", formatCommandDuration(entry.Duration)))

		// Build the line
		line := fmt.Sprintf("%s %s %s %s %s%s %s", timestamp, source, cmdType, cmdID, status, traceIDDisplay, duration)

		// Apply ANSI-aware truncation if line exceeds viewport width
		if ansi.StringWidth(line) > wrapWidth {
			line = ansi.Truncate(line, wrapWidth-3, "...")
		}

		content.WriteString(line)
		content.WriteString("\n")
	}

	return strings.TrimRight(content.String(), "\n")
}

// formatCommandDuration formats a duration for display in the command log.
func formatCommandDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

// renderFabricEventsWithSelection renders the fabric events with optional selection highlighting.
// Format: HH:MM [#channelslug] sender followed by word-wrapped content.
// Reply events show "↳ reply:" prefix. Coordinator/worker color styling applied.
// Returns: rendered content, plain text lines for selection extraction.
func (p *CoordinatorPanel) renderFabricEventsWithSelection(wrapWidth int, selStart, selEnd *selection.Point) (string, []string) {
	if len(p.fabricEvents) == 0 {
		emptyStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)
		return emptyStyle.Render("No inter-agent messages yet."), nil
	}

	var content strings.Builder
	var plainLines []string
	currentLine := 0

	for _, event := range p.fabricEvents {
		// Get sender from Thread.CreatedBy
		sender := event.Thread.CreatedBy
		if sender == "" {
			sender = event.AgentID
		}

		// Check if sender is a worker (used for sender styling)
		fromUpper := strings.ToUpper(sender)
		isWorker := strings.HasPrefix(fromUpper, "WORKER")

		// Left border uses channel color for consistent channel-based visual grouping
		channelSlug := event.ChannelSlug
		channelColor := chatrender.ChannelColor(channelSlug)
		leftBorder := lipgloss.NewStyle().Foreground(channelColor).Render("│")

		// Format timestamp
		timestamp := messageTimestampStyle.Render(event.Timestamp.Format("15:04"))

		// Build plain header: HH:MM [#channel] sender
		headerPlain := fmt.Sprintf("%s [#%s] %s", event.Timestamp.Format("15:04"), channelSlug, sender)

		// Style channel slug with appropriate color (reuse channelColor from border)
		channelStyled := lipgloss.NewStyle().Foreground(channelColor).Render("[#" + channelSlug + "]")

		// Style sender based on who sent it (case-insensitive matching)
		senderUpper := strings.ToUpper(sender)
		var senderStyled string
		switch {
		case senderUpper == message.ActorCoordinator:
			senderStyled = coordinatorSenderStyle.Render(sender)
		case senderUpper == strings.ToUpper(repository.ObserverID):
			senderStyled = observerSenderStyle.Render(sender)
		case senderUpper == message.ActorUser:
			senderStyled = userSenderStyle.Render(sender)
		case isWorker:
			senderStyled = workerSenderStyle.Render(sender)
		default:
			senderStyled = sender
		}

		// Format styled header: HH:MM [#channel] sender
		headerStyled := fmt.Sprintf("%s %s %s", timestamp, channelStyled, senderStyled)

		// Get content from Thread
		msgContent := event.Thread.Content
		if event.Type == fabric.EventReplyPosted {
			msgContent = "↳ reply: " + msgContent
		}

		// Word wrap content (account for left border + space)
		wrappedContent := chatrender.WordWrap(msgContent, wrapWidth-4)
		wrappedLines := strings.Split(wrappedContent, "\n")

		// Build plain lines for this entry
		plainLines = append(plainLines, headerPlain)
		plainLines = append(plainLines, wrappedLines...)
		plainLines = append(plainLines, "") // blank line

		// Header line with optional selection
		content.WriteString(leftBorder + " " + renderLineWithSelection(headerStyled, headerPlain, currentLine, wrapWidth, selStart, selEnd))
		content.WriteString("\n")
		currentLine++

		// Content lines with optional selection (unstyled, matches coordinator pane)
		for _, line := range wrappedLines {
			content.WriteString(leftBorder + " " + renderLineWithSelection(line, line, currentLine, wrapWidth, selStart, selEnd))
			content.WriteString("\n")
			currentLine++
		}

		// Blank line
		content.WriteString(renderLineWithSelection("", "", currentLine, wrapWidth, selStart, selEnd))
		content.WriteString("\n")
		currentLine++
	}

	return strings.TrimRight(content.String(), "\n"), plainLines
}

// padContentToBottom pads content to push it to the bottom of the viewport.
func padContentToBottom(content string, vpHeight int) string {
	contentLines := strings.Split(content, "\n")
	if len(contentLines) < vpHeight {
		padding := make([]string, vpHeight-len(contentLines))
		contentLines = append(padding, contentLines...)
		content = strings.Join(contentLines, "\n")
	}
	return content
}

// padContentAndLinesToBottom pads both styled content and plain lines to keep them aligned.
// This ensures line indices match between styled viewport content and plain text for selection.
// Returns the padded content, padded plain lines, and the number of padding lines added.
func padContentAndLinesToBottom(content string, plainLines []string, vpHeight int) (string, []string, int) {
	contentLines := strings.Split(content, "\n")
	paddingCount := 0
	if len(contentLines) < vpHeight {
		paddingCount = vpHeight - len(contentLines)
		contentPadding := make([]string, paddingCount)
		contentLines = append(contentPadding, contentLines...)
	}
	return strings.Join(contentLines, "\n"), plainLines, paddingCount
}

// renderInputPane renders the input area with channel indicator.
func (p *CoordinatorPanel) renderInputPane(width, height int) string {
	// Get input view
	inputView := p.input.View()

	// Build content with explicit space padding (matches chatpanel pattern)
	inputWidth := width - 2 - 2 // borders and padding
	content := lipgloss.JoinHorizontal(lipgloss.Left,
		" ",
		lipgloss.NewStyle().Width(inputWidth).Render(inputView),
		" ",
	)

	// Build channel indicator for bottom-right with color based on channel type
	channel := p.ActiveChannel()
	var channelIndicator string
	switch channel {
	case "dm":
		// Direct message to coordinator - use coordinator color
		dmStyle := lipgloss.NewStyle().Foreground(chatrender.CoordinatorColor)
		channelIndicator = dmStyle.Render("DM: Coordinator")
	case fabricdomain.SlugGeneral:
		// General channel - green
		generalStyle := lipgloss.NewStyle().Foreground(chatrender.ChannelGeneralColor)
		channelIndicator = generalStyle.Render("#" + channel)
	case fabricdomain.SlugTasks:
		// Tasks channel - orange
		tasksStyle := lipgloss.NewStyle().Foreground(chatrender.ChannelTasksColor)
		channelIndicator = tasksStyle.Render("#" + channel)
	case fabricdomain.SlugPlanning:
		// Planning channel - blue
		planningStyle := lipgloss.NewStyle().Foreground(chatrender.ChannelPlanningColor)
		channelIndicator = planningStyle.Render("#" + channel)
	case fabricdomain.SlugObserver:
		// Observer channel - use observer color
		observerStyle := lipgloss.NewStyle().Foreground(chatrender.ObserverColor)
		channelIndicator = observerStyle.Render("#" + channel)
	default:
		// Fallback - muted
		defaultStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)
		channelIndicator = defaultStyle.Render("#" + channel)
	}

	// Build thread indicator for top-right (only shown when in active thread)
	threadIndicator := p.formatThreadIndicator()
	if threadIndicator != "" {
		// Style with muted color to not distract from input
		threadStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)
		threadIndicator = threadStyle.Render(threadIndicator)
	}

	// Use default border color for input pane (no highlighting)
	return panes.BorderedPane(panes.BorderConfig{
		Content:            content,
		Width:              width,
		Height:             height,
		TopRight:           threadIndicator,
		BottomLeft:         p.input.ModeIndicator(),
		BottomRight:        channelIndicator,
		HeaderAction:       p.inputHeaderAction,
		Focused:            false, // Don't show focused border styling
		TitleColor:         styles.BorderDefaultColor,
		FocusedBorderColor: styles.BorderDefaultColor,
		// PreWrapped true because vimtextarea handles its own soft-wrapping
		PreWrapped: true,
	})
}

// Focus gives focus to the input.
func (p *CoordinatorPanel) Focus() {
	p.focused = true
	p.input.Focus()
}

// Blur removes focus from the input.
func (p *CoordinatorPanel) Blur() {
	p.focused = false
	p.input.Blur()
}

// IsFocused returns whether the panel is focused.
func (p *CoordinatorPanel) IsFocused() bool {
	return p.focused
}

// IsInputInNormalMode returns true if the vim input is in normal mode.
// Used by parent to determine if ESC should close the panel.
func (p *CoordinatorPanel) IsInputInNormalMode() bool {
	return p.input.InNormalMode()
}

// selectionBgStyle is the background highlight for selected text.
var selectionBgStyle = lipgloss.NewStyle().Background(lipgloss.AdaptiveColor{Light: "#ADD8E6", Dark: "#264F78"})

// renderLineWithSelection renders a line with selection highlighting applied.
func renderLineWithSelection(styledLine, plainLine string, lineNum, width int, selStart, selEnd *selection.Point) string {
	if selStart == nil || selEnd == nil {
		return styledLine
	}

	// Check if this line is within the selection range
	if lineNum < selStart.Line || lineNum > selEnd.Line {
		return styledLine
	}

	// Determine selection columns for this line
	startCol := 0
	endCol := len(plainLine)

	if lineNum == selStart.Line {
		startCol = selStart.Col
	}
	if lineNum == selEnd.Line {
		endCol = selEnd.Col
	}

	// Clamp to valid range
	if startCol > len(plainLine) {
		startCol = len(plainLine)
	}
	if endCol > len(plainLine) {
		endCol = len(plainLine)
	}
	if startCol >= endCol {
		return styledLine
	}

	// For simplicity, we'll highlight using the plain line
	// This loses ANSI styling but ensures accurate selection
	before := plainLine[:startCol]
	selected := plainLine[startCol:endCol]
	after := plainLine[endCol:]

	result := before + selectionBgStyle.Render(selected) + after

	// Pad to width for consistent appearance
	return padLineToWidth(result, width)
}

// padLineToWidth pads a line with spaces to the given width for consistent hover backgrounds.
func padLineToWidth(line string, width int) string {
	lineWidth := ansi.StringWidth(line)
	if lineWidth >= width {
		return line
	}
	return line + strings.Repeat(" ", width-lineWidth)
}

// CoordinatorPanelSubmitMsg is sent when the user submits a message.
type CoordinatorPanelSubmitMsg struct {
	WorkflowID controlplane.WorkflowID
	Content    string
	Channel    string // Fabric channel slug (dm, general, tasks, planning)
	ThreadID   string // Thread ID for replies (empty = new thread)
}

// FabricThreadCreatedMsg is sent when a new thread is created from a fabric message.
// The coordinator panel uses this to set the active thread for replies.
type FabricThreadCreatedMsg struct {
	WorkflowID controlplane.WorkflowID
	Channel    string // Channel slug where thread was created
	ThreadID   string // The new thread ID
}

// LoadThreadsMsg requests loading threads for the thread picker.
// Sent from CoordinatorPanel when user presses Ctrl+t.
type LoadThreadsMsg struct {
	WorkflowID controlplane.WorkflowID
	Channel    string // Channel slug to load threads from
}

// ThreadsLoadedMsg contains loaded threads for the thread picker.
// Sent from Model after loading threads from fabric service.
type ThreadsLoadedMsg struct {
	WorkflowID controlplane.WorkflowID
	Channel    string                // Channel slug threads were loaded from
	Threads    []fabricdomain.Thread // Loaded threads
}

// sendToCoordinator sends a message to the coordinator of the specified workflow.
func (m Model) sendToCoordinator(workflowID controlplane.WorkflowID, content string) tea.Cmd {
	return func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}

		// Get the workflow to access its v2 infrastructure
		wf, err := m.controlPlane.Get(context.Background(), workflowID)
		if err != nil || wf == nil {
			return nil
		}

		// Get the command submitter from the workflow's infrastructure
		infra := wf.Infra()
		if infra == nil {
			return nil
		}

		cmdSubmitter := infra.Core.CmdSubmitter
		if cmdSubmitter == nil {
			return nil
		}

		// Submit v2 command to send message to coordinator
		cmd := command.NewSendToProcessCommand(command.SourceUser, repository.CoordinatorID, content)
		cmdSubmitter.Submit(cmd)

		return nil
	}
}

// sendToFabricChannel sends a message to a fabric channel.
// The message is posted to the specified channel using the workflow's fabric service.
// If threadID is provided, the message is sent as a reply to that thread.
// If threadID is empty, a new thread is created and FabricThreadCreatedMsg is returned.
func (m Model) sendToFabricChannel(workflowID controlplane.WorkflowID, channelSlug, content, threadID string) tea.Cmd {
	return func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}

		// Get the workflow to access its infrastructure
		wf, err := m.controlPlane.Get(context.Background(), workflowID)
		if err != nil || wf == nil {
			return nil
		}

		// Get the fabric service from the workflow's infrastructure
		infra := wf.Infra()
		if infra == nil || infra.Core.FabricService == nil {
			// Fallback to coordinator if no fabric service
			return m.sendToCoordinator(workflowID, content)()
		}

		fabricSvc := infra.Core.FabricService

		if threadID != "" {
			// Reply to existing thread
			_, err = fabricSvc.Reply(fabric.ReplyInput{
				MessageID: threadID,
				Content:   content,
				Kind:      fabricdomain.KindInfo,
				CreatedBy: "user",
			})
			if err != nil {
				// Log error but don't fail
				return nil
			}
			// Thread ID stays the same for replies
			return nil
		}

		// Create new message (starts new thread)
		thread, err := fabricSvc.SendMessage(fabric.SendMessageInput{
			ChannelSlug: channelSlug,
			Content:     content,
			Kind:        fabricdomain.KindInfo,
			CreatedBy:   "user",
		})
		if err != nil {
			// Log error but don't fail
			return nil
		}

		// Return message to set active thread
		return FabricThreadCreatedMsg{
			WorkflowID: workflowID,
			Channel:    channelSlug,
			ThreadID:   thread.ID,
		}
	}
}

// loadThreadsForChannel loads threads from a fabric channel for the thread picker.
func (m Model) loadThreadsForChannel(workflowID controlplane.WorkflowID, channelSlug string) tea.Cmd {
	return func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}

		// Get the workflow to access its infrastructure
		wf, err := m.controlPlane.Get(context.Background(), workflowID)
		if err != nil || wf == nil {
			return nil
		}

		// Get the fabric service from the workflow's infrastructure
		infra := wf.Infra()
		if infra == nil || infra.Core.FabricService == nil {
			return nil
		}

		fabricSvc := infra.Core.FabricService

		// List messages (root threads) in the channel
		threads, err := fabricSvc.ListMessages(channelSlug, 0) // 0 = no limit
		if err != nil {
			return nil
		}

		return ThreadsLoadedMsg{
			WorkflowID: workflowID,
			Channel:    channelSlug,
			Threads:    threads,
		}
	}
}

// handleSlashCommand routes slash commands to their respective handlers.
// Returns (model, cmd) - unknown commands fall through to normal message routing.
func (m Model) handleSlashCommand(workflowID controlplane.WorkflowID, content string) (Model, tea.Cmd) {
	parts := strings.Fields(content)
	if len(parts) == 0 {
		return m, nil
	}

	slashCmd := parts[0]
	switch slashCmd {
	case "/stop":
		return m.handleStopCommand(workflowID, parts)
	case "/spawn":
		return m.handleSpawnCommand(workflowID)
	case "/retire":
		return m.handleRetireCommand(workflowID, parts)
	case "/replace":
		return m.handleReplaceCommand(workflowID, parts)
	default:
		// Unknown slash commands are sent to coordinator as-is
		return m, m.sendToCoordinator(workflowID, content)
	}
}

// handleStopCommand handles the /stop <process-id> [--force] command.
func (m Model) handleStopCommand(workflowID controlplane.WorkflowID, parts []string) (Model, tea.Cmd) {
	if len(parts) < 2 {
		return m, showWarning("Usage: /stop <process-id> [--force]")
	}

	processID := parts[1]
	force := len(parts) > 2 && parts[2] == "--force"

	return m, m.submitCommand(workflowID, func(submitter process.CommandSubmitter) {
		cmd := command.NewStopProcessCommand(command.SourceUser, processID, force, "user_requested")
		submitter.Submit(cmd)
	})
}

// handleSpawnCommand handles the /spawn command to spawn a new worker.
func (m Model) handleSpawnCommand(workflowID controlplane.WorkflowID) (Model, tea.Cmd) {
	return m, m.submitCommand(workflowID, func(submitter process.CommandSubmitter) {
		cmd := command.NewSpawnProcessCommand(command.SourceUser, repository.RoleWorker)
		submitter.Submit(cmd)
	})
}

// handleRetireCommand handles the /retire <worker-id> [reason] command.
func (m Model) handleRetireCommand(workflowID controlplane.WorkflowID, parts []string) (Model, tea.Cmd) {
	if len(parts) < 2 {
		return m, showWarning("Usage: /retire <worker-id> [reason]")
	}

	workerID := parts[1]

	// Block retiring the coordinator
	if workerID == repository.CoordinatorID {
		return m, showWarning("Cannot retire coordinator. Use /replace coordinator instead.")
	}

	reason := "user_requested"
	if len(parts) > 2 {
		reason = strings.Join(parts[2:], " ")
	}

	return m, m.submitCommand(workflowID, func(submitter process.CommandSubmitter) {
		cmd := command.NewRetireProcessCommand(command.SourceUser, workerID, reason)
		submitter.Submit(cmd)
	})
}

// handleReplaceCommand handles the /replace <process-id> [reason] command.
func (m Model) handleReplaceCommand(workflowID controlplane.WorkflowID, parts []string) (Model, tea.Cmd) {
	if len(parts) < 2 {
		return m, showWarning("Usage: /replace <process-id> [reason]")
	}

	processID := parts[1]

	reason := "user_requested"
	if len(parts) > 2 {
		reason = strings.Join(parts[2:], " ")
	}

	return m, m.submitCommand(workflowID, func(submitter process.CommandSubmitter) {
		cmd := command.NewReplaceProcessCommand(command.SourceUser, processID, reason)
		submitter.Submit(cmd)
	})
}

// showWarning returns a command that shows a warning toast.
func showWarning(msg string) tea.Cmd {
	return func() tea.Msg {
		return mode.ShowToastMsg{Message: msg, Style: toaster.StyleWarn}
	}
}

// submitCommand submits a command to the specified workflow's command submitter.
func (m Model) submitCommand(workflowID controlplane.WorkflowID, fn func(process.CommandSubmitter)) tea.Cmd {
	return func() tea.Msg {
		if m.controlPlane == nil {
			return nil
		}

		wf, err := m.controlPlane.Get(context.Background(), workflowID)
		if err != nil || wf == nil {
			return nil
		}
		infra := wf.Infra()
		if infra == nil {
			return nil
		}

		cmdSubmitter := infra.Core.CmdSubmitter
		if cmdSubmitter == nil {
			return nil
		}

		fn(cmdSubmitter)
		return nil
	}
}
