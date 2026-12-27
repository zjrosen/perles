package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/fabric"
	"github.com/zjrosen/perles/internal/testutil"
)

// The MCP drift test checks the "## MCP Tools" section of
// docs/orchestration/index.md against the tools the coordinator, worker and
// observer servers really register. The servers are built the way production
// builds them (constructor plus SetFabricService), so a tool added through any
// path is seen. The page shape (AM7):
//
//   - "### Coordinator Tools" and "### Worker Tools" list the role's own
//     tools (every tool not named fabric_*), one row per tool:
//     | `tool` | Role | What it does for you |.
//   - "### Fabric Messaging Tools" is one shared table for every fabric_*
//     tool. A fabric tool counts as documented for every role that has it
//     when it has a row there.
//   - The second cell ("Who can call it") names exactly the roles that
//     register the tool. In the shared table a tool only one role has must say
//     so ("Workers only"), and a tool whose observer handler is restricted to
//     #observer (docsObserverRestricted) must name `#observer` in that cell.
//   - The observer has no table of its own: the page states it gets only
//     fabric tools, so an observer tool not named fabric_* fails.

const (
	// docsOrchestrationPage is the orchestration page, as named in failure messages.
	docsOrchestrationPage = "docs/orchestration/index.md"
	// docsMCPHeading is the section that holds the tool tables.
	docsMCPHeading = "## MCP Tools"
	// docsCoordinatorToolsHeading is the coordinator's own tool table.
	docsCoordinatorToolsHeading = "### Coordinator Tools"
	// docsWorkerToolsHeading is the worker's own tool table.
	docsWorkerToolsHeading = "### Worker Tools"
	// docsFabricToolsHeading is the shared fabric_* tool table.
	docsFabricToolsHeading = "### Fabric Messaging Tools"
	// docsMCPRowFormat is the row format of every tool table.
	docsMCPRowFormat = "| `%s` | %s | What it does for you |"
	// fabricToolPrefix marks the tools that belong in the shared fabric table.
	fabricToolPrefix = "fabric_"
)

// mcpRole is one MCP server role.
type mcpRole string

const (
	roleCoordinator mcpRole = "coordinator"
	roleWorker      mcpRole = "worker"
	roleObserver    mcpRole = "observer"
)

// mcpRoles are the roles in the order the page names them.
var mcpRoles = []mcpRole{roleCoordinator, roleWorker, roleObserver}

// docsRoleLabels is how the "Who can call it" cell names each role.
var docsRoleLabels = map[mcpRole]string{
	roleCoordinator: "Coordinator",
	roleWorker:      "Workers",
	roleObserver:    "Observer",
}

// docsMCPSections are the tool table sections under "## MCP Tools", with the
// role whose own (non-fabric) tools each lists; "" is the shared fabric table.
// Each must exist and have rows.
var docsMCPSections = map[string]mcpRole{
	docsCoordinatorToolsHeading: roleCoordinator,
	docsWorkerToolsHeading:      roleWorker,
	docsFabricToolsHeading:      "",
}

// docsObserverRestricted lists the observer tools whose handler only acts in
// #observer, with the restriction as the value. TestDocsDrift_MCPTools probes
// each handler, so an entry whose restriction is gone fails.
var docsObserverRestricted = map[string]string{
	"fabric_send":  "sends only to #observer (wrapChannelRestriction)",
	"fabric_reply": "replies only in #observer threads (wrapReplyRestriction)",
}

// docsMCPExclusions lists registered tools that are deliberately not rows of
// the tool tables, with the reason as the value. An entry that no role
// registers fails the test.
var docsMCPExclusions = map[string]string{}

// roleTools builds the coordinator, worker and observer servers the way
// production does and returns each role's registered tool names, sorted.
func roleTools(t *testing.T, svc *fabric.Service) (map[mcpRole][]string, *ObserverServer) {
	t.Helper()
	cs := NewCoordinatorServer("", 0, nil)
	cs.SetFabricService(svc)
	ws := NewWorkerServer("docs-drift")
	ws.SetFabricService(svc)
	obs := NewObserverServer("docs-drift")
	obs.SetFabricService(svc)
	t.Cleanup(func() {
		cs.Stop()
		ws.Stop()
		obs.Stop()
	})
	return map[mcpRole][]string{
		roleCoordinator: slices.Sorted(slices.Values(registeredToolNames(cs.Server))),
		roleWorker:      slices.Sorted(slices.Values(registeredToolNames(ws.Server))),
		roleObserver:    slices.Sorted(slices.Values(registeredToolNames(obs.Server))),
	}, obs
}

