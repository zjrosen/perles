package keys

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/key"
	"github.com/stretchr/testify/require"
)

// updateKeysDoc rewrites the generated block of docs/reference/keybindings.md:
// go test ./internal/keys/... -update
var updateKeysDoc = flag.Bool("update", false, "rewrite the generated block of docs/reference/keybindings.md")

const (
	keysDocPath       = keyDocsRepoRoot + "docs/reference/keybindings.md"
	keysDocBeginMark  = "<!-- BEGIN GENERATED: go test ./internal/keys/... -update -->"
	keysDocEndMark    = "<!-- END GENERATED -->"
	keysDocUpdateHint = "docs/reference/keybindings.md is out of date with the help overlay groups in internal/keys/help.go; run: go test ./internal/keys/... -update"
)

// keysDocMode is one help overlay the reference page lists, under Heading.
type keysDocMode struct {
	Heading string
	Help    func() HelpColumns
}

// keysDocModes are the help overlays on the reference page, in page order.
func keysDocModes() []keysDocMode {
	return []keysDocMode{
		{Heading: "Kanban", Help: KanbanHelp},
		{Heading: "Search", Help: SearchHelp},
		{Heading: "Dependency Explorer", Help: TreeHelp},
		{Heading: "Dashboard", Help: DashboardHelp},
	}
}

// TestKeybindingsReferenceDoc keeps docs/reference/keybindings.md in sync with
// the help overlay groups. Only the block between the markers is generated;
// the text around it is hand-written and preserved by -update.
func TestKeybindingsReferenceDoc(t *testing.T) {
	resetKeyBindings(t)

	generated := renderKeysReference(keysDocModes())

	raw, err := os.ReadFile(keysDocPath)
	require.NoError(t, err, "read %s", keysDocPath)
	page := strings.ReplaceAll(string(raw), "\r\n", "\n")

	require.Equal(t, 1, strings.Count(page, keysDocBeginMark), "%s must contain %q exactly once", keysDocPath, keysDocBeginMark)
	require.Equal(t, 1, strings.Count(page, keysDocEndMark), "%s must contain %q exactly once", keysDocPath, keysDocEndMark)
	blockStart := strings.Index(page, keysDocBeginMark) + len(keysDocBeginMark)
	end := strings.Index(page[blockStart:], keysDocEndMark)
	require.True(t, end >= 0, "%s must contain %q after %q", keysDocPath, keysDocEndMark, keysDocBeginMark)
	end += blockStart

	head := page[:blockStart]
	tail := page[end:]
	current := page[blockStart:end]
	want := "\n\n" + generated + "\n"

	if *updateKeysDoc {
		if current != want {
			path, err := filepath.Abs(keysDocPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, []byte(head+want+tail), 0o644))
		}
		return
	}

	require.Equal(t, want, current, keysDocUpdateHint)
}

// TestRenderKeysReference_Rows checks the rows the page must have: every key
// of a binding (not only its help text), in normalized form, under the mode and
// section the overlay shows it in.
func TestRenderKeysReference_Rows(t *testing.T) {
	resetKeyBindings(t)

	out := renderKeysReference(keysDocModes())
	require.Equal(t, out, renderKeysReference(keysDocModes()), "deterministic")
	for _, want := range []string{
		"## Kanban\n\n### Actions\n\n| Key | Action |\n|-----|--------|\n",
		"## Search\n",
		"## Dependency Explorer\n",
		"## Dashboard\n",
		"### Workflow Actions",
		"### Coordinator",
		"### Epic Tree",
		"| `ctrl+space` | search mode |",
		"| `ctrl+o` | dashboard |",
		"| `h` / `left` / `l` / `right` | left/right |",
		"| `l` / `right` / `tab` | focus details panel |",
	} {
		require.Contains(t, out, want)
	}
}

// TestRenderKeysReference_Format checks cell escaping, key normalization,
// duplicate keys and that a disabled binding or empty section is skipped.
func TestRenderKeysReference_Format(t *testing.T) {
	disabled := key.NewBinding(key.WithKeys("z"), key.WithHelp("z", "off"))
	disabled.SetEnabled(false)
	modes := []keysDocMode{{Heading: "Mode", Help: func() HelpColumns {
		return HelpColumns{
			{{Title: "One", Bindings: []key.Binding{
				key.NewBinding(key.WithKeys(" ", "ctrl+@"), key.WithHelp("space", "a | b")),
				helpJoin("j/k", "move", key.NewBinding(key.WithKeys("j", "down")), key.NewBinding(key.WithKeys("j", "k"))),
				disabled,
			}}},
			{{Title: "Empty", Bindings: []key.Binding{disabled}}},
		}
	}}}

	out := renderKeysReference(modes)
	require.Equal(t, "## Mode\n\n### One\n\n| Key | Action |\n|-----|--------|\n"+
		"| `space` / `ctrl+space` | a \\| b |\n"+
		"| `j` / `down` / `k` | move |", out)
}

// renderKeysReference renders the help overlay groups of modes as Markdown:
// one ## heading per mode and one ### table per overlay section.
func renderKeysReference(modes []keysDocMode) string {
	var b bytes.Buffer
	for _, m := range modes {
		fmt.Fprintf(&b, "## %s\n", m.Heading)
		for _, column := range m.Help() {
			for _, sec := range column {
				var rows []string
				for _, binding := range sec.Bindings {
					if !binding.Enabled() {
						continue
					}
					rows = append(rows, fmt.Sprintf("| %s | %s |", keysDocKeyCell(binding.Keys()), keysDocCell(binding.Help().Desc)))
				}
				if len(rows) == 0 {
					continue
				}
				fmt.Fprintf(&b, "\n### %s\n\n", sec.Title)
				b.WriteString("| Key | Action |\n|-----|--------|\n")
				b.WriteString(strings.Join(rows, "\n") + "\n")
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// keysDocKeyCell renders a binding's keys, normalized and deduplicated, as
// backticked spans joined by " / ".
func keysDocKeyCell(keys []string) string {
	var names []string
	for _, k := range keys {
		name := normalizeKeyName(k)
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for i, name := range names {
		names[i] = "`" + name + "`"
	}
	return strings.Join(names, " / ")
}

// keysDocCell makes s safe for a single Markdown table cell.
func keysDocCell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, "|", `\|`)
}
