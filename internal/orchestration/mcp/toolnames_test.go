package mcp

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestToolNames_MatchesRegisteredTools builds every server the way production wires it (with a
// real fabric service) and checks ToolNames is exactly the union of what they register.
func TestToolNames_MatchesRegisteredTools(t *testing.T) {
	svc := createTestFabricServiceForWorkerTest(t)

	cs := NewCoordinatorServer(t.TempDir(), 0, nil)
	cs.SetFabricService(svc)
	ws := NewWorkerServer("worker-1")
	ws.SetFabricService(svc)
	obs := NewObserverServer("observer")
	obs.SetFabricService(svc)

	var want []string
	for _, s := range []*Server{cs.Server, ws.Server, obs.Server} {
		names := registeredToolNames(s)
		require.NotEmpty(t, names)
		want = append(want, names...)
	}
	slices.Sort(want)
	want = slices.Compact(want)

	require.Equal(t, want, ToolNames())
}

func TestToolNames_CoversEveryRole(t *testing.T) {
	names := ToolNames()
	for _, name := range []string{
		"spawn_worker",                   // coordinator
		"query_worker_state",             // coordinator
		"report_implementation_complete", // worker
		"post_accountability_summary",    // worker
		"fabric_join",                    // worker fabric tool
		"fabric_send",                    // shared fabric tool
	} {
		require.Contains(t, names, name)
	}
	require.True(t, slices.IsSorted(names), "ToolNames must be sorted")
	require.Equal(t, len(names), len(slices.Compact(slices.Clone(names))), "ToolNames must not repeat")
}

func TestToolNames_ReturnsCopy(t *testing.T) {
	names := ToolNames()
	names[0] = "mutated"
	require.NotEqual(t, "mutated", ToolNames()[0])
}

func TestUnknownToolNames(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "real tools only",
			text: "Call `assign_task`, then `query_worker_state`; reply with fabric_reply.",
		},
		{
			name: "unknown tool sharing a tool verb",
			text: "Use `query_workflow_state` to check progress.",
			want: []string{"query_workflow_state"},
		},
		{
			name: "misspelled tool",
			text: "Use the `notifiy_user` tool to alert the user.",
			want: []string{"notifiy_user"},
		},
		{
			name: "sorted and de-duplicated",
			text: "signal_ready, query_workflow_state, signal_ready",
			want: []string{"query_workflow_state", "signal_ready"},
		},
		{
			name: "snake_case words that are not tool-like",
			text: "Pass task_id and worker_id; the phase is awaiting_review; set session_storage.",
		},
		{
			name: "allowlisted words that start with a tool verb",
			text: "Restore from fabric_events.jsonl; the stream ends with stop_reason or stop_sequence.",
		},
		{
			name: "camelCase and plain words are ignored",
			text: "assignTask query worker state QUERY_WORKFLOW_STATE",
		},
		{
			name: "empty text",
			text: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, UnknownToolNames(tt.text))
		})
	}
}

func TestEditDistance(t *testing.T) {
	require.Equal(t, 0, editDistance("notify_user", "notify_user"))
	require.Equal(t, 1, editDistance("notifiy_user", "notify_user"))
	require.Equal(t, 3, editDistance("", "abc"))
	require.Equal(t, 3, editDistance("abc", ""))
	require.Equal(t, 3, editDistance("kitten", "sitting"))
}
