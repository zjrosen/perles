package help

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/zjrosen/perles/internal/beads/bql"
	"github.com/zjrosen/perles/internal/keys"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/teatest"
	"github.com/stretchr/testify/require"
)

func TestHelp_New(t *testing.T) {
	m := New()

	// Verify model is created with correct mode
	require.Equal(t, ModeKanban, m.mode, "expected mode to be ModeKanban")

	// Verify global keys are populated
	require.NotEmpty(t, keys.Common.Up.Keys(), "expected Up keys to be set")
	require.NotEmpty(t, keys.Common.Down.Keys(), "expected Down keys to be set")
	require.NotEmpty(t, keys.Common.Left.Keys(), "expected Left keys to be set")
	require.NotEmpty(t, keys.Common.Right.Keys(), "expected Right keys to be set")
	require.NotEmpty(t, keys.Common.Help.Keys(), "expected Help keys to be set")
	require.NotEmpty(t, keys.Common.Quit.Keys(), "expected Quit keys to be set")
}

func TestHelp_SetSize(t *testing.T) {
	m := New()

	// Set dimensions
	m = m.SetSize(120, 40)

	require.Equal(t, 120, m.width, "expected width to be 120")
	require.Equal(t, 40, m.height, "expected height to be 40")

	// Verify SetSize returns new model (immutability)
	m2 := m.SetSize(80, 24)
	require.Equal(t, 80, m2.width, "expected new model width to be 80")
	require.Equal(t, 24, m2.height, "expected new model height to be 24")
	require.Equal(t, 120, m.width, "expected original model width unchanged")
}

func TestHelp_View_ContainsSections(t *testing.T) {
	m := New().SetSize(80, 24)
	view := m.View()

	require.Contains(t, view, "Navigation", "expected view to contain Navigation section")
	require.Contains(t, view, "Actions", "expected view to contain Actions section")
	require.Contains(t, view, "General", "expected view to contain General section")
}

func TestHelp_View_ContainsKeybindings(t *testing.T) {
	m := New().SetSize(80, 24)
	view := m.View()

	// Navigation keys (combined)
	require.Contains(t, view, "h/l", "expected view to contain h/l keys")
	require.Contains(t, view, "j/k", "expected view to contain j/k keys")
	require.Contains(t, view, "left/right", "expected view to contain left/right description")
	require.Contains(t, view, "up/down", "expected view to contain up/down description")

	// Action keys
	require.Contains(t, view, "enter", "expected view to contain enter key")
	require.Contains(t, view, "r", "expected view to contain refresh key")
	require.Contains(t, view, "/", "expected view to contain search key")

	// General keys
	require.Contains(t, view, "?", "expected view to contain help key")
	require.Contains(t, view, "q", "expected view to contain quit key")

	// Issue editing goes through the unified issue editor
	require.Contains(t, view, "ctrl+e", "expected view to contain issue editor key")
	require.Contains(t, view, "edit issue", "expected view to describe issue editor")
}

func TestHelp_View_OmitsUnhandledKeys(t *testing.T) {
	m := New().SetSize(120, 40)
	view := m.View()

	// s/p pickers were replaced by the ctrl+e issue editor; esc has no board handler.
	require.NotContains(t, view, "change status", "kanban help should not advertise s (change status)")
	require.NotContains(t, view, "change priority", "kanban help should not advertise p (change priority)")
	require.NotContains(t, view, "go back", "kanban help should not advertise esc (go back)")
}

func TestHelp_View_ContainsFooter(t *testing.T) {
	m := New().SetSize(80, 24)
	view := m.View()

	require.Contains(t, view, "Press ? or Esc to close", "expected view to contain footer")
}

func TestHelp_View_ContainsTitle(t *testing.T) {
	m := New().SetSize(80, 24)
	view := m.View()

	require.Contains(t, view, "Keybindings", "expected view to contain title")
}

func TestHelp_Overlay(t *testing.T) {
	m := New().SetSize(80, 24)

	// Create a simple background
	background := strings.Repeat(strings.Repeat(".", 80)+"\n", 24)

	result := m.Overlay(background)

	// Should contain help content
	require.Contains(t, result, "Navigation", "expected overlay to contain Navigation")
	require.Contains(t, result, "Keybindings", "expected overlay to contain title")

	// Should still have some background visible (dots at edges)
	// The overlay is centered, so edges should have background content
	lines := strings.Split(result, "\n")
	require.NotEmpty(t, lines, "expected result to have lines")

	// First line should have background content (dots)
	require.Contains(t, lines[0], ".", "expected first line to contain background")
}

