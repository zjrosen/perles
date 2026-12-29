package dashboard

// Behavior tests for every key the dashboard handlers dispatch on (perles-m6t.2).
// Each test presses a key through Model.Update (or CoordinatorPanel.Update) and
// asserts the resulting message or state, so the handlers can move from string
// literals to key.Bindings without changing what any key does.

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/mode"
	"github.com/zjrosen/perles/internal/orchestration/controlplane"
	"github.com/zjrosen/perles/internal/testutil"
	"github.com/zjrosen/perles/internal/ui/tree"
)

// press sends the named key through Model.Update.
func press(t *testing.T, m Model, k string) (Model, tea.Cmd) {
	t.Helper()
	result, cmd := m.Update(testutil.KeyPress(k))
	out, ok := result.(Model)
	require.True(t, ok, "Update(%q) should return a dashboard Model", k)
	return out, cmd
}

// runCmd executes cmd and returns its message (nil for a nil cmd).
func runCmd(cmd tea.Cmd) tea.Msg {
	if cmd == nil {
		return nil
	}
	return cmd()
}

func requireDashboardQuit(t *testing.T, cmd tea.Cmd, k string) {
	t.Helper()
	require.NotNil(t, cmd, "%q should return a command", k)
	_, ok := runCmd(cmd).(QuitMsg)
	require.True(t, ok, "%q should return dashboard QuitMsg", k)
}

func requireToast(t *testing.T, cmd tea.Cmd, contains string) {
	t.Helper()
	require.NotNil(t, cmd)
	toast, ok := runCmd(cmd).(mode.ShowToastMsg)
	require.True(t, ok, "expected ShowToastMsg")
	require.Contains(t, toast.Message, contains)
}

func threeWorkflows() []*controlplane.WorkflowInstance {
	return []*controlplane.WorkflowInstance{
		createTestWorkflow("wf-1", "Alpha", controlplane.WorkflowRunning),
		createTestWorkflow("wf-2", "Beta", controlplane.WorkflowPending),
		createTestWorkflow("wf-3", "Gamma", controlplane.WorkflowPaused),
	}
}

// === Workflow table ===

func TestKeys_Table_Navigation(t *testing.T) {
	tests := []struct {
		key  string
		want int
	}{
		{"j", 2}, {"down", 2},
		{"k", 0}, {"up", 0},
		{"g", 0},
		{"G", 2},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			m, _ := createTestModel(t, threeWorkflows())
			m.selectedIndex = 1
			m, _ = press(t, m, tt.key)
			require.Equal(t, tt.want, m.selectedIndex)
		})
	}
}

func TestKeys_Table_SlashActivatesFilter(t *testing.T) {
	m, _ := createTestModel(t, threeWorkflows())
	m, _ = press(t, m, "/")
	require.True(t, m.filter.IsActive())
}

func TestKeys_Table_EscClearsFilterThenQuits(t *testing.T) {
	m, _ := createTestModel(t, threeWorkflows())
	m, _ = press(t, m, "/")
	m, _ = press(t, m, "B")
	m, _ = press(t, m, "enter") // confirm filter, input inactive
	require.False(t, m.filter.IsActive())
	require.True(t, m.filter.HasFilter())

	m, cmd := press(t, m, "esc")
	require.False(t, m.filter.HasFilter(), "first esc clears the filter")
	require.Nil(t, cmd)

	_, cmd = press(t, m, "esc")
	requireDashboardQuit(t, cmd, "esc")
}

func TestKeys_Table_FilterInputKeys(t *testing.T) {
	m, _ := createTestModel(t, threeWorkflows())
	m, _ = press(t, m, "/")
	m, _ = press(t, m, "q") // typed into the filter, does not quit
	require.True(t, m.filter.IsActive())
	m, _ = press(t, m, "esc")
	require.False(t, m.filter.IsActive(), "esc in the filter input deactivates it")
	require.False(t, m.filter.HasFilter(), "esc in the filter input clears it")
}

func TestKeys_Help_ToggleAndClose(t *testing.T) {
	for _, closeKey := range []string{"?", "esc"} {
		t.Run(closeKey, func(t *testing.T) {
			m, _ := createTestModel(t, threeWorkflows())
			m, _ = press(t, m, "?")
			require.True(t, m.showHelp)

			// Other keys are swallowed while help shows.
			m.selectedIndex = 1
			m, cmd := press(t, m, "j")
			require.True(t, m.showHelp)
			require.Equal(t, 1, m.selectedIndex)
			require.Nil(t, cmd)
			_, cmd = press(t, m, "q")
			require.Nil(t, cmd, "q is swallowed while help shows")

			m, _ = press(t, m, closeKey)
			require.False(t, m.showHelp)
		})
	}
}

