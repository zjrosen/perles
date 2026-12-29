package keys

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/key"
)

// DashboardKeyConflict reports what k, a terminal key name such as "ctrl+o",
// already does in Kanban, or "" when it is free. Kanban matches its own keys
// before the dashboard key or, for the later ones, would lose them to it, so
// neither can share a key.
func DashboardKeyConflict(k string) string {
	return boundAction(k, "in Kanban", append(helpBindings(KanbanHelp()), appBindings()...))
}

// SearchKeyConflict reports what k already does in Kanban or Search, or "" when
// it is free. The app matches the search key before either mode sees it, also
// while text is typed, so a key that types or edits text is not free either.
func SearchKeyConflict(k string) string {
	if action := DashboardKeyConflict(k); action != "" {
		return action
	}
	bindings := helpBindings(SearchHelp())
	bindings = append(bindings, helpBindings(TreeHelp())...)
	// Pane, field and text keys the help overlays do not list.
	bindings = append(bindings,
		Component.Tab, Component.ShiftTab, Component.Next, Component.Prev, Component.Delete)
	if action := boundAction(k, "in Search", bindings); action != "" {
		return action
	}
	if k == "space" || utf8.RuneCountInString(k) == 1 {
		return "typing text"
	}
	return ""
}

// appBindings are the keys the app itself matches while Kanban is shown.
func appBindings() []key.Binding {
	return []key.Binding{App.ToggleChatPanel, App.ChatFocus, Component.Close}
}

// helpBindings returns every binding of the overlay columns.
func helpBindings(columns HelpColumns) []key.Binding {
	var all []key.Binding
	for _, column := range columns {
		for _, section := range column {
			all = append(all, section.Bindings...)
		}
	}
	return all
}

// boundAction describes the binding of bindings that has key k, or returns "".
// The mode-switch bindings are skipped: they are what is being configured.
func boundAction(k, where string, bindings []key.Binding) string {
	for _, b := range bindings {
		if slices.Equal(b.Keys(), Kanban.SwitchMode.Keys()) || slices.Equal(b.Keys(), Kanban.Dashboard.Keys()) {
			continue
		}
		if slices.Contains(b.Keys(), k) {
			return strings.TrimSpace(b.Help().Desc) + " " + where
		}
	}
	return ""
}