// cellRoles returns the roles a "Who can call it" cell names. "#observer" is a
// channel, not the observer role.
func cellRoles(cell string) []mcpRole {
	lower := strings.ReplaceAll(strings.ToLower(cell), "#observer", "")
	var roles []mcpRole
	for _, role := range mcpRoles {
		if strings.Contains(lower, string(role)) {
			roles = append(roles, role)
		}
	}
	return roles
}

// rolesLabel renders roles the way the "Who can call it" cell names them.
func rolesLabel(roles []mcpRole) string {
	labels := make([]string, 0, len(roles))
	for _, role := range roles {
		labels = append(labels, docsRoleLabels[role])
	}
	return strings.Join(labels, ", ")
}

// checkMCPTools compares tools (each role's registered tool names) with the
// tool tables of the orchestration page and returns one message per problem: a
// missing or empty section, a tool with no row, a row that names no tool of
// its table, a "Who can call it" cell that names the wrong roles or lacks a
// worker-only or #observer marker, an observer tool outside fabric_*, or a
// stale exclusion or restriction entry.
func checkMCPTools(content string, tools map[mcpRole][]string, sections map[string]mcpRole, restricted, exclusions map[string]string) []string {
	var problems []string
	owners := make(map[string][]mcpRole) // tool → the roles that register it, in mcpRoles order
	for _, role := range mcpRoles {
		for _, name := range tools[role] {
			owners[name] = append(owners[name], role)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(exclusions)) {
		if _, ok := owners[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"stale exclusion %q in docsMCPExclusions: no role registers this tool; delete this exclusion", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(restricted)) {
		if !slices.Contains(tools[roleObserver], name) {
			problems = append(problems, fmt.Sprintf(
				"stale entry %q in docsObserverRestricted: the observer does not register this tool; delete this entry", name))
		}
	}

	mcp, err := testutil.CutDocSection(docsOrchestrationPage, content, docsMCPHeading)
	if err != nil {
		return append(problems, err.Error())
	}
	// The tool tables must sit between "## MCP Tools" and the next heading of
	// its level or higher (mcpEnd, a line number; past the page when none).
	mcpEnd := math.MaxInt
	for _, h := range testutil.DocHeadings(content) {
		if h.Line > mcp.Line && h.Level <= 2 {
			mcpEnd = h.Line
			break
		}
	}

	type docRow struct {
		section string
		line    int
	}
	rows := make(map[string][]docRow) // tool → the rows that name it
	sectionLines := make(map[string]int)
	for _, heading := range slices.Sorted(maps.Keys(sections)) {
		section, err := testutil.CutDocSection(docsOrchestrationPage, content, heading)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if section.Line < mcp.Line || section.Line > mcpEnd {
			problems = append(problems, fmt.Sprintf("%s:%d: %q must be under %q (line %d)",
				docsOrchestrationPage, section.Line, heading, docsMCPHeading, mcp.Line))
			continue
		}
		tableRows, err := section.TableRows()
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		sectionLines[heading] = section.Line
		role := sections[heading]
		for _, row := range tableRows {
			name, ok := testutil.BacktickedCell(row.Cells[0])
			if !ok || len(row.Cells) < 2 {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: row in %q does not start with a backticked tool and a role cell; expected "+docsMCPRowFormat,
					docsOrchestrationPage, row.Line, heading, "tool", "Who can call it"))
				continue
			}
			rows[name] = append(rows[name], docRow{section: heading, line: row.Line})
			want, registered := owners[name]
			isFabric := strings.HasPrefix(name, fabricToolPrefix)
			switch {
			case !registered:
				problems = append(problems, fmt.Sprintf(
					"%s:%d: extra tool %q in %q: no MCP server registers it (internal/orchestration/mcp, internal/orchestration/fabric/mcp/tools.go); remove the row or register the tool",
					docsOrchestrationPage, row.Line, name, heading))
				continue
			case role == "" && !isFabric:
				problems = append(problems, fmt.Sprintf(
					"%s:%d: tool %q in %q is not a %s* tool; move its row to the table of the role that registers it",
					docsOrchestrationPage, row.Line, name, heading, fabricToolPrefix))
				continue
			case role != "" && (isFabric || !slices.Contains(want, role)):
				problems = append(problems, fmt.Sprintf(
					"%s:%d: tool %q in %q is not a %s tool (registered by: %s); move its row to %q",
					docsOrchestrationPage, row.Line, name, heading, docsRoleLabels[role], rolesLabel(want),
					tableFor(name, want)))
				continue
			}
			roleCell := row.Cells[1]
			if got := cellRoles(roleCell); !slices.Equal(got, want) {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: tool %q in %q: \"Who can call it\" names %q but the tool is registered by %q; expected "+docsMCPRowFormat,
					docsOrchestrationPage, row.Line, name, heading, rolesLabel(got), rolesLabel(want), name, rolesLabel(want)))
			}
			if role == "" && len(want) == 1 && !strings.Contains(strings.ToLower(roleCell), "only") {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: tool %q in %q: only %s registers it, so the shared table must say so; expected "+docsMCPRowFormat,
					docsOrchestrationPage, row.Line, name, heading, docsRoleLabels[want[0]], name, docsRoleLabels[want[0]]+" only"))
			}
			if _, ok := restricted[name]; ok && slices.Contains(want, roleObserver) && !strings.Contains(roleCell, "#observer") {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: tool %q in %q: the observer's %s is restricted (%s), so \"Who can call it\" must state it; expected "+docsMCPRowFormat,
					docsOrchestrationPage, row.Line, name, heading, name, restricted[name], name, "...; observer in `#observer` only"))
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(owners)) {
		want := owners[name]
		if !strings.HasPrefix(name, fabricToolPrefix) && slices.Contains(want, roleObserver) {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: observer tool %q is not a %s* tool, but %q states the observer gets only fabric tools; document it and extend this test",
				docsOrchestrationPage, mcp.Line, name, fabricToolPrefix, docsMCPHeading))
		}
		if _, excluded := exclusions[name]; excluded || len(rows[name]) > 0 {
			continue
		}
		heading := tableFor(name, want)
		if line, ok := sectionLines[heading]; ok {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: missing tool %q: add a row "+docsMCPRowFormat+" to the %q table",
				docsOrchestrationPage, line, name, name, rolesLabel(want), heading))
		} else if _, known := sections[heading]; !known {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: missing tool %q (registered by: %s): no table documents this role's tools; add one to docsMCPSections",
				docsOrchestrationPage, mcp.Line, name, rolesLabel(want)))
		}
		// Otherwise the section is missing or empty, which is already reported.
	}
	return problems
}