func TestKeys_Table_StartPauseResume(t *testing.T) {
	m, mockCP := createTestModel(t, threeWorkflows())
	mockCP.On("Start", mock.Anything, controlplane.WorkflowID("wf-2")).Return(nil).Once()
	mockCP.On("Pause", mock.Anything, controlplane.WorkflowID("wf-1")).Return(nil).Once()
	mockCP.On("Resume", mock.Anything, controlplane.WorkflowID("wf-3")).Return(nil).Once()

	m.selectedIndex = 1 // pending
	_, cmd := press(t, m, "s")
	runCmd(cmd)

	m.selectedIndex = 0 // running
	_, cmd = press(t, m, "x")
	runCmd(cmd)

	m.selectedIndex = 2 // paused: s resumes
	_, cmd = press(t, m, "s")
	runCmd(cmd)

	mockCP.AssertExpectations(t)
}

func TestKeys_Table_ArchiveWithoutFlag(t *testing.T) {
	m, _ := createTestModel(t, threeWorkflows())
	_, cmd := press(t, m, "a")
	requireToast(t, cmd, "Archive requires session persistence")
}

func TestKeys_Table_OpenInBrowserWithoutSession(t *testing.T) {
	m, _ := createTestModel(t, threeWorkflows())
	_, cmd := press(t, m, "o")
	requireToast(t, cmd, "No session directory available")
}

func TestKeys_Table_NewWorkflow(t *testing.T) {
	for _, k := range []string{"n", "N"} {
		t.Run(k, func(t *testing.T) {
			m, _, _ := createTestModelWithRegistryService(t, []*controlplane.WorkflowInstance{})
			m, _ = press(t, m, k)
			require.True(t, m.InNewWorkflowModal())
		})
	}
}

func TestKeys_Table_Rename(t *testing.T) {
	m, _ := createTestModel(t, threeWorkflows())
	m, _ = press(t, m, "r")
	require.NotNil(t, m.renameModal)
	require.Equal(t, controlplane.WorkflowID("wf-1"), m.renameModalWfID)
}

func TestKeys_Table_CoordinatorPanelKeys(t *testing.T) {
	m, _ := createTestModel(t, threeWorkflows())

	// ctrl+k / ctrl+j without a panel do nothing.
	m, cmd := press(t, m, "ctrl+k")
	require.Nil(t, cmd)
	require.False(t, m.showCoordinatorPanel)

	m, _ = press(t, m, "ctrl+w")
	require.True(t, m.showCoordinatorPanel)
	require.NotNil(t, m.coordinatorPanel)
	require.Equal(t, FocusTable, m.focus)

	start := m.coordinatorPanel.ActiveTab()
	m, _ = press(t, m, "ctrl+j")
	require.NotEqual(t, start, m.coordinatorPanel.ActiveTab())
	m, _ = press(t, m, "ctrl+k")
	require.Equal(t, start, m.coordinatorPanel.ActiveTab())

	m, _ = press(t, m, "ctrl+w")
	require.False(t, m.showCoordinatorPanel)
	require.Nil(t, m.coordinatorPanel)
}

func TestKeys_Table_EnterFocusesCoordinator(t *testing.T) {
	// Panel closed: enter opens it and focuses it.
	m, _ := createTestModel(t, threeWorkflows())
	m, _ = press(t, m, "enter")
	require.True(t, m.showCoordinatorPanel)
	require.Equal(t, FocusCoordinator, m.focus)

	// Panel open: enter focuses it.
	m, _ = createTestModel(t, threeWorkflows())
	m, _ = press(t, m, "ctrl+w")
	m, _ = press(t, m, "enter")
	require.Equal(t, FocusCoordinator, m.focus)
}

func TestKeys_Table_Quit(t *testing.T) {
	for _, k := range []string{"q", "ctrl+c"} {
		t.Run(k, func(t *testing.T) {
			m, _ := createTestModel(t, threeWorkflows())
			_, cmd := press(t, m, k)
			requireDashboardQuit(t, cmd, k)
		})
	}
}

func TestKeys_Table_UnboundKeyIsNoop(t *testing.T) {
	m, _ := createTestModel(t, threeWorkflows())
	m.selectedIndex = 1
	m, cmd := press(t, m, "z")
	require.Nil(t, cmd)
	require.Equal(t, 1, m.selectedIndex)
	require.Equal(t, FocusTable, m.focus)
}

