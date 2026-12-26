package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/log"
)

// writeUserWorkflow writes ~/.perles/workflows/<dir>/template.yaml (key = dir) plus the
// given template files under baseDir.
func writeUserWorkflow(t *testing.T, baseDir, dir, yamlTail string, files map[string]string) {
	t.Helper()

	wfDir := filepath.Join(baseDir, "workflows", dir)
	require.NoError(t, os.MkdirAll(wfDir, 0o755))
	yaml := `registry:
  - namespace: "workflow"
    key: "` + dir + `"
    version: "v1"
    name: "` + dir + `"
    description: "tool-name lint test"
` + yamlTail
	require.NoError(t, os.WriteFile(filepath.Join(wfDir, "template.yaml"), []byte(yaml), 0o600))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(wfDir, name), []byte(content), 0o600))
	}
}

// TestNewRegistryService_WarnsOnUnknownTools is the only test in this package that calls
// log.Init (it initializes the process-wide logger once), so every lint case runs here.
func TestNewRegistryService_WarnsOnUnknownTools(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "debug.log")
	cleanup, err := log.Init(logPath)
	require.NoError(t, err)
	t.Cleanup(cleanup) // runs before t.TempDir removal, so Windows can delete the file

	userDir := t.TempDir()
	writeUserWorkflow(t, userDir, "unknown-tool", `    system_prompt: "coordinator.md"
    nodes:
      - key: "step1"
        name: "Step 1"
        template: "step1.md"
      - key: "step2"
        name: "Step 2"
        template: "step1.md"
`, map[string]string{
		"coordinator.md": "Use `query_workflow_state` to see the workers, then `assign_task`.\n",
		"step1.md":       "Ask with notifiy_user when stuck.\n",
	})
	writeUserWorkflow(t, userDir, "real-tools", `    nodes:
      - key: "step1"
        name: "Step 1"
        template: "step1.md"
`, map[string]string{
		// Real tools, plain snake_case words and allowlisted words do not warn.
		"step1.md": "Call query_worker_state with task_id; restore from fabric_events.jsonl.\n",
	})

	builtinFS := fstest.MapFS{
		"workflows/builtin/template.yaml": &fstest.MapFile{Data: []byte(`registry:
  - namespace: "workflow"
    key: "builtin-wf"
    version: "v1"
    name: "Built-in"
    description: "built-in"
    nodes:
      - key: "step1"
        name: "Step 1"
        template: "builtin-step1.md"
`)},
		"workflows/builtin/builtin-step1.md": &fstest.MapFile{Data: []byte("query_builtin_only\n")},
	}

	svc, err := NewRegistryService(builtinFS, nil, userDir)
	require.NoError(t, err)

	// Every workflow still loads.
	for _, key := range []string{"unknown-tool", "real-tools", "builtin-wf"} {
		_, err := svc.GetByKey("workflow", key)
		require.NoError(t, err, key)
	}

	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	var warnings []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "workflow template names unknown tools") {
			warnings = append(warnings, line)
		}
	}

	// One warning per offending template file, each naming the unknown tokens; the shared
	// step1.md is checked once. Built-in workflows are left to their tests.
	require.Len(t, warnings, 2, "warnings: %v", warnings)
	for _, w := range warnings {
		require.Contains(t, w, "[WARN]")
		require.Contains(t, w, "key=unknown-tool")
	}
	require.Contains(t, string(data), "template=workflows/unknown-tool/coordinator.md tools=query_workflow_state")
	require.Contains(t, string(data), "template=workflows/unknown-tool/step1.md tools=notifiy_user")
}