// tableFor returns the heading of the table that should document name, given
// the roles that register it: the shared fabric table for fabric_* tools,
// otherwise the first role's own table ("" for the observer, which has none).
func tableFor(name string, roles []mcpRole) string {
	if strings.HasPrefix(name, fabricToolPrefix) {
		return docsFabricToolsHeading
	}
	if len(roles) == 0 {
		return ""
	}
	for heading, role := range docsMCPSections {
		if role == roles[0] {
			return heading
		}
	}
	return ""
}

func TestDocsDrift_MCPTools(t *testing.T) {
	data, err := os.ReadFile("../../../" + docsOrchestrationPage)
	require.NoError(t, err)

	svc := newTestFabricService()
	tools, obs := roleTools(t, svc)
	for _, role := range mcpRoles {
		require.NotEmpty(t, tools[role], "role %s registers no tools", role)
	}

	// Probe each docsObserverRestricted handler outside #observer: a
	// restriction that is gone must not leave the page claiming it.
	msg, err := svc.SendMessage(fabric.SendMessageInput{ChannelSlug: "general", Content: "probe", CreatedBy: "coordinator"})
	require.NoError(t, err)
	probes := map[string]string{
		"fabric_send":  `{"channel": "general", "content": "probe"}`,
		"fabric_reply": `{"message_id": "` + msg.ID + `", "content": "probe"}`,
	}
	for _, name := range slices.Sorted(maps.Keys(docsObserverRestricted)) {
		args, ok := probes[name]
		require.True(t, ok, "docsObserverRestricted entry %q has no probe in TestDocsDrift_MCPTools; add one", name)
		handler, ok := obs.GetHandler(name)
		require.True(t, ok, "the observer does not register %q", name)
		_, err := handler(context.Background(), json.RawMessage(args))
		require.ErrorContains(t, err, "#observer",
			"the observer's %q is no longer restricted to #observer; delete its docsObserverRestricted entry and fix the page", name)
	}

	for _, problem := range checkMCPTools(string(data), tools, docsMCPSections, docsObserverRestricted, docsMCPExclusions) {
		t.Error(problem)
	}
}