// === Focus cycling ===

func TestKeys_FocusCycling(t *testing.T) {
	forward := []string{"tab", "ctrl+n"}
	backward := []string{"shift+tab", "ctrl+p"}

	for _, k := range forward {
		t.Run(k, func(t *testing.T) {
			m, _ := createTestModel(t, threeWorkflows())
			m, _ = press(t, m, k)
			require.Equal(t, FocusEpicView, m.focus)
			require.Equal(t, EpicFocusTree, m.epicViewFocus)
			m, _ = press(t, m, k)
			require.Equal(t, EpicFocusDetails, m.epicViewFocus)
			m, _ = press(t, m, k)
			require.Equal(t, FocusTable, m.focus, "no coordinator panel: details wraps to table")
		})
	}
	for _, k := range backward {
		t.Run(k, func(t *testing.T) {
			m, _ := createTestModel(t, threeWorkflows())
			m, _ = press(t, m, k)
			require.Equal(t, FocusEpicView, m.focus)
			require.Equal(t, EpicFocusDetails, m.epicViewFocus)
			m, _ = press(t, m, k)
			require.Equal(t, EpicFocusTree, m.epicViewFocus)
			m, _ = press(t, m, k)
			require.Equal(t, FocusTable, m.focus)
		})
	}
}

// coordinatorFocusedModel returns a model with the coordinator panel open and
// focused, its input in insert mode (vim off).
func coordinatorFocusedModel(t *testing.T) Model {
	t.Helper()
	m, _ := createTestModel(t, threeWorkflows())
	m, _ = press(t, m, "enter")
	require.Equal(t, FocusCoordinator, m.focus)
	require.True(t, m.coordinatorPanel.IsFocused())
	require.False(t, m.coordinatorPanel.IsInputInNormalMode())
	return m
}

func TestKeys_Coordinator_TabCyclesChannel(t *testing.T) {
	m := coordinatorFocusedModel(t)
	require.Equal(t, "dm", m.coordinatorPanel.ActiveChannel())
	m, _ = press(t, m, "tab")
	require.Equal(t, FocusCoordinator, m.focus, "tab keeps coordinator focus")
	require.NotEqual(t, "dm", m.coordinatorPanel.ActiveChannel(), "tab cycles the channel")
}

func TestKeys_Coordinator_InsertModeFocusKeys(t *testing.T) {
	tests := []struct {
		key     string
		focus   DashboardFocus
		epicSub EpicViewFocus
	}{
		{"ctrl+n", FocusTable, EpicFocusTree},
		{"shift+tab", FocusEpicView, EpicFocusDetails},
		{"ctrl+p", FocusEpicView, EpicFocusDetails},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			m := coordinatorFocusedModel(t)
			m, _ = press(t, m, tt.key)
			require.Equal(t, tt.focus, m.focus)
			if tt.focus == FocusEpicView {
				require.Equal(t, tt.epicSub, m.epicViewFocus)
			}
		})
	}
}

func TestKeys_Coordinator_InsertModeTypesKeys(t *testing.T) {
	m := coordinatorFocusedModel(t)
	for _, k := range []string{"q", "?", "j", "s"} {
		var cmd tea.Cmd
		m, cmd = press(t, m, k)
		if cmd != nil {
			_, isQuit := runCmd(cmd).(QuitMsg)
			require.False(t, isQuit, "%q types into the input", k)
		}
	}
	require.Equal(t, "q?js", m.coordinatorPanel.input.Value())
	require.False(t, m.showHelp)
	require.Equal(t, FocusCoordinator, m.focus)
}

func TestKeys_Coordinator_InsertModeCtrlCQuits(t *testing.T) {
	m := coordinatorFocusedModel(t)
	_, cmd := press(t, m, "ctrl+c")
	requireDashboardQuit(t, cmd, "ctrl+c")
}

func TestKeys_Coordinator_InsertModePanelTabs(t *testing.T) {
	m := coordinatorFocusedModel(t)
	start := m.coordinatorPanel.ActiveTab()
	m, _ = press(t, m, "ctrl+j")
	require.NotEqual(t, start, m.coordinatorPanel.ActiveTab())
	m, _ = press(t, m, "ctrl+k")
	require.Equal(t, start, m.coordinatorPanel.ActiveTab())
}

