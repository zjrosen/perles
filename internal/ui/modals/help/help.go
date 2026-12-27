// Package help contains the help overlay component.
package help

import (
	"strings"

	"github.com/zjrosen/perles/internal/flags"
	"github.com/zjrosen/perles/internal/keys"
	"github.com/zjrosen/perles/internal/ui/shared/overlay"
	"github.com/zjrosen/perles/internal/ui/styles"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/lipgloss"
)

// BQLField represents a BQL field with its name and valid values.
type BQLField struct {
	Name   string
	Values string
}

// BQLOperator represents a BQL operator with its symbol and description.
type BQLOperator struct {
	Symbol string
	Desc   string
}

// BQLFields returns the list of BQL fields for help text.
func BQLFields() []BQLField {
	return []BQLField{
		{Name: "status", Values: "open, in_progress, blocked, deferred, closed, pinned, hooked, custom"},
		{Name: "type", Values: "bug, feature, task, epic, chore, decision, spike, story, milestone, message, molecule, gate, event, custom"},
		{Name: "priority", Values: "p0, p1, p2, p3, p4"},
		{Name: "blocked", Values: "true, false"},
		{Name: "ready", Values: "true, false"},
		{Name: "pinned", Values: "true, false"},
		{Name: "is_template", Values: "true, false"},
		{Name: "label", Values: "string (use ~ for contains)"},
		{Name: "title", Values: "string (use ~ for contains)"},
		{Name: "description", Values: "string (use ~ for contains)"},
		{Name: "design", Values: "string (use ~ for contains)"},
		{Name: "notes", Values: "string (use ~ for contains)"},
		{Name: "acceptance_criteria", Values: "string (use ~ for contains)"},
		{Name: "close_reason", Values: "string (use ~ for contains)"},
		{Name: "id", Values: "string"},
		{Name: "assignee", Values: "string"},
		{Name: "owner", Values: "string"},
		{Name: "sender", Values: "string"},
		{Name: "created_by", Values: "string"},
		{Name: "mol_type", Values: "string"},
		{Name: "created", Values: "date (now, today, yesterday, -7d)"},
		{Name: "updated", Values: "date (now, today, yesterday, -7d)"},
		{Name: "started", Values: "date (now, today, yesterday, -7d)"},
		{Name: "closed", Values: "date (now, today, yesterday, -7d)"},
		{Name: "due", Values: "date (now, today, yesterday, -7d)"},
		{Name: "defer_until", Values: "date (now, today, yesterday, -7d)"},
	}
}

// BQLFieldLabelWidth returns the label column width that fits the longest
// BQL field name plus one space of padding.
func BQLFieldLabelWidth() int {
	width := 0
	for _, f := range BQLFields() {
		width = max(width, lipgloss.Width(f.Name))
	}
	return width + 1
}

// RenderBQLFieldRow renders one field row as a fixed-width label followed by
// its values, wrapping the values onto continuation lines (aligned under the
// first value) when they are wider than valueWidth. A valueWidth <= 0
// disables wrapping.
func RenderBQLFieldRow(labelStyle, valueStyle lipgloss.Style, labelWidth, valueWidth int, name, values string) string {
	label := labelStyle.Width(labelWidth).Render(name)
	if valueWidth > 0 {
		valueStyle = valueStyle.Width(valueWidth)
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, label, valueStyle.Render(values))
}

// BQLOperators returns the list of BQL operators for help text.
func BQLOperators() []BQLOperator {
	return []BQLOperator{
		{Symbol: "=  !=", Desc: "equality"},
		{Symbol: "<  >  <=  >=", Desc: "comparison (priority, dates)"},
		{Symbol: "~  !~", Desc: "contains / not contains (strings)"},
		{Symbol: "in (a, b, c)", Desc: "match any value"},
		{Symbol: "and  or  not", Desc: "logical"},
		{Symbol: "expand", Desc: "include related: up, down, all"},
		{Symbol: "depth", Desc: "expansion levels: 1-10, or * (unlimited)"},
	}
}

