// Package search implements the search mode controller for BQL-powered issue search.
package search

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	zone "github.com/lrstanley/bubblezone"

	"github.com/zjrosen/perles/internal/config"
	"github.com/zjrosen/perles/internal/keys"
	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/mode"
	"github.com/zjrosen/perles/internal/mode/shared"
	"github.com/zjrosen/perles/internal/task"
	"github.com/zjrosen/perles/internal/ui/details"
	"github.com/zjrosen/perles/internal/ui/modals/commenteditor"
	"github.com/zjrosen/perles/internal/ui/modals/help"
	"github.com/zjrosen/perles/internal/ui/modals/issueeditor"
	"github.com/zjrosen/perles/internal/ui/shared/colorpicker"
	"github.com/zjrosen/perles/internal/ui/shared/diffviewer"
	"github.com/zjrosen/perles/internal/ui/shared/editor"
	"github.com/zjrosen/perles/internal/ui/shared/formmodal"
	"github.com/zjrosen/perles/internal/ui/shared/issuebadge"
	"github.com/zjrosen/perles/internal/ui/shared/modal"
	"github.com/zjrosen/perles/internal/ui/shared/panes"
	"github.com/zjrosen/perles/internal/ui/shared/picker"
	"github.com/zjrosen/perles/internal/ui/shared/toaster"
	"github.com/zjrosen/perles/internal/ui/shared/vimtextarea"
	"github.com/zjrosen/perles/internal/ui/styles"
	"github.com/zjrosen/perles/internal/ui/tree"
)

// FocusPane represents which pane has focus in the search mode.
type FocusPane int

const (
	FocusSearch  FocusPane = iota // Left: search input
	FocusResults                  // Left: results list
	FocusDetails                  // Right: detail view
)

// ViewMode represents overlay states within search mode.
type ViewMode int

const (
	ViewSearch ViewMode = iota
	ViewHelp
	ViewSaveColumn
	ViewSaveAction    // Action picker: existing vs new view
	ViewNewView       // New view modal
	ViewDeleteConfirm // Delete issue confirmation modal
	ViewAddComment    // Add comment modal
	ViewEditIssue     // Unified issue editor modal
)

type searchPane int

const (
	searchPaneNone searchPane = iota
	searchPaneInput
	searchPaneResults
	searchPaneTree
	searchPaneDetails
)

const (
	minHorizontalPaneWidth = 48
	mainPaneGap            = 1
)

type mainPaneLayout struct {
	stacked     bool
	leftWidth   int
	rightWidth  int
	leftHeight  int
	rightHeight int
	gap         int
}

// Model holds the search mode state.
type Model struct {
	services mode.Services

	// Sub-mode state
	subMode mode.SubMode

	// List sub-mode (BQL search with flat results)
	input         vimtextarea.Model
	results       []task.Issue
	resultsList   list.Model
	selectedIdx   int
	searchErr     error
	showSearchErr bool // Only show error after blur, not during typing
	searchVersion int  // Incremented on each input change for debounce

	// Tree sub-mode (issue ID with tree rendering)
	tree     *tree.Model // Tree rendering model (from internal/ui/tree)
	treeRoot *task.Issue // Root issue for header display

	// Detail panel
	details   details.Model
	hasDetail bool // True when an issue is selected

	// Overlays
	view          ViewMode
	help          help.Model
	picker        picker.Model
	selectedIssue *task.Issue // Issue being edited in picker
	viewSelector  formmodal.Model
	newViewModal  formmodal.Model
	modal         modal.Model
	commentEditor commenteditor.Model
	issueEditor   issueeditor.Model // Unified issue editor modal

	// Delete operation state
	deleteIssueIDs []string // IDs to delete (includes descendants for epics)

	// Focus management
	focus FocusPane

	// Layout
	width         int
	height        int
	maximizedPane searchPane

	// User-defined actions (key -> action config)
	actions map[string]config.ActionConfig
}

// newViewSaveMsg is sent when creating a new view from search.
type newViewSaveMsg struct {
	ViewName   string
	ColumnName string
	Color      string
	Query      string
}

// updateViewSaveMsg is sent when adding a column to existing views.
type updateViewSaveMsg struct {
	ColumnName  string
	Color       string
	Query       string
	ViewIndices []int
}

// closeSaveViewMsg closes any save view modal and returns to search.
type closeSaveViewMsg struct{}

// saveTreeActionNewViewMsg is triggered when user selects "Save to new view" in action picker.
type saveTreeActionNewViewMsg struct {
	issueID  string // from m.treeRoot.ID
	treeMode string // from m.tree.Mode()
}

// saveTreeActionExistingViewMsg is triggered when user selects "Save to existing view".
type saveTreeActionExistingViewMsg struct {
	issueID  string
	treeMode string
}

// treeNewViewSaveMsg is the form submission for new view creation with tree column.
type treeNewViewSaveMsg struct {
	ViewName   string
	ColumnName string
	Color      string
	IssueID    string
	TreeMode   string
}

// treeUpdateViewSaveMsg is the form submission for adding tree column to existing views.
type treeUpdateViewSaveMsg struct {
	ColumnName  string
	Color       string
	IssueID     string
	TreeMode    string
	ViewIndices []int
}

// makeNewViewFormConfig creates the formmodal config for creating a new view.
func makeNewViewFormConfig(existingViews []config.ViewConfig, currentQuery string) formmodal.FormConfig {
	return formmodal.FormConfig{
		Title: "Create New View",
		Fields: []formmodal.FieldConfig{
			{
				Key:         "viewName",
				Type:        formmodal.FieldTypeText,
				Label:       "View Name",
				Hint:        "required",
				Placeholder: "View name",
				MaxLength:   50,
			},
			{
				Key:         "columnName",
				Type:        formmodal.FieldTypeText,
				Label:       "Column Name",
				Hint:        "optional",
				Placeholder: "defaults to view name",
				MaxLength:   30,
			},
			{
				Key:          "color",
				Type:         formmodal.FieldTypeColor,
				Label:        "Color",
				Hint:         "Enter to change",
				InitialColor: "#73F59F",
			},
		},
		SubmitLabel: " Save ",
		MinWidth:    50,
		Validate: func(values map[string]any) error {
			viewName := strings.TrimSpace(values["viewName"].(string))
			if viewName == "" {
				return fmt.Errorf("View name is required")
			}
			for _, v := range existingViews {
				if strings.EqualFold(v.Name, viewName) {
					return fmt.Errorf("View '%s' already exists", v.Name)
				}
			}
			return nil
		},
		OnSubmit: func(values map[string]any) tea.Msg {
			viewName := strings.TrimSpace(values["viewName"].(string))
			columnName := strings.TrimSpace(values["columnName"].(string))
			if columnName == "" {
				columnName = viewName
			}
			return newViewSaveMsg{
				ViewName:   viewName,
				ColumnName: columnName,
				Color:      values["color"].(string),
				Query:      currentQuery,
			}
		},
		OnCancel: func() tea.Msg { return closeSaveViewMsg{} },
	}
}

// makeUpdateViewFormConfig creates the formmodal config for adding a column to existing views.
func makeUpdateViewFormConfig(views []config.ViewConfig, currentQuery string) formmodal.FormConfig {
	options := make([]formmodal.ListOption, len(views))
	for i, v := range views {
		options[i] = formmodal.ListOption{
			Label:    v.Name,
			Value:    fmt.Sprintf("%d", i),
			Selected: false,
		}
	}

	return formmodal.FormConfig{
		Title: "Save as Column",
		Fields: []formmodal.FieldConfig{
			{
				Key:         "columnName",
				Type:        formmodal.FieldTypeText,
				Label:       "Column Name",
				Hint:        "required",
				Placeholder: "Enter column name...",
			},
			{
				Key:          "color",
				Type:         formmodal.FieldTypeColor,
				Label:        "Color",
				Hint:         "Enter to change",
				InitialColor: "#73F59F",
			},
			{
				Key:         "views",
				Type:        formmodal.FieldTypeList,
				Label:       "Add to Views",
				Hint:        "Space to toggle",
				MultiSelect: true,
				Options:     options,
			},
		},
		SubmitLabel: " Save ",
		MinWidth:    50,
		Validate: func(values map[string]any) error {
			name := strings.TrimSpace(values["columnName"].(string))
			if name == "" {
				return fmt.Errorf("column name is required")
			}
			selectedViews := values["views"].([]string)
			if len(selectedViews) == 0 {
				return fmt.Errorf("select at least one view")
			}
			return nil
		},
		OnSubmit: func(values map[string]any) tea.Msg {
			columnName := strings.TrimSpace(values["columnName"].(string))
			selectedViews := values["views"].([]string)

			indices := make([]int, 0, len(selectedViews))
			for _, s := range selectedViews {
				if idx, err := strconv.Atoi(s); err == nil {
					indices = append(indices, idx)
				}
			}

			return updateViewSaveMsg{
				ColumnName:  columnName,
				Color:       values["color"].(string),
				Query:       currentQuery,
				ViewIndices: indices,
			}
		},
		OnCancel: func() tea.Msg { return closeSaveViewMsg{} },
	}
}

// makeNewViewTreeFormConfig creates form config for saving tree to a new view.
func makeNewViewTreeFormConfig(existingViews []string, issueID, treeMode string) formmodal.FormConfig {
	return formmodal.FormConfig{
		Title: "Save Tree to New View",
		Fields: []formmodal.FieldConfig{
			{
				Key:         "viewName",
				Type:        formmodal.FieldTypeText,
				Label:       "View Name",
				Hint:        "required",
				Placeholder: "My View",
				MaxLength:   50,
			},
			{
				Key:          "columnName",
				Type:         formmodal.FieldTypeText,
				Label:        "Column Name",
				Hint:         "optional",
				InitialValue: fmt.Sprintf("tree: %s", issueID),
				MaxLength:    30,
			},
			{
				Key:          "color",
				Type:         formmodal.FieldTypeColor,
				Label:        "Color",
				Hint:         "Enter to change",
				InitialColor: "#73F59F",
			},
			{
				Key:   "treeMode",
				Type:  formmodal.FieldTypeToggle,
				Label: "Tree Mode",
				Options: []formmodal.ListOption{
					{Label: "Dependencies", Value: "deps"},
					{Label: "Parent-Child", Value: "child"},
				},
				InitialToggleIndex: treeModeToIndex(treeMode),
			},
		},
		SubmitLabel: " Save ",
		MinWidth:    50,
		Validate: func(values map[string]any) error {
			viewName := strings.TrimSpace(values["viewName"].(string))
			if viewName == "" {
				return fmt.Errorf("View name is required")
			}
			for _, v := range existingViews {
				if strings.EqualFold(v, viewName) {
					return fmt.Errorf("View '%s' already exists", v)
				}
			}
			return nil
		},
		OnSubmit: func(values map[string]any) tea.Msg {
			viewName := strings.TrimSpace(values["viewName"].(string))
			columnName := strings.TrimSpace(values["columnName"].(string))
			if columnName == "" {
				columnName = viewName
			}
			return treeNewViewSaveMsg{
				ViewName:   viewName,
				ColumnName: columnName,
				Color:      values["color"].(string),
				IssueID:    issueID,
				TreeMode:   values["treeMode"].(string),
			}
		},
		OnCancel: func() tea.Msg { return closeSaveViewMsg{} },
	}
}

