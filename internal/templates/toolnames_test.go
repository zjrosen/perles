package templates

import (
	"io/fs"
	"path"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/communityworkflows"
	"github.com/zjrosen/perles/internal/orchestration/mcp"
	"github.com/zjrosen/perles/internal/orchestration/workflow"
)

// unknownToolsInFS returns, per file, the tool-like words in every workflow template
// (.md and template.yaml) of fsys that are not MCP tools.
func unknownToolsInFS(t *testing.T, fsys fs.FS) map[string][]string {
	t.Helper()

	found := map[string][]string{}
	scanned := 0
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || (path.Ext(p) != ".md" && path.Ext(p) != ".yaml") {
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		scanned++
		if unknown := mcp.UnknownToolNames(string(data)); len(unknown) > 0 {
			found[p] = unknown
		}
		return nil
	})
	require.NoError(t, err)
	require.NotZero(t, scanned, "no templates found to lint")
	return found
}

func TestTemplates_NameOnlyRealTools(t *testing.T) {
	sources := map[string]fs.FS{
		"built-in":  RegistryFS(),
		"community": communityworkflows.RegistryFS(),
		// Chat panel (and target_mode: orchestration) markdown workflows.
		"chat-panel": workflow.BuiltinTemplatesFS(),
	}
	for name, fsys := range sources {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, unknownToolsInFS(t, fsys),
				"templates name tools that are not MCP tools (see mcp.ToolNames)")
		})
	}
}

func TestTemplates_EpicInstructionsLinted(t *testing.T) {
	// v1-epic-instructions.md is the default system prompt for every epic workflow; make
	// sure the walk above really reaches it in both sources.
	for _, fsys := range []fs.FS{RegistryFS(), communityworkflows.RegistryFS()} {
		data, err := fs.ReadFile(fsys, "workflows/v1-epic-instructions.md")
		require.NoError(t, err)
		require.Empty(t, mcp.UnknownToolNames(string(data)))
	}
}

func TestTemplates_LintFailsOnUnknownTool(t *testing.T) {
	fixture := fstest.MapFS{
		"workflows/bad/template.yaml": &fstest.MapFile{Data: []byte("registry:\n  - key: bad\n")},
		"workflows/bad/coordinator.md": &fstest.MapFile{
			Data: []byte("Call `query_workflow_state` to see the workers, then `assign_task`.\n"),
		},
	}

	require.Equal(t,
		map[string][]string{"workflows/bad/coordinator.md": {"query_workflow_state"}},
		unknownToolsInFS(t, fixture))
}