// BQLExamples returns example BQL queries for help text.
func BQLExamples() []string {
	return []string{
		"status = open",
		"status = open and ready = true",
		"type = bug and priority <= p1",
		"type in (bug, task) and status != closed",
		`title ~ "auth" or label ~ "security"`,
		"created >= -7d order by priority",
		"status = open and defer_until > now",
		"blocked = false and priority = p0",
		"type = epic expand down",
		"type = epic expand down depth *",
		"id = x expand up",
		`metadata.team = "backend"`,
		"metadata.component != nil",
		`type = task and metadata.team = "backend"`,
	}
}

// compactBQLExamples is the subset of examples shown in the Search help
// overlay (simple ones are skipped to keep it compact).
var compactBQLExamples = []string{
	"status = open and ready = true",
	"type in (bug, task) and status != closed",
	"status = open and defer_until > now",
	"created >= -7d order by priority",
	"type = epic expand down",
}

var (
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(styles.OverlayTitleColor).
			PaddingLeft(2)

	dividerStyle = lipgloss.NewStyle().
			Foreground(styles.OverlayBorderColor)

	sectionStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(styles.OverlayTitleColor).
			MarginTop(1)

	keyStyle = lipgloss.NewStyle().
			Foreground(styles.TextSecondaryColor).
			Width(11)

	descStyle = lipgloss.NewStyle().
			Foreground(styles.TextDescriptionColor)

	boxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(styles.OverlayBorderColor)

	contentStyle = lipgloss.NewStyle().
			Padding(0, 2)

	footerStyle = lipgloss.NewStyle().
			Foreground(styles.TextMutedColor).
			MarginTop(1)
)

// HelpMode indicates which mode's help to display.
type HelpMode int

const (
	ModeKanban HelpMode = iota
	ModeSearch
	ModeSearchTree // Tree sub-mode within search
	ModeDashboard  // Dashboard mode
)

// UserAction represents a user-defined action for display in the help overlay.
type UserAction struct {
	Key         string // Display key (e.g., "1", "f1", "ctrl+1")
	Description string // Human-readable description
}

// Model holds the help view state.
type Model struct {
	mode        HelpMode
	width       int
	height      int
	flags       *flags.Registry
	userActions []UserAction // User-defined actions for kanban mode
}

// New creates a new help view for kanban mode.
func New() Model {
	return Model{
		mode: ModeKanban,
	}
}

// WithFlags sets the feature flags registry for conditional rendering.
func (m Model) WithFlags(f *flags.Registry) Model {
	m.flags = f
	return m
}

// WithUserActions sets the user-defined actions to display in kanban help.
func (m Model) WithUserActions(actions []UserAction) Model {
	m.userActions = actions
	return m
}

// NewSearch creates a new help view for search mode.
func NewSearch() Model {
	return Model{
		mode: ModeSearch,
	}
}

// SetMode changes the help mode (for sub-mode switching).
func (m Model) SetMode(mode HelpMode) Model {
	m.mode = mode
	return m
}

// SetSize updates dimensions.
func (m Model) SetSize(width, height int) Model {
	m.width = width
	m.height = height
	return m
}

// View renders the help overlay (standalone, no background).
func (m Model) View() string {
	return m.Overlay("")
}

// Overlay renders the help box on top of a background view.
func (m Model) Overlay(background string) string {
	helpBox := m.renderContent()

	if background == "" {
		return lipgloss.Place(
			m.width, m.height,
			lipgloss.Center, lipgloss.Center,
			helpBox,
		)
	}

	// Use shared overlay package
	return overlay.Place(overlay.Config{
		Width:    m.width,
		Height:   m.height,
		Position: overlay.Center,
	}, helpBox, background)
}