// docsDriftMCPPage is a minimal page in the AM7 shape, with CRLF line endings.
const docsDriftMCPPage = "# Orchestration\r\n\r\n" +
	"## MCP Tools\r\n\r\nIntro.\r\n\r\n" +
	"### Coordinator Tools\r\n\r\n" +
	"| Tool | Who can call it | What it does for you |\r\n|---|---|---|\r\n" +
	"| `spawn_worker` | Coordinator | Starts a worker |\r\n\r\n" +
	"### Worker Tools\r\n\r\n" +
	"| Tool | Who can call it | What it does for you |\r\n|---|---|---|\r\n" +
	"| `report_review_verdict` | Workers | Reports a verdict |\r\n\r\n" +
	"### Fabric Messaging Tools\r\n\r\n" +
	"| Tool | Who can call it | What it does for you |\r\n|---|---|---|\r\n" +
	"| `fabric_join` | Workers only | Announces readiness |\r\n" +
	"| `fabric_send` | Coordinator, workers; observer in `#observer` only | Posts a message |\r\n" +
	"| `fabric_inbox` | Coordinator, workers, observer | Lists unread messages |\r\n\r\n" +
	"## Session Storage\r\n"

// docsDriftTools matches docsDriftMCPPage.
func docsDriftTools() map[mcpRole][]string {
	return map[mcpRole][]string{
		roleCoordinator: {"fabric_inbox", "fabric_send", "spawn_worker"},
		roleWorker:      {"fabric_inbox", "fabric_join", "fabric_send", "report_review_verdict"},
		roleObserver:    {"fabric_inbox", "fabric_send"},
	}
}

var docsDriftRestricted = map[string]string{"fabric_send": "test"}

func checkDriftPage(page string, tools map[mcpRole][]string) []string {
	return checkMCPTools(page, tools, docsMCPSections, docsDriftRestricted, nil)
}

func TestDocsDrift_MCPTools_Pass(t *testing.T) {
	require.Empty(t, checkDriftPage(docsDriftMCPPage, docsDriftTools()))
}

// The shared table alone documents a fabric tool for all three roles (AM7).
func TestDocsDrift_MCPTools_SharedFabricRowCoversEveryRole(t *testing.T) {
	tools := docsDriftTools()
	for role := range tools {
		require.Contains(t, tools[role], "fabric_inbox")
	}
	require.Empty(t, checkDriftPage(docsDriftMCPPage, tools))
}

func TestDocsDrift_MCPTools_MissingWorkerTool(t *testing.T) {
	tools := docsDriftTools()
	tools[roleWorker] = append(tools[roleWorker], "fake_tool")
	require.Equal(t, []string{
		"docs/orchestration/index.md:13: missing tool \"fake_tool\": add a row | `fake_tool` | Workers | What it does for you | to the \"### Worker Tools\" table",
	}, checkDriftPage(docsDriftMCPPage, tools))
}

func TestDocsDrift_MCPTools_MissingFabricTool(t *testing.T) {
	tools := docsDriftTools()
	tools[roleCoordinator] = append(tools[roleCoordinator], "fabric_fake")
	tools[roleWorker] = append(tools[roleWorker], "fabric_fake")
	require.Equal(t, []string{
		"docs/orchestration/index.md:19: missing tool \"fabric_fake\": add a row | `fabric_fake` | Coordinator, Workers | What it does for you | to the \"### Fabric Messaging Tools\" table",
	}, checkDriftPage(docsDriftMCPPage, tools))
}

func TestDocsDrift_MCPTools_ExtraTool(t *testing.T) {
	tools := docsDriftTools()
	tools[roleCoordinator] = slices.DeleteFunc(tools[roleCoordinator], func(s string) bool { return s == "spawn_worker" })
	require.Equal(t, []string{
		"docs/orchestration/index.md:11: extra tool \"spawn_worker\" in \"### Coordinator Tools\": no MCP server registers it (internal/orchestration/mcp, internal/orchestration/fabric/mcp/tools.go); remove the row or register the tool",
	}, checkDriftPage(docsDriftMCPPage, tools))
}

