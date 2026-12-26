package registry

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/log"
)

// TestMain initializes the process-wide logger once for this package, so tests can
// subscribe to it with log.NewListener (log.Init only takes effect once per process).
func TestMain(m *testing.M) {
	os.Exit(runWithLogger(m))
}

func runWithLogger(m *testing.M) int {
	dir, err := os.MkdirTemp("", "registry-test-log")
	if err != nil {
		panic(err)
	}
	cleanup, err := log.Init(filepath.Join(dir, "debug.log"))
	if err != nil {
		panic(err)
	}
	code := m.Run()
	cleanup() // close the log file first so Windows can remove the directory
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "remove test log dir: %v\n", err)
	}
	return code
}

// collectLogUntil subscribes to the logger, runs fn, then logs a sentinel and returns every
// entry logged before it, so the caller sees all of fn's output and nothing is left unread.
func collectLogUntil(t *testing.T, fn func()) []string {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listener := log.NewListener(ctx)
	require.NotNil(t, listener, "logger not initialized")

	fn()
	sentinel := "collectLogUntil sentinel " + t.Name()
	log.Info(log.CatConfig, sentinel)

	var entries []string
	for {
		event, ok := listener.Listen()().(log.LogEvent)
		require.True(t, ok, "timed out waiting for log sentinel")
		if strings.Contains(event.Payload, sentinel) {
			return entries
		}
		entries = append(entries, event.Payload)
	}
}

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

func TestNewRegistryService_WarnsOnUnknownTools(t *testing.T) {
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

	var svc *RegistryService
	entries := collectLogUntil(t, func() {
		var err error
		svc, err = NewRegistryService(builtinFS, nil, userDir)
		require.NoError(t, err)
	})

	// Every workflow still loads.
	for _, key := range []string{"unknown-tool", "real-tools", "builtin-wf"} {
		_, err := svc.GetByKey("workflow", key)
		require.NoError(t, err, key)
	}

	var warnings []string
	for _, entry := range entries {
		if strings.Contains(entry, "workflow template names unknown tools") {
			warnings = append(warnings, entry)
		}
	}

	// One warning per offending template file, each naming the unknown tokens; the shared
	// step1.md is checked once. Built-in workflows are left to their tests.
	require.Len(t, warnings, 2, "warnings: %v", warnings)
	for _, w := range warnings {
		require.Contains(t, w, "[WARN]")
		require.Contains(t, w, "key=unknown-tool")
	}
	all := strings.Join(warnings, "")
	require.Contains(t, all, "template=workflows/unknown-tool/coordinator.md tools=query_workflow_state")
	require.Contains(t, all, "template=workflows/unknown-tool/step1.md tools=notifiy_user")
}