// makeUpdateViewTreeFormConfig creates form config for adding tree column to existing views.
func makeUpdateViewTreeFormConfig(views []string, issueID, treeMode string) formmodal.FormConfig {
	options := make([]formmodal.ListOption, len(views))
	for i, v := range views {
		options[i] = formmodal.ListOption{
			Label:    v,
			Value:    fmt.Sprintf("%d", i),
			Selected: false,
		}
	}

	return formmodal.FormConfig{
		Title: "Add Tree Column to Views",
		Fields: []formmodal.FieldConfig{
			{
				Key:          "columnName",
				Type:         formmodal.FieldTypeText,
				Label:        "Column Name",
				Hint:         "required",
				InitialValue: fmt.Sprintf("tree: %s", issueID),
				MaxLength:    30,
			},
			{
				Key:          "color",
				Type:         formmodal.FieldTypeColor,
				Label:        "Color",
				Hint:         "Enter to change",
				InitialColor: "#73F59F",
			},
			{
				Key:   "treeMode",
				Type:  formmodal.FieldTypeToggle,
				Label: "Tree Mode",
				Options: []formmodal.ListOption{
					{Label: "Dependencies", Value: "deps"},
					{Label: "Parent-Child", Value: "child"},
				},
				InitialToggleIndex: treeModeToIndex(treeMode),
			},
			{
				Key:         "views",
				Type:        formmodal.FieldTypeList,
				Label:       "Add to Views",
				Hint:        "Space to toggle",
				MultiSelect: true,
				Options:     options,
			},
		},
		SubmitLabel: " Save ",
		MinWidth:    50,
		Validate: func(values map[string]any) error {
			name := strings.TrimSpace(values["columnName"].(string))
			if name == "" {
				return fmt.Errorf("column name is required")
			}
			selectedViews := values["views"].([]string)
			if len(selectedViews) == 0 {
				return fmt.Errorf("select at least one view")
			}
			return nil
		},
		OnSubmit: func(values map[string]any) tea.Msg {
			columnName := strings.TrimSpace(values["columnName"].(string))
			selectedViews := values["views"].([]string)

			indices := make([]int, 0, len(selectedViews))
			for _, s := range selectedViews {
				if idx, err := strconv.Atoi(s); err == nil {
					indices = append(indices, idx)
				}
			}

			return treeUpdateViewSaveMsg{
				ColumnName:  columnName,
				Color:       values["color"].(string),
				IssueID:     issueID,
				TreeMode:    values["treeMode"].(string),
				ViewIndices: indices,
			}
		},
		OnCancel: func() tea.Msg { return closeSaveViewMsg{} },
	}
}

// treeModeToIndex converts tree mode string to toggle index.
// Accepts both the config value ("child") and the tree model value ("children").
func treeModeToIndex(mode string) int {
	if mode == "child" || mode == string(tree.ModeChildren) {
		return 1
	}
	return 0 // "deps" is default
}

// New creates a new search mode controller.
func New(services mode.Services) Model {
	input := vimtextarea.New(vimtextarea.Config{
		VimEnabled:  services.Config.UI.VimMode,
		DefaultMode: vimtextarea.ModeNormal,
		Placeholder: "Enter BQL query ex: status in (open,in_progress) and label not in (backlog) order by priority,created desc",
		MaxHeight:   3,
	})
	// Wire up clipboard for yank operations
	if services.Clipboard != nil {
		input = input.SetClipboard(services.Clipboard)
	}
	if services.SyntaxHighlighter != nil {
		if lexer, ok := services.SyntaxHighlighter.NewSyntaxLexer().(vimtextarea.SyntaxLexer); ok {
			input.SetLexer(lexer)
		}
	}
	input.Focus()

	// Configure results list with custom delegate
	var delegate issueDelegate
	if services.Clock != nil {
		delegate = newIssueDelegateWithClock(services.Clock)
	} else {
		delegate = newIssueDelegate()
	}
	resultsList := list.New([]list.Item{}, delegate, 0, 0)
	resultsList.SetShowTitle(false)
	resultsList.SetShowStatusBar(false)
	resultsList.SetShowHelp(false)
	resultsList.SetFilteringEnabled(false)

	// Get user-defined actions from config (may be nil)
	var actions map[string]config.ActionConfig
	if services.Config != nil && services.Config.UI.Actions.IssueAction != nil {
		actions = services.Config.UI.Actions.IssueAction
	}

	// Convert user actions to help.UserAction for display in help overlay
	var userActions []help.UserAction
	for _, action := range actions {
		userActions = append(userActions, help.UserAction{
			Key:         action.Key,
			Description: action.Description,
		})
	}

	return Model{
		services:    services,
		input:       input,
		resultsList: resultsList,
		focus:       FocusSearch,
		view:        ViewSearch,
		help:        help.NewSearch().WithUserActions(userActions),
		actions:     actions,
	}
}

// Init returns initial commands for the mode.
// This is called once at app startup when search mode is not active,
// so it returns nil. Actual initialization happens via EnterMsg.
func (m Model) Init() tea.Cmd {
	return nil
}

// handleEnter processes the EnterMsg to configure and activate search mode.
func (m Model) handleEnter(msg EnterMsg) (Model, tea.Cmd) {
	if msg.SubMode == mode.SubModeTree {
		// Tree sub-mode: show dependency/child tree for an issue
		m.subMode = mode.SubModeTree
		if m.maximizedPane == searchPaneInput || m.maximizedPane == searchPaneResults {
			m.maximizedPane = searchPaneNone
		}
		m.focus = FocusResults // Focus tree panel
		m.tree = nil           // Clear old tree so handleTreeLoaded doesn't preserve stale selection
		m.treeRoot = &task.Issue{ID: msg.IssueID}
		if m.width > 0 && m.height > 0 {
			m = m.SetSize(m.width, m.height)
		}
		return m, m.loadTree(msg.IssueID)
	}

	// List sub-mode: BQL search
	m.subMode = mode.SubModeList
	if m.maximizedPane == searchPaneTree {
		m.maximizedPane = searchPaneNone
	}
	m.focus = FocusSearch // Focus search input
	m.input.Focus()
	m.input.SetValue(msg.Query)
	// Clear tree state from any previous tree sub-mode usage
	m.tree = nil
	m.treeRoot = nil
	if m.width > 0 && m.height > 0 {
		m = m.SetSize(m.width, m.height)
	}
	return m, m.executeSearch()
}

// SetSize handles terminal resize.
func (m Model) SetSize(width, height int) Model {
	m.width = width
	m.height = height

	// Guard against zero dimensions
	if width == 0 || height == 0 {
		return m
	}

	// Update input size (vimtextarea uses SetSize for width/height)
	inputWidth, _ := m.inputPaneSize()
	inputHeight := 3
	m.input.SetSize(inputWidth, inputHeight)

	// Update results list
	resultsWidth, resultsHeight := m.resultsPaneSize()
	listHeight := max(resultsHeight-2, 1)
	listWidth := max(resultsWidth-2, 1)
	m.resultsList.SetSize(listWidth, listHeight)

	// Update details panel (height-2 accounts for top/bottom border)
	if m.hasDetail {
		detailsWidth, detailsHeight := m.detailsPaneSize()
		m.details = m.details.SetSize(max(detailsWidth-2, 1), max(detailsHeight-2, 1))
	}

	// Update help
	m.help = m.help.SetSize(width, height)

	// Update tree model if present (tree sub-mode)
	if m.tree != nil {
		treeWidth, treeHeight := m.treePaneSize()
		m.tree.SetSize(max(treeWidth-2, 1), max(treeHeight-2, 1))
	}

	if m.view == ViewAddComment {
		m.commentEditor = m.commentEditor.SetSize(width, height)
	}
	if m.view == ViewEditIssue {
		m.issueEditor = m.issueEditor.SetSize(width, height)
	}

	return m
}

func (m Model) useStackedLayout() bool {
	return m.width/2 < minHorizontalPaneWidth
}

func (m Model) mainPaneLayout() mainPaneLayout {
	layout := mainPaneLayout{gap: mainPaneGap}
	if m.useStackedLayout() {
		layout.stacked = true
		layout.leftWidth = m.width
		layout.rightWidth = m.width
		layout.leftHeight = max((m.height-layout.gap)/2, 1)
		layout.rightHeight = max(m.height-layout.leftHeight-layout.gap, 1)
		return layout
	}

	layout.leftWidth = m.width / 2
	layout.rightWidth = m.width - layout.leftWidth - layout.gap
	layout.leftHeight = m.height
	layout.rightHeight = m.height
	return layout
}

func (m Model) effectiveMaximizedPane() searchPane {
	switch m.maximizedPane {
	case searchPaneInput, searchPaneResults:
		if m.subMode != mode.SubModeList {
			return searchPaneNone
		}
	case searchPaneTree:
		if m.subMode != mode.SubModeTree {
			return searchPaneNone
		}
	case searchPaneDetails, searchPaneNone:
		// Always valid.
	default:
		return searchPaneNone
	}
	return m.maximizedPane
}

func (m Model) inputPanelHeight() int {
	return min(m.input.TotalDisplayLines(), 3) + 2
}

func (m Model) inputPaneSize() (int, int) {
	if m.effectiveMaximizedPane() == searchPaneInput {
		return max(m.width-4, 1), m.height
	}
	layout := m.mainPaneLayout()
	return max(layout.leftWidth-4, 1), m.inputPanelHeight()
}

func (m Model) resultsPaneSize() (int, int) {
	if m.effectiveMaximizedPane() == searchPaneResults {
		return m.width, m.height
	}
	layout := m.mainPaneLayout()
	return layout.leftWidth, max(layout.leftHeight-m.inputPanelHeight(), 1)
}

func (m Model) treePaneSize() (int, int) {
	if m.effectiveMaximizedPane() == searchPaneTree {
		return m.width, m.height
	}
	layout := m.mainPaneLayout()
	return layout.leftWidth, layout.leftHeight
}

func (m Model) detailsPaneSize() (int, int) {
	if m.effectiveMaximizedPane() == searchPaneDetails {
		return m.width, m.height
	}
	layout := m.mainPaneLayout()
	return layout.rightWidth, layout.rightHeight
}

func (m Model) headerAction(pane searchPane) panes.HeaderAction {
	label := "[+]"
	if m.effectiveMaximizedPane() == pane {
		label = "[-]"
	}
	return panes.HeaderAction{
		Label:  label,
		ZoneID: makeSearchPaneActionZoneID(pane),
	}
}

func (m Model) toggleMaximizedPane(pane searchPane) Model {
	if m.effectiveMaximizedPane() == pane {
		m.maximizedPane = searchPaneNone
	} else {
		m.maximizedPane = pane
	}

	switch pane {
	case searchPaneInput:
		m.focus = FocusSearch
		m.input.Focus()
		m.showSearchErr = false
	case searchPaneResults, searchPaneTree:
		m.focus = FocusResults
		m.input.Blur()
	case searchPaneDetails:
		m.focus = FocusDetails
		m.input.Blur()
	}

	if m.width > 0 && m.height > 0 {
		m = m.SetSize(m.width, m.height)
	}
	return m
}

