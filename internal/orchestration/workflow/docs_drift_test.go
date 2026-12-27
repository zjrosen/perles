package workflow

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/testutil"
)

// The chat workflows drift test checks the "## Chat Panel Workflows" section
// of docs/orchestration/custom-workflows.md against the loader:
//   - the first table of "### Frontmatter Fields" has one row per yaml tag of
//     frontmatter, and the second one row per yaml tag of agentRoleConfigYAML
//     (the agent_roles entry keys), found by reflection;
//   - the backticked chat_* IDs in that subsection are exactly the built-in
//     workflows the chat panel lists (ListByTargetMode(TargetChat));
//   - the markdown example in "### Example" loads through the production
//     parser as a chat-panel workflow.
//
// The test checks names only. Some decoded fields (category, workers,
// agent_roles) are not used by the chat panel yet (perles-3ij item 8); the page
// documents what each field is for, so they need no exclusion.

const (
	// docsChatPage is the custom workflows page, as named in failure messages.
	docsChatPage = "docs/orchestration/custom-workflows.md"
	// docsChatHeading is the chat panel workflows section.
	docsChatHeading = "## Chat Panel Workflows"
	// docsChatFieldsHeading is the subsection with the two field tables.
	docsChatFieldsHeading = "### Frontmatter Fields"
	// docsChatExampleHeading is the subsection with the example workflow file.
	docsChatExampleHeading = "### Example"
)

// docsChatFieldTable describes one field table of the Frontmatter Fields subsection.
type docsChatFieldTable struct {
	what       string            // "frontmatter field" or "agent_roles key"
	source     string            // Go type the fields come from, as named in failure messages
	rowFormat  string            // expected row, with %s for the field name
	exclusions map[string]string // fields deliberately not in the table, with the reason
	exclName   string            // name of the exclusion map, as named in failure messages
}

// docsChatFieldExclusions lists frontmatter yaml tags that are deliberately not
// rows of the first table, with the reason. A stale entry fails the test.
var docsChatFieldExclusions = map[string]string{}

// docsChatRoleKeyExclusions lists agentRoleConfigYAML yaml tags that are
// deliberately not rows of the second table, with the reason. A stale entry
// fails the test.
var docsChatRoleKeyExclusions = map[string]string{}

var docsChatFieldTables = []docsChatFieldTable{
	{
		what:       "frontmatter field",
		source:     "frontmatter (internal/orchestration/workflow/loader.go)",
		rowFormat:  "| `%s` | Type | Required | Description |",
		exclusions: docsChatFieldExclusions,
		exclName:   "docsChatFieldExclusions",
	},
	{
		what:       "agent_roles key",
		source:     "agentRoleConfigYAML (internal/orchestration/workflow/loader.go)",
		rowFormat:  "| `%s` | Type | Description |",
		exclusions: docsChatRoleKeyExclusions,
		exclName:   "docsChatRoleKeyExclusions",
	},
}

// yamlFields returns the yaml tag names of the fields of struct type t. A
// field with no tag or a "-" tag is not decoded by name and is skipped.
func yamlFields(t reflect.Type) []string {
	var names []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" {
			continue
		}
		names = append(names, name)
	}
	return names
}