func TestHelp_Overlay_EmptyBackground(t *testing.T) {
	m := New().SetSize(80, 24)

	// Empty background should render like View()
	result := m.Overlay("")
	view := m.View()

	// Both should contain the same help content
	require.Contains(t, result, "Navigation")
	require.Contains(t, view, "Navigation")
}

func TestHelp_View_VariousSizes(t *testing.T) {
	tests := []struct {
		name   string
		width  int
		height int
	}{
		{"standard 80x24", 80, 24},
		{"large 120x40", 120, 40},
		{"narrow 60x20", 60, 20},
		{"wide 200x30", 200, 30},
		{"tall 80x50", 80, 50},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := New().SetSize(tt.width, tt.height)
			view := m.View()

			// All sizes should render the core content
			require.Contains(t, view, "Navigation", "expected Navigation section")
			require.Contains(t, view, "Actions", "expected Actions section")
			require.Contains(t, view, "General", "expected General section")
			require.Contains(t, view, "Keybindings", "expected title")
			require.Contains(t, view, "Press ? or Esc to close", "expected footer")
		})
	}
}

func TestHelp_Overlay_Centering(t *testing.T) {
	m := New().SetSize(80, 24)

	// Create background of known size
	bg := strings.Repeat(strings.Repeat(".", 80)+"\n", 24)
	bg = strings.TrimSuffix(bg, "\n")

	result := m.Overlay(bg)
	lines := strings.Split(result, "\n")

	// Help content should be centered in the overlay
	require.GreaterOrEqual(t, len(lines), 10, "expected at least 10 lines")

	// Help content should appear somewhere in the middle
	foundOverlay := false
	for _, line := range lines {
		if strings.Contains(line, "Keybindings") {
			foundOverlay = true
			break
		}
	}
	require.True(t, foundOverlay, "expected to find overlay content in result")
}

func TestHelp_Overlay_BackgroundPreservation(t *testing.T) {
	m := New().SetSize(80, 24)

	// Create background
	bg := strings.Repeat(strings.Repeat(".", 80)+"\n", 24)
	bg = strings.TrimSuffix(bg, "\n")

	result := m.Overlay(bg)

	// Background dots should be preserved around the help content
	dotCount := strings.Count(result, ".")
	// Should have some dots preserved (not all replaced by help content)
	require.Greater(t, dotCount, 100, "expected background dots to be preserved around help")
}

func TestHelp_renderBinding(t *testing.T) {
	// Test rendering a binding using the package-level function
	output := renderBinding(keys.Common.Quit)

	require.Contains(t, output, "q", "expected binding to contain key")
	require.Contains(t, output, "quit", "expected binding to contain description")
}

func TestHelp_renderBinding_KanbanQuitConfirm(t *testing.T) {
	// Test rendering the kanban-specific quit confirm binding
	output := renderBinding(keys.Kanban.QuitConfirm)

	require.Contains(t, output, "ctrl+c", "expected binding to contain ctrl+c key")
	require.Contains(t, output, "quit", "expected binding to contain description")
}

func TestHelp_renderBinding_SearchQuitConfirm(t *testing.T) {
	// Test rendering the search-specific quit confirm binding
	output := renderBinding(keys.Search.QuitConfirm)

	require.Contains(t, output, "ctrl+c", "expected binding to contain ctrl+c key")
	require.Contains(t, output, "quit", "expected binding to contain description")
}

// teatest integration - verify View() produces valid output
func TestHelp_View_Stability(t *testing.T) {
	m := New().SetSize(80, 24)
	view1 := m.View()
	view2 := m.View()

	// Same model should produce identical output
	require.Equal(t, view1, view2, "expected stable output from same model")

	// Output should be non-empty and contain expected content
	require.NotEmpty(t, view1, "expected non-empty view")
	require.Greater(t, len(view1), 100, "expected substantial output")
}

// Search mode tests
func TestHelp_NewSearch(t *testing.T) {
	m := NewSearch()

	// Verify model is created with search mode
	require.Equal(t, ModeSearch, m.mode, "expected mode to be ModeSearch")

	// Verify global search keys are populated
	require.NotEmpty(t, keys.Search.Up.Keys(), "expected Up keys to be set")
	require.NotEmpty(t, keys.Search.Down.Keys(), "expected Down keys to be set")
	require.NotEmpty(t, keys.Search.Left.Keys(), "expected Left keys to be set")
	require.NotEmpty(t, keys.Search.Right.Keys(), "expected Right keys to be set")
	require.NotEmpty(t, keys.Search.Help.Keys(), "expected Help keys to be set")
	require.NotEmpty(t, keys.Search.Quit.Keys(), "expected Quit keys to be set")
}