// Update handles messages.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	// Handle key messages
	if keyMsg, ok := msg.(tea.KeyMsg); ok {
		return m.handleKey(keyMsg)
	}

	// Handle mouse messages - route to appropriate component
	if mouseMsg, ok := msg.(tea.MouseMsg); ok {
		if m.view == ViewAddComment {
			var cmd tea.Cmd
			m.commentEditor, cmd = m.commentEditor.Update(mouseMsg)
			return m, cmd
		}
		// When issue editor is open, forward mouse events to it
		if m.view == ViewEditIssue {
			var cmd tea.Cmd
			m.issueEditor, cmd = m.issueEditor.Update(mouseMsg)
			return m, cmd
		}
		// Forward wheel events to details regardless of focus
		if mouseMsg.Button == tea.MouseButtonWheelUp || mouseMsg.Button == tea.MouseButtonWheelDown {
			var cmd tea.Cmd
			m.details, cmd = m.details.Update(mouseMsg)
			return m, cmd
		}

		// Handle left-click release for issue selection
		if mouseMsg.Button == tea.MouseButtonLeft && mouseMsg.Action == tea.MouseActionRelease {
			return m.handleMouseClick(mouseMsg)
		}

		// Non-wheel events only forwarded when details focused
		if m.focus == FocusDetails {
			var cmd tea.Cmd
			m.details, cmd = m.details.Update(mouseMsg)
			return m, cmd
		}
		return m, nil
	}

	switch msg := msg.(type) {
	case EnterMsg:
		return m.handleEnter(msg)

	case searchResultsMsg:
		return m.handleSearchResults(msg)

	case treeLoadedMsg:
		return m.handleTreeLoaded(msg)

	case details.NavigateToDependencyMsg:
		return m.navigateToDependency(msg.IssueID)

	case commentAddedMsg:
		return m.handleCommentAdded(msg)

	case issueSavedMsg:
		return m.handleIssueSaved(msg)

	case debounceSearchMsg:
		// Only execute if version matches (not stale)
		if msg.version == m.searchVersion {
			return m, m.executeSearch()
		}
		return m, nil

	case colorpicker.SelectMsg, colorpicker.CancelMsg:
		// Route colorpicker messages to the appropriate component
		switch m.view {
		case ViewSaveColumn:
			var cmd tea.Cmd
			m.viewSelector, cmd = m.viewSelector.Update(msg)
			return m, cmd
		case ViewNewView:
			var cmd tea.Cmd
			m.newViewModal, cmd = m.newViewModal.Update(msg)
			return m, cmd
		}
		return m, nil

	case closeSaveViewMsg:
		m.view = ViewSearch
		return m, nil

	case saveActionExistingViewMsg:
		// Transition to existing view selector
		m.viewSelector = formmodal.New(makeUpdateViewFormConfig(m.services.Config.Views, msg.query)).
			SetSize(m.width, m.height)
		m.view = ViewSaveColumn
		return m, nil

	case saveActionNewViewMsg:
		// Transition to new view modal
		m.newViewModal = formmodal.New(makeNewViewFormConfig(m.services.Config.Views, msg.query)).
			SetSize(m.width, m.height)
		m.view = ViewNewView
		return m, nil

	case newViewSaveMsg:
		m.view = ViewSearch
		return m, tea.Batch(
			func() tea.Msg {
				return SaveSearchToNewViewMsg(msg)
			},
			func() tea.Msg {
				return mode.ShowToastMsg{Message: fmt.Sprintf("Created view '%s'", msg.ViewName), Style: toaster.StyleSuccess}
			},
		)

	case updateViewSaveMsg:
		m.view = ViewSearch
		count := len(msg.ViewIndices)
		toastMsg := fmt.Sprintf("Column added to %d view(s)", count)
		if count == 1 {
			toastMsg = "Column added to 1 view"
		}
		return m, tea.Batch(
			func() tea.Msg {
				return SaveSearchAsColumnMsg(msg)
			},
			func() tea.Msg { return mode.ShowToastMsg{Message: toastMsg, Style: toaster.StyleSuccess} },
		)

	// Tree save action picker handlers
	case saveTreeActionNewViewMsg:
		existingViews := make([]string, len(m.services.Config.Views))
		for i, v := range m.services.Config.Views {
			existingViews[i] = v.Name
		}
		cfg := makeNewViewTreeFormConfig(existingViews, msg.issueID, msg.treeMode)
		m.newViewModal = formmodal.New(cfg).SetSize(m.width, m.height)
		m.view = ViewNewView
		return m, nil

	case saveTreeActionExistingViewMsg:
		viewNames := make([]string, len(m.services.Config.Views))
		for i, v := range m.services.Config.Views {
			viewNames[i] = v.Name
		}
		cfg := makeUpdateViewTreeFormConfig(viewNames, msg.issueID, msg.treeMode)
		m.viewSelector = formmodal.New(cfg).SetSize(m.width, m.height)
		m.view = ViewSaveColumn
		return m, nil

	// Tree form submission handlers
	case treeNewViewSaveMsg:
		m.view = ViewSearch
		return m, tea.Batch(
			func() tea.Msg {
				return SaveTreeToNewViewMsg(msg)
			},
			func() tea.Msg {
				return mode.ShowToastMsg{Message: fmt.Sprintf("Created view '%s'", msg.ViewName), Style: toaster.StyleSuccess}
			},
		)

	case treeUpdateViewSaveMsg:
		m.view = ViewSearch
		count := len(msg.ViewIndices)
		toastMsg := fmt.Sprintf("Tree column added to %d view(s)", count)
		if count == 1 {
			toastMsg = "Tree column added to 1 view"
		}
		return m, tea.Batch(
			func() tea.Msg {
				return SaveTreeAsColumnMsg(msg)
			},
			func() tea.Msg { return mode.ShowToastMsg{Message: toastMsg, Style: toaster.StyleSuccess} },
		)

	case details.DeleteIssueMsg:
		return m.openDeleteConfirm(msg)

	case details.OpenCommentModalMsg:
		m.commentEditor = commenteditor.NewWithVimMode(msg.Issue, m.services.Config.UI.VimMode).
			SetSize(m.width, m.height)
		m.view = ViewAddComment
		return m, m.commentEditor.Init()

	case details.OpenEditMenuMsg:
		issue := msg.Issue
		m.selectedIssue = &issue // Store for title/description comparison on save
		m.issueEditor = issueeditor.NewWithExecutorAndVimMode(msg.Issue, m.services.QueryExecutor, m.services.Config.UI.VimMode).
			SetSize(m.width, m.height)
		m.view = ViewEditIssue
		return m, m.issueEditor.Init()

	case editor.ExecMsg:
		if m.view == ViewAddComment {
			var cmd tea.Cmd
			m.commentEditor, cmd = m.commentEditor.Update(msg)
			return m, cmd
		}
		// Forward to issueeditor modal if open - this allows Ctrl+G external editor
		// to work from the modal's description field.
		if m.view == ViewEditIssue {
			var cmd tea.Cmd
			m.issueEditor, cmd = m.issueEditor.Update(msg)
			return m, cmd
		}
		return m, nil

	case editor.FinishedMsg:
		if m.view == ViewAddComment {
			var cmd tea.Cmd
			m.commentEditor, cmd = m.commentEditor.Update(msg)
			return m, cmd
		}
		// Forward to issueeditor modal if open - ensures editor results return
		// to the modal's description field when editing via Ctrl+G.
		if m.view == ViewEditIssue {
			var cmd tea.Cmd
			m.issueEditor, cmd = m.issueEditor.Update(msg)
			return m, cmd
		}
		return m, nil

	case modal.SubmitMsg:
		return m.handleModalSubmit(msg)

	case modal.CancelMsg:
		return m.handleModalCancel()

	case commenteditor.SaveMsg:
		m.view = ViewSearch
		return m, m.addCommentCmd(msg.IssueID, msg.Author, msg.Text)

	case commenteditor.CancelMsg:
		m.view = ViewSearch
		return m, nil

	case issueeditor.SaveMsg:
		m.view = ViewSearch
		opts := msg.BuildUpdateOptions(m.selectedIssue)
		m.selectedIssue = nil
		return m, m.saveIssueCmd(msg.IssueID, opts)

	case issueeditor.CancelMsg:
		m.view = ViewSearch
		m.selectedIssue = nil // Clear on cancel too
		return m, nil

	case issueDeletedMsg:
		return m.handleIssueDeleted(msg)

	case shared.ActionExecutedMsg:
		return m.handleActionExecuted(msg)
	}

	// Forward remaining messages (e.g., async parent search results) to the issue editor.
	if m.view == ViewEditIssue {
		var cmd tea.Cmd
		m.issueEditor, cmd = m.issueEditor.Update(msg)
		return m, cmd
	}

	return m, nil
}

// View renders the search mode.
func (m Model) View() string {
	// Handle overlays
	// Note: Modal overlays internally call zone.Scan(), so we scan here for consistency
	switch m.view {
	case ViewHelp:
		return zone.Scan(m.help.Overlay(m.renderMainView()))
	case ViewSaveAction:
		return zone.Scan(m.picker.Overlay(m.renderMainView()))
	case ViewSaveColumn:
		return zone.Scan(m.viewSelector.Overlay(m.renderMainView()))
	case ViewNewView:
		return zone.Scan(m.newViewModal.Overlay(m.renderMainView()))
	case ViewDeleteConfirm:
		return zone.Scan(m.modal.Overlay(m.renderMainView()))
	case ViewAddComment:
		return m.commentEditor.Overlay(m.renderMainView())
	case ViewEditIssue:
		// formmodal.Overlay() already calls zone.Scan() internally;
		// wrapping again causes background tree zones to interfere
		// with the editor's clickable zones.
		return m.issueEditor.Overlay(m.renderMainView())
	}

	return zone.Scan(m.renderMainView())
}