// chatSubsection cuts heading from content and checks that it sits inside the
// Chat Panel Workflows section: after its heading and before the next "##" or
// "#" heading.
func chatSubsection(content, heading string) (testutil.DocSection, error) {
	parent, err := testutil.CutDocSection(docsChatPage, content, docsChatHeading)
	if err != nil {
		return testutil.DocSection{}, err
	}
	section, err := testutil.CutDocSection(docsChatPage, content, heading)
	if err != nil {
		return testutil.DocSection{}, err
	}
	parentEnd := len(strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")) + 1
	for _, h := range testutil.DocHeadings(content) {
		if h.Line > parent.Line && h.Level <= 2 {
			parentEnd = h.Line
			break
		}
	}
	if section.Line < parent.Line || section.Line > parentEnd {
		return testutil.DocSection{}, fmt.Errorf("%s:%d: section misplaced: %q must be inside %q (line %d)",
			docsChatPage, section.Line, heading, docsChatHeading, parent.Line)
	}
	return section, nil
}

// splitTables groups rows into tables: rows on consecutive lines (the header
// and separator lines TableRows skips count as consecutive) form one table.
func splitTables(section testutil.DocSection, rows []testutil.DocTableRow) [][]testutil.DocTableRow {
	var tables [][]testutil.DocTableRow
	for i, row := range rows {
		if i == 0 || !onlyTableLines(section, rows[i-1].Line, row.Line) {
			tables = append(tables, nil)
		}
		tables[len(tables)-1] = append(tables[len(tables)-1], row)
	}
	return tables
}

// onlyTableLines reports whether every page line strictly between from and to
// is a table line (starts with |).
func onlyTableLines(section testutil.DocSection, from, to int) bool {
	for line := from + 1; line < to; line++ {
		if !strings.HasPrefix(strings.TrimSpace(section.Lines[line-section.Line-1]), "|") {
			return false
		}
	}
	return true
}

// checkChatFields compares the field tables of the Frontmatter Fields
// subsection with fields (one name list per entry of tables) and returns one
// message per problem: a missing, misplaced or empty section, a wrong number
// of tables, a field with no row, a row that names no field, or a stale
// exclusion.
func checkChatFields(content string, tables []docsChatFieldTable, fields [][]string) []string {
	var problems []string
	for i, table := range tables {
		for _, name := range slices.Sorted(maps.Keys(table.exclusions)) {
			if !slices.Contains(fields[i], name) {
				problems = append(problems, fmt.Sprintf(
					"stale exclusion %q in %s: not a yaml tag of %s; delete this exclusion", name, table.exclName, table.source))
			}
		}
	}

	section, err := chatSubsection(content, docsChatFieldsHeading)
	if err != nil {
		return append(problems, err.Error())
	}
	rows, err := section.TableRows()
	if err != nil {
		return append(problems, err.Error())
	}
	pageTables := splitTables(section, rows)
	if len(pageTables) != len(tables) {
		return append(problems, fmt.Sprintf(
			"%s:%d: %q has %d tables, want %d: the frontmatter fields, then the agent_roles keys",
			docsChatPage, section.Line, docsChatFieldsHeading, len(pageTables), len(tables)))
	}

	for i, table := range tables {
		documented := make(map[string]bool)
		for _, row := range pageTables[i] {
			name, ok := testutil.BacktickedCell(row.Cells[0])
			if !ok {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: row in %q does not start with a backticked %s; expected %s",
					docsChatPage, row.Line, docsChatFieldsHeading, table.what, fmt.Sprintf(table.rowFormat, "<name>")))
				continue
			}
			documented[name] = true
			if !slices.Contains(fields[i], name) {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: extra %s %q in %q: not a yaml tag of %s; remove the row or add the field",
					docsChatPage, row.Line, table.what, name, docsChatFieldsHeading, table.source))
			}
		}
		for _, name := range slices.Sorted(slices.Values(fields[i])) {
			if documented[name] {
				continue
			}
			if _, excluded := table.exclusions[name]; excluded {
				continue
			}
			problems = append(problems, fmt.Sprintf(
				"%s:%d: missing %s %q (%s): add a row %s to table %d of %q",
				docsChatPage, section.Line, table.what, name, table.source, fmt.Sprintf(table.rowFormat, name), i+1, docsChatFieldsHeading))
		}
	}
	return problems
}

// docsChatIDPattern matches a backticked built-in chat workflow ID.
var docsChatIDPattern = regexp.MustCompile("`(chat_[a-z0-9_]+)`")

// checkChatIDs compares the backticked chat_* IDs of the Frontmatter Fields
// subsection with ids, the built-in workflows the chat panel lists, and
// returns one message per problem.
func checkChatIDs(content string, ids []string) []string {
	section, err := chatSubsection(content, docsChatFieldsHeading)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	documented := make(map[string]bool)
	for i, line := range section.Lines {
		for _, m := range docsChatIDPattern.FindAllStringSubmatch(line, -1) {
			documented[m[1]] = true
			if !slices.Contains(ids, m[1]) {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: extra built-in chat workflow %q in %q: not a chat-panel workflow in internal/orchestration/workflow/templates/; remove it",
					docsChatPage, section.Line+1+i, m[1], docsChatFieldsHeading))
			}
		}
	}
	for _, id := range slices.Sorted(slices.Values(ids)) {
		if !documented[id] {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: missing built-in chat workflow %q: add `%s` to the list of built-in chat workflow IDs in %q",
				docsChatPage, section.Line, id, id, docsChatFieldsHeading))
		}
	}
	return problems
}