// renderContent builds the help box content.
func (m Model) renderContent() string {
	switch m.mode {
	case ModeSearchTree:
		return m.renderTreeContent()
	case ModeSearch:
		return m.renderSearchContent()
	case ModeDashboard:
		return m.renderDashboardContent()
	default:
		return m.renderKanbanContent()
	}
}

// renderKanbanContent renders the kanban mode help.
func (m Model) renderKanbanContent() string {
	// Column style with right margin for spacing
	columnStyle := lipgloss.NewStyle().MarginRight(4)

	// Navigation column
	var navCol strings.Builder
	navCol.WriteString(sectionStyle.Render("Navigation"))
	navCol.WriteString("\n")
	navCol.WriteString(renderKeyDesc("h/l", "left/right"))
	navCol.WriteString(renderKeyDesc("j/k", "up/down"))
	navCol.WriteString(renderBinding(keys.Kanban.SwitchMode))
	navCol.WriteString(renderBinding(keys.App.ToggleChatPanel))
	navCol.WriteString(renderBinding(keys.App.ChatFocus))
	navCol.WriteString(renderBinding(keys.App.ChatNextTab))
	navCol.WriteString(renderBinding(keys.App.ChatPrevTab))
	navCol.WriteString(renderBinding(keys.App.ChatNextSession))
	navCol.WriteString(renderBinding(keys.App.ChatPrevSession))
	navCol.WriteString(renderBinding(keys.Kanban.Dashboard))

	// Actions column
	var actionsCol strings.Builder
	actionsCol.WriteString(sectionStyle.Render("Actions"))
	actionsCol.WriteString("\n")
	actionsCol.WriteString(renderBinding(keys.Kanban.Enter))
	actionsCol.WriteString(renderBinding(keys.Kanban.Refresh))
	actionsCol.WriteString(renderBinding(keys.Kanban.Yank))
	actionsCol.WriteString(renderBinding(keys.Kanban.NewIssue))
	actionsCol.WriteString(renderBinding(keys.Kanban.AddColumn))
	actionsCol.WriteString(renderBinding(keys.Kanban.EditColumn))
	actionsCol.WriteString(renderBinding(keys.Kanban.DeleteColumn))
	actionsCol.WriteString(renderBinding(keys.Kanban.MoveColumnLeft))
	actionsCol.WriteString(renderBinding(keys.Kanban.MoveColumnRight))
	actionsCol.WriteString(renderKeyDesc("m", "toggle tree mode"))
	actionsCol.WriteString(renderBinding(keys.Component.EditAction))
	actionsCol.WriteString(renderBinding(keys.Component.DelAction))
	actionsCol.WriteString(renderBinding(keys.DiffViewer.Open))

	// Views column
	var viewsCol strings.Builder
	viewsCol.WriteString(sectionStyle.Render("Views"))
	viewsCol.WriteString("\n")
	viewsCol.WriteString(renderBinding(keys.Kanban.NextView))
	viewsCol.WriteString(renderBinding(keys.Kanban.PrevView))
	viewsCol.WriteString(renderBinding(keys.Kanban.ViewMenu))
	viewsCol.WriteString(renderBinding(keys.Kanban.SearchFromColumn))

	// General column (with User Actions below if configured)
	var generalCol strings.Builder
	generalCol.WriteString(sectionStyle.Render("General"))
	generalCol.WriteString("\n")
	generalCol.WriteString(renderBinding(keys.Common.Help))
	generalCol.WriteString(renderBinding(keys.Kanban.ToggleStatus))
	generalCol.WriteString(renderBinding(keys.Common.Quit))
	generalCol.WriteString(m.renderUserActionsHint())

	// User Actions below General (only if user has configured actions)
	if len(m.userActions) > 0 {
		generalCol.WriteString("\n")
		generalCol.WriteString(m.renderUserActions())
	}

	// Join columns horizontally, aligned at top
	columns := lipgloss.JoinHorizontal(
		lipgloss.Top,
		columnStyle.Render(actionsCol.String()),
		columnStyle.Render(viewsCol.String()),
		columnStyle.Render(navCol.String()),
		generalCol.String(), // Last column doesn't need right margin
	)

	// Calculate box width based on columns content
	columnsWidth := lipgloss.Width(columns)
	boxWidth := columnsWidth + 4 // Add horizontal padding (2 each side)

	// Build body content with padding
	body := contentStyle.Render(columns + "\n" + footerStyle.Render("Press ? or Esc to close"))

	// Divider spans full box width
	divider := dividerStyle.Render(strings.Repeat("─", boxWidth))

	// Build final content: title, divider, body
	var content strings.Builder
	content.WriteString(titleStyle.Render("Keybindings"))
	content.WriteString("\n")
	content.WriteString(divider)
	content.WriteString("\n")
	content.WriteString(body)

	return boxStyle.Width(boxWidth).Render(content.String())
}

