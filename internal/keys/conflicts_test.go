package keys

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDashboardKeyConflict(t *testing.T) {
	for k, want := range map[string]string{
		"r":      "refresh issues in Kanban",
		"j":      "up/down in Kanban",
		"left":   "left/right in Kanban",
		"ctrl+d": "delete issue in Kanban",
		"ctrl+n": "next view in Kanban",
		"ctrl+w": "toggle chat panel in Kanban",
		"ctrl+x": "close in Kanban",
		// Free, or only used in Search.
		"ctrl+o": "",
		"ctrl+@": "",
		"ctrl+s": "",
		"b":      "",
		"f2":     "",
	} {
		require.Equal(t, want, DashboardKeyConflict(k), k)
	}
}

func TestSearchKeyConflict(t *testing.T) {
	for k, want := range map[string]string{
		"r":         "refresh issues in Kanban",
		"ctrl+s":    "save to view in Search",
		"u":         "go back (prev root) in Search",
		"shift+tab": "prev field in Search",
		"backspace": "delete in Search",
		"b":         "typing text",
		"5":         "typing text",
		"space":     "typing text",
		"ctrl+@":    "",
		"ctrl+o":    "",
		"alt+s":     "",
		"f5":        "",
	} {
		require.Equal(t, want, SearchKeyConflict(k), k)
	}
}
