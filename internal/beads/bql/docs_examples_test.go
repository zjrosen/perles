package bql

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// docsExamplePages are the docs pages whose ```bql blocks must hold valid
// queries, relative to this package directory.
var docsExamplePages = []string{
	"../../../docs/bql/index.md",
	"../../../docs/usage/search.md",
}

// docsExampleExclusions lists bql examples that are deliberately invalid,
// keyed by the exact query line, with the reason as the value. An entry that
// no longer appears on any page fails the test.
var docsExampleExclusions = map[string]string{}

// docsExample is one query line from a ```bql block.
type docsExample struct {
	page  string
	line  int // 1-based line of the query on the page
	query string
}

// extractBQLExamples returns every non-empty line inside the ```bql blocks of
// content, one query per line. CRLF line endings are normalized first.
func extractBQLExamples(page, content string) []docsExample {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var examples []docsExample
	inBlock := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case !inBlock && trimmed == "```bql":
			inBlock = true
		case inBlock && strings.HasPrefix(trimmed, "```"):
			inBlock = false
		case inBlock && trimmed != "":
			examples = append(examples, docsExample{page: page, line: i + 1, query: trimmed})
		}
	}
	return examples
}

// checkBQLExamples parses and validates the bql examples of each page and
// returns one message per problem: an invalid example, a page with no
// examples, or a stale exclusion.
func checkBQLExamples(pages map[string]string, exclusions map[string]string) []string {
	var problems []string
	seen := make(map[string]bool)
	for _, page := range slices.Sorted(maps.Keys(pages)) {
		examples := extractBQLExamples(page, pages[page])
		if len(examples) == 0 {
			problems = append(problems, fmt.Sprintf("%s: no examples found in ```bql blocks", page))
			continue
		}
		for _, ex := range examples {
			if _, excluded := exclusions[ex.query]; excluded {
				seen[ex.query] = true
				continue
			}
			query, err := NewParser(ex.query).Parse()
			if err == nil {
				err = Validate(query)
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s:%d: %q: %v", ex.page, ex.line, ex.query, err))
			}
		}
	}
	for _, query := range slices.Sorted(maps.Keys(exclusions)) {
		if !seen[query] {
			problems = append(problems, fmt.Sprintf("stale exclusion %q: not found in any ```bql block", query))
		}
	}
	return problems
}

func TestDocsExamples(t *testing.T) {
	pages := make(map[string]string, len(docsExamplePages))
	for _, path := range docsExamplePages {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		pages[filepath.ToSlash(strings.TrimPrefix(path, "../../../"))] = string(data)
	}
	for _, problem := range checkBQLExamples(pages, docsExampleExclusions) {
		t.Error(problem)
	}
}

func TestDocsExamples_InvalidExampleNamesPageAndLine(t *testing.T) {
	page := "# Page\r\n\r\n```bql\r\ntype = bug\r\nnot blocked and priority = p0\r\n```\r\n"
	problems := checkBQLExamples(map[string]string{"docs/x.md": page}, nil)
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "docs/x.md:5:")
	require.Contains(t, problems[0], "not blocked and priority = p0")
}

func TestDocsExamples_NoExamplesFails(t *testing.T) {
	page := "# Page\n\n```sql\ntype = bug\n```\n"
	problems := checkBQLExamples(map[string]string{"docs/x.md": page}, nil)
	require.Equal(t, []string{"docs/x.md: no examples found in ```bql blocks"}, problems)
}

func TestDocsExamples_StaleExclusionFails(t *testing.T) {
	page := "```bql\ntype = bug\n```\n"
	problems := checkBQLExamples(map[string]string{"docs/x.md": page},
		map[string]string{"status ~ open": "shows a validation error"})
	require.Equal(t, []string{`stale exclusion "status ~ open": not found in any ` + "```bql block"}, problems)
}

func TestDocsExamples_ExclusionSkipsInvalidExample(t *testing.T) {
	page := "```bql\nstatus ~ open\n```\n"
	problems := checkBQLExamples(map[string]string{"docs/x.md": page},
		map[string]string{"status ~ open": "shows a validation error"})
	require.Empty(t, problems)
}

// The reference page documents these validator behaviors in prose; keep them
// in step with Validate.
func TestDocsExamples_DocumentedValidatorBehavior(t *testing.T) {
	accepted := []string{
		"metadata.team ~ nil",
		"metadata.team !~ nil",
		"status = open AND type = bug ORDER BY priority DESC",
		"type = epic EXPAND DOWN DEPTH 2",
		"label = area:auth/api",
		`label = "2026-q1"`,
		`title ~ "it's"`,
	}
	for _, q := range accepted {
		query, err := NewParser(q).Parse()
		require.NoError(t, err, q)
		require.NoError(t, Validate(query), q)
	}
	rejected := []string{
		"status = open order by metadata.team",
		"Status = open",
		"label = 2026-q1",
	}
	for _, q := range rejected {
		query, err := NewParser(q).Parse()
		if err == nil {
			err = Validate(query)
		}
		require.Error(t, err, q)
	}
}