// handleKey processes keyboard input.
func (m Model) handleKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	// Handle overlays first
	switch m.view {
	case ViewHelp:
		switch {
		case key.Matches(msg, keys.Search.Quit):
			return m, tea.Quit
		case key.Matches(msg, keys.Common.Escape), key.Matches(msg, keys.Common.Help):
			m.view = ViewSearch
		}
		return m, nil

	case ViewSaveColumn:
		// Handle key messages
		var cmd tea.Cmd
		m.viewSelector, cmd = m.viewSelector.Update(msg)
		return m, cmd

	case ViewSaveAction:
		if key.Matches(msg, keys.Search.QuitConfirm) {
			// Close overlay instead of quitting
			m.view = ViewSearch
			return m, nil
		}
		// Delegate to picker
		var cmd tea.Cmd
		m.picker, cmd = m.picker.Update(msg)
		return m, cmd

	case ViewNewView:
		var cmd tea.Cmd
		m.newViewModal, cmd = m.newViewModal.Update(msg)
		return m, cmd

	case ViewDeleteConfirm:
		if key.Matches(msg, keys.Search.QuitConfirm) {
			// Close overlay instead of quitting
			m.view = ViewSearch
			m.selectedIssue = nil
			m.deleteIssueIDs = nil
			return m, nil
		}
		// Delegate to modal
		var cmd tea.Cmd
		m.modal, cmd = m.modal.Update(msg)
		return m, cmd

	case ViewAddComment:
		if key.Matches(msg, keys.Search.QuitConfirm) {
			m.view = ViewSearch
			return m, nil
		}
		var cmd tea.Cmd
		m.commentEditor, cmd = m.commentEditor.Update(msg)
		return m, cmd

	case ViewEditIssue:
		if key.Matches(msg, keys.Search.QuitConfirm) {
			// Close overlay instead of quitting
			m.view = ViewSearch
			return m, nil
		}
		// Delegate to issue editor
		var cmd tea.Cmd
		m.issueEditor, cmd = m.issueEditor.Update(msg)
		return m, cmd
	}

	// When focused on search input, only intercept specific keys
	// All other keys (including j/k/h/l) go to the input
	// Only bindings with no printable keys are matched here: keys.Search.Down
	// (j/down) would intercept keys that should type into the input (j/k/h/l).
	if m.focus == FocusSearch {
		// When vim is enabled and in insert mode, ESC should switch to normal mode (handled by vimtextarea)
		// Only exit search when vim is disabled or already in normal mode
		if (!m.input.VimEnabled() || m.input.InNormalMode()) && key.Matches(msg, keys.Search.Blur) {
			m.input.Blur()
			return m, func() tea.Msg { return ExitToKanbanMsg{} }
		}

		switch {
		case key.Matches(msg, keys.Search.QuitConfirm):
			return m, func() tea.Msg { return mode.RequestQuitMsg{} }
		case key.Matches(msg, keys.Component.Tab, keys.Component.Next):
			// Exit search input, move to results
			m.input.Blur()
			m.focus = FocusResults
			m.showSearchErr = true // Show any pending error now
			return m, nil
		case key.Matches(msg, keys.Component.Prev):
			// Cycle backward from search to details
			m.input.Blur()
			m.showSearchErr = true
			m.focus = FocusDetails
			return m, nil
		case key.Matches(msg, keys.Search.Execute):
			m.input.Blur()
			m.focus = FocusResults
			m.showSearchErr = true // Show any pending error now
			return m, m.executeSearch()
		case key.Matches(msg, keys.Search.SwitchMode):
			// Let app handle mode switch (ctrl+space)
			return m, nil
		case key.Matches(msg, keys.Search.SaveColumn):
			// Save current query as column (works even while typing)
			query := m.input.Value()
			if query == "" {
				return m, func() tea.Msg { return mode.ShowToastMsg{Message: "Enter a query first", Style: toaster.StyleWarn} }
			}
			// Show action picker to choose between existing view or new view
			m.picker = picker.NewWithConfig(picker.Config{
				Title: "Save search query as column:",
				Options: []picker.Option{
					{Label: "Save to existing view", Value: "existing"},
					{Label: "Save to new view", Value: "new"},
				},
				OnSelect: func(opt picker.Option) tea.Msg {
					if opt.Value == "new" {
						return saveActionNewViewMsg{query: query}
					}
					return saveActionExistingViewMsg{query: query}
				},
				OnCancel: func() tea.Msg { return closeSaveViewMsg{} },
			}).SetSize(m.width, m.height).SetBoxWidth(30)
			m.view = ViewSaveAction
			return m, nil
		case key.Matches(msg, keys.Search.InputDown):
			// Down arrow always moves to results
			m.input.Blur()
			m.focus = FocusResults
			m.showSearchErr = true
			return m, nil
		default:
			// Pass all other keys to input (including j/k/h/l)
			oldValue := m.input.Value()
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)

			// If value changed, trigger debounced search
			if m.input.Value() != oldValue {
				m.searchVersion++
				debounceCmd := debounceSearch(m.searchVersion, 300*time.Millisecond)
				return m, tea.Batch(cmd, debounceCmd)
			}
			return m, cmd
		}
	}

	// Tree sub-mode specific handling (when focused on tree panel)
	if m.subMode == mode.SubModeTree && m.focus == FocusResults {
		switch {
		case key.Matches(msg, keys.Search.QuitConfirm):
			return m, func() tea.Msg { return mode.RequestQuitMsg{} }
		case key.Matches(msg, keys.Search.Quit):
			return m, tea.Quit
		case key.Matches(msg, keys.Search.Blur):
			return m, func() tea.Msg { return ExitToKanbanMsg{} }
		case key.Matches(msg, keys.Search.Help):
			m.help = m.help.SetMode(help.ModeSearchTree)
			m.view = ViewHelp
			return m, nil
		case key.Matches(msg, keys.Search.FocusSearch):
			// Switch from tree to list sub-mode
			m.subMode = mode.SubModeList
			m.focus = FocusSearch
			m.input.Focus()
			m.showSearchErr = false
			return m, nil
		case key.Matches(msg, keys.Search.Down):
			if m.tree != nil {
				m.tree.MoveCursor(1)
				m.updateDetailFromTree()
			}
			return m, nil
		case key.Matches(msg, keys.Search.Up):
			if m.tree != nil {
				m.tree.MoveCursor(-1)
				m.updateDetailFromTree()
			}
			return m, nil
		case key.Matches(msg, keys.Search.OpenTree):
			return m.refocusTree()
		case key.Matches(msg, keys.Search.TreeBack):
			return m.treeGoBack()
		case key.Matches(msg, keys.Search.TreeRoot):
			return m.treeGoToOriginal()
		case key.Matches(msg, keys.Search.TreeDir):
			return m.toggleTreeDirection()
		case key.Matches(msg, keys.Component.ModeToggle):
			return m.toggleTreeMode()
		case key.Matches(msg, keys.Search.SaveColumn):
			// Save current tree as column
			if m.tree == nil || m.treeRoot == nil {
				return m, func() tea.Msg {
					return mode.ShowToastMsg{Message: "No tree to save", Style: toaster.StyleWarn}
				}
			}
			// Capture tree state before showing picker
			issueID := m.treeRoot.ID
			treeMode := string(m.tree.Mode())

			// Show action picker
			m.picker = picker.NewWithConfig(picker.Config{
				Title: "Save tree view as column:",
				Options: []picker.Option{
					{Label: "Save to existing view", Value: "existing"},
					{Label: "Save to new view", Value: "new"},
				},
				OnSelect: func(opt picker.Option) tea.Msg {
					if opt.Value == "new" {
						return saveTreeActionNewViewMsg{
							issueID:  issueID,
							treeMode: treeMode,
						}
					}
					return saveTreeActionExistingViewMsg{
						issueID:  issueID,
						treeMode: treeMode,
					}
				},
				OnCancel: func() tea.Msg { return closeSaveViewMsg{} },
			}).SetSize(m.width, m.height).SetBoxWidth(30)
			m.view = ViewSaveAction
			return m, nil
		case key.Matches(msg, keys.Search.Right):
			// Move focus to details panel
			m.focus = FocusDetails
			return m, nil
		case key.Matches(msg, keys.Search.Yank):
			// Yank (copy) issue ID to clipboard
			return m.yankTreeIssueID()
		case key.Matches(msg, keys.Component.Tab, keys.Component.Next):
			m.focus = FocusDetails
			return m, nil
		case key.Matches(msg, keys.Component.Prev):
			m.focus = FocusDetails
			return m, nil
		}
	}

	// Not in search input - handle navigation and global keys
	switch {
	case key.Matches(msg, keys.Search.QuitConfirm):
		return m, func() tea.Msg { return mode.RequestQuitMsg{} }

	case key.Matches(msg, keys.Search.Quit):
		return m, tea.Quit

	case key.Matches(msg, keys.Search.Blur):
		// Exit search mode back to kanban
		return m, func() tea.Msg { return ExitToKanbanMsg{} }

	case key.Matches(msg, keys.Search.Help):
		m.help = m.help.SetMode(help.ModeSearch)
		m.view = ViewHelp
		return m, nil

	case key.Matches(msg, keys.DiffViewer.Open):
		// Open diff viewer overlay
		return m, func() tea.Msg {
			return diffviewer.ShowDiffViewerMsg{}
		}

	case key.Matches(msg, keys.Search.FocusSearch):
		// Focus search input
		m.focus = FocusSearch
		m.input.Focus()
		m.showSearchErr = false // Hide error while typing
		return m, nil

	case key.Matches(msg, keys.Search.SwitchMode):
		// Let app handle mode switch (ctrl+space)
		return m, nil

	case key.Matches(msg, keys.Search.SaveColumn):
		// Save current query as column
		query := m.input.Value()
		if query == "" {
			return m, func() tea.Msg { return mode.ShowToastMsg{Message: "Enter a query first", Style: toaster.StyleWarn} }
		}
		// Show action picker to choose between existing view or new view
		m.picker = picker.NewWithConfig(picker.Config{
			Title: "Save search query as column:",
			Options: []picker.Option{
				{Label: "Save to existing view", Value: "existing"},
				{Label: "Save to new view", Value: "new"},
			},
			OnSelect: func(opt picker.Option) tea.Msg {
				if opt.Value == "new" {
					return saveActionNewViewMsg{query: query}
				}
				return saveActionExistingViewMsg{query: query}
			},
			OnCancel: func() tea.Msg { return closeSaveViewMsg{} },
		}).SetSize(m.width, m.height).SetBoxWidth(30)
		m.view = ViewSaveAction
		return m, nil

	case key.Matches(msg, keys.Search.Left):
		// Move focus left
		if m.focus == FocusDetails {
			if m.details.IsOnLeftEdge() {
				// Already on left edge of details, move to results
				m.focus = FocusResults
			} else {
				// Delegate to details (move from deps pane to content)
				var cmd tea.Cmd
				m.details, cmd = m.details.Update(msg)
				return m, cmd
			}
		}
		return m, nil

	case key.Matches(msg, keys.Search.Right):
		// Move focus right
		switch m.focus {
		case FocusResults:
			m.focus = FocusDetails
		case FocusDetails:
			// Delegate to details (move from content to deps pane)
			var cmd tea.Cmd
			m.details, cmd = m.details.Update(msg)
			return m, cmd
		}
		return m, nil

	case key.Matches(msg, keys.Component.Next):
		// In tree sub-mode: cycle Results <-> Details (no search input)
		if m.subMode == mode.SubModeTree {
			switch m.focus {
			case FocusResults:
				m.focus = FocusDetails
			case FocusDetails:
				m.focus = FocusResults
			}
			return m, nil
		}
		// List sub-mode: cycle Search -> Results -> Details -> Search
		switch m.focus {
		case FocusSearch:
			m.input.Blur()
			m.focus = FocusResults
			m.showSearchErr = true
		case FocusResults:
			m.focus = FocusDetails
		case FocusDetails:
			m.focus = FocusSearch
			m.input.Focus()
			m.showSearchErr = false
		}
		return m, nil

	case key.Matches(msg, keys.Component.Prev):
		// In tree sub-mode: cycle Details <-> Results (no search input)
		if m.subMode == mode.SubModeTree {
			switch m.focus {
			case FocusResults:
				m.focus = FocusDetails
			case FocusDetails:
				m.focus = FocusResults
			}
			return m, nil
		}
		// List sub-mode: cycle Details -> Results -> Search -> Details
		switch m.focus {
		case FocusSearch:
			m.input.Blur()
			m.showSearchErr = true
			m.focus = FocusDetails
		case FocusDetails:
			m.focus = FocusResults
		case FocusResults:
			m.focus = FocusSearch
			m.input.Focus()
			m.showSearchErr = false
		}
		return m, nil

	case key.Matches(msg, keys.Component.Tab):
		// In tree sub-mode: cycle Results <-> Details (no search input)
		if m.subMode == mode.SubModeTree {
			switch m.focus {
			case FocusResults:
				m.focus = FocusDetails
			case FocusDetails:
				m.focus = FocusResults
			}
			return m, nil
		}
		// List sub-mode: cycle Search -> Results -> Details -> Search
		switch m.focus {
		case FocusSearch:
			m.input.Blur()
			m.focus = FocusResults
			m.showSearchErr = true
		case FocusResults:
			m.focus = FocusDetails
		case FocusDetails:
			m.focus = FocusSearch
			m.input.Focus()
			m.showSearchErr = false
		}
		return m, nil

	case key.Matches(msg, keys.Search.Down):
		return m.handleNavDown()

	case key.Matches(msg, keys.Search.Up):
		// On first result item, move to search input
		if m.focus == FocusResults && m.selectedIdx == 0 {
			m.focus = FocusSearch
			m.input.Focus()
			m.showSearchErr = false
			return m, nil
		}
		return m.handleNavUp()

	case key.Matches(msg, keys.Search.Yank):
		// Yank (copy) issue ID to clipboard
		if m.focus == FocusDetails {
			// Use issue ID from details view (may be a navigated dependency)
			return m.yankDetailsIssueID()
		}
		if m.focus == FocusResults {
			return m.yankIssueID()
		}
		return m, nil

	case key.Matches(msg, keys.Search.OpenTree):
		if m.focus == FocusResults {
			// Switch to tree sub-mode for selected issue
			return m.switchToTreeSubMode()
		}
		if m.focus == FocusDetails {
			// Open picker for selected field
			var cmd tea.Cmd
			m.details, cmd = m.details.Update(msg)
			return m, cmd
		}
		return m, nil

	case key.Matches(msg, keys.Component.EditAction):
		// Only handle in list pane; let details delegation handle when focused on details
		if m.focus == FocusResults {
			issue := m.getSelectedIssue()
			if issue != nil {
				return m, func() tea.Msg {
					return details.OpenEditMenuMsg{Issue: *issue}
				}
			}
			return m, nil
		}
		// Fall through to details delegation when focused on details

	case key.Matches(msg, keys.Component.DelAction):
		// Only handle in list pane (list sub-mode); tree sub-mode handles 'd' for direction toggle first
		if m.focus == FocusResults {
			issue := m.getSelectedIssue()
			if issue != nil {
				return m, func() tea.Msg {
					return details.DeleteIssueMsg{
						IssueID:   issue.ID,
						IssueType: issue.Type,
					}
				}
			}
			return m, nil
		}
		// Fall through to details delegation when focused on details
	}

	// Check user-defined actions (after built-in keys)
	// Only trigger when focused on results pane (covers both list and tree sub-modes)
	if m.focus == FocusResults {
		if action, _, ok := shared.MatchUserAction(msg, m.actions); ok {
			if issue := m.getSelectedIssue(); issue != nil {
				return m, shared.ExecuteAction(action, issue, m.services.WorkDir)
			}
			return m, func() tea.Msg {
				return mode.ShowToastMsg{Message: "No issue selected", Style: toaster.StyleWarn}
			}
		}
	}

	// Delegate remaining keys to details if focused there
	if m.focus == FocusDetails {
		var cmd tea.Cmd
		m.details, cmd = m.details.Update(msg)
		return m, cmd
	}

	return m, nil
}