func TestDocsDrift_MCPTools_ToolInWrongTable(t *testing.T) {
	page := strings.Replace(docsDriftMCPPage, "| `report_review_verdict` | Workers |", "| `fabric_inbox` | Coordinator, workers, observer |", 1)
	page = strings.Replace(page, "| `spawn_worker` | Coordinator | Starts a worker |\r\n",
		"| `spawn_worker` | Coordinator | Starts a worker |\r\n| `report_review_verdict` | Workers | x |\r\n", 1)
	require.Equal(t, []string{
		"docs/orchestration/index.md:12: tool \"report_review_verdict\" in \"### Coordinator Tools\" is not a Coordinator tool (registered by: Workers); move its row to \"### Worker Tools\"",
		"docs/orchestration/index.md:18: tool \"fabric_inbox\" in \"### Worker Tools\" is not a Workers tool (registered by: Coordinator, Workers, Observer); move its row to \"### Fabric Messaging Tools\"",
	}, checkDriftPage(page, docsDriftTools()))
}

func TestDocsDrift_MCPTools_NonFabricRowInFabricTable(t *testing.T) {
	page := strings.Replace(docsDriftMCPPage, "| `fabric_inbox` | Coordinator, workers, observer | Lists unread messages |",
		"| `fabric_inbox` | Coordinator, workers, observer | Lists unread messages |\r\n| `spawn_worker` | Coordinator | x |", 1)
	require.Equal(t, []string{
		"docs/orchestration/index.md:26: tool \"spawn_worker\" in \"### Fabric Messaging Tools\" is not a fabric_* tool; move its row to the table of the role that registers it",
	}, checkDriftPage(page, docsDriftTools()))
}

func TestDocsDrift_MCPTools_WrongRoles(t *testing.T) {
	page := strings.Replace(docsDriftMCPPage, "| `fabric_inbox` | Coordinator, workers, observer |", "| `fabric_inbox` | Coordinator, workers |", 1)
	require.Equal(t, []string{
		"docs/orchestration/index.md:25: tool \"fabric_inbox\" in \"### Fabric Messaging Tools\": \"Who can call it\" names \"Coordinator, Workers\" but the tool is registered by \"Coordinator, Workers, Observer\"; expected | `fabric_inbox` | Coordinator, Workers, Observer | What it does for you |",
	}, checkDriftPage(page, docsDriftTools()))
}

// AM7 negative: the worker-only marker on fabric_join is required.
func TestDocsDrift_MCPTools_WorkerOnlyMarkerMissing(t *testing.T) {
	page := strings.Replace(docsDriftMCPPage, "| `fabric_join` | Workers only |", "| `fabric_join` | Workers |", 1)
	require.Equal(t, []string{
		"docs/orchestration/index.md:23: tool \"fabric_join\" in \"### Fabric Messaging Tools\": only Workers registers it, so the shared table must say so; expected | `fabric_join` | Workers only | What it does for you |",
	}, checkDriftPage(page, docsDriftTools()))
}

// AM7 negative: the observer's #observer scope on fabric_send is required.
func TestDocsDrift_MCPTools_ObserverScopeMissing(t *testing.T) {
	page := strings.Replace(docsDriftMCPPage, "Coordinator, workers; observer in `#observer` only", "Coordinator, workers, observer", 1)
	require.Equal(t, []string{
		"docs/orchestration/index.md:24: tool \"fabric_send\" in \"### Fabric Messaging Tools\": the observer's fabric_send is restricted (test), so \"Who can call it\" must state it; expected | `fabric_send` | ...; observer in `#observer` only | What it does for you |",
	}, checkDriftPage(page, docsDriftTools()))
}

func TestDocsDrift_MCPTools_ObserverNonFabricTool(t *testing.T) {
	tools := docsDriftTools()
	tools[roleObserver] = append(tools[roleObserver], "observe_all")
	require.Equal(t, []string{
		"docs/orchestration/index.md:3: observer tool \"observe_all\" is not a fabric_* tool, but \"## MCP Tools\" states the observer gets only fabric tools; document it and extend this test",
		"docs/orchestration/index.md:3: missing tool \"observe_all\" (registered by: Observer): no table documents this role's tools; add one to docsMCPSections",
	}, checkDriftPage(docsDriftMCPPage, tools))
}