// renderUserActionsHint renders a General row saying that 0-9 can be bound
// in ui.actions, or nothing when actions are configured (they get their own
// User Actions section instead).
func (m Model) renderUserActionsHint() string {
	if len(m.userActions) > 0 {
		return ""
	}
	return renderKeyDesc("0-9", "user actions")
}

// renderUserActions renders the User Actions section listing the configured
// actions, or nothing when none are configured.
func (m Model) renderUserActions() string {
	if len(m.userActions) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(sectionStyle.Render("User Actions"))
	b.WriteString("\n")
	for _, action := range m.userActions {
		b.WriteString(renderKeyDesc(action.Key, action.Description))
	}
	return b.String()
}

// joinColumns joins columns horizontally, aligned at top, with a right margin
// on every column but the last. Empty columns are skipped.
func joinColumns(columnStyle lipgloss.Style, cols ...string) string {
	var nonEmpty []string
	for _, c := range cols {
		if c != "" {
			nonEmpty = append(nonEmpty, c)
		}
	}
	rendered := make([]string, len(nonEmpty))
	for i, c := range nonEmpty {
		if i < len(nonEmpty)-1 {
			c = columnStyle.Render(c)
		}
		rendered[i] = c
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, rendered...)
}

func renderBinding(b key.Binding) string {
	help := b.Help()
	return renderKeyDesc(help.Key, help.Desc)
}

func renderKeyDesc(key, desc string) string {
	return keyStyle.Render(key) + descStyle.Render(desc) + "\n"
}