// checkChatExample extracts the one markdown fence of the Example subsection
// and parses it with ParseWorkflowFile, the parser user workflow files go
// through. It returns one message per problem: a missing or misplaced section,
// not exactly one markdown fence, a parse error, or a target_mode that hides
// the workflow from the chat panel.
func checkChatExample(content string) []string {
	section, err := chatSubsection(content, docsChatExampleHeading)
	if err != nil {
		return []string{err.Error()}
	}
	type fence struct {
		line int
		body string
	}
	var fences []fence
	var body []string
	start := 0
	for i, line := range section.Lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case start == 0 && trimmed == "```markdown":
			start = section.Line + 1 + i
			body = nil
		case start != 0 && trimmed == "```":
			fences = append(fences, fence{line: start, body: strings.Join(body, "\n") + "\n"})
			start = 0
		case start != 0:
			body = append(body, line)
		}
	}
	if len(fences) != 1 {
		return []string{fmt.Sprintf("%s:%d: %q has %d ```markdown fences, want 1: the example workflow file",
			docsChatPage, section.Line, docsChatExampleHeading, len(fences))}
	}

	wf, err := ParseWorkflowFile(fences[0].body, "example.md", "", SourceUser)
	if err != nil {
		return []string{fmt.Sprintf("%s:%d: the example in %q does not load: %v",
			docsChatPage, fences[0].line, docsChatExampleHeading, err)}
	}
	if wf.TargetMode != TargetChat && wf.TargetMode != TargetBoth {
		return []string{fmt.Sprintf("%s:%d: the example in %q has target_mode %q; the chat panel shows only chat or omitted",
			docsChatPage, fences[0].line, docsChatExampleHeading, wf.TargetMode)}
	}
	return nil
}

func TestDocsDrift_ChatWorkflows(t *testing.T) {
	page, err := os.ReadFile("../../../" + docsChatPage)
	require.NoError(t, err)

	fields := [][]string{
		yamlFields(reflect.TypeFor[frontmatter]()),
		yamlFields(reflect.TypeFor[agentRoleConfigYAML]()),
	}
	require.Contains(t, fields[0], "target_mode", "yamlFields must find the frontmatter fields")
	require.Contains(t, fields[1], "constraints", "yamlFields must find the agent_roles keys")
	for _, problem := range checkChatFields(string(page), docsChatFieldTables, fields) {
		t.Error(problem)
	}

	reg, err := NewRegistryWithBuiltins()
	require.NoError(t, err)
	var ids []string
	for _, wf := range reg.ListByTargetMode(TargetChat) {
		ids = append(ids, wf.ID)
	}
	require.Contains(t, ids, "chat_cook", "the chat panel must list the built-in chat_cook workflow")
	for _, problem := range checkChatIDs(string(page), ids) {
		t.Error(problem)
	}

	for _, problem := range checkChatExample(string(page)) {
		t.Error(problem)
	}
}

const docsDriftChatPage = "# Custom Workflows\r\n\r\n## Chat Panel Workflows\r\n\r\n### Frontmatter Fields\r\n\r\n" +
	"| Field | Type | Required | Description |\r\n|---|---|---|---|\r\n" +
	"| `name` | string | Yes | Name |\r\n| `agent_roles` | map | No | Roles |\r\n\r\n" +
	"Each `agent_roles` entry takes these keys:\r\n\r\n" +
	"| Key | Type | Description |\r\n|---|---|---|\r\n" +
	"| `constraints` | list of strings | Rules |\r\n\r\n" +
	"A user file with the same ID as a built-in chat workflow (`chat_cook`) replaces it.\r\n\r\n" +
	"### Example\r\n\r\n```markdown\r\n---\r\nname: \"Bug Triage\"\r\ntarget_mode: \"chat\"\r\n---\r\n\r\n# Bug Triage\r\n```\r\n\r\n" +
	"---\r\n\r\n## Troubleshooting\r\n"

// docsDriftChatFields are the fields docsDriftChatPage documents.
var docsDriftChatFields = [][]string{{"name", "agent_roles"}, {"constraints"}}

func TestDocsDrift_ChatWorkflows_YAMLFields(t *testing.T) {
	type sample struct {
		Name    string `yaml:"name"`
		Opts    string `yaml:"opts,omitempty"`
		Skipped string `yaml:"-"`
		Untyped string
	}
	require.Equal(t, []string{"name", "opts"}, yamlFields(reflect.TypeFor[sample]()))
}

func TestDocsDrift_ChatWorkflows_FieldsPass(t *testing.T) {
	require.Empty(t, checkChatFields(docsDriftChatPage, docsChatFieldTables, docsDriftChatFields))
}

