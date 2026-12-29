package chatpanel

// Behavior tests for every key the chat panel dispatches on (perles-m6t.2).
// Each test presses a key through Model.Update and asserts the resulting
// message or state, so the handler can move from tea.KeyX compares and string
// literals to key.Bindings without changing what any key does.

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/workflow"
	"github.com/zjrosen/perles/internal/testutil"
)

// keysTestModel returns a visible, focused panel with three sessions and two
// chat workflows.
func keysTestModel(t *testing.T) Model {
	t.Helper()
	registry := workflow.NewRegistry()
	for _, id := range []string{"wf-a", "wf-b"} {
		registry.Add(workflow.Workflow{
			ID:         id,
			Name:       "Workflow " + id,
			Content:    "content " + id,
			Source:     workflow.SourceUser,
			TargetMode: workflow.TargetChat,
		})
	}
	m := New(Config{
		ClientType:       "claude",
		WorkDir:          "/test/dir",
		SessionTimeout:   30 * time.Minute,
		WorkflowRegistry: registry,
	}).SetSize(80, 24)
	m.visible = true
	m.focused = true
	m, _ = m.CreateSession("session-2")
	m, _ = m.CreateSession("session-3")
	require.Equal(t, []string{DefaultSessionID, "session-2", "session-3"}, m.sessionOrder)
	return m
}

func pressKey(m Model, k string) (Model, tea.Cmd) {
	return m.Update(testutil.KeyPress(k))
}

func TestKeys_TabSwitching(t *testing.T) {
	tests := []struct {
		key  string
		from int
		want int
	}{
		{"ctrl+]", TabChat, TabSessions},
		{"ctrl+]", TabWorkflows, TabChat},
		{"ctrl+j", TabChat, TabSessions},
		{"ctrl+k", TabChat, TabWorkflows},
		{"ctrl+t", TabChat, TabWorkflows},
		{"ctrl+t", TabSessions, TabWorkflows},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			m := keysTestModel(t)
			m.activeTab = tt.from
			m, cmd := pressKey(m, tt.key)
			require.Nil(t, cmd)
			require.Equal(t, tt.want, m.activeTab)
		})
	}
}

func TestKeys_CtrlCRequestsQuit(t *testing.T) {
	for _, tab := range []int{TabChat, TabSessions, TabWorkflows} {
		m := keysTestModel(t)
		m.activeTab = tab
		_, cmd := pressKey(m, "ctrl+c")
		require.NotNil(t, cmd)
		_, ok := cmd().(RequestQuitMsg)
		require.True(t, ok, "ctrl+c should request quit on tab %d", tab)
	}
}

func TestKeys_SessionCycling(t *testing.T) {
	for _, tab := range []int{TabChat, TabSessions} {
		m := keysTestModel(t)
		m.activeTab = tab
		m, _ = pressKey(m, "ctrl+n")
		require.Equal(t, "session-2", m.ActiveSessionID())
		m, _ = pressKey(m, "ctrl+p")
		require.Equal(t, DefaultSessionID, m.ActiveSessionID())
		m, _ = pressKey(m, "ctrl+p")
		require.Equal(t, "session-3", m.ActiveSessionID(), "ctrl+p wraps")
	}
}

func TestKeys_KeysIgnoredWhenNotFocused(t *testing.T) {
	m := keysTestModel(t)
	m.focused = false
	for _, k := range []string{"ctrl+]", "ctrl+j", "ctrl+k", "ctrl+t", "ctrl+n", "ctrl+c"} {
		var cmd tea.Cmd
		m, cmd = pressKey(m, k)
		require.Nil(t, cmd, k)
		require.Equal(t, TabChat, m.activeTab, k)
		require.Equal(t, DefaultSessionID, m.ActiveSessionID(), k)
	}
}

// === Sessions tab ===

func sessionsTab(t *testing.T) Model {
	t.Helper()
	m := keysTestModel(t)
	m.activeTab = TabSessions
	return m
}

func TestKeys_Sessions_CursorMovement(t *testing.T) {
	for _, down := range []string{"j", "down"} {
		m := sessionsTab(t)
		m.pendingRetireSessionID = "session-2"
		m, _ = pressKey(m, down)
		require.Equal(t, 1, m.sessionListCursor, down)
		require.Empty(t, m.pendingRetireSessionID, "%s clears pending retire", down)
		m.sessionListCursor = 3
		m, _ = pressKey(m, down)
		require.Equal(t, 3, m.sessionListCursor, "%s stops at the last session", down)
	}
	for _, up := range []string{"k", "up"} {
		m := sessionsTab(t)
		m.sessionListCursor = 2
		m.pendingRetireSessionID = "session-2"
		m, _ = pressKey(m, up)
		require.Equal(t, 1, m.sessionListCursor, up)
		require.Empty(t, m.pendingRetireSessionID, "%s clears pending retire", up)
		m.sessionListCursor = 0
		m, _ = pressKey(m, up)
		require.Equal(t, 0, m.sessionListCursor, "%s stops at the top", up)
	}
}