// renderSearchContent renders the search mode help.
func (m Model) renderSearchContent() string {
	// Column style with right margin for spacing
	columnStyle := lipgloss.NewStyle().MarginRight(4)

	// Navigation column
	var navCol strings.Builder
	navCol.WriteString(sectionStyle.Render("Navigation"))
	navCol.WriteString("\n")
	navCol.WriteString(renderBinding(keys.Search.Left))
	navCol.WriteString(renderBinding(keys.Search.Right))
	navCol.WriteString(renderBinding(keys.Search.Up))
	navCol.WriteString(renderBinding(keys.Search.Down))
	navCol.WriteString(renderBinding(keys.Search.FocusSearch))
	navCol.WriteString(renderBinding(keys.Search.Blur))

	// Actions column
	var actionsCol strings.Builder
	actionsCol.WriteString(sectionStyle.Render("Actions"))
	actionsCol.WriteString("\n")
	actionsCol.WriteString(renderBinding(keys.Search.OpenTree))
	actionsCol.WriteString(renderBinding(keys.Search.Yank))
	actionsCol.WriteString(renderBinding(keys.Search.SaveColumn))
	actionsCol.WriteString(renderBinding(keys.Component.EditAction))
	actionsCol.WriteString(renderBinding(keys.Component.DelAction))
	actionsCol.WriteString(renderKeyDesc("c", "add comment (details)"))
	actionsCol.WriteString(renderBinding(keys.DiffViewer.Open))

	// General column
	var generalCol strings.Builder
	generalCol.WriteString(sectionStyle.Render("General"))
	generalCol.WriteString("\n")
	generalCol.WriteString(renderBinding(keys.Search.SwitchMode))
	generalCol.WriteString(renderBinding(keys.Search.Help))
	generalCol.WriteString(renderBinding(keys.Common.Quit))
	generalCol.WriteString(m.renderUserActionsHint())

	keybindingColumns := joinColumns(columnStyle, navCol.String(), actionsCol.String(), generalCol.String(), m.renderUserActions())

	// BQL Syntax section - two columns for fields/operators
	bqlStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)
	bqlLabelStyle := lipgloss.NewStyle().Foreground(styles.TextSecondaryColor).Width(12)
	bqlValueStyle := lipgloss.NewStyle().Foreground(styles.TextMutedColor)
	// Field names get a label column wide enough for the longest one; long
	// value lists (status, type) wrap so the overlay stays the same width.
	const bqlFieldValueWidth = 48
	fieldLabelWidth := BQLFieldLabelWidth()

	// Fields column - use shared BQL data
	var fieldsCol strings.Builder
	fieldsCol.WriteString(sectionStyle.Render("BQL Fields"))
	fieldsCol.WriteString("\n")
	for _, f := range BQLFields() {
		// For compact display in overlay, use shorter values for some fields
		values := f.Values
		switch f.Name {
		case "label", "title", "acceptance_criteria", "close_reason":
			values = "string (~ for contains)"
		case "created", "updated", "started", "closed", "due":
			values = "today, -7d"
		}
		fieldsCol.WriteString(RenderBQLFieldRow(bqlLabelStyle, bqlValueStyle, fieldLabelWidth, bqlFieldValueWidth, f.Name, values) + "\n")
	}

	// Operators column - use shared BQL data
	var opsCol strings.Builder
	opsCol.WriteString(sectionStyle.Render("BQL Operators"))
	opsCol.WriteString("\n")
	for _, op := range BQLOperators() {
		// For compact display, use shorter descriptions
		symbol := op.Symbol
		desc := op.Desc
		switch symbol {
		case "=  !=":
			// keep as is
		case "<  >  <=  >=":
			symbol = "<  >"
			desc = "comparison"
		case "~  !~":
			desc = "contains"
		case "in (a, b, c)":
			symbol = "in"
			desc = "match any: in (a, b)"
		case "and  or  not":
			symbol = "and or"
			desc = "logical"
		case "expand":
			desc = "up, down, all"
		case "depth":
			desc = "1-10 or * (unlimited)"
		}
		opsCol.WriteString(bqlLabelStyle.Render(symbol) + bqlValueStyle.Render(desc) + "\n")
	}
	// Add "not" separately for compact view
	opsCol.WriteString(bqlLabelStyle.Render("not") + bqlValueStyle.Render("negation") + "\n")

	// Join BQL columns
	bqlColumns := lipgloss.JoinHorizontal(
		lipgloss.Top,
		columnStyle.Render(fieldsCol.String()),
		opsCol.String(),
	)

	// Examples section - use shared BQL data (subset for compact view)
	var examplesCol strings.Builder
	examplesCol.WriteString(sectionStyle.Render("Examples"))
	examplesCol.WriteString("\n")
	for _, ex := range compactBQLExamples {
		examplesCol.WriteString(bqlStyle.Render(ex) + "\n")
	}

	// Calculate box width based on widest section
	keybindingsWidth := lipgloss.Width(keybindingColumns)
	bqlWidth := lipgloss.Width(bqlColumns)
	examplesWidth := lipgloss.Width(examplesCol.String())
	columnsWidth := max(keybindingsWidth, bqlWidth, examplesWidth)
	boxWidth := columnsWidth + 4 // Add horizontal padding (2 each side)

	// Build body content with padding
	allContent := keybindingColumns + "\n" + bqlColumns + "\n" + examplesCol.String() + "\n" + footerStyle.Render("Press ? or Esc to close")
	body := contentStyle.Render(allContent)

	// Divider spans full box width
	divider := dividerStyle.Render(strings.Repeat("─", boxWidth))

	// Build final content: title, divider, body
	var content strings.Builder
	content.WriteString(titleStyle.Render("Search Mode Help"))
	content.WriteString("\n")
	content.WriteString(divider)
	content.WriteString("\n")
	content.WriteString(body)

	return boxStyle.Width(boxWidth).Render(content.String())
}