// handleNavDown processes downward navigation.
func (m Model) handleNavDown() (Model, tea.Cmd) {
	if m.focus == FocusResults && len(m.results) > 0 {
		if m.selectedIdx < len(m.results)-1 {
			m.selectedIdx++
			m.resultsList.Select(m.selectedIdx)
			m.updateDetailPanel()
		}
	} else if m.focus == FocusDetails {
		var cmd tea.Cmd
		m.details, cmd = m.details.Update(tea.KeyMsg{Type: tea.KeyDown})
		return m, cmd
	}
	return m, nil
}

// handleNavUp processes upward navigation.
func (m Model) handleNavUp() (Model, tea.Cmd) {
	if m.focus == FocusResults && len(m.results) > 0 {
		if m.selectedIdx > 0 {
			m.selectedIdx--
			m.resultsList.Select(m.selectedIdx)
			m.updateDetailPanel()
		}
	} else if m.focus == FocusDetails {
		var cmd tea.Cmd
		m.details, cmd = m.details.Update(tea.KeyMsg{Type: tea.KeyUp})
		return m, cmd
	}
	return m, nil
}

// handleMouseClick handles left-click release events on issues and the search input.
func (m Model) handleMouseClick(msg tea.MouseMsg) (Model, tea.Cmd) {
	for _, pane := range []searchPane{searchPaneInput, searchPaneResults, searchPaneTree, searchPaneDetails} {
		zoneID := makeSearchPaneActionZoneID(pane)
		if z := zone.Get(zoneID); z != nil && z.InBounds(msg) {
			return m.toggleMaximizedPane(pane), nil
		}
	}

	// Click on search input focuses it
	if z := zone.Get(zoneSearchInput); z != nil && z.InBounds(msg) {
		m.focus = FocusSearch
		m.input.Focus()
		m.showSearchErr = false
		return m, nil
	}

	// Click on details panel focuses it
	if z := zone.Get(zoneSearchDetails); z != nil && z.InBounds(msg) {
		m.focus = FocusDetails
		m.input.Blur()
		return m, nil
	}

	switch m.subMode {
	case mode.SubModeList:
		// Check if click is within any registered issue zone in the results list
		for i, issue := range m.results {
			zoneID := makeSearchListZoneID(issue.ID)
			if z := zone.Get(zoneID); z != nil && z.InBounds(msg) {
				// Select the clicked issue
				m.selectedIdx = i
				m.resultsList.Select(i)
				m.focus = FocusResults
				m.updateDetailPanel()
				return m, nil
			}
		}

	case mode.SubModeTree:
		// Check if click is within any registered issue zone in the tree
		if m.tree != nil {
			for _, issueID := range m.tree.VisibleIssueIDs() {
				zoneID := makeSearchTreeZoneID(issueID)
				if z := zone.Get(zoneID); z != nil && z.InBounds(msg) {
					// Select the clicked issue in the tree
					m.tree.SelectByIssueID(issueID)
					m.focus = FocusResults
					m.updateDetailFromTree()
					return m, nil
				}
			}
		}
	}

	return m, nil
}

// updateDetailPanel updates the detail panel with the currently selected issue.
func (m *Model) updateDetailPanel() {
	if m.selectedIdx >= 0 && m.selectedIdx < len(m.results) {
		issue := m.results[m.selectedIdx]
		detailsWidth, detailsHeight := m.detailsPaneSize()

		// Preserve scroll position if viewing the same issue
		var prevOffset int
		var sameIssue bool
		if m.hasDetail {
			sameIssue = m.details.IssueID() == issue.ID
			if sameIssue {
				prevOffset = m.details.YOffset()
			}
		}

		m.details = details.New(issue, m.services.QueryExecutor, m.services.QueryHelpers, m.services.TaskExecutor).
			SetMarkdownStyle(m.services.Config.UI.MarkdownStyle).
			SetSize(max(detailsWidth-2, 1), max(detailsHeight-2, 1))

		// Restore scroll position for same issue
		if sameIssue {
			m.details = m.details.SetYOffset(prevOffset)
		}

		m.hasDetail = true
	}
}

// updateDetailFromTree updates the detail panel with the currently selected tree node.
func (m *Model) updateDetailFromTree() {
	if m.tree == nil {
		return
	}
	node := m.tree.SelectedNode()
	if node == nil {
		return
	}
	detailsWidth, detailsHeight := m.detailsPaneSize()

	// Preserve scroll position if viewing the same issue
	var prevOffset int
	var sameIssue bool
	if m.hasDetail {
		sameIssue = m.details.IssueID() == node.Issue.ID
		if sameIssue {
			prevOffset = m.details.YOffset()
		}
	}

	m.details = details.New(node.Issue, m.services.QueryExecutor, m.services.QueryHelpers, m.services.TaskExecutor).
		SetMarkdownStyle(m.services.Config.UI.MarkdownStyle).
		SetSize(max(detailsWidth-2, 1), max(detailsHeight-2, 1))

	// Restore scroll position for same issue
	if sameIssue {
		m.details = m.details.SetYOffset(prevOffset)
	}

	m.hasDetail = true
}

// refocusTree refocuses the tree on the currently selected node.
func (m Model) refocusTree() (Model, tea.Cmd) {
	if m.tree == nil {
		return m, nil
	}
	node := m.tree.SelectedNode()
	if node == nil || m.treeRoot == nil || node.Issue.ID == m.treeRoot.ID {
		return m, nil
	}

	// Update root for header display
	m.treeRoot = &node.Issue

	// Refocus tree (pushes old root to stack)
	if err := m.tree.Refocus(node.Issue.ID); err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Failed to refocus tree: " + err.Error(), Style: toaster.StyleError}
		}
	}

	// Update detail panel with new root
	m.updateDetailFromTree()

	return m, nil
}

// switchToTreeSubMode switches from list sub-mode to tree sub-mode for the selected issue.
func (m Model) switchToTreeSubMode() (Model, tea.Cmd) {
	issue := m.getSelectedIssue()
	if issue == nil {
		return m, nil
	}

	// Switch to tree sub-mode
	m.subMode = mode.SubModeTree
	m.treeRoot = issue

	// Load the tree for this issue
	return m, m.loadTree(issue.ID)
}

// treeGoBack navigates to the previous root in the tree history.
func (m Model) treeGoBack() (Model, tea.Cmd) {
	if m.tree == nil {
		return m, nil
	}

	needsRequery, requeryID := m.tree.GoBack()
	if needsRequery && requeryID != "" {
		// Parent not in cache, need to reload tree
		return m, m.loadTree(requeryID)
	}

	// Update header with new root
	if root := m.tree.Root(); root != nil {
		m.treeRoot = &root.Issue
	}

	// Update detail panel
	m.updateDetailFromTree()

	return m, nil
}

// treeGoToOriginal navigates to the original root of the tree.
func (m Model) treeGoToOriginal() (Model, tea.Cmd) {
	if m.tree == nil {
		return m, nil
	}

	if err := m.tree.GoToOriginal(); err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Failed to return to original: " + err.Error(), Style: toaster.StyleError}
		}
	}

	// Update header with original root
	if root := m.tree.Root(); root != nil {
		m.treeRoot = &root.Issue
	}

	// Update detail panel
	m.updateDetailFromTree()

	return m, nil
}

// toggleTreeDirection toggles the tree direction and reloads.
func (m Model) toggleTreeDirection() (Model, tea.Cmd) {
	if m.tree == nil || m.treeRoot == nil {
		return m, nil
	}

	// Toggle direction
	newDir := tree.DirectionDown
	if m.tree.Direction() == tree.DirectionDown {
		newDir = tree.DirectionUp
	}
	m.tree.SetDirection(newDir)

	// Reload tree with new direction
	return m, m.loadTree(m.treeRoot.ID)
}

