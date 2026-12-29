package kanban

// Behavior tests for the kanban ctrl+c handling that matched tea.KeyCtrlC
// (perles-m6t.2): ctrl+c asks to quit from the board and help, and closes
// every overlay instead of quitting.

import (
	"errors"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/keys"
	"github.com/zjrosen/perles/internal/mode"
	"github.com/zjrosen/perles/internal/task"
	"github.com/zjrosen/perles/internal/testutil"
)

func requireRequestQuit(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	require.NotNil(t, cmd)
	_, ok := cmd().(mode.RequestQuitMsg)
	require.True(t, ok, "expected mode.RequestQuitMsg")
}

func TestKeys_CtrlC_Board(t *testing.T) {
	m := createTestModel(t)
	m.err = errors.New("boom")
	m.errContext = "loading"
	m, cmd := m.Update(testutil.KeyPress("ctrl+c"))
	requireRequestQuit(t, cmd)
	require.Error(t, m.err, "ctrl+c does not dismiss the error")
	require.Equal(t, "loading", m.errContext)
}

func TestKeys_OtherKeyDismissesBoardError(t *testing.T) {
	m := createTestModel(t)
	m.err = errors.New("boom")
	m.errContext = "loading"
	m, _ = m.Update(testutil.KeyPress("?"))
	require.NoError(t, m.err)
	require.Empty(t, m.errContext)
	require.Equal(t, ViewHelp, m.view)
}

func TestKeys_CtrlC_Help(t *testing.T) {
	m := createTestModel(t)
	m.view = ViewHelp
	m, cmd := m.Update(testutil.KeyPress("ctrl+c"))
	requireRequestQuit(t, cmd)
	require.Equal(t, ViewHelp, m.view)

	_, cmd = m.Update(testutil.KeyPress("q"))
	require.NotNil(t, cmd)
	_, ok := cmd().(tea.QuitMsg)
	require.True(t, ok, "q in help quits")
}

func TestKeys_CtrlC_ClosesOverlays(t *testing.T) {
	views := []ViewMode{
		ViewColumnEditor, ViewNewViewModal, ViewDeleteViewModal, ViewViewMenu,
		ViewDeleteColumnModal, ViewRenameViewModal, ViewEditIssue, ViewNewIssue, ViewDeleteIssue,
	}
	for _, v := range views {
		m := createTestModel(t)
		m.view = v
		m.pendingDeleteColumn = 2
		m.deleteIssueIDs = []string{"x-1"}
		m.selectedIssue = &task.Issue{ID: "x-1"}
		m, cmd := m.Update(testutil.KeyPress("ctrl+c"))
		require.Nil(t, cmd, "view %d", v)
		require.Equal(t, ViewBoard, m.view, "view %d", v)
		switch v {
		case ViewDeleteColumnModal:
			require.Equal(t, -1, m.pendingDeleteColumn)
		case ViewDeleteIssue:
			require.Nil(t, m.deleteIssueIDs)
			require.Nil(t, m.selectedIssue)
		}
	}
}

// TestKeys_RemappedDashboardKeyIsShadowed records why ui.keybindings.dashboard
// may not name a key Kanban already uses: the board matches its own keys
// first, so the dashboard could not be opened.
func TestKeys_RemappedDashboardKeyIsShadowed(t *testing.T) {
	t.Cleanup(keys.ResetForTesting)

	keys.ApplyConfig("", "r")
	_, cmd := createTestModel(t).Update(testutil.KeyPress("r"))
	require.NotNil(t, cmd)
	require.IsType(t, RequestRefreshMsg{}, cmd(), "r still refreshes")

	keys.ApplyConfig("", "f2")
	_, cmd = createTestModel(t).Update(testutil.KeyPress("f2"))
	require.NotNil(t, cmd)
	require.IsType(t, SwitchToDashboardMsg{}, cmd())
}