func TestHelp_SearchView_ContainsSections(t *testing.T) {
	m := NewSearch().SetSize(100, 40)
	view := m.View()

	require.Contains(t, view, "Navigation", "expected view to contain Navigation section")
	require.Contains(t, view, "Actions", "expected view to contain Actions section")
	require.Contains(t, view, "General", "expected view to contain General section")
}

func TestHelp_SearchView_ContainsBQLFields(t *testing.T) {
	m := NewSearch().SetSize(100, 40)
	view := m.View()

	// BQL Fields section
	require.Contains(t, view, "BQL Fields", "expected view to contain BQL Fields section")
	require.Contains(t, view, "status", "expected view to contain status field")
	require.Contains(t, view, "type", "expected view to contain type field")
	require.Contains(t, view, "priority", "expected view to contain priority field")
	require.Contains(t, view, "blocked", "expected view to contain blocked field")
	require.Contains(t, view, "ready", "expected view to contain ready field")
	require.Contains(t, view, "label", "expected view to contain label field")
	require.Contains(t, view, "title", "expected view to contain title field")
	require.Contains(t, view, "created", "expected view to contain created field")
}

func TestHelp_SearchView_ContainsBQLOperators(t *testing.T) {
	m := NewSearch().SetSize(100, 40)
	view := m.View()

	// BQL Operators section
	require.Contains(t, view, "BQL Operators", "expected view to contain BQL Operators section")
	require.Contains(t, view, "equality", "expected view to contain equality operator")
	require.Contains(t, view, "comparison", "expected view to contain comparison operator")
	require.Contains(t, view, "contains", "expected view to contain contains operator")
	require.Contains(t, view, "logical", "expected view to contain logical operators")
}

func TestHelp_SearchView_ContainsKeybindings(t *testing.T) {
	m := NewSearch().SetSize(100, 40)
	view := m.View()

	// Navigation - h/l for pane focus, / and esc for search input
	require.Contains(t, view, "focus results", "expected h for focus results")
	require.Contains(t, view, "focus details", "expected l for focus details")
	require.Contains(t, view, "/", "expected / for focus search")
	require.Contains(t, view, "esc", "expected esc for blur")

	// Actions
	require.Contains(t, view, "y", "expected y for copy issue ID")
	require.Contains(t, view, "ctrl+s", "expected ctrl+s for save as column")
	require.Contains(t, view, "ctrl+e", "expected ctrl+e for edit issue")
	require.Contains(t, view, "edit issue", "expected edit issue description")
	require.Contains(t, view, "ctrl+d", "expected ctrl+d for delete issue")
	require.NotContains(t, view, "change status", "search help should not advertise s (change status)")
	require.NotContains(t, view, "change priority", "search help should not advertise p (change priority)")
}

func TestHelp_SearchView_ContainsExamples(t *testing.T) {
	m := NewSearch().SetSize(100, 40)
	view := m.View()

	// Examples section
	require.Contains(t, view, "Examples", "expected view to contain Examples section")
	require.Contains(t, view, "status = open", "expected view to contain status example")
	require.Contains(t, view, "type in (bug, task)", "expected view to contain type example")
	require.Contains(t, view, "created >", "expected view to contain created example")
	require.Contains(t, view, "expand down", "expected view to contain expand example")
}

func TestHelp_SearchView_ContainsTitle(t *testing.T) {
	m := NewSearch().SetSize(100, 40)
	view := m.View()

	require.Contains(t, view, "Search Mode Help", "expected view to contain title")
}

func TestHelp_SearchView_ContainsFooter(t *testing.T) {
	m := NewSearch().SetSize(100, 40)
	view := m.View()

	require.Contains(t, view, "Press ? or Esc to close", "expected view to contain footer")
}

// TestHelp_View_Golden uses teatest golden file comparison
// Run with -update flag to update golden files: go test -update ./internal/ui/help/...
func TestHelp_View_Golden(t *testing.T) {
	m := New().SetSize(80, 24)
	view := m.View()

	// teatest's RequireEqualOutput compares against golden files in testdata/
	teatest.RequireEqualOutput(t, []byte(view))
}