// toggleTreeMode toggles between deps and children modes and reloads.
func (m Model) toggleTreeMode() (Model, tea.Cmd) {
	if m.tree == nil || m.treeRoot == nil {
		return m, nil
	}

	// Toggle mode
	m.tree.ToggleMode()

	// Reload tree with new mode
	return m, m.loadTree(m.treeRoot.ID)
}

// yankTreeIssueID copies the selected tree node's issue ID to clipboard.
func (m Model) yankTreeIssueID() (Model, tea.Cmd) {
	if m.tree == nil {
		return m, func() tea.Msg { return mode.ShowToastMsg{Message: "No tree loaded", Style: toaster.StyleError} }
	}

	node := m.tree.SelectedNode()
	if node == nil {
		return m, func() tea.Msg { return mode.ShowToastMsg{Message: "No issue selected", Style: toaster.StyleError} }
	}

	if err := m.services.Clipboard.Copy(node.Issue.ID); err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Clipboard error: " + err.Error(), Style: toaster.StyleError}
		}
	}

	return m, func() tea.Msg {
		return mode.ShowToastMsg{Message: "Copied: " + node.Issue.ID, Style: toaster.StyleSuccess}
	}
}

// getSelectedIssue returns a pointer to the currently selected issue, or nil if none.
func (m Model) getSelectedIssue() *task.Issue {
	// Tree sub-mode: get selected node's issue
	if m.subMode == mode.SubModeTree && m.tree != nil {
		if node := m.tree.SelectedNode(); node != nil {
			return &node.Issue
		}
		return nil
	}

	// List sub-mode: get from results
	if m.selectedIdx >= 0 && m.selectedIdx < len(m.results) {
		issue := m.results[m.selectedIdx]
		return &issue
	}
	return nil
}

// executeSearch runs the BQL query and returns results.
func (m Model) executeSearch() tea.Cmd {
	query := m.input.Value()
	executor := m.services.QueryExecutor

	return func() tea.Msg {
		start := time.Now()
		log.Debug(log.CatBQL, "Executing search", "query", query)
		issues, err := executor.Execute(query)
		log.Debug(log.CatBQL, "Search completed",
			"query", query,
			"resultCount", len(issues),
			"duration_ms", time.Since(start).Milliseconds(),
			"error", err)
		return searchResultsMsg{issues: issues, err: err}
	}
}

// loadTree creates a command to load tree data for an issue.
func (m Model) loadTree(rootID string) tea.Cmd {
	executor := m.services.QueryExecutor
	dir := tree.DirectionDown
	if m.tree != nil {
		dir = m.tree.Direction()
	}

	expandDir := "down"
	if dir == tree.DirectionUp {
		expandDir = "up"
	}
	query := fmt.Sprintf(`id = "%s" expand %s depth *`, rootID, expandDir)

	return func() tea.Msg {
		start := time.Now()
		log.Debug(log.CatTree, "Loading tree", "rootID", rootID, "direction", expandDir)
		issues, err := executor.Execute(query)
		log.Debug(log.CatTree, "Tree loaded",
			"rootID", rootID,
			"issueCount", len(issues),
			"duration_ms", time.Since(start).Milliseconds(),
			"error", err)
		return treeLoadedMsg{
			Issues: issues,
			RootID: rootID,
			Err:    err,
		}
	}
}

// handleSearchResults processes the search results message.
func (m Model) handleSearchResults(msg searchResultsMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.searchErr = msg.err
		// Clear results so stale data doesn't show, but keep detail panel
		// so user can still navigate to it with 'l'
		m.results = nil
		m.resultsList.SetItems([]list.Item{})
		return m, nil
	}

	m.searchErr = nil
	m.showSearchErr = false // Clear error display on successful search

	// Preserve selected issue ID before updating results
	var prevSelectedID string
	if m.selectedIdx >= 0 && m.selectedIdx < len(m.results) {
		prevSelectedID = m.results[m.selectedIdx].ID
	}

	m.results = msg.issues

	// Convert to list items
	items := make([]list.Item, len(msg.issues))
	for i, issue := range msg.issues {
		items[i] = issueItem{issue: issue}
	}
	m.resultsList.SetItems(items)

	// Try to preserve selection on same issue, fall back to first item
	if len(msg.issues) > 0 {
		newIdx := 0
		if prevSelectedID != "" {
			for i, issue := range msg.issues {
				if issue.ID == prevSelectedID {
					newIdx = i
					break
				}
			}
		}
		m.selectedIdx = newIdx
		m.resultsList.Select(newIdx)
		m.updateDetailPanel()
	} else {
		m.hasDetail = false
	}

	return m, nil
}

// handleTreeLoaded processes tree loading results and initializes the tree model.
func (m Model) handleTreeLoaded(msg treeLoadedMsg) (Model, tea.Cmd) {
	if msg.Err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Error loading tree: " + msg.Err.Error(), Style: toaster.StyleError}
		}
	}

	// Find root issue
	var root *task.Issue
	for i := range msg.Issues {
		if msg.Issues[i].ID == msg.RootID {
			root = &msg.Issues[i]
			break
		}
	}

	if root == nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Root issue not found: " + msg.RootID, Style: toaster.StyleError}
		}
	}

	// Build issue map for tree
	issueMap := make(map[string]*task.Issue, len(msg.Issues))
	for i := range msg.Issues {
		issueMap[msg.Issues[i].ID] = &msg.Issues[i]
	}

	// Determine direction and mode (preserve existing if tree exists, else defaults)
	dir := tree.DirectionDown
	treeMode := tree.ModeDeps
	var previousSelectedID string
	if m.tree != nil {
		dir = m.tree.Direction()
		treeMode = m.tree.Mode()
		// Save selected issue ID to restore cursor position after rebuild
		if node := m.tree.SelectedNode(); node != nil {
			previousSelectedID = node.Issue.ID
		}
	}

	// Initialize tree model
	m.treeRoot = root
	clock := m.services.Clock
	m.tree = tree.New(msg.RootID, issueMap, dir, treeMode, clock)

	// Enable zone marking for mouse click support
	m.tree.SetZonePrefix(zoneSearchTreePrefix)

	// Set tree size based on available space (must be done before restoring cursor)
	treeWidth, treeHeight := m.treePaneSize()
	m.tree.SetSize(max(treeWidth-2, 1), max(treeHeight-2, 1))

	// Restore cursor to previously selected issue if it exists in new tree
	if previousSelectedID != "" {
		m.tree.SelectByIssueID(previousSelectedID)
	}

	// Update details panel with selected node
	m.updateDetailFromTree()

	return m, nil
}

// navigateToDependency loads and displays a dependency issue in the details panel.
func (m Model) navigateToDependency(issueID string) (Model, tea.Cmd) {
	if m.services.QueryExecutor == nil {
		return m, nil
	}

	// Load the issue by ID using query executor
	if m.services.QueryHelpers == nil {
		return m, nil
	}
	query := m.services.QueryHelpers.BuildIDQuery([]string{issueID})
	issues, err := m.services.QueryExecutor.Execute(query)
	if err != nil || len(issues) == 0 {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Issue not found: " + issueID, Style: toaster.StyleError}
		}
	}

	issue := issues[0]

	// Update the details panel with this issue
	detailsWidth, detailsHeight := m.detailsPaneSize()
	m.details = details.New(issue, m.services.QueryExecutor, m.services.QueryHelpers, m.services.TaskExecutor).
		SetMarkdownStyle(m.services.Config.UI.MarkdownStyle).
		SetSize(max(detailsWidth-2, 1), max(detailsHeight-2, 1))
	m.hasDetail = true

	// Try to find and select this issue in the results list
	if m.subMode == mode.SubModeList {
		for i, result := range m.results {
			if result.ID == issueID {
				m.selectedIdx = i
				m.resultsList.Select(i)
				break
			}
		}
	}

	// If in tree mode, select the node in the tree
	if m.subMode == mode.SubModeTree && m.tree != nil {
		m.tree.SelectByIssueID(issueID)
	}

	return m, nil
}

// renderMainView renders the main pane layout, stacking vertically on narrow terminals.
func (m Model) renderMainView() string {
	switch m.effectiveMaximizedPane() {
	case searchPaneInput:
		_, height := m.inputPaneSize()
		return zone.Mark(zoneSearchInput, m.renderInputPanel(m.width, height))
	case searchPaneResults:
		_, height := m.resultsPaneSize()
		return m.renderResultsPanel(m.width, height)
	case searchPaneTree:
		_, height := m.treePaneSize()
		return m.renderTreePane(m.width, height)
	case searchPaneDetails:
		_, height := m.detailsPaneSize()
		return zone.Mark(zoneSearchDetails, m.renderRightPanel(m.width, height))
	}

	layout := m.mainPaneLayout()

	// Left panel: search + results
	leftPanel := m.renderLeftPanel(layout.leftWidth, layout.leftHeight)

	// Right panel: details
	rightPanel := zone.Mark(zoneSearchDetails, m.renderRightPanel(layout.rightWidth, layout.rightHeight))

	if layout.stacked {
		gapBlock := strings.Repeat("\n", max(layout.gap-1, 0))
		return lipgloss.JoinVertical(
			lipgloss.Left,
			leftPanel,
			gapBlock,
			rightPanel,
		)
	}

	return lipgloss.JoinHorizontal(
		lipgloss.Top,
		leftPanel,
		strings.Repeat(" ", layout.gap),
		rightPanel,
	)
}

// renderLeftPanel renders the left panel, switching between list and tree sub-modes.
func (m Model) renderLeftPanel(width, height int) string {
	switch m.subMode {
	case mode.SubModeTree:
		return m.renderTreeLeftPanel(width, height)
	default:
		return m.renderListLeftPanel(width, height)
	}
}

func (m Model) renderInputPanel(width, height int) string {
	return panes.BorderedPane(panes.BorderConfig{
		Content:            m.input.View(),
		Width:              width,
		Height:             height,
		TopLeft:            "BQL Search",
		BottomLeft:         m.input.ModeIndicator(),
		HeaderAction:       m.headerAction(searchPaneInput),
		Focused:            m.focus == FocusSearch,
		TitleColor:         styles.OverlayTitleColor,
		FocusedBorderColor: styles.BorderHighlightFocusColor,
	})
}

// renderListLeftPanel renders the left panel with search input and results (list sub-mode).
func (m Model) renderListLeftPanel(width, height int) string {
	var sb strings.Builder

	inputHeight := m.inputPanelHeight()
	resultsHeight := max(height-inputHeight, 1)

	sb.WriteString(zone.Mark(zoneSearchInput, m.renderInputPanel(width, inputHeight)))
	sb.WriteString("\n")
	sb.WriteString(m.renderResultsPanel(width, resultsHeight))

	return sb.String()
}