func TestDocsDrift_MCPTools_BadRow(t *testing.T) {
	page := strings.Replace(docsDriftMCPPage, "| `spawn_worker` | Coordinator | Starts a worker |", "| spawn_worker | Coordinator | Starts a worker |", 1)
	require.Equal(t, []string{
		"docs/orchestration/index.md:11: row in \"### Coordinator Tools\" does not start with a backticked tool and a role cell; expected | `tool` | Who can call it | What it does for you |",
		"docs/orchestration/index.md:7: missing tool \"spawn_worker\": add a row | `spawn_worker` | Coordinator | What it does for you | to the \"### Coordinator Tools\" table",
	}, checkDriftPage(page, docsDriftTools()))
}

func TestDocsDrift_MCPTools_ExclusionSkipsMissingTool(t *testing.T) {
	tools := docsDriftTools()
	tools[roleWorker] = append(tools[roleWorker], "hidden_tool")
	require.Empty(t, checkMCPTools(docsDriftMCPPage, tools, docsMCPSections, docsDriftRestricted,
		map[string]string{"hidden_tool": "internal"}))
}

func TestDocsDrift_MCPTools_StaleExclusion(t *testing.T) {
	require.Equal(t, []string{
		`stale exclusion "gone_tool" in docsMCPExclusions: no role registers this tool; delete this exclusion`,
	}, checkMCPTools(docsDriftMCPPage, docsDriftTools(), docsMCPSections, docsDriftRestricted,
		map[string]string{"gone_tool": "was removed"}))
}

func TestDocsDrift_MCPTools_StaleRestriction(t *testing.T) {
	require.Equal(t, []string{
		`stale entry "fabric_join" in docsObserverRestricted: the observer does not register this tool; delete this entry`,
	}, checkMCPTools(docsDriftMCPPage, docsDriftTools(), docsMCPSections,
		map[string]string{"fabric_send": "test", "fabric_join": "never"}, nil))
}

func TestDocsDrift_MCPTools_SectionMissing(t *testing.T) {
	page := "# Orchestration\n\n## Session Storage\n\n| `x` | y |\n"
	require.Equal(t, []string{`docs/orchestration/index.md: section missing: no "## MCP Tools" heading`},
		checkDriftPage(page, docsDriftTools()))

	// A mistyped subsection heading fails loudly instead of being skipped.
	page = strings.Replace(docsDriftMCPPage, "### Worker Tools", "### Workers Tools", 1)
	require.Equal(t, []string{`docs/orchestration/index.md: section missing: no "### Worker Tools" heading`},
		checkDriftPage(page, docsDriftTools()))
}

func TestDocsDrift_MCPTools_SectionEmpty(t *testing.T) {
	page := strings.Replace(docsDriftMCPPage, "| `report_review_verdict` | Workers | Reports a verdict |\r\n", "", 1)
	require.Equal(t, []string{`docs/orchestration/index.md:13: section empty: "### Worker Tools" has no table rows`},
		checkDriftPage(page, docsDriftTools()))
}

func TestDocsDrift_MCPTools_SectionOutsideMCPTools(t *testing.T) {
	page := "### Worker Tools\n\n| `report_review_verdict` | Workers | x |\n\n" +
		strings.Replace(docsDriftMCPPage, "### Worker Tools", "### Other", 1)
	require.Equal(t, []string{
		`docs/orchestration/index.md:1: "### Worker Tools" must be under "## MCP Tools" (line 7)`,
	}, checkDriftPage(page, docsDriftTools()))
}

func TestDocsDrift_MCPTools_SectionUnderLaterHeading(t *testing.T) {
	// "### Worker Tools" moved below "## Session Storage" is not an MCP tools table.
	page := strings.Replace(docsDriftMCPPage, "### Worker Tools", "### Other", 1) +
		"\r\n### Worker Tools\r\n\r\n| `report_review_verdict` | Workers | x |\r\n"
	require.Equal(t, []string{
		`docs/orchestration/index.md:29: "### Worker Tools" must be under "## MCP Tools" (line 3)`,
	}, checkDriftPage(page, docsDriftTools()))
}
