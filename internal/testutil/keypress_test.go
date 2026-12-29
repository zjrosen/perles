package testutil

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"
)

func TestKeyPress(t *testing.T) {
	cases := map[string]tea.KeyType{
		"enter":     tea.KeyEnter,
		"esc":       tea.KeyEsc,
		"tab":       tea.KeyTab,
		"shift+tab": tea.KeyShiftTab,
		"up":        tea.KeyUp,
		"down":      tea.KeyDown,
		"left":      tea.KeyLeft,
		"right":     tea.KeyRight,
		"ctrl+c":    tea.KeyCtrlC,
		"ctrl+]":    tea.KeyCtrlCloseBracket,
		"ctrl+@":    tea.KeyCtrlAt,
		"ctrl+n":    tea.KeyCtrlN,
	}
	for name, kt := range cases {
		msg := KeyPress(name)
		require.Equal(t, kt, msg.Type, name)
		require.Equal(t, name, msg.String(), name)
	}
	for _, name := range []string{"q", "G", "/", "?", "@"} {
		msg := KeyPress(name)
		require.Equal(t, tea.KeyRunes, msg.Type, name)
		require.Equal(t, name, msg.String(), name)
	}
}