// coordinatorNormalModeModel returns a model whose focused coordinator input is
// in vim normal mode.
func coordinatorNormalModeModel(t *testing.T) Model {
	t.Helper()
	m, _ := createTestModel(t, threeWorkflows())
	m.vimMode = true
	m, _ = press(t, m, "enter")
	require.Equal(t, FocusCoordinator, m.focus)
	m, _ = press(t, m, "esc") // insert -> normal
	require.True(t, m.coordinatorPanel.IsInputInNormalMode())
	return m
}

func TestKeys_Coordinator_NormalMode(t *testing.T) {
	t.Run("?", func(t *testing.T) {
		m := coordinatorNormalModeModel(t)
		m, _ = press(t, m, "?")
		require.True(t, m.showHelp)
	})
	t.Run("ctrl+w", func(t *testing.T) {
		m := coordinatorNormalModeModel(t)
		m, _ = press(t, m, "ctrl+w")
		require.False(t, m.showCoordinatorPanel)
		require.Nil(t, m.coordinatorPanel)
		require.Equal(t, FocusTable, m.focus)
	})
	t.Run("ctrl+j/ctrl+k", func(t *testing.T) {
		m := coordinatorNormalModeModel(t)
		start := m.coordinatorPanel.ActiveTab()
		m, _ = press(t, m, "ctrl+j")
		require.NotEqual(t, start, m.coordinatorPanel.ActiveTab())
		m, _ = press(t, m, "ctrl+k")
		require.Equal(t, start, m.coordinatorPanel.ActiveTab())
	})
	for _, k := range []string{"q", "ctrl+c"} {
		t.Run(k, func(t *testing.T) {
			m := coordinatorNormalModeModel(t)
			_, cmd := press(t, m, k)
			requireDashboardQuit(t, cmd, k)
		})
	}
	t.Run("i forwarded to vim", func(t *testing.T) {
		m := coordinatorNormalModeModel(t)
		m, _ = press(t, m, "i")
		require.False(t, m.coordinatorPanel.IsInputInNormalMode(), "i enters insert mode")
	})
}

// Without a panel, coordinator focus handles its keys in handleCoordinatorKeys.
func TestKeys_Coordinator_NoPanel(t *testing.T) {
	newModel := func(t *testing.T) Model {
		m, _ := createTestModel(t, threeWorkflows())
		m.focus = FocusCoordinator
		return m
	}
	t.Run("?", func(t *testing.T) {
		m, _ := press(t, newModel(t), "?")
		require.True(t, m.showHelp)
	})
	t.Run("ctrl+w", func(t *testing.T) {
		m, _ := press(t, newModel(t), "ctrl+w")
		require.Equal(t, FocusTable, m.focus)
		require.False(t, m.showCoordinatorPanel)
	})
	for _, k := range []string{"ctrl+k", "ctrl+j"} {
		t.Run(k, func(t *testing.T) {
			m, cmd := press(t, newModel(t), k)
			require.Nil(t, cmd)
			require.Equal(t, FocusCoordinator, m.focus)
		})
	}
	for _, k := range []string{"q", "ctrl+c", "esc"} {
		t.Run(k, func(t *testing.T) {
			_, cmd := press(t, newModel(t), k)
			requireDashboardQuit(t, cmd, k)
		})
	}
}

// === CoordinatorPanel.Update ===

func TestKeys_CoordinatorPanel_TabKeysWhenUnfocused(t *testing.T) {
	panel := NewCoordinatorPanel(false, false, true, nil)
	require.False(t, panel.IsFocused())
	start := panel.ActiveTab()
	panel, _ = panel.Update(testutil.KeyPress("ctrl+j"))
	require.NotEqual(t, start, panel.ActiveTab())
	panel, _ = panel.Update(testutil.KeyPress("ctrl+k"))
	require.Equal(t, start, panel.ActiveTab())

	// Other keys are ignored while unfocused.
	panel, _ = panel.Update(testutil.KeyPress("tab"))
	require.Equal(t, "dm", panel.ActiveChannel())
}

func focusedPanel(t *testing.T) *CoordinatorPanel {
	t.Helper()
	panel := NewCoordinatorPanel(false, false, true, nil)
	panel.SetWorkflow("wf-1", nil)
	panel.Focus()
	return panel
}

func TestKeys_CoordinatorPanel_Tab(t *testing.T) {
	panel := focusedPanel(t)
	panel, _ = panel.Update(testutil.KeyPress("tab"))
	require.NotEqual(t, "dm", panel.ActiveChannel())
	require.Equal(t, panel.messagesTabIndex(), panel.ActiveTab())
}