// renderTreeContent renders the tree sub-mode help.
func (m Model) renderTreeContent() string {
	// Column style with right margin for spacing
	columnStyle := lipgloss.NewStyle().MarginRight(4)

	// Navigation column - tree-specific navigation
	var navCol strings.Builder
	navCol.WriteString(sectionStyle.Render("Navigation"))
	navCol.WriteString("\n")
	navCol.WriteString(renderKeyDesc("j/↓", "move cursor down"))
	navCol.WriteString(renderKeyDesc("k/↑", "move cursor up"))
	navCol.WriteString(renderKeyDesc("l/Tab", "focus details panel"))
	navCol.WriteString(renderKeyDesc("h", "focus tree panel"))

	// Tree Actions column
	var actionsCol strings.Builder
	actionsCol.WriteString(sectionStyle.Render("Tree Actions"))
	actionsCol.WriteString("\n")
	actionsCol.WriteString(renderKeyDesc("Enter", "refocus on node"))
	actionsCol.WriteString(renderKeyDesc("u", "go back (prev root)"))
	actionsCol.WriteString(renderKeyDesc("U", "go to original root"))
	actionsCol.WriteString(renderKeyDesc("d", "toggle direction"))
	actionsCol.WriteString(renderKeyDesc("m", "toggle mode (deps/children)"))
	actionsCol.WriteString(renderKeyDesc("y", "copy issue ID"))
	actionsCol.WriteString(renderBinding(keys.Search.SaveColumn))
	actionsCol.WriteString(renderBinding(keys.Component.EditAction))
	actionsCol.WriteString(renderBinding(keys.Component.DelAction))
	actionsCol.WriteString(renderKeyDesc("c", "add comment (details)"))
	actionsCol.WriteString(renderBinding(keys.DiffViewer.Open))

	// General column
	var generalCol strings.Builder
	generalCol.WriteString(sectionStyle.Render("General"))
	generalCol.WriteString("\n")
	generalCol.WriteString(renderKeyDesc("/", "switch to list mode"))
	generalCol.WriteString(renderBinding(keys.Kanban.SwitchMode))
	generalCol.WriteString(renderKeyDesc("Esc", "return to kanban"))
	generalCol.WriteString(renderKeyDesc("?", "toggle this help"))
	generalCol.WriteString(renderBinding(keys.Common.Quit))
	generalCol.WriteString(m.renderUserActionsHint())

	columns := joinColumns(columnStyle, navCol.String(), actionsCol.String(), generalCol.String(), m.renderUserActions())

	// Calculate box width based on columns content
	columnsWidth := lipgloss.Width(columns)
	boxWidth := columnsWidth + 4 // Add horizontal padding (2 each side)

	// Build body content with padding
	body := contentStyle.Render(columns + "\n" + footerStyle.Render("Press ? or Esc to close"))

	// Divider spans full box width
	divider := dividerStyle.Render(strings.Repeat("─", boxWidth))

	// Build final content: title, divider, body
	var content strings.Builder
	content.WriteString(titleStyle.Render("Tree Mode Help"))
	content.WriteString("\n")
	content.WriteString(divider)
	content.WriteString("\n")
	content.WriteString(body)

	return boxStyle.Width(boxWidth).Render(content.String())
}

