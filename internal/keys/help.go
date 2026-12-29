package keys

import "github.com/charmbracelet/bubbles/key"

// HelpSection is one titled block of rows in the help overlay.
type HelpSection struct {
	Title    string
	Bindings []key.Binding
}

// HelpColumns is the content of one help overlay: one entry per column, each
// a stack of sections rendered top to bottom.
type HelpColumns [][]HelpSection

// The help functions build the overlay groups from the package-level
// bindings each time they are called, so a key rebound by ApplyConfig shows
// its configured key. The overlay text of a row can differ from the binding's
// own help (helpAs), but its keys always come from the binding the handler
// matches.

// helpAs returns a copy of b that shows key k and description desc in help.
func helpAs(b key.Binding, k, desc string) key.Binding {
	b.SetHelp(k, desc)
	return b
}

// helpJoin returns a binding with the keys of every binding in bs, shown in
// help as one row with key k and description desc (e.g. h/l for left/right).
func helpJoin(k, desc string, bs ...key.Binding) key.Binding {
	var all []string
	for _, b := range bs {
		all = append(all, b.Keys()...)
	}
	return key.NewBinding(key.WithKeys(all...), key.WithHelp(k, desc))
}

// commentDetailsHelp is the add-comment row of the issue details pane.
func commentDetailsHelp() key.Binding {
	return helpAs(Component.CommentAction, "c", "add comment (details)")
}

// ChatPanelHelp returns the AI chat panel keys (kanban and search).
func ChatPanelHelp() []key.Binding {
	return []key.Binding{
		App.ToggleChatPanel,
		App.ChatFocus,
		App.ChatNextTab,
		App.ChatPrevTab,
		App.ChatCycleTab,
		App.ChatWorkflows,
		App.ChatNextSession,
		App.ChatPrevSession,
	}
}

// KanbanHelp returns the kanban help overlay columns. The overlay adds the
// user actions after the last column.
func KanbanHelp() HelpColumns {
	nav := []key.Binding{
		helpJoin("h/l", "left/right", Common.Left, Common.Right),
		helpJoin("j/k", "up/down", Common.Down, Common.Up),
		Kanban.SwitchMode,
	}
	nav = append(nav, ChatPanelHelp()...)
	nav = append(nav, Kanban.Dashboard)

	return HelpColumns{
		{{Title: "Actions", Bindings: []key.Binding{
			Kanban.Enter,
			Kanban.Refresh,
			Kanban.Yank,
			Kanban.NewIssue,
			Kanban.AddColumn,
			Kanban.EditColumn,
			Kanban.DeleteColumn,
			Kanban.MoveColumnLeft,
			Kanban.MoveColumnRight,
			helpAs(Component.ModeToggle, "m", "toggle tree mode"),
			Component.EditAction,
			Component.DelAction,
			DiffViewer.Open,
		}}},
		{{Title: "Views", Bindings: []key.Binding{
			Kanban.NextView,
			Kanban.PrevView,
			Kanban.ViewMenu,
			Kanban.SearchFromColumn,
		}}},
		{{Title: "Navigation", Bindings: nav}},
		{{Title: "General", Bindings: []key.Binding{
			Common.Help,
			Kanban.ToggleStatus,
			Common.Quit,
		}}},
	}
}

// SearchHelp returns the search (list sub-mode) help overlay columns. The
// overlay adds the user actions after the last column.
func SearchHelp() HelpColumns {
	return HelpColumns{
		{{Title: "Navigation", Bindings: []key.Binding{
			Search.Left,
			Search.Right,
			Search.Up,
			Search.Down,
			Search.FocusSearch,
			Search.Blur,
		}}},
		{{Title: "Actions", Bindings: []key.Binding{
			Search.OpenTree,
			Search.Yank,
			Search.SaveColumn,
			Component.EditAction,
			Component.DelAction,
			commentDetailsHelp(),
			DiffViewer.Open,
		}}},
		{{Title: "General", Bindings: []key.Binding{
			Search.SwitchMode,
			Search.Help,
			Search.Quit,
		}}},
	}
}

// TreeHelp returns the search tree sub-mode help overlay columns. The overlay
// adds the user actions after the last column.
func TreeHelp() HelpColumns {
	return HelpColumns{
		{{Title: "Navigation", Bindings: []key.Binding{
			helpAs(Search.Down, "j/↓", "move cursor down"),
			helpAs(Search.Up, "k/↑", "move cursor up"),
			helpJoin("l/Tab", "focus details panel", Search.Right, Component.Tab),
			helpAs(Search.Left, "h", "focus tree panel"),
		}}},
		{{Title: "Tree Actions", Bindings: []key.Binding{
			helpAs(Search.OpenTree, "Enter", "refocus on node"),
			helpAs(Search.TreeBack, "u", "go back (prev root)"),
			helpAs(Search.TreeRoot, "U", "go to original root"),
			Search.TreeDir,
			helpAs(Component.ModeToggle, "m", "toggle mode (deps/children)"),
			Search.Yank,
			Search.SaveColumn,
			Component.EditAction,
			Component.DelAction,
			commentDetailsHelp(),
			DiffViewer.Open,
		}}},
		{{Title: "General", Bindings: []key.Binding{
			helpAs(Search.FocusSearch, "/", "switch to list mode"),
			Search.SwitchMode,
			helpAs(Search.Blur, "Esc", "return to kanban"),
			helpAs(Search.Help, "?", "toggle this help"),
			Search.Quit,
		}}},
	}
}

// CoordinatorHelp returns the dashboard coordinator panel keys.
func CoordinatorHelp() HelpSection {
	return HelpSection{Title: "Coordinator", Bindings: []key.Binding{
		Dashboard.FocusCoordinator,
		helpAs(Dashboard.ToggleCoordinator, "ctrl+w", "toggle coordinator"),
		Dashboard.PrevTab,
		Dashboard.NextTab,
		helpAs(Dashboard.CycleChannel, "tab", "cycle channel"),
		Dashboard.ThreadPicker,
	}}
}

// EpicTreeHelp returns the dashboard epic tree and details keys.
func EpicTreeHelp() HelpSection {
	return HelpSection{Title: "Epic Tree", Bindings: []key.Binding{
		Component.EditAction,
		commentDetailsHelp(),
		helpAs(Dashboard.Yank, "y", "copy ID/description"),
		helpJoin("h/l", "tree ↔ details", Dashboard.TreePane, Dashboard.DetailsPane),
		helpAs(Dashboard.TreeRefocus, "enter", "refocus on node"),
		Dashboard.TreeDirection,
		Component.ModeToggle,
	}}
}

// DashboardHelp returns the dashboard help overlay columns.
func DashboardHelp() HelpColumns {
	return HelpColumns{
		{{Title: "Navigation", Bindings: []key.Binding{
			Dashboard.Up,
			Dashboard.Down,
			Dashboard.GotoTop,
			Dashboard.GotoBottom,
			helpAs(Dashboard.NextZone, "tab", "next focus zone"),
			helpAs(Dashboard.PrevZone, "shift+tab", "previous focus zone"),
			Dashboard.Filter,
			helpAs(Dashboard.Back, "esc", "clear filter / kanban"),
		}}},
		{
			{Title: "Workflow Actions", Bindings: []key.Binding{
				Dashboard.Start,
				Dashboard.Stop,
				Dashboard.New,
				Dashboard.Rename,
				helpAs(Dashboard.Archive, "a", "archive (session-persistence)"),
				Dashboard.OpenInBrowser,
				Dashboard.Help,
				Dashboard.Quit,
			}},
			CoordinatorHelp(),
		},
		{EpicTreeHelp()},
	}
}
