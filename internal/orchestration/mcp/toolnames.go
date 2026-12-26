package mcp

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

// ToolNames returns the sorted, de-duplicated names of every MCP tool exposed to the
// coordinator, worker and observer.
//
// The list is derived from the tool definitions themselves: it builds each server the way
// production does (tools registered at construction plus the fabric tools added by
// SetFabricService) and reads back what was registered. There is no second, hand-kept list,
// so adding, removing or renaming a tool in coordinator.go, worker.go or observer.go changes
// this list automatically.
func ToolNames() []string {
	return slices.Clone(toolNames())
}

var toolNames = sync.OnceValue(func() []string {
	cs := NewCoordinatorServer("", 0, nil)
	cs.SetFabricService(nil)
	ws := NewWorkerServer("toolnames")
	ws.SetFabricService(nil)
	obs := NewObserverServer("toolnames")
	obs.SetFabricService(nil)

	var names []string
	for _, s := range []*Server{cs.Server, ws.Server, obs.Server} {
		names = append(names, registeredToolNames(s)...)
		s.Stop()
	}
	slices.Sort(names)
	return slices.Compact(names)
})

// registeredToolNames returns the names of the tools registered on s.
func registeredToolNames(s *Server) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.tools))
	for name := range s.tools {
		names = append(names, name)
	}
	return names
}

// snakeCaseToken matches snake_case words such as assign_task or task_id.
var snakeCaseToken = regexp.MustCompile(`\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b`)

// nonToolWords are snake_case words that look like tool names (they start with a tool's
// verb, e.g. "stop" or "fabric") but are not MCP tools, so prompts may name them freely.
var nonToolWords = map[string]bool{
	"fabric_events": true, // fabric_events.jsonl, the session's fabric event log
	"stop_reason":   true, // provider stream field
	"stop_sequence": true, // provider stream field
}

// maxTypoDistance is the largest edit distance at which a snake_case word is treated as a
// misspelling of a real tool name (notifiy_user for notify_user).
const maxTypoDistance = 2

// UnknownToolNames returns the tool-like words in text that are not MCP tools, sorted and
// de-duplicated. It is the lint that keeps templates and prompts in sync with ToolNames.
//
// A snake_case word is tool-like when its first segment is the first segment of a real tool
// name (query_workflow_state shares "query" with query_worker_state) or when it is within
// two edits of a real tool name. Words in the allowlist of known non-tool words, and other
// snake_case words such as task_id or awaiting_review, are not reported.
func UnknownToolNames(text string) []string {
	tools := toolNames()
	prefixes := make(map[string]bool, len(tools))
	for _, name := range tools {
		prefix, _, _ := strings.Cut(name, "_")
		prefixes[prefix] = true
	}

	var unknown []string
	for _, word := range snakeCaseToken.FindAllString(text, -1) {
		if nonToolWords[word] || slices.Contains(tools, word) || slices.Contains(unknown, word) {
			continue
		}
		prefix, _, _ := strings.Cut(word, "_")
		if prefixes[prefix] || nearToolName(word, tools) {
			unknown = append(unknown, word)
		}
	}
	slices.Sort(unknown)
	return unknown
}

// nearToolName reports whether word is within maxTypoDistance edits of a tool name.
func nearToolName(word string, tools []string) bool {
	for _, name := range tools {
		if editDistance(word, name) <= maxTypoDistance {
			return true
		}
	}
	return false
}

// editDistance returns the Levenshtein distance between two ASCII strings.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}
