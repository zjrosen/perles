package search

// Behavior tests for the search keys that the handler matched with tea.KeyX
// compares and msg.String() literals (perles-m6t.2). Each test presses a key
// through Model.Update and asserts the resulting message or state, so the
// handler can move to key.Bindings without changing what any key does.

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mode"
	"github.com/zjrosen/perles/internal/task"
	"github.com/zjrosen/perles/internal/testutil"
	"github.com/zjrosen/perles/internal/ui/tree"
)

func pressKey(m Model, k string) (Model, tea.Cmd) {
	return m.Update(testutil.KeyPress(k))
}

func requireRequestQuit(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	require.NotNil(t, cmd)
	_, ok := cmd().(mode.RequestQuitMsg)
	require.True(t, ok, "expected mode.RequestQuitMsg")
}

func requireTeaQuit(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	require.NotNil(t, cmd)
	_, ok := cmd().(tea.QuitMsg)
	require.True(t, ok, "expected tea.QuitMsg")
}

// === Help overlay ===

func TestKeys_Help(t *testing.T) {
	t.Run("q quits", func(t *testing.T) {
		m := createTestModel(t)
		m.view = ViewHelp
		_, cmd := pressKey(m, "q")
		requireTeaQuit(t, cmd)
	})
	for _, k := range []string{"esc", "?"} {
		t.Run(k+" closes", func(t *testing.T) {
			m := createTestModel(t)
			m.view = ViewHelp
			m, cmd := pressKey(m, k)
			require.Nil(t, cmd)
			require.Equal(t, ViewSearch, m.view)
		})
	}
	t.Run("ctrl+c ignored", func(t *testing.T) {
		m := createTestModel(t)
		m.view = ViewHelp
		m, cmd := pressKey(m, "ctrl+c")
		require.Nil(t, cmd)
		require.Equal(t, ViewHelp, m.view)
	})
}

// === ctrl+c closes overlays ===

func TestKeys_CtrlCClosesOverlays(t *testing.T) {
	for _, v := range []ViewMode{ViewSaveAction, ViewDeleteConfirm, ViewAddComment, ViewEditIssue} {
		m := createTestModel(t)
		m.view = v
		m.selectedIssue = &task.Issue{ID: "x-1"}
		m.deleteIssueIDs = []string{"x-1"}
		m, cmd := pressKey(m, "ctrl+c")
		require.Nil(t, cmd, "view %d", v)
		require.Equal(t, ViewSearch, m.view, "view %d", v)
		if v == ViewDeleteConfirm {
			require.Nil(t, m.selectedIssue)
			require.Nil(t, m.deleteIssueIDs)
		}
	}
}

// === Search input focus ===

func TestKeys_SearchInput(t *testing.T) {
	t.Run("ctrl+c", func(t *testing.T) {
		m := createTestModel(t)
		require.Equal(t, FocusSearch, m.focus)
		_, cmd := pressKey(m, "ctrl+c")
		requireRequestQuit(t, cmd)
	})
	for _, k := range []string{"tab", "ctrl+n", "down"} {
		t.Run(k, func(t *testing.T) {
			m := createTestModel(t)
			m.showSearchErr = false
			m, _ = pressKey(m, k)
			require.Equal(t, FocusResults, m.focus)
			require.True(t, m.showSearchErr)
		})
	}
	t.Run("ctrl+p", func(t *testing.T) {
		m := createTestModel(t)
		m, _ = pressKey(m, "ctrl+p")
		require.Equal(t, FocusDetails, m.focus)
		require.True(t, m.showSearchErr)
	})
	t.Run("letters type into the input", func(t *testing.T) {
		m := createTestModel(t)
		for _, k := range []string{"q", "u", "U", "d", "m", "j"} {
			m, _ = pressKey(m, k)
		}
		require.Equal(t, FocusSearch, m.focus)
		require.Equal(t, "quUdmj", m.input.Value())
	})
}

// === Results/details focus (list sub-mode) ===

func TestKeys_List_QuitKeys(t *testing.T) {
	m := createTestModelWithResults(t)
	m.focus = FocusResults
	_, cmd := pressKey(m, "ctrl+c")
	requireRequestQuit(t, cmd)
	_, cmd = pressKey(m, "q")
	requireTeaQuit(t, cmd)
}

func TestKeys_List_FocusCycling(t *testing.T) {
	tests := []struct {
		key  string
		from FocusPane
		want FocusPane
	}{
		{"ctrl+n", FocusResults, FocusDetails},
		{"ctrl+n", FocusDetails, FocusSearch},
		{"ctrl+p", FocusResults, FocusSearch},
		{"ctrl+p", FocusDetails, FocusResults},
		{"tab", FocusResults, FocusDetails},
		{"tab", FocusDetails, FocusSearch},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			m := createTestModelWithResults(t)
			m.focus = tt.from
			m, _ = pressKey(m, tt.key)
			require.Equal(t, tt.want, m.focus)
		})
	}
}

// === Tree sub-mode ===

func TestKeys_Tree_QuitKeys(t *testing.T) {
	m := createTreeTestModel(t)
	_, cmd := pressKey(m, "ctrl+c")
	requireRequestQuit(t, cmd)
	_, cmd = pressKey(m, "q")
	requireTeaQuit(t, cmd)
}

func TestKeys_Tree_GoBackAndOriginal(t *testing.T) {
	m := createTreeTestModel(t)
	m, _ = pressKey(m, "j")
	m, _ = pressKey(m, "enter") // refocus on child-1
	require.Equal(t, "child-1", m.tree.Root().Issue.ID)

	m, _ = pressKey(m, "u")
	require.Equal(t, "root-1", m.tree.Root().Issue.ID, "u returns to the previous root")
	require.Equal(t, "root-1", m.treeRoot.ID)

	m, _ = pressKey(m, "j")
	m, _ = pressKey(m, "enter")
	m, _ = pressKey(m, "U")
	require.Equal(t, "root-1", m.tree.Root().Issue.ID, "U returns to the original root")
}

func TestKeys_Tree_DirectionAndMode(t *testing.T) {
	m := createTreeTestModel(t)
	m, cmd := pressKey(m, "d")
	require.Equal(t, tree.DirectionUp, m.tree.Direction())
	require.NotNil(t, cmd, "d reloads the tree")

	m = createTreeTestModel(t)
	m, cmd = pressKey(m, "m")
	require.Equal(t, tree.ModeChildren, m.tree.Mode())
	require.NotNil(t, cmd, "m reloads the tree")
}

func TestKeys_Tree_FocusCycling(t *testing.T) {
	for _, k := range []string{"tab", "ctrl+n", "ctrl+p"} {
		t.Run(k, func(t *testing.T) {
			m := createTreeTestModel(t)
			m, _ = pressKey(m, k)
			require.Equal(t, FocusDetails, m.focus)
			m, _ = pressKey(m, k)
			require.Equal(t, FocusResults, m.focus)
		})
	}
}
