package testutil

import (
	tea "github.com/charmbracelet/bubbletea"
)

// KeyPress returns the tea.KeyMsg a terminal sends for the key named k, in
// tea.KeyMsg.String() form: "enter", "esc", "tab", "shift+tab", "up",
// "ctrl+]", "ctrl+n" and so on. Any other name is typed as runes ("q", "G",
// "/", "?"). Behavior tests use it to press keys by the names the handlers
// match on, so a test reads like the key it exercises.
func KeyPress(k string) tea.KeyMsg {
	// tea's named keys are the control codes (0-31, 127) and the negative
	// special keys (arrows, tab variants, function keys).
	for kt := tea.KeyType(-200); kt <= 127; kt++ {
		if kt == tea.KeyRunes {
			continue
		}
		if kt.String() == k {
			return tea.KeyMsg{Type: kt}
		}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}
