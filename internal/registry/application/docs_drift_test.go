package registry

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/communityworkflows"
	registry "github.com/zjrosen/perles/internal/registry/domain"
	"github.com/zjrosen/perles/internal/templates"
	"github.com/zjrosen/perles/internal/testutil"
)

// The workflows drift test checks that every dashboard workflow in the
// "workflow" registry namespace (the namespace the New Workflow dialog lists)
// has a row on docs/orchestration/workflows.md: built-in workflows
// (internal/templates/workflows/) by bold name in "## Built-in Templates",
// community workflows (communityworkflows/workflows/) by backticked key in
// "## Community Workflows". Every row of those tables must name a workflow.
// Registrations in other namespaces, such as lang-guidelines (golang-guidelines,
// key golang), are not dashboard workflows and are not required.

const (
	// docsWorkflowsPage is the workflows page, as named in failure messages.
	docsWorkflowsPage = "docs/orchestration/workflows.md"
	// docsWorkflowNamespace is the registry namespace of dashboard workflows.
	docsWorkflowNamespace = "workflow"
)

// docsWorkflowTable describes one workflow table on the workflows page.
type docsWorkflowTable struct {
	heading    string                      // section heading, e.g. "## Built-in Templates"
	source     string                      // source directory, as named in failure messages
	rowFormat  string                      // expected row, with %s for the workflow's cell value
	cellValue  func(string) (string, bool) // extracts the workflow's cell value from a first cell
	exclusions map[string]string           // cell values deliberately not on the page, with the reason
	exclName   string                      // name of the exclusion map, as named in failure messages
}

// docsBuiltinWorkflowExclusions lists built-in workflow names that are
// deliberately not rows of the Built-in Templates table, with the reason as
// the value. An entry that is not a built-in workflow name fails the test.
var docsBuiltinWorkflowExclusions = map[string]string{}

// docsCommunityWorkflowExclusions lists community workflow keys that are
// deliberately not rows of the Community Workflows table, with the reason as
// the value. An entry that is not a community workflow key fails the test.
var docsCommunityWorkflowExclusions = map[string]string{}

// boldCell returns the text of a cell that is exactly one **bold** span.
func boldCell(cell string) (string, bool) {
	inner, ok := strings.CutPrefix(cell, "**")
	if !ok {
		return "", false
	}
	inner, ok = strings.CutSuffix(inner, "**")
	if !ok || inner == "" || strings.Contains(inner, "*") {
		return "", false
	}
	return inner, true
}

var (
	docsBuiltinWorkflowTable = docsWorkflowTable{
		heading:    "## Built-in Templates",
		source:     "internal/templates/workflows/",
		rowFormat:  "| **%s** | Description |",
		cellValue:  boldCell,
		exclusions: docsBuiltinWorkflowExclusions,
		exclName:   "docsBuiltinWorkflowExclusions",
	}
	docsCommunityWorkflowTable = docsWorkflowTable{
		heading:    "## Community Workflows",
		source:     "communityworkflows/workflows/",
		rowFormat:  "| `%s` | Description |",
		cellValue:  testutil.BacktickedCell,
		exclusions: docsCommunityWorkflowExclusions,
		exclName:   "docsCommunityWorkflowExclusions",
	}
)

// docsWorkflowSet returns the dashboard workflows among regs that come from
// source, keyed by the value of their first cell on the page (the name for
// built-in workflows, the key for community ones) with namespace::key as the
// value. Registrations outside the workflow namespace are left out.
func docsWorkflowSet(regs []*registry.Registration, source registry.Source) map[string]string {
	set := make(map[string]string)
	for _, r := range regs {
		if r.Namespace() != docsWorkflowNamespace || r.Source() != source {
			continue
		}
		value := r.Name()
		if source == registry.SourceCommunity {
			value = r.Key()
		}
		set[value] = r.Namespace() + "::" + r.Key()
	}
	return set
}

// checkWorkflowRows compares table's section of content with workflows (cell
// value to namespace::key) and returns one message per problem: a missing or
// empty section, a workflow with no row, a row that names no workflow, or a
// stale exclusion.
func checkWorkflowRows(content string, table docsWorkflowTable, workflows map[string]string) []string {
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(table.exclusions)) {
		if _, ok := workflows[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"stale exclusion %q in %s: not a workflow in %s; delete this exclusion", name, table.exclName, table.source))
		}
	}

	section, err := testutil.CutDocSection(docsWorkflowsPage, content, table.heading)
	if err != nil {
		return append(problems, err.Error())
	}
	rows, err := section.TableRows()
	if err != nil {
		return append(problems, err.Error())
	}

	documented := make(map[string]bool)
	for _, row := range rows {
		value, ok := table.cellValue(row.Cells[0])
		if !ok {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: row in %q does not name a workflow; expected %s",
				docsWorkflowsPage, row.Line, table.heading, fmt.Sprintf(table.rowFormat, "<name>")))
			continue
		}
		documented[value] = true
		if _, ok := workflows[value]; !ok {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: extra workflow %q in %q: not a %q-namespace workflow in %s; remove the row or add the workflow",
				docsWorkflowsPage, row.Line, value, table.heading, docsWorkflowNamespace, table.source))
		}
	}
	for _, value := range slices.Sorted(maps.Keys(workflows)) {
		if documented[value] {
			continue
		}
		if _, excluded := table.exclusions[value]; excluded {
			continue
		}
		problems = append(problems, fmt.Sprintf(
			"%s:%d: missing workflow %q (%s): add a row %s to the %q table",
			docsWorkflowsPage, section.Line, value, workflows[value], fmt.Sprintf(table.rowFormat, value), table.heading))
	}
	return problems
}

