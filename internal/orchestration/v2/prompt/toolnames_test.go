package prompt_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/mcp"
)

// promptSources are the non-test Go files whose string literals are agent-facing prompts:
// everything under v2/prompt plus the controlplane nudge and resume messages.
func promptSources(t *testing.T) []string {
	t.Helper()

	var files []string
	err := filepath.WalkDir(".", func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			files = append(files, p)
		}
		return nil
	})
	require.NoError(t, err)

	files = append(files,
		filepath.Join("..", "..", "controlplane", "recovery.go"),
		filepath.Join("..", "..", "controlplane", "supervisor.go"),
	)
	return files
}

// unknownToolsInGoStrings returns the tool-like words in the string literals of a Go file
// that are not MCP tools. Comments and identifiers are not checked.
func unknownToolsInGoStrings(t *testing.T, file string) []string {
	t.Helper()

	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
	require.NoError(t, err)

	var b strings.Builder
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, err := strconv.Unquote(lit.Value)
		require.NoError(t, err, "unquote %s", lit.Value)
		b.WriteString(s)
		b.WriteString("\n")
		return true
	})
	return mcp.UnknownToolNames(b.String())
}

func TestPrompts_NameOnlyRealTools(t *testing.T) {
	files := promptSources(t)
	require.Contains(t, files, "coordinator.go")
	require.Contains(t, files, filepath.Join("roles", "reviewer.go"))

	for _, file := range files {
		t.Run(filepath.ToSlash(file), func(t *testing.T) {
			require.Empty(t, unknownToolsInGoStrings(t, file),
				"prompt strings name tools that are not MCP tools (see mcp.ToolNames)")
		})
	}
}

func TestPrompts_LintFailsOnUnknownTool(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fixture.go")
	src := "package fixture\n\n" +
		"// query_comment_only is a comment, not a prompt.\n" +
		"const nudge = `Use query_workflow_state, then fabric_send.`\n" +
		"var resume = \"Call \" + \"signal_ready when done.\"\n"
	require.NoError(t, os.WriteFile(file, []byte(src), 0o600))

	require.Equal(t, []string{"query_workflow_state", "signal_ready"}, unknownToolsInGoStrings(t, file))
}