// renderDashboardContent renders the dashboard mode help.
func (m Model) renderDashboardContent() string {
	// Column style with right margin for spacing
	columnStyle := lipgloss.NewStyle().MarginRight(4)

	// Navigation column
	var navCol strings.Builder
	navCol.WriteString(sectionStyle.Render("Navigation"))
	navCol.WriteString("\n")
	navCol.WriteString(renderBinding(keys.Dashboard.Up))
	navCol.WriteString(renderBinding(keys.Dashboard.Down))
	navCol.WriteString(renderBinding(keys.Dashboard.GotoTop))
	navCol.WriteString(renderBinding(keys.Dashboard.GotoBottom))
	navCol.WriteString(renderKeyDesc("tab", "next focus zone"))
	navCol.WriteString(renderKeyDesc("shift+tab", "previous focus zone"))
	navCol.WriteString(renderKeyDesc("/", "filter workflows"))
	navCol.WriteString(renderKeyDesc("esc", "clear filter / kanban"))

	// Workflow Actions column
	var actionsCol strings.Builder
	actionsCol.WriteString(sectionStyle.Render("Workflow Actions"))
	actionsCol.WriteString("\n")
	actionsCol.WriteString(renderBinding(keys.Dashboard.Start))
	actionsCol.WriteString(renderBinding(keys.Dashboard.Stop))
	actionsCol.WriteString(renderBinding(keys.Dashboard.New))
	actionsCol.WriteString(renderBinding(keys.Dashboard.Rename))
	actionsCol.WriteString(renderKeyDesc("a", "archive (session-persistence)"))
	actionsCol.WriteString(renderBinding(keys.Dashboard.OpenInBrowser))
	actionsCol.WriteString(renderBinding(keys.Dashboard.Help))
	actionsCol.WriteString(renderKeyDesc("q", "back to kanban"))

	// Coordinator section below Workflow Actions
	actionsCol.WriteString("\n")
	actionsCol.WriteString(sectionStyle.Render("Coordinator"))
	actionsCol.WriteString("\n")
	actionsCol.WriteString(renderKeyDesc("enter", "focus coordinator"))
	actionsCol.WriteString(renderKeyDesc("ctrl+w", "toggle coordinator"))
	actionsCol.WriteString(renderKeyDesc("ctrl+k", "previous tab"))
	actionsCol.WriteString(renderKeyDesc("ctrl+j", "next tab"))

	// Epic Tree column
	var treeCol strings.Builder
	treeCol.WriteString(sectionStyle.Render("Epic Tree"))
	treeCol.WriteString("\n")
	treeCol.WriteString(renderBinding(keys.Component.EditAction))
	treeCol.WriteString(renderKeyDesc("c", "add comment (details)"))
	treeCol.WriteString(renderKeyDesc("y", "copy ID/description"))
	treeCol.WriteString(renderKeyDesc("h/l", "tree ↔ details"))
	treeCol.WriteString(renderKeyDesc("enter", "refocus on node"))
	treeCol.WriteString(renderKeyDesc("d", "toggle direction"))
	treeCol.WriteString(renderKeyDesc("m", "toggle mode"))

	// Join columns horizontally, aligned at top
	columns := lipgloss.JoinHorizontal(
		lipgloss.Top,
		columnStyle.Render(navCol.String()),
		columnStyle.Render(actionsCol.String()),
		treeCol.String(),
	)

	// Calculate box width based on columns content
	columnsWidth := lipgloss.Width(columns)
	boxWidth := columnsWidth + 4 // Add horizontal padding (2 each side)

	// Build body content with padding
	body := contentStyle.Render(columns + "\n" + footerStyle.Render("Press ? or Esc to close"))

	// Divider spans full box width
	divider := dividerStyle.Render(strings.Repeat("─", boxWidth))

	// Build final content: title, divider, body
	var content strings.Builder
	content.WriteString(titleStyle.Render("Dashboard Help"))
	content.WriteString("\n")
	content.WriteString(divider)
	content.WriteString("\n")
	content.WriteString(body)

	return boxStyle.Width(boxWidth).Render(content.String())
}

// NewDashboard creates a new help view for dashboard mode.
func NewDashboard() Model {
	return Model{
		mode: ModeDashboard,
	}
}