func TestDocsDrift_Workflows(t *testing.T) {
	page, err := os.ReadFile("../../../" + docsWorkflowsPage)
	require.NoError(t, err)

	builtin, err := NewRegistryService(templates.RegistryFS(), nil, "")
	require.NoError(t, err)
	builtins := docsWorkflowSet(builtin.List(), registry.SourceBuiltIn)
	require.Equal(t, "workflow::cook", builtins["Cook"], "the built-in workflow set must include Cook")
	golang, err := builtin.GetByKey("lang-guidelines", "golang")
	require.NoError(t, err, "golang-guidelines is a built-in lang-guidelines registration")
	require.NotContains(t, builtins, golang.Name(), "lang-guidelines registrations must not be required on the page")
	for _, problem := range checkWorkflowRows(string(page), docsBuiltinWorkflowTable, builtins) {
		t.Error(problem)
	}

	// Enable every community workflow, as a user listing them all in
	// orchestration.community_workflows would.
	available, err := LoadRegistryFromYAMLWithSource(communityworkflows.RegistryFS(), registry.SourceCommunity)
	require.NoError(t, err)
	var ids []string
	for _, r := range available {
		ids = append(ids, r.Namespace()+"/"+r.Key())
	}
	community, err := NewRegistryService(templates.RegistryFS(),
		&CommunitySource{FS: communityworkflows.RegistryFS(), EnabledIDs: ids}, "")
	require.NoError(t, err)
	communities := docsWorkflowSet(community.List(), registry.SourceCommunity)
	require.Equal(t, "workflow::joke-contest", communities["joke-contest"], "the community workflow set must include joke-contest")
	for _, problem := range checkWorkflowRows(string(page), docsCommunityWorkflowTable, communities) {
		t.Error(problem)
	}
}

const docsDriftWorkflowsPage = "# Workflow Templates\r\n\r\n## Built-in Templates\r\n\r\n" +
	"| Template | Description |\r\n|---|---|\r\n" +
	"| **Alpha** | Alpha workflow |\r\n\r\n---\r\n\r\n## Community Workflows\r\n\r\n" +
	"| ID | Description |\r\n|----|-------------|\r\n" +
	"| `beta` | Beta workflow |\r\n\r\n## Typical Workflow\r\n"

// docsDriftRegistryFS holds one workflow per namespace and source the
// workflows drift test cares about.
func docsDriftRegistryFS(namespace, key, name string) fstest.MapFS {
	return fstest.MapFS{
		"workflows/" + key + "/template.yaml": &fstest.MapFile{Data: []byte(`
registry:
  - namespace: "` + namespace + `"
    key: "` + key + `"
    version: "v1"
    name: "` + name + `"
    description: "test"
    nodes:
      - key: "only"
        name: "Only"
        template: "only.md"
`)},
		"workflows/" + key + "/only.md": &fstest.MapFile{Data: []byte("# only")},
	}
}

func TestDocsDrift_Workflows_Set(t *testing.T) {
	var regs []*registry.Registration
	for _, c := range []struct {
		namespace, key, name string
		source               registry.Source
	}{
		{"workflow", "alpha", "Alpha", registry.SourceBuiltIn},
		{"lang-guidelines", "golang", "Golang", registry.SourceBuiltIn},
		{"workflow", "beta", "Beta", registry.SourceCommunity},
		{"workflow", "gamma", "Gamma", registry.SourceUser},
	} {
		loaded, err := LoadRegistryFromYAMLWithSource(docsDriftRegistryFS(c.namespace, c.key, c.name), c.source)
		require.NoError(t, err)
		regs = append(regs, loaded...)
	}
	require.Equal(t, map[string]string{"Alpha": "workflow::alpha"}, docsWorkflowSet(regs, registry.SourceBuiltIn),
		"built-in workflows are keyed by name; lang-guidelines is left out")
	require.Equal(t, map[string]string{"beta": "workflow::beta"}, docsWorkflowSet(regs, registry.SourceCommunity),
		"community workflows are keyed by key")
}