// TestHelp_SearchView_Golden uses teatest golden file comparison for search mode
func TestHelp_SearchView_Golden(t *testing.T) {
	m := NewSearch().SetSize(100, 40)
	view := m.View()

	teatest.RequireEqualOutput(t, []byte(view))
}

// TestHelp_TreeView_Golden uses teatest golden file comparison for tree mode
func TestHelp_TreeView_Golden(t *testing.T) {
	m := New().SetMode(ModeSearchTree).SetSize(100, 40)
	view := m.View()

	teatest.RequireEqualOutput(t, []byte(view))
}

func TestHelp_TreeView_ContainsIssueActions(t *testing.T) {
	m := New().SetMode(ModeSearchTree).SetSize(120, 40)
	view := m.View()

	require.Contains(t, view, "toggle direction", "expected d for toggle direction")
	require.Contains(t, view, "ctrl+s", "expected ctrl+s for save to view")
	require.Contains(t, view, "ctrl+e", "expected ctrl+e for edit issue")
	require.Contains(t, view, "ctrl+d", "expected ctrl+d for delete issue")
}

func TestHelp_DashboardView_EpicTreeKeys(t *testing.T) {
	m := NewDashboard().SetSize(120, 40)
	view := m.View()

	require.Contains(t, view, "Epic Tree", "expected Epic Tree section")
	require.Contains(t, view, "ctrl+e", "expected ctrl+e for edit issue")
	require.Contains(t, view, "add comment", "expected c for add comment")
	require.Contains(t, view, "copy ID/description", "expected y for copy")
	require.Contains(t, view, "refocus on node", "expected enter for refocus")
	require.Contains(t, view, "toggle direction", "expected d for toggle direction")
	require.Contains(t, view, "toggle mode", "expected m for toggle mode")
}

// TestHelpOverlay_ShowsCustomKeys verifies help displays configured key bindings, not hardcoded defaults
func TestHelpOverlay_ShowsCustomKeys(t *testing.T) {
	// Apply custom key binding
	keys.ResetForTesting()
	defer keys.ResetForTesting()
	keys.ApplyConfig("ctrl+k", "")

	// Tree mode should show the configured key, not hardcoded "Ctrl+Space"
	m := New().SetMode(ModeSearchTree).SetSize(100, 40)
	view := m.View()

	// Should contain the configured key's display text from the binding
	require.Contains(t, view, "ctrl+k")
	require.NotContains(t, view, "Ctrl+Space", "expected tree mode help to NOT show hardcoded Ctrl+Space")
}

// User Actions tests
func TestHelp_WithUserActions_ShowsUserActionsSection(t *testing.T) {
	actions := []UserAction{
		{Key: "1", Description: "Open Claude with issue"},
		{Key: "2", Description: "Show notification"},
	}
	m := New().WithUserActions(actions).SetSize(120, 40)
	view := m.View()

	// Should contain User Actions section
	require.Contains(t, view, "User Actions", "expected view to contain User Actions section")
	// Should contain action keys and descriptions
	require.Contains(t, view, "1", "expected view to contain key 1")
	require.Contains(t, view, "Open Claude with issue", "expected view to contain first action description")
	require.Contains(t, view, "2", "expected view to contain key 2")
	require.Contains(t, view, "Show notification", "expected view to contain second action description")
}

func TestHelp_NoUserActions_NoUserActionsSection(t *testing.T) {
	m := New().SetSize(80, 24)
	view := m.View()

	// Should NOT contain User Actions section when no actions configured
	require.NotContains(t, view, "User Actions", "expected view to NOT contain User Actions section")
}

func TestHelp_EmptyUserActions_NoUserActionsSection(t *testing.T) {
	m := New().WithUserActions([]UserAction{}).SetSize(80, 24)
	view := m.View()

	// Should NOT contain User Actions section when empty actions slice
	require.NotContains(t, view, "User Actions", "expected view to NOT contain User Actions section")
}

func TestHelp_UserActions_FormattingConsistentWithBuiltIn(t *testing.T) {
	actions := []UserAction{
		{Key: "f1", Description: "Test action"},
	}
	m := New().WithUserActions(actions).SetSize(120, 40)
	view := m.View()

	// User action should be formatted similarly to built-in actions
	// (key followed by description, same styling)
	require.Contains(t, view, "f1", "expected view to contain f1 key")
	require.Contains(t, view, "Test action", "expected view to contain action description")

	// The view should still contain all standard sections
	require.Contains(t, view, "Navigation", "expected view to contain Navigation section")
	require.Contains(t, view, "Actions", "expected view to contain Actions section")
	require.Contains(t, view, "General", "expected view to contain General section")
}