func (m Model) renderResultsPanel(width, height int) string {
	var resultsContent string
	if m.searchErr != nil && m.showSearchErr {
		errStyle := lipgloss.NewStyle().
			Foreground(styles.StatusErrorColor).
			Padding(1, 2)
		resultsContent = errStyle.Render("Error: " + m.searchErr.Error())
	} else if len(m.results) == 0 && m.input.Value() != "" {
		emptyStyle := lipgloss.NewStyle().
			Foreground(styles.TextSecondaryColor).
			Italic(true).
			Padding(1, 2)
		resultsContent = emptyStyle.Render("No results found")
	} else if len(m.results) > 0 {
		resultsContent = m.resultsList.View()
	} else {
		emptyStyle := lipgloss.NewStyle().
			Foreground(styles.TextSecondaryColor).
			Italic(true).
			Padding(1, 2)
		resultsContent = emptyStyle.Render("Enter a BQL query to search")
	}

	var resultsCount string
	if len(m.results) > 0 {
		resultsCount = fmt.Sprintf("Count: %d", len(m.results))
	}

	return panes.BorderedPane(panes.BorderConfig{
		Content:            resultsContent,
		Width:              width,
		Height:             height,
		TopRight:           resultsCount,
		HeaderAction:       m.headerAction(searchPaneResults),
		Focused:            m.focus == FocusResults,
		TitleColor:         styles.OverlayTitleColor,
		FocusedBorderColor: styles.BorderHighlightFocusColor,
	})
}

// renderRightPanel renders the right panel with issue details.
func (m Model) renderRightPanel(width, height int) string {
	var content string
	if !m.hasDetail {
		// Empty state
		emptyStyle := lipgloss.NewStyle().
			Foreground(styles.TextSecondaryColor).
			Padding(1, 2)
		content = emptyStyle.Render("Select an issue to view details")
	} else {
		content = m.details.View()
	}

	// Wrap in titled border
	return panes.BorderedPane(panes.BorderConfig{
		Content:            content,
		Width:              width,
		Height:             height,
		TopLeft:            "Issue Details",
		HeaderAction:       m.headerAction(searchPaneDetails),
		Focused:            m.focus == FocusDetails,
		TitleColor:         styles.OverlayTitleColor,
		FocusedBorderColor: styles.BorderHighlightFocusColor,
	})
}

// renderCompactProgress renders a compact progress bar with percentage and counts.
func renderCompactProgress(closed, total int) string {
	if total == 0 {
		return ""
	}
	percent := float64(closed) / float64(total) * 100
	barWidth := 15
	filledWidth := int(float64(barWidth) * float64(closed) / float64(total))

	filledStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)
	emptyStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)

	filled := filledStyle.Render(strings.Repeat("█", filledWidth))
	empty := emptyStyle.Render(strings.Repeat("░", barWidth-filledWidth))

	return fmt.Sprintf("%s%s %.0f%% (%d/%d)", filled, empty, percent, closed, total)
}

func (m Model) renderTreePane(width, height int) string {
	var content string
	if m.tree != nil {
		content = m.tree.View()
	} else {
		emptyStyle := lipgloss.NewStyle().
			Foreground(styles.TextSecondaryColor).
			Italic(true).
			PaddingLeft(1)
		content = emptyStyle.Render("Loading tree...")
	}

	// Left title: direction and mode indicators
	dir := "↓ down"
	if m.tree != nil && m.tree.Direction() == tree.DirectionUp {
		dir = "↑ up"
	}
	mode := "deps"
	if m.tree != nil && m.tree.Mode() == tree.ModeChildren {
		mode = "children"
	}
	leftTitle := fmt.Sprintf("Tree (%s) (%s)", dir, mode)

	// Right title: progress bar
	var rightTitle string
	if m.tree != nil && m.tree.Root() != nil {
		closed, total := m.tree.Root().CalculateProgress()
		rightTitle = renderCompactProgress(closed, total)
	}

	return panes.BorderedPane(panes.BorderConfig{
		Content:            content,
		Width:              width,
		Height:             height,
		TopLeft:            leftTitle,
		TopRight:           rightTitle,
		HeaderAction:       m.headerAction(searchPaneTree),
		Focused:            m.focus == FocusResults, // Tree panel uses "results" focus
		TitleColor:         styles.OverlayTitleColor,
		FocusedBorderColor: styles.BorderHighlightFocusColor,
	})
}

// renderTreeLeftPanel renders the left panel with tree content (tree sub-mode).
func (m Model) renderTreeLeftPanel(width, height int) string {
	return m.renderTreePane(width, height)
}

// Message types

// searchResultsMsg carries the results of a BQL query.
type searchResultsMsg struct {
	issues []task.Issue
	err    error
}

// treeLoadedMsg carries the results of loading a tree for an issue.
type treeLoadedMsg struct {
	Issues []task.Issue
	RootID string
	Err    error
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

// saveActionExistingViewMsg is produced when "existing view" is selected in save action picker.
type saveActionExistingViewMsg struct {
	query string
}

// saveActionNewViewMsg is produced when "new view" is selected in save action picker.
type saveActionNewViewMsg struct {
	query string
}

// debounceSearchMsg triggers a search after debounce delay.
type debounceSearchMsg struct {
	version int // Only execute if this matches current searchVersion
}

// SaveSearchAsColumnMsg is sent when user saves a search as a column.
// This bubbles up to the app level for config persistence.
type SaveSearchAsColumnMsg struct {
	ColumnName  string
	Color       string
	Query       string
	ViewIndices []int
}

// SaveSearchToNewViewMsg is sent when user creates a new view from search.
// This bubbles up to the app level for config persistence.
type SaveSearchToNewViewMsg struct {
	ViewName   string
	ColumnName string
	Color      string
	Query      string
}

// SaveTreeToNewViewMsg creates a new view with a tree column.
// This bubbles up to the app level for config persistence.
type SaveTreeToNewViewMsg struct {
	ViewName   string
	ColumnName string
	Color      string
	IssueID    string
	TreeMode   string
}

// SaveTreeAsColumnMsg adds a tree column to existing views.
// This bubbles up to the app level for config persistence.
type SaveTreeAsColumnMsg struct {
	ColumnName  string
	Color       string
	IssueID     string
	TreeMode    string
	ViewIndices []int
}

// ExitToKanbanMsg requests switching back to kanban mode.
// This is sent when the user presses ESC in the main search view (not in an overlay).
type ExitToKanbanMsg struct{}

// PostDeleteRefreshMsg requests the app flush BQL/dep-graph caches after an
// issue deletion in search mode, then call back into HandlePostDeleteRefresh
// so the search results are re-queried with fresh data.
type PostDeleteRefreshMsg struct {
	ParentID    string // Parent of deleted issue (for tree re-rooting)
	WasTreeRoot bool   // True if the deleted issue was the tree root
}

// EnterMsg requests entering search mode with the given configuration.
// This is sent by app.go when switching to search mode.
type EnterMsg struct {
	SubMode mode.SubMode
	Query   string // For list sub-mode
	IssueID string // For tree sub-mode
}

// Async commands

// debounceSearch creates a command that waits then triggers a search.
func debounceSearch(version int, delay time.Duration) tea.Cmd {
	return tea.Tick(delay, func(t time.Time) tea.Msg {
		return debounceSearchMsg{version: version}
	})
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

// HandleDBChanged processes database change notifications from the app.
// This is called by app.go when the centralized watcher detects changes.
// The app handles re-subscription; this method just triggers the refresh.
func (m Model) HandleDBChanged() (Model, tea.Cmd) {
	switch m.subMode {
	case mode.SubModeTree:
		// Reload tree with current root
		if m.treeRoot != nil {
			return m, m.loadTree(m.treeRoot.ID)
		}
		return m, nil
	default:
		// Re-execute current search for list sub-mode
		return m, m.executeSearch()
	}
}

// Message handlers

// handleIssueSaved processes the consolidated issue save result.
func (m Model) handleIssueSaved(msg issueSavedMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Save failed: " + msg.err.Error(), Style: toaster.StyleError}
		}
	}

	// Patch local results array for responsiveness
	for i, issue := range m.results {
		if issue.ID == msg.issueID {
			if msg.opts.Title != nil {
				m.results[i].TitleText = *msg.opts.Title
			}
			if msg.opts.Description != nil {
				m.results[i].DescriptionText = *msg.opts.Description
			}
			if msg.opts.Notes != nil {
				m.results[i].Notes = *msg.opts.Notes
			}
			if msg.opts.Priority != nil {
				m.results[i].Priority = *msg.opts.Priority
			}
			if msg.opts.Status != nil {
				m.results[i].Status = *msg.opts.Status
			}
			if msg.opts.Labels != nil {
				m.results[i].Labels = *msg.opts.Labels
			}
			break
		}
	}

	// Update the details panel to reflect saved changes
	if msg.opts.Priority != nil {
		m.details = m.details.UpdatePriority(*msg.opts.Priority)
	}
	if msg.opts.Status != nil {
		m.details = m.details.UpdateStatus(*msg.opts.Status)
	}
	if msg.opts.Labels != nil {
		m.details = m.details.UpdateLabels(*msg.opts.Labels)
	}

	// Refresh list items since issueItem holds Issue by value
	m.refreshResultsListItems()

	return m, func() tea.Msg {
		return mode.ShowToastMsg{Message: "Issue updated", Style: toaster.StyleSuccess}
	}
}

// handleCommentAdded refreshes the affected issue across search results, tree state,
// and the details panel after a successful comment creation.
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
	} else if m.hasDetail && m.details.IssueID() == msg.issueID {
		refreshed = m.details.Issue()
		ok = true
	} else {
		for i := range m.results {
			if m.results[i].ID == msg.issueID {
				refreshed = m.results[i]
				ok = true
				break
			}
		}
	}

	if ok {
		if msg.refreshErr == nil {
			refreshed.Comments = msg.comments
			refreshed.CommentCount = len(msg.comments)
		} else if msg.issue == nil {
			refreshed.CommentCount++
		}
		m.replaceIssue(refreshed)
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

func (m *Model) replaceIssue(issue task.Issue) {
	updatedResults := false
	for i := range m.results {
		if m.results[i].ID == issue.ID {
			m.results[i] = issue
			updatedResults = true
			break
		}
	}
	if updatedResults {
		m.refreshResultsListItems()
	}

	if m.tree != nil {
		selectedID := ""
		if node := m.tree.SelectedNode(); node != nil {
			selectedID = node.Issue.ID
		}
		if m.tree.SelectByIssueID(issue.ID) {
			if node := m.tree.SelectedNode(); node != nil {
				node.Issue = issue
			}
			if selectedID != "" && selectedID != issue.ID {
				m.tree.SelectByIssueID(selectedID)
			}
		}
	}

	if m.hasDetail && m.details.IssueID() == issue.ID {
		m.details = m.details.ReplaceIssue(issue)
	}
}

func (m *Model) refreshResultsListItems() {
	items := make([]list.Item, len(m.results))
	for i, issue := range m.results {
		items[i] = issueItem{issue: issue}
	}
	m.resultsList.SetItems(items)
	if m.selectedIdx >= 0 && m.selectedIdx < len(m.results) {
		m.resultsList.Select(m.selectedIdx)
	}
}

// yankIssueID copies the selected issue ID to clipboard.
func (m Model) yankIssueID() (Model, tea.Cmd) {
	if m.selectedIdx < 0 || m.selectedIdx >= len(m.results) {
		return m, func() tea.Msg { return mode.ShowToastMsg{Message: "No issue selected", Style: toaster.StyleError} }
	}

	issue := m.results[m.selectedIdx]
	if err := m.services.Clipboard.Copy(issue.ID); err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Clipboard error: " + err.Error(), Style: toaster.StyleError}
		}
	}

	return m, func() tea.Msg { return mode.ShowToastMsg{Message: "Copied: " + issue.ID, Style: toaster.StyleSuccess} }
}