func TestKeys_CoordinatorPanel_CtrlT(t *testing.T) {
	// DM: hint toast.
	panel := focusedPanel(t)
	_, cmd := panel.Update(testutil.KeyPress("ctrl+t"))
	requireToast(t, cmd, "Thread picker")

	// Channel: request thread load.
	panel = focusedPanel(t)
	panel.CycleChannel()
	channel := panel.ActiveChannel()
	_, cmd = panel.Update(testutil.KeyPress("ctrl+t"))
	require.NotNil(t, cmd)
	load, ok := runCmd(cmd).(LoadThreadsMsg)
	require.True(t, ok, "ctrl+t in a channel should request threads")
	require.Equal(t, channel, load.Channel)
	require.Equal(t, controlplane.WorkflowID("wf-1"), load.WorkflowID)
}

func TestKeys_CoordinatorPanel_EscClearsThread(t *testing.T) {
	panel := focusedPanel(t)
	panel.CycleChannel()
	panel.SetActiveThread("thread-1")
	panel, _ = panel.Update(testutil.KeyPress("esc"))
	require.Empty(t, panel.ActiveThreadID())
}

func TestKeys_CoordinatorPanel_EscWithInputKeepsThread(t *testing.T) {
	panel := focusedPanel(t)
	panel.CycleChannel()
	panel.SetActiveThread("thread-1")
	panel, _ = panel.Update(testutil.KeyPress("x"))
	panel, _ = panel.Update(testutil.KeyPress("esc"))
	require.Equal(t, "thread-1", panel.ActiveThreadID())
}

// === Epic tree ===

func TestKeys_EpicView_Global(t *testing.T) {
	for _, sub := range []EpicViewFocus{EpicFocusTree, EpicFocusDetails} {
		t.Run("?", func(t *testing.T) {
			m := createEpicTreeTestModelWithTree(t)
			m.epicViewFocus = sub
			m, _ = press(t, m, "?")
			require.True(t, m.showHelp)
		})
		t.Run("ctrl+w", func(t *testing.T) {
			m := createEpicTreeTestModelWithTree(t)
			m.epicViewFocus = sub
			m, _ = press(t, m, "ctrl+w")
			require.True(t, m.showCoordinatorPanel)
		})
		for _, k := range []string{"q", "ctrl+c", "esc"} {
			t.Run(k, func(t *testing.T) {
				m := createEpicTreeTestModelWithTree(t)
				m.epicViewFocus = sub
				_, cmd := press(t, m, k)
				requireDashboardQuit(t, cmd, k)
			})
		}
	}
}

func TestKeys_EpicTree_Cursor(t *testing.T) {
	for _, k := range []string{"j", "down"} {
		t.Run(k, func(t *testing.T) {
			m := createEpicTreeTestModelWithTree(t)
			m, _ = press(t, m, k)
			require.Equal(t, "task-1", m.epicTree.SelectedNode().Issue.ID)
			require.True(t, m.hasEpicDetail)
		})
	}
	for _, k := range []string{"k", "up"} {
		t.Run(k, func(t *testing.T) {
			m := createEpicTreeTestModelWithTree(t)
			m.epicTree.MoveCursor(2)
			m, _ = press(t, m, k)
			require.Equal(t, "task-1", m.epicTree.SelectedNode().Issue.ID)
		})
	}
}

func TestKeys_EpicTree_EnterRefocuses(t *testing.T) {
	m := createEpicTreeTestModelWithTree(t)
	m.epicTree.MoveCursor(1)
	m, _ = press(t, m, "enter")
	require.Equal(t, "task-1", m.epicTree.Root().Issue.ID)
}

func TestKeys_EpicTree_DirectionAndMode(t *testing.T) {
	m := createEpicTreeTestModelWithTree(t)
	m.lastLoadedEpicID = "epic-123"
	m, cmd := press(t, m, "d")
	require.Equal(t, tree.DirectionUp, m.epicTree.Direction())
	require.NotNil(t, cmd, "d reloads the tree")

	m = createEpicTreeTestModelWithTree(t)
	m, _ = press(t, m, "m")
	require.Equal(t, tree.ModeChildren, m.epicTree.Mode())
}