func TestDocsDrift_ChatWorkflows_MissingField(t *testing.T) {
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:5: missing frontmatter field \"fake_field\" (frontmatter (internal/orchestration/workflow/loader.go)): add a row | `fake_field` | Type | Required | Description | to table 1 of \"### Frontmatter Fields\"",
	}, checkChatFields(docsDriftChatPage, docsChatFieldTables, [][]string{{"name", "agent_roles", "fake_field"}, {"constraints"}}))
}

func TestDocsDrift_ChatWorkflows_MissingRoleKey(t *testing.T) {
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:5: missing agent_roles key \"fake_key\" (agentRoleConfigYAML (internal/orchestration/workflow/loader.go)): add a row | `fake_key` | Type | Description | to table 2 of \"### Frontmatter Fields\"",
	}, checkChatFields(docsDriftChatPage, docsChatFieldTables, [][]string{{"name", "agent_roles"}, {"constraints", "fake_key"}}))
}

func TestDocsDrift_ChatWorkflows_FieldInWrongTable(t *testing.T) {
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:16: extra agent_roles key \"constraints\" in \"### Frontmatter Fields\": not a yaml tag of agentRoleConfigYAML (internal/orchestration/workflow/loader.go); remove the row or add the field",
		"docs/orchestration/custom-workflows.md:5: missing agent_roles key \"other\" (agentRoleConfigYAML (internal/orchestration/workflow/loader.go)): add a row | `other` | Type | Description | to table 2 of \"### Frontmatter Fields\"",
	}, checkChatFields(docsDriftChatPage, docsChatFieldTables, [][]string{{"name", "agent_roles"}, {"other"}}))
}

func TestDocsDrift_ChatWorkflows_RowNotAField(t *testing.T) {
	page := strings.Replace(docsDriftChatPage, "| `name` |", "| name |", 1)
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:9: row in \"### Frontmatter Fields\" does not start with a backticked frontmatter field; expected | `<name>` | Type | Required | Description |",
		"docs/orchestration/custom-workflows.md:5: missing frontmatter field \"name\" (frontmatter (internal/orchestration/workflow/loader.go)): add a row | `name` | Type | Required | Description | to table 1 of \"### Frontmatter Fields\"",
	}, checkChatFields(page, docsChatFieldTables, docsDriftChatFields))
}

func TestDocsDrift_ChatWorkflows_TableCount(t *testing.T) {
	page := strings.Replace(docsDriftChatPage, "| Key | Type | Description |\r\n|---|---|---|\r\n| `constraints` | list of strings | Rules |\r\n", "", 1)
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:5: \"### Frontmatter Fields\" has 1 tables, want 2: the frontmatter fields, then the agent_roles keys",
	}, checkChatFields(page, docsChatFieldTables, docsDriftChatFields))
}

func TestDocsDrift_ChatWorkflows_ExclusionSkipsMissingField(t *testing.T) {
	tables := slices.Clone(docsChatFieldTables)
	tables[0].exclusions = map[string]string{"hidden": "internal"}
	require.Empty(t, checkChatFields(docsDriftChatPage, tables, [][]string{{"name", "agent_roles", "hidden"}, {"constraints"}}))
}

func TestDocsDrift_ChatWorkflows_StaleExclusion(t *testing.T) {
	tables := slices.Clone(docsChatFieldTables)
	tables[1].exclusions = map[string]string{"gone": "was removed"}
	require.Equal(t, []string{
		`stale exclusion "gone" in docsChatRoleKeyExclusions: not a yaml tag of agentRoleConfigYAML (internal/orchestration/workflow/loader.go); delete this exclusion`,
	}, checkChatFields(docsDriftChatPage, tables, docsDriftChatFields))
}

func TestDocsDrift_ChatWorkflows_SectionMissing(t *testing.T) {
	parentGone := strings.Replace(docsDriftChatPage, "## Chat Panel Workflows", "## Chat Workflows", 1)
	want := []string{`docs/orchestration/custom-workflows.md: section missing: no "## Chat Panel Workflows" heading`}
	require.Equal(t, want, checkChatFields(parentGone, docsChatFieldTables, docsDriftChatFields))
	require.Equal(t, want, checkChatIDs(parentGone, []string{"chat_cook"}))
	require.Equal(t, want, checkChatExample(parentGone))

	fieldsGone := strings.Replace(docsDriftChatPage, "### Frontmatter Fields", "### Fields", 1)
	require.Equal(t, []string{`docs/orchestration/custom-workflows.md: section missing: no "### Frontmatter Fields" heading`},
		checkChatFields(fieldsGone, docsChatFieldTables, docsDriftChatFields))

	exampleGone := strings.Replace(docsDriftChatPage, "### Example", "### Sample", 1)
	require.Equal(t, []string{`docs/orchestration/custom-workflows.md: section missing: no "### Example" heading`},
		checkChatExample(exampleGone))
}

