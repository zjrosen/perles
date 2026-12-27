package cmd

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

// updateCLIDoc rewrites the generated block of docs/reference/cli.md:
// go test ./cmd/... -update
var updateCLIDoc = flag.Bool("update", false, "rewrite the generated block of docs/reference/cli.md")

const (
	cliDocPath       = "../docs/reference/cli.md"
	cliDocBeginMark  = "<!-- BEGIN GENERATED: go test ./cmd/... -update -->"
	cliDocEndMark    = "<!-- END GENERATED -->"
	cliDocUpdateHint = "docs/reference/cli.md is out of date with the cobra commands; run: go test ./cmd/... -update"
)

// TestCLIReferenceDoc keeps docs/reference/cli.md in sync with the production
// cobra tree rooted at rootCmd. Only the block between the markers is
// generated; the text around it is hand-written and preserved by -update.
func TestCLIReferenceDoc(t *testing.T) {
	// cobra adds these built-ins when a command executes; add them here so the
	// page lists what a user actually gets. Each call is idempotent.
	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()
	rootCmd.InitDefaultVersionFlag()

	generated := renderCLIReference(rootCmd)

	raw, err := os.ReadFile(cliDocPath)
	require.NoError(t, err, "read %s", cliDocPath)
	page := strings.ReplaceAll(string(raw), "\r\n", "\n")

	require.Equal(t, 1, strings.Count(page, cliDocBeginMark), "%s must contain %q exactly once", cliDocPath, cliDocBeginMark)
	require.Equal(t, 1, strings.Count(page, cliDocEndMark), "%s must contain %q exactly once", cliDocPath, cliDocEndMark)
	blockStart := strings.Index(page, cliDocBeginMark) + len(cliDocBeginMark)
	end := strings.Index(page[blockStart:], cliDocEndMark)
	require.True(t, end >= 0, "%s must contain %q after %q", cliDocPath, cliDocEndMark, cliDocBeginMark)
	end += blockStart

	head := page[:blockStart]
	tail := page[end:]
	current := page[blockStart:end]
	want := "\n\n" + generated + "\n"

	if *updateCLIDoc {
		if current != want {
			path, err := filepath.Abs(cliDocPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, []byte(head+want+tail), 0o644))
		}
		return
	}

	require.Equal(t, want, current, cliDocUpdateHint)
}

// TestRenderCLIReference_Deterministic renders the tree twice and expects the
// same bytes, and checks the commands and flags the page must list.
func TestRenderCLIReference_Deterministic(t *testing.T) {
	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()
	rootCmd.InitDefaultVersionFlag()

	first := renderCLIReference(rootCmd)
	require.Equal(t, first, renderCLIReference(rootCmd))

	for _, want := range []string{
		"### perles help",
		"### perles completion",
		"### perles completion bash",
		"### perles daemon",
		"### perles update",
		"### perles registry:list",
		"| `-v`, `--version` | string |",
		"| `-p`, `--port` | int | `0` |",
		"| `-n`, `--namespace` | string |",
		"| `-l`, `--label` | stringArray | `[]` |",
		"| `-c`, `--config` | string |",
		"| `-d`, `--debug` | bool | `false` |",
		"| `-b`, `--beads-dir` | string |",
		"| `--markdown-style` | string |",
	} {
		require.Contains(t, first, want)
	}
	require.NotContains(t, first, "__complete", "hidden commands are omitted")
}

// TestRenderCLIReference_OmitsHiddenAndDeprecated checks the renderer skips
// hidden or deprecated commands and flags (none exist in perles today).
func TestRenderCLIReference_OmitsHiddenAndDeprecated(t *testing.T) {
	root := &cobra.Command{Use: "tool", Short: "Root"}
	root.Flags().Bool("visible", false, "shown | piped")
	root.Flags().Bool("secret", false, "hidden flag")
	require.NoError(t, root.Flags().MarkHidden("secret"))
	root.Flags().Bool("old", false, "deprecated flag")
	require.NoError(t, root.Flags().MarkDeprecated("old", "use --visible"))

	root.AddCommand(
		&cobra.Command{Use: "shown", Short: "Shown", Run: func(*cobra.Command, []string) {}},
		&cobra.Command{Use: "ghost", Short: "Ghost", Hidden: true, Run: func(*cobra.Command, []string) {}},
		&cobra.Command{Use: "legacy", Short: "Legacy", Deprecated: "gone", Run: func(*cobra.Command, []string) {}},
	)

	out := renderCLIReference(root)
	require.Contains(t, out, "### tool shown")
	require.Contains(t, out, "| `--visible` | bool | `false` | shown \\| piped |")
	for _, absent := range []string{"ghost", "legacy", "secret", "--old"} {
		require.NotContains(t, out, absent)
	}
}

// renderCLIReference renders the commands and flags under root as Markdown.
func renderCLIReference(root *cobra.Command) string {
	cmds := visibleCommands(root)
	for _, c := range cmds {
		c.InitDefaultHelpFlag()
	}

	var b bytes.Buffer
	b.WriteString("## Commands\n\n")
	b.WriteString("| Command | Description |\n")
	b.WriteString("|---------|-------------|\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "| `%s` | %s |\n", c.CommandPath(), cliDocCell(c.Short))
	}

	global := visibleFlags(root.PersistentFlags())
	if len(global) > 0 {
		b.WriteString("\n## Global flags\n\n")
		b.WriteString("These flags work with every command.\n\n")
		writeFlagTable(&b, global)
	}

	b.WriteString("\n## Command reference\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "\n### %s\n\n", c.CommandPath())
		fmt.Fprintf(&b, "%s\n\n", cliDocCell(c.Short))
		fmt.Fprintf(&b, "```text\n%s\n```\n", c.UseLine())

		var local []*pflag.Flag
		for _, f := range visibleFlags(c.LocalFlags()) {
			// Skip only the root persistent flag itself (listed under Global
			// flags), not a local flag that happens to share its name.
			if root.PersistentFlags().Lookup(f.Name) != f {
				local = append(local, f)
			}
		}
		if len(local) > 0 {
			b.WriteString("\n")
			writeFlagTable(&b, local)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// visibleCommands returns root and its descendants depth-first in name order,
// skipping hidden and deprecated commands and their subtrees.
func visibleCommands(root *cobra.Command) []*cobra.Command {
	var out []*cobra.Command
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Hidden || c.Deprecated != "" {
			return
		}
		out = append(out, c)
		children := append([]*cobra.Command(nil), c.Commands()...)
		sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })
		for _, child := range children {
			walk(child)
		}
	}
	walk(root)
	return out
}

// visibleFlags returns the non-hidden, non-deprecated flags of fs by name.
func visibleFlags(fs *pflag.FlagSet) []*pflag.Flag {
	var out []*pflag.Flag
	fs.VisitAll(func(f *pflag.Flag) {
		if !f.Hidden && f.Deprecated == "" {
			out = append(out, f)
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func writeFlagTable(b *bytes.Buffer, flags []*pflag.Flag) {
	b.WriteString("| Flag | Type | Default | Description |\n")
	b.WriteString("|------|------|---------|-------------|\n")
	for _, f := range flags {
		name := "`--" + f.Name + "`"
		if f.Shorthand != "" {
			name = "`-" + f.Shorthand + "`, " + name
		}
		def := ""
		if f.DefValue != "" {
			def = "`" + f.DefValue + "`"
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s |\n", name, f.Value.Type(), def, cliDocCell(f.Usage))
	}
}

// cliDocCell makes s safe for a single Markdown table cell.
func cliDocCell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, "|", `\|`)
}