func TestKeys_EpicTree_PaneSwitch(t *testing.T) {
	for _, k := range []string{"l", "right"} {
		t.Run("tree "+k, func(t *testing.T) {
			m := createEpicTreeTestModelWithTree(t)
			m, _ = press(t, m, k)
			require.Equal(t, EpicFocusDetails, m.epicViewFocus)
		})
	}
	for _, k := range []string{"h", "left"} {
		t.Run("tree "+k, func(t *testing.T) {
			m := createEpicTreeTestModelWithTree(t)
			m, _ = press(t, m, k)
			require.Equal(t, EpicFocusTree, m.epicViewFocus)
			require.Equal(t, FocusEpicView, m.focus)
		})
	}
	for _, k := range []string{"h", "left"} {
		t.Run("details "+k, func(t *testing.T) {
			m := createEpicTreeTestModelWithTree(t)
			m.epicViewFocus = EpicFocusDetails
			m, _ = press(t, m, k)
			require.Equal(t, EpicFocusTree, m.epicViewFocus)
		})
	}
	for _, k := range []string{"l", "right"} {
		t.Run("details "+k, func(t *testing.T) {
			m := createEpicTreeTestModelWithTree(t)
			m.epicViewFocus = EpicFocusDetails
			m, _ = press(t, m, k)
			require.Equal(t, EpicFocusDetails, m.epicViewFocus)
		})
	}
}

func TestKeys_EpicTree_Yank(t *testing.T) {
	m := createEpicTreeTestModelWithTree(t)
	clip := mocks.NewMockClipboard(t)
	clip.EXPECT().Copy("epic-123").Return(nil).Once()
	m.services.Clipboard = clip
	_, cmd := press(t, m, "y")
	requireToast(t, cmd, "epic-123")
}

func TestKeys_EpicDetails_YankDescription(t *testing.T) {
	m := createEpicTreeTestModelWithTree(t)
	m.epicTree.SelectedNode().Issue.DescriptionText = "the description"
	m.epicViewFocus = EpicFocusDetails
	clip := mocks.NewMockClipboard(t)
	clip.EXPECT().Copy("the description").Return(nil).Once()
	m.services.Clipboard = clip
	_, cmd := press(t, m, "y")
	require.NotNil(t, cmd)
}

func TestKeys_EpicTree_CtrlEOpensEditor(t *testing.T) {
	for _, sub := range []EpicViewFocus{EpicFocusTree, EpicFocusDetails} {
		m := createEpicTreeTestModelWithTree(t)
		m.epicViewFocus = sub
		m, _ = press(t, m, "ctrl+e")
		require.NotNil(t, m.issueEditor)
		require.Equal(t, "epic-123", m.editingIssue.ID)
	}
}

// epicDetailsScrollModel returns a model whose details pane shows a long issue.
func epicDetailsScrollModel(t *testing.T) Model {
	t.Helper()
	m := createEpicTreeTestModelWithTree(t)
	var desc strings.Builder
	for i := range 200 {
		fmt.Fprintf(&desc, "line %d\n\n", i)
	}
	m.epicTree.SelectedNode().Issue.DescriptionText = desc.String()
	m.updateEpicDetail()
	m.epicViewFocus = EpicFocusDetails
	require.True(t, m.hasEpicDetail)
	return m
}

func TestKeys_EpicDetails_ScrollKeysForwarded(t *testing.T) {
	// G scrolls the details to the bottom, g back to the top; j/k move a line.
	m := epicDetailsScrollModel(t)
	top := m.epicDetails.View()

	m, _ = press(t, m, "G")
	bottom := m.epicDetails.View()
	require.True(t, top != bottom, "G should scroll details")

	m, _ = press(t, m, "g")
	require.True(t, top == m.epicDetails.View(), "g should scroll back to top")

	m, _ = press(t, m, "j")
	require.True(t, top != m.epicDetails.View(), "j should scroll down")
	m, _ = press(t, m, "k")
	require.True(t, top == m.epicDetails.View(), "k should scroll up")
}

func TestKeys_EpicDetails_ArrowKeysNotForwarded(t *testing.T) {
	// Only j/k/g/G reach the details pane; the arrow keys are not forwarded.
	m := epicDetailsScrollModel(t)
	top := m.epicDetails.View()
	m, cmd := press(t, m, "down")
	require.Nil(t, cmd)
	require.True(t, top == m.epicDetails.View(), "down should not scroll details")
}

func TestKeys_EpicDetails_NoDetailIsNoop(t *testing.T) {
	m := createEpicTreeTestModelWithTree(t)
	m.epicViewFocus = EpicFocusDetails
	m.hasEpicDetail = false
	m, cmd := press(t, m, "j")
	require.Nil(t, cmd)
	require.Equal(t, EpicFocusDetails, m.epicViewFocus)
}