func TestDocsDrift_ChatWorkflows_SectionEmpty(t *testing.T) {
	page := strings.Replace(docsDriftChatPage, "| `name` | string | Yes | Name |\r\n| `agent_roles` | map | No | Roles |\r\n", "", 1)
	page = strings.Replace(page, "| `constraints` | list of strings | Rules |\r\n", "", 1)
	require.Equal(t, []string{`docs/orchestration/custom-workflows.md:5: section empty: "### Frontmatter Fields" has no table rows`},
		checkChatFields(page, docsChatFieldTables, docsDriftChatFields))
}

func TestDocsDrift_ChatWorkflows_SectionMisplaced(t *testing.T) {
	// The Frontmatter Fields subsection moved under Troubleshooting.
	page := strings.Replace(docsDriftChatPage, "## Chat Panel Workflows\r\n\r\n", "", 1)
	page = strings.Replace(page, "## Troubleshooting", "## Chat Panel Workflows", 1)
	require.Equal(t, []string{
		`docs/orchestration/custom-workflows.md:3: section misplaced: "### Frontmatter Fields" must be inside "## Chat Panel Workflows" (line 31)`,
	}, checkChatFields(page, docsChatFieldTables, docsDriftChatFields))

	// Example under a later "##" heading of the same page.
	page = strings.Replace(docsDriftChatPage, "### Example", "## Other\r\n\r\n### Example", 1)
	require.Equal(t, []string{
		`docs/orchestration/custom-workflows.md:22: section misplaced: "### Example" must be inside "## Chat Panel Workflows" (line 3)`,
	}, checkChatExample(page))
}

func TestDocsDrift_ChatWorkflows_IDs(t *testing.T) {
	require.Empty(t, checkChatIDs(docsDriftChatPage, []string{"chat_cook"}))
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:5: missing built-in chat workflow \"chat_fake\": add `chat_fake` to the list of built-in chat workflow IDs in \"### Frontmatter Fields\"",
	}, checkChatIDs(docsDriftChatPage, []string{"chat_cook", "chat_fake"}))
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:18: extra built-in chat workflow \"chat_cook\" in \"### Frontmatter Fields\": not a chat-panel workflow in internal/orchestration/workflow/templates/; remove it",
	}, checkChatIDs(docsDriftChatPage, nil))
}

func TestDocsDrift_ChatWorkflows_ExamplePass(t *testing.T) {
	require.Empty(t, checkChatExample(docsDriftChatPage))
	omitted := strings.Replace(docsDriftChatPage, "target_mode: \"chat\"\r\n", "", 1)
	require.Empty(t, checkChatExample(omitted), "an omitted target_mode shows the workflow in the chat panel")
}

func TestDocsDrift_ChatWorkflows_ExampleBroken(t *testing.T) {
	noName := strings.Replace(docsDriftChatPage, "name: \"Bug Triage\"\r\n", "", 1)
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:22: the example in \"### Example\" does not load: parsing frontmatter: frontmatter missing required field: name",
	}, checkChatExample(noName))

	badYAML := strings.Replace(docsDriftChatPage, "name: \"Bug Triage\"", "name: [unclosed", 1)
	problems := checkChatExample(badYAML)
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "does not load: parsing frontmatter: parsing YAML")

	orchestration := strings.Replace(docsDriftChatPage, "target_mode: \"chat\"", "target_mode: \"orchestration\"", 1)
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:22: the example in \"### Example\" has target_mode \"orchestration\"; the chat panel shows only chat or omitted",
	}, checkChatExample(orchestration))
}

func TestDocsDrift_ChatWorkflows_ExampleFenceCount(t *testing.T) {
	none := strings.Replace(docsDriftChatPage, "```markdown", "```yaml", 1)
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:20: \"### Example\" has 0 ```markdown fences, want 1: the example workflow file",
	}, checkChatExample(none))

	two := strings.Replace(docsDriftChatPage, "\r\n---\r\n\r\n## Troubleshooting", "\r\n```markdown\r\n---\r\nname: x\r\n---\r\n```\r\n\r\n## Troubleshooting", 1)
	require.Equal(t, []string{
		"docs/orchestration/custom-workflows.md:20: \"### Example\" has 2 ```markdown fences, want 1: the example workflow file",
	}, checkChatExample(two))
}