// TestHelp_BQLExamples_Parse checks that every example the help overlay and
// the column editor show is a valid BQL query.
func TestHelp_BQLExamples_Parse(t *testing.T) {
	examples := append(append([]string{}, BQLExamples()...), compactBQLExamples...)
	for _, ex := range examples {
		query, err := bql.NewParser(ex).Parse()
		require.NoError(t, err, "help example %q does not parse", ex)
		require.NoError(t, bql.Validate(query), "help example %q does not validate", ex)
	}
}

func TestHelp_DashboardView_WorkflowAndCoordinatorKeys(t *testing.T) {
	view := NewDashboard().SetSize(120, 40).View()

	for _, want := range []string{
		"shift+tab", "filter workflows", "clear filter / kanban", "rename workflow",
		"archive (session-persistence)", "open in browser", "back to kanban", "Coordinator",
		"focus coordinator", "toggle coordinator", "previous tab", "next tab",
	} {
		require.Contains(t, view, want)
	}
}

func TestHelp_ModeViews_ListDiffCommentAndUserActionKeys(t *testing.T) {
	kanban := New().SetSize(160, 40).View()
	require.Contains(t, kanban, "toggle tree mode")
	require.Contains(t, kanban, "git diff")
	require.Contains(t, kanban, "0-9")

	for _, m := range []Model{NewSearch(), New().SetMode(ModeSearchTree)} {
		view := m.SetSize(160, 60).View()
		require.Contains(t, view, "add comment (details)")
		require.Contains(t, view, "git diff")
		require.Contains(t, view, "0-9")
	}

	withActions := NewSearch().WithUserActions([]UserAction{{Key: "1", Description: "Open Claude"}}).SetSize(160, 60).View()
	require.NotContains(t, withActions, "0-9", "configured actions replace the 0-9 hint")
	require.Contains(t, withActions, "Open Claude")
}

// TestHelp_GroupsRendered checks that every section title and binding of each
// mode's keys help group appears in that mode's overlay, as a row with the
// binding's help key followed by its description.
func TestHelp_GroupsRendered(t *testing.T) {
	keys.ResetForTesting()
	t.Cleanup(keys.ResetForTesting)

	for _, tc := range []struct {
		name   string
		model  Model
		groups keys.HelpColumns
	}{
		{"kanban", New(), keys.KanbanHelp()},
		{"search", NewSearch(), keys.SearchHelp()},
		{"tree", NewSearch().SetMode(ModeSearchTree), keys.TreeHelp()},
		{"dashboard", NewDashboard(), keys.DashboardHelp()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := ansi.Strip(tc.model.SetSize(200, 60).View())
			lines := strings.Split(view, "\n")
			bindings := 0
			for _, sections := range tc.groups {
				for _, sec := range sections {
					require.Contains(t, view, sec.Title, "section title %q", sec.Title)
					for _, b := range sec.Bindings {
						bindings++
						h := b.Help()
						require.NotEmpty(t, h.Key, "binding %v has no help key", b.Keys())
						row := regexp.MustCompile(`(^|\s)` + regexp.QuoteMeta(h.Key) + `\s+` + regexp.QuoteMeta(h.Desc) + `(\s|$)`)
						require.True(t, slices.ContainsFunc(lines, row.MatchString),
							"no row %q %q in the %s help:\n%s", h.Key, h.Desc, tc.name, view)
					}
				}
			}
			require.NotZero(t, bindings)
		})
	}
}

// TestHelp_GroupsRendered_ConfiguredKey checks that a key rebound through
// ApplyConfig shows in the help with its configured key.
func TestHelp_GroupsRendered_ConfiguredKey(t *testing.T) {
	keys.ApplyConfig("ctrl+f", "ctrl+b")
	t.Cleanup(keys.ResetForTesting)

	kanban := ansi.Strip(New().SetSize(200, 60).View())
	require.Regexp(t, `ctrl\+f\s+search mode`, kanban)
	require.Regexp(t, `ctrl\+b\s+dashboard`, kanban)
	tree := ansi.Strip(NewSearch().SetMode(ModeSearchTree).SetSize(200, 60).View())
	require.Regexp(t, `ctrl\+f\s+switch mode`, tree)
}