// yankDetailsIssueID copies the issue ID from the details view to clipboard.
// This handles the case where the user has navigated into a dependency.
func (m Model) yankDetailsIssueID() (Model, tea.Cmd) {
	issueID := m.details.IssueID()
	if issueID == "" {
		return m, func() tea.Msg { return mode.ShowToastMsg{Message: "No issue selected", Style: toaster.StyleError} }
	}

	if err := m.services.Clipboard.Copy(issueID); err != nil {
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Clipboard error: " + err.Error(), Style: toaster.StyleError}
		}
	}

	return m, func() tea.Msg { return mode.ShowToastMsg{Message: "Copied: " + issueID, Style: toaster.StyleSuccess} }
}

// Zone ID prefixes for mouse click detection.
// Search mode uses unique prefixes to avoid collisions with board zones.
const (
	zoneSearchInput      = "search:input"
	zoneSearchDetails    = "search:details"
	zoneSearchListPrefix = "search:list:"
	zoneSearchTreePrefix = "search:tree:"
	zoneSearchActionBase = "search:action:"
)

// makeSearchListZoneID creates a zone ID for an issue in the search results list.
func makeSearchListZoneID(issueID string) string {
	return zoneSearchListPrefix + issueID
}

// makeSearchTreeZoneID creates a zone ID for an issue in the search tree.
func makeSearchTreeZoneID(issueID string) string {
	return zoneSearchTreePrefix + issueID
}

func makeSearchPaneActionZoneID(pane searchPane) string {
	switch pane {
	case searchPaneInput:
		return zoneSearchActionBase + "input"
	case searchPaneResults:
		return zoneSearchActionBase + "results"
	case searchPaneTree:
		return zoneSearchActionBase + "tree"
	case searchPaneDetails:
		return zoneSearchActionBase + "details"
	default:
		return zoneSearchActionBase + "unknown"
	}
}

// issueItem wraps task.Issue for the list component.
type issueItem struct {
	issue task.Issue
}

// FilterValue implements list.Item interface.
func (i issueItem) FilterValue() string { return i.issue.TitleText }

// issueDelegate renders issues in board style.
type issueDelegate struct {
	clock shared.Clock
}

func newIssueDelegate() issueDelegate {
	return issueDelegate{clock: shared.RealClock{}}
}

func newIssueDelegateWithClock(clock shared.Clock) issueDelegate {
	return issueDelegate{clock: clock}
}

// Height returns the height of a single list item.
func (d issueDelegate) Height() int { return 1 }

// Spacing returns the spacing between list items.
func (d issueDelegate) Spacing() int { return 0 }

// Update handles updates for list items (no-op for read-only display).
func (d issueDelegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }

// Render renders a single list item.
func (d issueDelegate) Render(w io.Writer, m list.Model, index int, item list.Item) {
	issue := item.(issueItem).issue
	width := m.Width()

	// Format: > [T][P2][id] Title...          10h ago 💬 3
	selected := index == m.Index()

	prefix := " "
	if selected {
		prefix = styles.SelectionIndicatorStyle.Render(">")
	}

	// Use shared issuebadge component for type/priority/id
	badge := issuebadge.RenderBadge(issue)

	// Build left prefix (before title)
	leftPrefix := prefix + badge + " "

	// Build right metadata: comment indicator + timestamp (comments first for alignment)
	metaStyle := lipgloss.NewStyle().Foreground(styles.TextSecondaryColor)
	timestamp := shared.FormatRelativeTimeWithClock(issue.CreatedAt, d.clock)
	commentInd := styles.FormatCommentIndicator(issue.CommentCount)

	rightMeta := timestamp
	if commentInd != "" {
		rightMeta = commentInd + " " + timestamp
	}
	rightRendered := metaStyle.Render(rightMeta)

	// Calculate available width for title
	leftPrefixWidth := lipgloss.Width(leftPrefix)
	rightWidth := lipgloss.Width(rightRendered)
	availableWidth := width - leftPrefixWidth - rightWidth - 1 // -1 for spacing

	// Truncate title if needed
	title := issue.TitleText
	if availableWidth > 0 && lipgloss.Width(title) > availableWidth {
		title = styles.TruncateString(title, availableWidth)
	} else if availableWidth <= 0 {
		// Very narrow: show minimal title and truncate metadata if needed
		title = ""
		maxRight := width - leftPrefixWidth - 1 // -1 for minimal spacing
		if maxRight > 0 && rightWidth > maxRight {
			rightMeta = styles.TruncateString(rightMeta, maxRight)
			rightRendered = metaStyle.Render(rightMeta)
			rightWidth = lipgloss.Width(rightRendered)
		} else if maxRight <= 0 {
			// Extremely narrow: omit metadata entirely
			rightRendered = ""
			rightWidth = 0
		}
	}

	// Calculate padding to right-align metadata
	contentWidth := leftPrefixWidth + lipgloss.Width(title)
	padding := max(1, width-contentWidth-rightWidth)

	line := fmt.Sprintf("%s%s%s%s",
		leftPrefix,
		title,
		strings.Repeat(" ", padding),
		rightRendered,
	)

	// Wrap with zone mark for mouse click detection
	zoneID := makeSearchListZoneID(issue.ID)
	_, _ = fmt.Fprint(w, zone.Mark(zoneID, line))
}

// openDeleteConfirm opens the delete confirmation modal.
func (m Model) openDeleteConfirm(msg details.DeleteIssueMsg) (Model, tea.Cmd) {
	// Find the issue to delete
	var issue *task.Issue
	for i := range m.results {
		if m.results[i].ID == msg.IssueID {
			issue = &m.results[i]
			break
		}
	}
	if issue == nil {
		// Try loading from executor
		if m.services.QueryExecutor != nil && m.services.QueryHelpers != nil {
			query := m.services.QueryHelpers.BuildIDQuery([]string{msg.IssueID})
			issues, err := m.services.QueryExecutor.Execute(query)
			if err == nil && len(issues) == 1 {
				issue = &issues[0]
			}
		}
	}
	if issue == nil {
		return m, nil
	}

	m.modal, m.deleteIssueIDs = shared.CreateDeleteModal(issue, m.services.QueryExecutor)
	m.modal.SetSize(m.width, m.height)
	m.selectedIssue = issue
	m.view = ViewDeleteConfirm
	return m, m.modal.Init()
}

// handleModalSubmit processes modal confirmation.
func (m Model) handleModalSubmit(_ modal.SubmitMsg) (Model, tea.Cmd) {
	if m.view == ViewDeleteConfirm {
		if m.selectedIssue != nil {
			issueIDs := m.deleteIssueIDs
			parentID := m.selectedIssue.ParentID
			// Determine if this is the tree root being deleted
			wasTreeRoot := m.subMode == mode.SubModeTree &&
				m.treeRoot != nil &&
				m.selectedIssue.ID == m.treeRoot.ID
			m.selectedIssue = nil
			m.deleteIssueIDs = nil
			return m, m.deleteIssueCmd(issueIDs, parentID, wasTreeRoot)
		}
		m.view = ViewSearch
		m.deleteIssueIDs = nil
		return m, nil
	}
	return m, nil
}

// handleModalCancel processes modal cancellation.
func (m Model) handleModalCancel() (Model, tea.Cmd) {
	if m.view == ViewDeleteConfirm {
		m.view = ViewSearch
		m.selectedIssue = nil
		m.deleteIssueIDs = nil
		return m, nil
	}
	return m, nil
}

// handleIssueDeleted processes issue deletion results.
// On success, emits PostDeleteRefreshMsg so the app can flush BQL/dep-graph
// caches before the search results are re-queried.
func (m Model) handleIssueDeleted(msg issueDeletedMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.view = ViewSearch
		m.selectedIssue = nil
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: "Error: " + msg.err.Error(), Style: toaster.StyleError}
		}
	}

	m.view = ViewSearch
	m.selectedIssue = nil

	// Emit PostDeleteRefreshMsg so the app flushes caches before we re-query.
	return m, func() tea.Msg {
		return PostDeleteRefreshMsg{
			ParentID:    msg.parentID,
			WasTreeRoot: msg.wasTreeRoot,
		}
	}
}

// HandlePostDeleteRefresh re-queries search results after the app has flushed
// BQL/dep-graph caches following an issue deletion.
func (m Model) HandlePostDeleteRefresh(parentID string, wasTreeRoot bool) (Model, tea.Cmd) {
	// Tree sub-mode: refresh tree or exit to kanban
	if m.subMode == mode.SubModeTree {
		if wasTreeRoot {
			if parentID != "" {
				// Re-root tree to parent
				return m, tea.Batch(
					m.loadTree(parentID),
					func() tea.Msg { return mode.ShowToastMsg{Message: "Issue deleted", Style: toaster.StyleSuccess} },
				)
			}
			// No parent - exit to kanban
			return m, tea.Batch(
				func() tea.Msg { return ExitToKanbanMsg{} },
				func() tea.Msg { return mode.ShowToastMsg{Message: "Issue deleted", Style: toaster.StyleSuccess} },
			)
		}
		// Non-root deleted - refresh with same root
		return m, tea.Batch(
			m.loadTree(m.treeRoot.ID),
			func() tea.Msg { return mode.ShowToastMsg{Message: "Issue deleted", Style: toaster.StyleSuccess} },
		)
	}

	// List sub-mode: re-execute search
	return m, tea.Batch(
		m.executeSearch(),
		func() tea.Msg { return mode.ShowToastMsg{Message: "Issue deleted", Style: toaster.StyleSuccess} },
	)
}

// handleActionExecuted processes user action execution results.
// Shows an error toast if the action failed to start; otherwise silent.
func (m Model) handleActionExecuted(msg shared.ActionExecutedMsg) (Model, tea.Cmd) {
	if msg.Err != nil {
		errorMessage := msg.Name
		if errorMessage != "" {
			errorMessage += ": "
		}
		errorMessage += msg.Err.Error()
		return m, func() tea.Msg {
			return mode.ShowToastMsg{Message: errorMessage, Style: toaster.StyleError}
		}
	}
	return m, nil
}

// Message types for delete operations

type issueDeletedMsg struct {
	issueID     string
	parentID    string // Parent of deleted issue (for re-rooting tree)
	wasTreeRoot bool   // True if deleted issue was tree root
	err         error
}

func (m Model) deleteIssueCmd(issueIDs []string, parentID string, wasTreeRoot bool) tea.Cmd {
	return func() tea.Msg {
		if len(issueIDs) == 0 {
			return issueDeletedMsg{parentID: parentID, wasTreeRoot: wasTreeRoot, err: nil}
		}
		err := m.services.TaskExecutor.DeleteIssues(issueIDs)
		return issueDeletedMsg{
			issueID:     issueIDs[0],
			parentID:    parentID,
			wasTreeRoot: wasTreeRoot,
			err:         err,
		}
	}
}