func TestKeys_Sessions_EnterOnCreateRequestsNewSession(t *testing.T) {
	m := sessionsTab(t)
	_, cmd := pressKey(m, "enter")
	require.NotNil(t, cmd)
	_, ok := cmd().(NewSessionRequestMsg)
	require.True(t, ok)
}

func TestKeys_Sessions_EnterSwitchesSession(t *testing.T) {
	m := sessionsTab(t)
	m.sessionListCursor = 3
	m, _ = pressKey(m, "enter")
	require.Equal(t, "session-3", m.ActiveSessionID())
	require.Equal(t, TabChat, m.activeTab)
}

func TestKeys_Sessions_DTwiceRetires(t *testing.T) {
	m := sessionsTab(t)
	m.sessionListCursor = 2
	m, _ = pressKey(m, "d")
	require.Equal(t, "session-2", m.pendingRetireSessionID, "first d marks pending")
	require.Equal(t, 3, m.SessionCount())
	m, _ = pressKey(m, "d")
	require.Empty(t, m.pendingRetireSessionID)
	require.Equal(t, 2, m.SessionCount(), "second d retires")
	require.NotContains(t, m.sessionOrder, "session-2")
}

func TestKeys_Sessions_DOnCreateIsNoop(t *testing.T) {
	m := sessionsTab(t)
	m, cmd := pressKey(m, "d")
	require.Nil(t, cmd)
	require.Empty(t, m.pendingRetireSessionID)
	require.Equal(t, 3, m.SessionCount())
}

func TestKeys_Sessions_EscCancelsPendingRetire(t *testing.T) {
	m := sessionsTab(t)
	m.sessionListCursor = 2
	m, _ = pressKey(m, "d")
	m, _ = pressKey(m, "esc")
	require.Empty(t, m.pendingRetireSessionID)
	require.Equal(t, TabSessions, m.activeTab)
}

func TestKeys_Sessions_OtherKeysBlocked(t *testing.T) {
	m := sessionsTab(t)
	m.sessionListCursor = 2
	m, _ = pressKey(m, "d")
	m, cmd := pressKey(m, "x")
	require.Nil(t, cmd)
	require.Empty(t, m.pendingRetireSessionID, "another key clears pending retire")
	require.Empty(t, m.input.Value(), "keys are not forwarded to the input")
}

// === Workflows tab ===

func workflowsTab(t *testing.T) Model {
	t.Helper()
	m := keysTestModel(t)
	m.activeTab = TabWorkflows
	return m
}

func TestKeys_Workflows_CursorMovement(t *testing.T) {
	for _, down := range []string{"j", "down"} {
		m := workflowsTab(t)
		m, _ = pressKey(m, down)
		require.Equal(t, 1, m.workflowListCursor, down)
		m, _ = pressKey(m, down)
		require.Equal(t, 1, m.workflowListCursor, "%s stops at the last workflow", down)
	}
	for _, up := range []string{"k", "up"} {
		m := workflowsTab(t)
		m.workflowListCursor = 1
		m, _ = pressKey(m, up)
		require.Equal(t, 0, m.workflowListCursor, up)
		m, _ = pressKey(m, up)
		require.Equal(t, 0, m.workflowListCursor, "%s stops at the top", up)
	}
}

func TestKeys_Workflows_EnterSelects(t *testing.T) {
	m := workflowsTab(t)
	m.workflowListCursor = 1
	want := m.getWorkflowsForTab()[1]
	m, _ = pressKey(m, "enter")
	require.Equal(t, TabChat, m.activeTab)
	require.NotNil(t, m.activeWorkflow)
	require.Equal(t, want.ID, m.activeWorkflow.ID)
}

func TestKeys_Workflows_OtherKeysBlocked(t *testing.T) {
	m := workflowsTab(t)
	m, cmd := pressKey(m, "x")
	require.Nil(t, cmd)
	require.Equal(t, TabWorkflows, m.activeTab)
	require.Empty(t, m.input.Value())
}

// === Chat tab ===

func TestKeys_Chat_TypesIntoInput(t *testing.T) {
	m := keysTestModel(t)
	for _, k := range []string{"j", "k", "d", "q"} {
		m, _ = pressKey(m, k)
	}
	require.Equal(t, "jkdq", m.input.Value())
	require.Equal(t, TabChat, m.activeTab)
}