func TestDocsDrift_Workflows_Pass(t *testing.T) {
	require.Empty(t, checkWorkflowRows(docsDriftWorkflowsPage, docsBuiltinWorkflowTable, map[string]string{"Alpha": "workflow::alpha"}))
	require.Empty(t, checkWorkflowRows(docsDriftWorkflowsPage, docsCommunityWorkflowTable, map[string]string{"beta": "workflow::beta"}))
}

func TestDocsDrift_Workflows_MissingWorkflow(t *testing.T) {
	require.Equal(t, []string{
		"docs/orchestration/workflows.md:3: missing workflow \"Fake\" (workflow::fake): add a row | **Fake** | Description | to the \"## Built-in Templates\" table",
	}, checkWorkflowRows(docsDriftWorkflowsPage, docsBuiltinWorkflowTable,
		map[string]string{"Alpha": "workflow::alpha", "Fake": "workflow::fake"}))
	require.Equal(t, []string{
		"docs/orchestration/workflows.md:11: missing workflow \"fake\" (workflow::fake): add a row | `fake` | Description | to the \"## Community Workflows\" table",
	}, checkWorkflowRows(docsDriftWorkflowsPage, docsCommunityWorkflowTable,
		map[string]string{"beta": "workflow::beta", "fake": "workflow::fake"}))
}

func TestDocsDrift_Workflows_ExtraWorkflow(t *testing.T) {
	require.Equal(t, []string{
		"docs/orchestration/workflows.md:7: extra workflow \"Alpha\" in \"## Built-in Templates\": not a \"workflow\"-namespace workflow in internal/templates/workflows/; remove the row or add the workflow",
	}, checkWorkflowRows(docsDriftWorkflowsPage, docsBuiltinWorkflowTable, map[string]string{}))
}

func TestDocsDrift_Workflows_RowNotAWorkflow(t *testing.T) {
	page := strings.Replace(docsDriftWorkflowsPage, "**Alpha**", "Alpha", 1)
	require.Equal(t, []string{
		"docs/orchestration/workflows.md:7: row in \"## Built-in Templates\" does not name a workflow; expected | **<name>** | Description |",
		"docs/orchestration/workflows.md:3: missing workflow \"Alpha\" (workflow::alpha): add a row | **Alpha** | Description | to the \"## Built-in Templates\" table",
	}, checkWorkflowRows(page, docsBuiltinWorkflowTable, map[string]string{"Alpha": "workflow::alpha"}))
}

func TestDocsDrift_Workflows_ExclusionSkipsMissingWorkflow(t *testing.T) {
	table := docsBuiltinWorkflowTable
	table.exclusions = map[string]string{"Hidden": "not ready"}
	require.Empty(t, checkWorkflowRows(docsDriftWorkflowsPage, table,
		map[string]string{"Alpha": "workflow::alpha", "Hidden": "workflow::hidden"}))
}

func TestDocsDrift_Workflows_StaleExclusion(t *testing.T) {
	table := docsCommunityWorkflowTable
	table.exclusions = map[string]string{"gone": "was removed"}
	require.Equal(t, []string{
		`stale exclusion "gone" in docsCommunityWorkflowExclusions: not a workflow in communityworkflows/workflows/; delete this exclusion`,
	}, checkWorkflowRows(docsDriftWorkflowsPage, table, map[string]string{"beta": "workflow::beta"}))
}

func TestDocsDrift_Workflows_SectionMissing(t *testing.T) {
	page := strings.Replace(docsDriftWorkflowsPage, "## Community Workflows", "## Contributed Workflows", 1)
	require.Equal(t, []string{`docs/orchestration/workflows.md: section missing: no "## Community Workflows" heading`},
		checkWorkflowRows(page, docsCommunityWorkflowTable, map[string]string{"beta": "workflow::beta"}))
}

func TestDocsDrift_Workflows_SectionEmpty(t *testing.T) {
	page := strings.Replace(docsDriftWorkflowsPage, "| **Alpha** | Alpha workflow |\r\n", "", 1)
	require.Equal(t, []string{`docs/orchestration/workflows.md:3: section empty: "## Built-in Templates" has no table rows`},
		checkWorkflowRows(page, docsBuiltinWorkflowTable, map[string]string{"Alpha": "workflow::alpha"}))
}

func TestDocsDrift_Workflows_BoldCell(t *testing.T) {
	for cell, want := range map[string]string{"**Cook**": "Cook", "**Research to Tasks**": "Research to Tasks"} {
		got, ok := boldCell(cell)
		require.True(t, ok, cell)
		require.Equal(t, want, got)
	}
	for _, cell := range []string{"Cook", "**Cook", "Cook**", "****", "**Co*ok**", "`cook`"} {
		_, ok := boldCell(cell)
		require.False(t, ok, cell)
	}
}
