package keys

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/testutil"
)

// The key drift test checks that every key the Kanban, Search, Dashboard and
// AI chat panel handlers handle, and every key the help overlay shows, is a
// backticked key in the first cell of a table row on the usage page that owns
// it. docs/reference/keybindings.md is generated from the help overlay groups
// (docs_reference_test.go), so it lists every help key by construction; this
// test keeps the hand-written usage tables in step with the handlers and the
// groups. It does not check the context a key works in (proposal Q4).
//
// The handler extractor parses each handler file with go/parser (no go/types)
// and reads the keys of every key.Matches(K, B...) target: keys.Group.Field
// (resolved to its WithKeys at run time through keyGroups), a
// key.NewBinding(...) call, or an identifier the same file binds to a
// key.NewBinding(...) call. Any other target fails the test. Handlers match
// key.Bindings only, so a string key compare (K.String() == "x", or case "x":
// in a switch whose tag is K.String()) or a tea.KeyX compare (K.Type ==
// tea.KeyX, or case tea.KeyX: in a switch whose tag is K.Type) fails the test
// too, where K is a key message identifier (keyMsgIdents). Other string
// switches (opt.Value, slash commands), tea.KeyMsg type assertions, type
// switches and composite literals are not key compares and are skipped.
//
// The help keys come straight from the help groups (keys.KanbanHelp() and the
// others): the help keys (WithHelp) of every binding, split on "/" and ",".
// The overlay renders these groups (internal/ui/modals/help, whose golden
// tests pin the output) and adds the 0-9 user actions row to the Kanban,
// Search and Tree overlays (UserActions).
//
// Key names on both sides go through normalizeKeyName.

const (
	// keyDocsGlobalPage and keyDocsGlobalHeading are the global-keys table: a key
	// listed there counts as documented for every entry with global set.
	keyDocsGlobalPage    = "docs/usage/index.md"
	keyDocsGlobalHeading = "## Common Keybindings"
	// keyDocsRowFormat is the expected row format, as named in failure messages.
	keyDocsRowFormat = "| `%s` | Action |"
	// keyDocsRepoRoot is the repository root, relative to this package.
	keyDocsRepoRoot = "../../"
)

// keyDocSection is one docs section whose tables document keys. Parent, when
// set, is the heading the section must sit under.
type keyDocSection struct {
	Page    string
	Heading string
	Parent  string
	// Extra lists keys the section documents that no scanned source handles,
	// with the reason as the value. An entry that the section no longer lists,
	// or that a scanned source now handles, fails the test.
	Extra map[string]string
}

// keyDocsEntry pairs a key source with the sections that document it (AM4):
// handler files (Files) or one help overlay (Help).
type keyDocsEntry struct {
	Name  string
	Files []string
	Help  func() HelpColumns
	// UserActions adds the 0-9 user actions row the overlay shows after the
	// groups of Help.
	UserActions bool
	Sections    []keyDocSection
	// Global adds the global-keys table to Sections.
	Global bool
	// Missing lists source keys deliberately not documented, with the reason
	// as the value. An entry the source no longer has fails the test.
	Missing map[string]string
}

var (
	globalKeysSection = keyDocSection{Page: keyDocsGlobalPage, Heading: keyDocsGlobalHeading}
	chatPanelSection  = keyDocSection{Page: "docs/usage/index.md", Heading: "## AI Chat Panel"}

	kanbanSections = []keyDocSection{
		{Page: "docs/usage/kanban.md", Heading: "### Navigation", Parent: "## Keybindings", Extra: map[string]string{
			// The board component moves the selection (keys.Common.Left/Right/Down/Up).
			"left":  "handled by internal/ui/board/board.go",
			"right": "handled by internal/ui/board/board.go",
			"down":  "handled by internal/ui/board/board.go",
			"up":    "handled by internal/ui/board/board.go",
		}},
		{Page: "docs/usage/kanban.md", Heading: "### Views", Parent: "## Keybindings"},
		{Page: "docs/usage/kanban.md", Heading: "### Columns", Parent: "## Keybindings"},
		{Page: "docs/usage/kanban.md", Heading: "### Issues", Parent: "## Keybindings"},
		{Page: "docs/usage/kanban.md", Heading: "### General", Parent: "## Keybindings"},
	}
	searchSection = keyDocSection{Page: "docs/usage/search.md", Heading: "## Keybindings"}
	treeSection   = keyDocSection{Page: "docs/usage/dependency-explorer.md", Heading: "## Keybindings"}

	dashboardSections = []keyDocSection{
		{Page: "docs/usage/dashboard.md", Heading: "## Focus Zones"},
		{Page: "docs/usage/dashboard.md", Heading: "### Workflow Table Keys", Parent: "## Workflow Table"},
		{Page: "docs/usage/dashboard.md", Heading: "### Epic Tree Keys", Parent: "## Epic Tree and Details"},
		{Page: "docs/usage/dashboard.md", Heading: "### Coordinator Panel Keys", Parent: "## Coordinator Panel", Extra: map[string]string{
			// The chat input is a vimtextarea; @ is read from the typed text, not as a key.
			"alt+enter": "handled by internal/ui/shared/vimtextarea (newline)",
			"ctrl+g":    "handled by internal/ui/shared/vimtextarea (external editor)",
			"@":         "coordinator_panel.go reads @ from the input text (mention autocomplete)",
		}},
	}
)

// keyDocsEntries are the source/page pairs the test checks.
var keyDocsEntries = []keyDocsEntry{
	{
		Name:     "kanban",
		Files:    []string{"internal/mode/kanban/handlers.go", "internal/mode/kanban/kanban.go"},
		Sections: kanbanSections,
		Global:   true,
	},
	{
		// The search handlers serve both the list and the tree sub-mode, so a key
		// on either page counts (Q4: the per-context split is not checked).
		Name:     "search",
		Files:    []string{"internal/mode/search/search.go"},
		Sections: []keyDocSection{searchSection, treeSection},
		Global:   true,
	},
	{
		Name: "dashboard",
		Files: []string{
			"internal/mode/dashboard/model.go",
			"internal/mode/dashboard/epic_tree.go",
			"internal/mode/dashboard/coordinator_panel.go",
			"internal/mode/dashboard/filter.go",
		},
		Sections: dashboardSections,
		Global:   true,
	},
	{
		Name:     "chat panel",
		Files:    []string{"internal/ui/shared/chatpanel/model.go"},
		Sections: []keyDocSection{chatPanelSection},
	},
	{
		// The Kanban help lists the chat panel keys too (chatPanelHelp).
		Name:        "help: KanbanHelp",
		Help:        KanbanHelp,
		UserActions: true,
		Sections:    append(slices.Clone(kanbanSections), chatPanelSection),
		Global:      true,
		Missing: map[string]string{
			// keys.App.ChatFocus: the Kanban help lists the chat panel keys; tab is
			// described in the AI Chat Panel prose, and the chat panel table lists
			// the keys that work with the chat focused.
			"tab": "chat panel focus (keys.App.ChatFocus), described in the ## AI Chat Panel prose",
		},
	},
	{Name: "help: SearchHelp", Help: SearchHelp, UserActions: true, Sections: []keyDocSection{searchSection}, Global: true},
	{Name: "help: TreeHelp", Help: TreeHelp, UserActions: true, Sections: []keyDocSection{treeSection}, Global: true},
	{Name: "help: DashboardHelp", Help: DashboardHelp, Sections: dashboardSections, Global: true},
}

// keyMsgIdents are the identifiers that hold a tea.KeyMsg in the handlers.
var keyMsgIdents = map[string]bool{"msg": true, "keyMsg": true}

// keyGroups are the keys package binding groups a keys.Group.Field target may
// name.
func keyGroups() map[string]any {
	return map[string]any{
		"App":        App,
		"Common":     Common,
		"Component":  Component,
		"Dashboard":  Dashboard,
		"DiffViewer": DiffViewer,
		"Kanban":     Kanban,
		"LogOverlay": LogOverlay,
		"Search":     Search,
	}
}

// lookupBinding resolves keys.<group>.<field>.
func lookupBinding(group, field string) (key.Binding, error) {
	g, ok := keyGroups()[group]
	if !ok {
		return key.Binding{}, fmt.Errorf("keys.%s is not a binding group in keyGroups", group)
	}
	v := reflect.ValueOf(g).FieldByName(field)
	if !v.IsValid() {
		return key.Binding{}, fmt.Errorf("keys.%s has no field %s", group, field)
	}
	b, ok := v.Interface().(key.Binding)
	if !ok {
		return key.Binding{}, fmt.Errorf("keys.%s.%s is not a key.Binding", group, field)
	}
	return b, nil
}

// arrowKeys maps the arrow glyphs the docs and help use to key names.
var arrowKeys = map[string]string{"↑": "up", "↓": "down", "←": "left", "→": "right"}

// normalizeKeyName turns a key as written in code, help or docs into one name:
// " " → space, ctrl+@ → ctrl+space, ^x → ctrl+x, <left> → left, arrow glyphs
// → up/down/left/right, and a multi-character name in lower case (Enter →
// enter) while a single character keeps its case (G stays G).
func normalizeKeyName(raw string) string {
	if raw == " " {
		return "space"
	}
	k := strings.TrimSpace(raw)
	if len(k) > 2 && strings.HasPrefix(k, "<") && strings.HasSuffix(k, ">") {
		k = k[1 : len(k)-1]
	}
	if name, ok := arrowKeys[k]; ok {
		return name
	}
	if len(k) > 1 && strings.HasPrefix(k, "^") {
		k = "ctrl+" + k[1:]
	}
	if len([]rune(k)) > 1 {
		k = strings.ToLower(k)
	}
	if k == "ctrl+@" {
		return "ctrl+space"
	}
	return k
}

// splitHelpKeys splits a help display string such as "h/l", "ctrl+j/n" or
// "esc, q" into normalized key names. A bare character after a ctrl+ part
// shares its modifier ("ctrl+j/n" → ctrl+j, ctrl+n). "/" alone is the slash
// key.
func splitHelpKeys(display string) []string {
	if strings.TrimSpace(display) == "/" {
		return []string{"/"}
	}
	var out []string
	prefix := ""
	for _, part := range strings.FieldsFunc(display, func(r rune) bool { return r == '/' || r == ',' }) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name := normalizeKeyName(part)
		switch {
		case strings.HasPrefix(name, "ctrl+"):
			prefix = "ctrl+"
		case prefix != "" && len([]rune(name)) == 1:
			name = prefix + name
		default:
			prefix = ""
		}
		out = append(out, name)
	}
	return out
}

// keySite is where a key was found: file:line.
type keySite struct {
	File string
	Line int
}

func (s keySite) String() string {
	if s.Line == 0 {
		return s.File
	}
	return fmt.Sprintf("%s:%d", s.File, s.Line)
}

// keySet maps a key name to the first place it was found.
type keySet map[string]keySite

func (s keySet) add(name string, site keySite) {
	if _, ok := s[name]; !ok {
		s[name] = site
	}
}

// extractHandlerKeys returns the keys of the key.Matches targets in the
// handler source, and one problem per unresolvable target and per string or
// tea.KeyX key compare.
func extractHandlerKeys(file string, src []byte) (keySet, []string) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s: parse: %v", file, err)}
	}
	found := keySet{}
	var problems []string
	site := func(n ast.Node) keySite { return keySite{File: file, Line: fset.Position(n.Pos()).Line} }

	// Identifiers bound to key.NewBinding(...) anywhere in the file.
	bindings := map[string]*ast.CallExpr{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(n.Rhs) && isPkgCall(n.Rhs[i], "key", "NewBinding") {
					bindings[id.Name] = n.Rhs[i].(*ast.CallExpr)
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if i < len(n.Values) && isPkgCall(n.Values[i], "key", "NewBinding") {
					bindings[id.Name] = n.Values[i].(*ast.CallExpr)
				}
			}
		}
		return true
	})

	compare := func(e ast.Expr, what string) {
		problems = append(problems, fmt.Sprintf(
			"%s: %s key compare: match a key.Binding (keys.Group.Field) with key.Matches instead", site(e), what))
	}
	teaKey := func(e ast.Expr) {
		if sel, ok := e.(*ast.SelectorExpr); ok && isIdent(sel.X, "tea") {
			compare(sel, "tea."+sel.Sel.Name)
		}
	}
	stringKey := func(e ast.Expr) {
		if s, ok := stringLit(e); ok {
			compare(e, strconv.Quote(s))
		}
	}

	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SwitchStmt:
			switch {
			case isKeyMsgCall(n.Tag, "String"):
				forEachCaseValue(n, stringKey)
			case isKeyMsgField(n.Tag, "Type"):
				forEachCaseValue(n, teaKey)
			}
		case *ast.BinaryExpr:
			if n.Op != token.EQL && n.Op != token.NEQ {
				return true
			}
			for _, pair := range [][2]ast.Expr{{n.X, n.Y}, {n.Y, n.X}} {
				switch {
				case isKeyMsgCall(pair[0], "String"):
					stringKey(pair[1])
				case isKeyMsgField(pair[0], "Type"):
					teaKey(pair[1])
				}
			}
		case *ast.CallExpr:
			if !isPkgCall(n, "key", "Matches") || len(n.Args) < 2 {
				return true
			}
			for _, target := range n.Args[1:] {
				keyNames, err := matchTargetKeys(target, bindings)
				if err != nil {
					problems = append(problems, fmt.Sprintf("%s: key.Matches target: %v", site(target), err))
					continue
				}
				for _, k := range keyNames {
					found.add(normalizeKeyName(k), site(target))
				}
			}
		}
		return true
	})
	return found, problems
}

// matchTargetKeys returns the WithKeys of a key.Matches target.
func matchTargetKeys(target ast.Expr, bindings map[string]*ast.CallExpr) ([]string, error) {
	switch t := target.(type) {
	case *ast.SelectorExpr:
		if group, ok := t.X.(*ast.SelectorExpr); ok && isIdent(group.X, "keys") {
			b, err := lookupBinding(group.Sel.Name, t.Sel.Name)
			if err != nil {
				return nil, err
			}
			return b.Keys(), nil
		}
	case *ast.CallExpr:
		if isPkgCall(t, "key", "NewBinding") {
			return newBindingKeys(t)
		}
	case *ast.Ident:
		if call, ok := bindings[t.Name]; ok {
			return newBindingKeys(call)
		}
	}
	return nil, fmt.Errorf("cannot resolve %s: use keys.Group.Field or a key.NewBinding(key.WithKeys(...)) in the same file", exprString(target))
}

// newBindingKeys returns the string literals of the key.WithKeys options of a
// key.NewBinding call.
func newBindingKeys(call *ast.CallExpr) ([]string, error) {
	var out []string
	for _, opt := range call.Args {
		if !isPkgCall(opt, "key", "WithKeys") {
			continue
		}
		for _, arg := range opt.(*ast.CallExpr).Args {
			s, ok := stringLit(arg)
			if !ok {
				return nil, fmt.Errorf("key.WithKeys argument %s is not a string literal", exprString(arg))
			}
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("key.NewBinding has no key.WithKeys strings")
	}
	return out, nil
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// isPkgCall reports whether e is a call pkg.name(...).
func isPkgCall(e ast.Expr, pkg, name string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && isIdent(sel.X, pkg) && sel.Sel.Name == name
}

// isKeyMsgCall reports whether e is K.method() for a key message identifier K.
func isKeyMsgCall(e ast.Expr, method string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	return isKeyMsgField(call.Fun, method)
}

// isKeyMsgField reports whether e is K.field for a key message identifier K.
func isKeyMsgField(e ast.Expr, field string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != field {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && keyMsgIdents[id.Name]
}

func forEachCaseValue(s *ast.SwitchStmt, fn func(ast.Expr)) {
	for _, stmt := range s.Body.List {
		if cc, ok := stmt.(*ast.CaseClause); ok {
			for _, e := range cc.List {
				fn(e)
			}
		}
	}
}

func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func exprString(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return exprString(e.X) + "." + e.Sel.Name
	case *ast.CallExpr:
		return exprString(e.Fun) + "(...)"
	}
	return fmt.Sprintf("%T", e)
}

// docRowKeys returns the keys a table row's first cell documents: each
// backticked span, normalized, with `a`-`b` read as the range a-b (the 0-9
// user actions). A cell that starts with "Click" is a mouse row and has none.
func docRowKeys(cell string) []string {
	if strings.HasPrefix(cell, "Click") {
		return nil
	}
	var out []string
	rest := cell
	for {
		start := strings.Index(rest, "`")
		if start < 0 {
			return out
		}
		end := strings.Index(rest[start+1:], "`")
		if end < 0 {
			return out
		}
		span := rest[start+1 : start+1+end]
		rest = rest[start+1+end+1:]
		if strings.HasPrefix(rest, "-`") {
			if close := strings.Index(rest[2:], "`"); close >= 0 {
				out = append(out, span+"-"+rest[2:2+close])
				rest = rest[2+close+1:]
				continue
			}
		}
		out = append(out, normalizeKeyName(span))
	}
}

// docKey is one key a docs row documents.
type docKey struct {
	Name string
	Line int
}

// readKeySection cuts sec from content, checks it sits under its parent and
// has rows, and returns the keys its tables document.
func readKeySection(content string, sec keyDocSection) ([]docKey, int, error) {
	cut, err := testutil.CutDocSection(sec.Page, content, sec.Heading)
	if err != nil {
		return nil, 0, err
	}
	if sec.Parent != "" {
		parent, err := testutil.CutDocSection(sec.Page, content, sec.Parent)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: parent of %q: %w", sec.Page, sec.Heading, err)
		}
		parentLevel := len(sec.Parent) - len(strings.TrimLeft(sec.Parent, "#"))
		parentEnd := math.MaxInt
		for _, h := range testutil.DocHeadings(content) {
			if h.Line > parent.Line && h.Level <= parentLevel {
				parentEnd = h.Line
				break
			}
		}
		if cut.Line < parent.Line || cut.Line > parentEnd {
			return nil, 0, fmt.Errorf("%s:%d: %q must be under %q (line %d)", sec.Page, cut.Line, sec.Heading, sec.Parent, parent.Line)
		}
	}
	rows, err := cut.TableRows()
	if err != nil {
		return nil, 0, err
	}
	var keys []docKey
	for _, row := range rows {
		for _, k := range docRowKeys(row.Cells[0]) {
			keys = append(keys, docKey{Name: k, Line: row.Line})
		}
	}
	if len(keys) == 0 {
		return nil, 0, fmt.Errorf("%s:%d: section has no key rows: %q has table rows but none starts with a backticked key; expected "+keyDocsRowFormat,
			sec.Page, cut.Line, sec.Heading, "key")
	}
	return keys, cut.Line, nil
}

// sectionID names a section in maps and messages.
func sectionID(sec keyDocSection) string { return sec.Page + " " + sec.Heading }

// entrySections returns the sections an entry's keys may be documented in.
func entrySections(e keyDocsEntry) []keyDocSection {
	if e.Global {
		return append(slices.Clone(e.Sections), globalKeysSection)
	}
	return e.Sections
}

// checkKeyDocs compares the keys of each entry's source with its sections and
// returns one message per problem: an extractor problem, a missing or empty
// section or one outside its parent, a source key no section documents, a
// documented key no source of the section handles, or a stale exclusion.
// files maps a repo-relative path to its source; pages maps a page to its
// content.
func checkKeyDocs(entries []keyDocsEntry, files, pages map[string]string) []string {
	var problems []string

	// Source keys per entry.
	sources := make([]keySet, len(entries))
	for i, e := range entries {
		sources[i] = keySet{}
		for _, file := range e.Files {
			found, fileProblems := extractHandlerKeys(file, []byte(files[file]))
			problems = append(problems, fileProblems...)
			for _, name := range slices.Sorted(maps.Keys(found)) {
				sources[i].add(name, found[name])
			}
		}
		if e.Help != nil {
			for name, site := range helpKeys(e.Help()) {
				sources[i].add(name, site)
			}
		}
		if e.UserActions {
			sources[i].add("0-9", keySite{File: "help overlay user actions"})
		}
	}

	// Documented keys per section, read once.
	type sectionKeys struct {
		keys []docKey
		line int
		ok   bool
	}
	read := map[string]sectionKeys{}
	var order []keyDocSection
	for _, e := range entries {
		for _, sec := range entrySections(e) {
			id := sectionID(sec)
			if _, done := read[id]; done {
				continue
			}
			order = append(order, sec)
			keys, line, err := readKeySection(pages[sec.Page], sec)
			if err != nil {
				problems = append(problems, err.Error())
			}
			read[id] = sectionKeys{keys: keys, line: line, ok: err == nil}
		}
	}

	// Missing: a source key no section of the entry documents.
	for i, e := range entries {
		for _, name := range slices.Sorted(maps.Keys(e.Missing)) {
			if _, ok := sources[i][name]; !ok {
				problems = append(problems, fmt.Sprintf(
					"stale exclusion %q in the Missing list of entry %q: its source no longer has this key; delete this exclusion", name, e.Name))
			}
		}
		secs := entrySections(e)
		if slices.ContainsFunc(secs, func(s keyDocSection) bool { return !read[sectionID(s)].ok }) {
			continue // a section is missing, empty or misplaced: already reported
		}
		for _, name := range slices.Sorted(maps.Keys(sources[i])) {
			if _, excluded := e.Missing[name]; excluded {
				continue
			}
			documented := slices.ContainsFunc(secs, func(s keyDocSection) bool {
				return slices.ContainsFunc(read[sectionID(s)].keys, func(k docKey) bool { return k.Name == name })
			})
			if documented {
				continue
			}
			first := secs[0]
			headings := make([]string, 0, len(secs))
			for _, s := range secs {
				headings = append(headings, fmt.Sprintf("%s %q", s.Page, s.Heading))
			}
			problems = append(problems, fmt.Sprintf(
				"%s:%d: missing key %q (%s, %s): add a row "+keyDocsRowFormat+" to one of: %s",
				first.Page, read[sectionID(first)].line, name, e.Name, sources[i][name], name, strings.Join(headings, ", ")))
		}
	}

	// Extra: a documented key no source of the section handles.
	for _, sec := range order {
		sk := read[sectionID(sec)]
		handled := keySet{}
		var names []string
		for i, e := range entries {
			if slices.ContainsFunc(entrySections(e), func(s keyDocSection) bool { return sectionID(s) == sectionID(sec) }) {
				names = append(names, e.Name)
				for name, site := range sources[i] {
					handled.add(name, site)
				}
			}
		}
		listed := map[string]bool{}
		for _, k := range sk.keys {
			listed[k.Name] = true
		}
		for _, name := range slices.Sorted(maps.Keys(sec.Extra)) {
			if _, ok := handled[name]; ok || (sk.ok && !listed[name]) {
				problems = append(problems, fmt.Sprintf(
					"stale exclusion %q in the Extra list of %s %q: the section no longer lists it or a source now handles it; delete this exclusion",
					name, sec.Page, sec.Heading))
			}
		}
		seen := map[string]bool{}
		for _, k := range sk.keys {
			if _, ok := handled[k.Name]; ok || seen[k.Name] {
				continue
			}
			if _, excluded := sec.Extra[k.Name]; excluded {
				continue
			}
			seen[k.Name] = true
			problems = append(problems, fmt.Sprintf(
				"%s:%d: extra key %q in %q: no source of %s handles it; remove it from the row, or add an Extra exclusion with the component that handles it",
				sec.Page, k.Line, k.Name, sec.Heading, strings.Join(names, ", ")))
		}
	}
	return problems
}

// helpKeys returns the keys a help overlay shows: the help keys of every
// binding in its groups, each found in its section.
func helpKeys(cols HelpColumns) keySet {
	found := keySet{}
	for _, column := range cols {
		for _, sec := range column {
			for _, b := range sec.Bindings {
				for _, k := range splitHelpKeys(b.Help().Key) {
					found.add(k, keySite{File: fmt.Sprintf("help section %q", sec.Title)})
				}
			}
		}
	}
	return found
}

// readKeyDocsInputs reads every source file and page the entries name.
func readKeyDocsInputs(t *testing.T, entries []keyDocsEntry) (files, pages map[string]string) {
	t.Helper()
	files = map[string]string{}
	pages = map[string]string{}
	read := func(path string) string {
		data, err := os.ReadFile(keyDocsRepoRoot + path)
		require.NoError(t, err)
		return string(data)
	}
	for _, e := range entries {
		for _, f := range e.Files {
			files[f] = read(f)
		}
		for _, sec := range entrySections(e) {
			pages[sec.Page] = read(sec.Page)
		}
	}
	return files, pages
}

// resetKeyBindings restores the default bindings for a test that reads them:
// other tests in this package rebind keys through ApplyConfig.
func resetKeyBindings(t *testing.T) {
	t.Helper()
	ResetForTesting()
	t.Cleanup(ResetForTesting)
}

func TestDocsDrift_Keys(t *testing.T) {
	resetKeyBindings(t)

	files, pages := readKeyDocsInputs(t, keyDocsEntries)
	for _, problem := range checkKeyDocs(keyDocsEntries, files, pages) {
		t.Error(problem)
	}
}

func TestDocsDrift_Keys_NormalizeKeyName(t *testing.T) {
	for raw, want := range map[string]string{
		" ":                              "space",
		"space":                          "space",
		"ctrl+@":                         "ctrl+space",
		tea.KeyCtrlAt.String():           "ctrl+space",
		"^space":                         "ctrl+space",
		"^v":                             "ctrl+v",
		"^":                              "^",
		"<left>":                         "left",
		"↑":                              "up",
		"↓":                              "down",
		"←":                              "left",
		"→":                              "right",
		"Enter":                          "enter",
		"esc":                            "esc",
		"Esc":                            "esc",
		"Tab":                            "tab",
		"G":                              "G",
		"U":                              "U",
		"ctrl+x":                         "ctrl+x",
		" ctrl+x ":                       "ctrl+x",
		tea.KeyCtrlCloseBracket.String(): "ctrl+]",
		tea.KeyEnter.String():            "enter",
		tea.KeyEsc.String():              "esc",
	} {
		require.Equal(t, want, normalizeKeyName(raw), "normalizeKeyName(%q)", raw)
	}
}

func TestDocsDrift_Keys_SplitHelpKeys(t *testing.T) {
	for display, want := range map[string][]string{
		"h/l":      {"h", "l"},
		"ctrl+j/n": {"ctrl+j", "ctrl+n"},
		"ctrl+k/p": {"ctrl+k", "ctrl+p"},
		"esc/q":    {"esc", "q"},
		"esc, q":   {"esc", "q"},
		"/":        {"/"},
		"l/Tab":    {"l", "tab"},
		"k/↑":      {"k", "up"},
		"^space":   {"ctrl+space"},
		"0-9":      {"0-9"},
	} {
		require.Equal(t, want, splitHelpKeys(display), "splitHelpKeys(%q)", display)
	}
}

func TestDocsDrift_Keys_DocRowKeys(t *testing.T) {
	for cell, want := range map[string][]string{
		"`ctrl+x`":                 {"ctrl+x"},
		"`h` / `<left>`":           {"h", "left"},
		"`j` / `k` (or `↓` / `↑`)": {"j", "k", "down", "up"},
		"`d` `d`":                  {"d", "d"},
		"`0`-`9`":                  {"0-9"},
		"`Enter`":                  {"enter"},
		"`q` / `ctrl+c` / `esc`":   {"q", "ctrl+c", "esc"},
		"Click `[+]` / `[-]`":      nil,
		"ctrl+x":                   nil,
		"`unterminated":            nil,
	} {
		require.Equal(t, want, docRowKeys(cell), "docRowKeys(%q)", cell)
	}
}

// keyFixtureSrc exercises every key.Matches target form, the string and
// tea.KeyX key compares that fail, and the forms the extractor must skip.
const keyFixtureSrc = `package fixture

var localBinding = key.NewBinding(key.WithKeys("l1", "ctrl+@"))

func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	if keyMsg, ok := msg.(tea.KeyMsg); ok { // type assertion: not a key
		if keyMsg.String() == "s1" || "s2" != keyMsg.String() {
		}
		_ = keyMsg
	}
	switch msg := msg.(type) {
	case tea.KeyMsg: // type switch: not a key
		switch msg.String() {
		case "c1", " ":
		}
		switch msg.Type {
		case tea.KeyEsc:
		}
		if msg.Type == tea.KeyCtrlCloseBracket || msg.Type != tea.KeyCtrlAt {
		}
		inline := key.NewBinding(key.WithKeys("i1"))
		switch {
		case key.Matches(msg, keys.Common.Help), key.Matches(msg, localBinding, inline):
		case key.Matches(msg, key.NewBinding(key.WithKeys("n1"))):
		}
	}
	_ = tea.KeyMsg{Type: tea.KeyF1} // composite literal: not a compare
	switch opt.Value { // not a key switch
	case "create":
	}
	if other.String() == "x1" { // not a key message identifier
	}
	return m, nil
}
`

func TestDocsDrift_Keys_ExtractHandlerKeys(t *testing.T) {
	resetKeyBindings(t)
	found, problems := extractHandlerKeys("fixture.go", []byte(keyFixtureSrc))
	const hint = " key compare: match a key.Binding (keys.Group.Field) with key.Matches instead"
	require.Equal(t, []string{
		`fixture.go:7: "s1"` + hint,
		`fixture.go:7: "s2"` + hint,
		`fixture.go:14: "c1"` + hint,
		`fixture.go:14: " "` + hint,
		"fixture.go:17: tea.KeyEsc" + hint,
		"fixture.go:19: tea.KeyCtrlCloseBracket" + hint,
		"fixture.go:19: tea.KeyCtrlAt" + hint,
	}, problems)
	require.Equal(t, []string{"?", "ctrl+space", "i1", "l1", "n1"}, slices.Sorted(maps.Keys(found)))
	require.Equal(t, keySite{File: "fixture.go", Line: 23}, found["?"])
}

// The real handlers match key.Bindings only: no string or tea.KeyX compare is
// left, and the chat panel's ctrl+] comes from its binding.
func TestDocsDrift_Keys_RealHandlersMatchBindings(t *testing.T) {
	resetKeyBindings(t)
	for _, e := range keyDocsEntries {
		for _, file := range e.Files {
			src, err := os.ReadFile(keyDocsRepoRoot + file)
			require.NoError(t, err)
			found, problems := extractHandlerKeys(file, src)
			require.Empty(t, problems, file)
			if file == "internal/ui/shared/chatpanel/model.go" {
				require.Contains(t, found, "ctrl+]")
			}
		}
	}
}

// kanban.go only type-asserts tea.KeyMsg: no key and no compare failure.
func TestDocsDrift_Keys_KanbanTypeAssertionIgnored(t *testing.T) {
	const file = "internal/mode/kanban/kanban.go"
	src, err := os.ReadFile(keyDocsRepoRoot + file)
	require.NoError(t, err)
	require.Contains(t, string(src), "msg.(tea.KeyMsg)")
	found, problems := extractHandlerKeys(file, src)
	require.Empty(t, problems)
	require.Empty(t, found)
}

func TestDocsDrift_Keys_UnresolvedMatchesTarget(t *testing.T) {
	src := "package f\nfunc h(msg tea.KeyMsg) {\n" +
		"\t_ = key.Matches(msg, m.keys.Up)\n" +
		"\t_ = key.Matches(msg, keys.Nope.Up)\n" +
		"\t_ = key.Matches(msg, keys.Common.Nope)\n" +
		"\t_ = key.Matches(msg, unknown)\n" +
		"\t_ = key.Matches(msg, key.NewBinding(key.WithHelp(\"x\", \"y\")))\n" +
		"\t_ = key.Matches(msg, key.NewBinding(key.WithKeys(name)))\n}\n"
	_, problems := extractHandlerKeys("f.go", []byte(src))
	require.Equal(t, []string{
		"f.go:3: key.Matches target: cannot resolve m.keys.Up: use keys.Group.Field or a key.NewBinding(key.WithKeys(...)) in the same file",
		"f.go:4: key.Matches target: keys.Nope is not a binding group in keyGroups",
		"f.go:5: key.Matches target: keys.Common has no field Nope",
		"f.go:6: key.Matches target: cannot resolve unknown: use keys.Group.Field or a key.NewBinding(key.WithKeys(...)) in the same file",
		"f.go:7: key.Matches target: key.NewBinding has no key.WithKeys strings",
		"f.go:8: key.Matches target: key.WithKeys argument name is not a string literal",
	}, problems)
}

func TestDocsDrift_Keys_ParseError(t *testing.T) {
	_, problems := extractHandlerKeys("bad.go", []byte("package"))
	require.Len(t, problems, 1)
	require.True(t, strings.HasPrefix(problems[0], "bad.go: parse: "), problems[0])
}

func TestDocsDrift_Keys_HelpKeys(t *testing.T) {
	found := helpKeys(HelpColumns{
		{{Title: "One", Bindings: []key.Binding{
			key.NewBinding(key.WithKeys("h", "left", "l"), key.WithHelp("h/l", "move")),
			key.NewBinding(key.WithKeys("ctrl+j", "ctrl+n"), key.WithHelp("ctrl+j/n", "next")),
		}}},
		{{Title: "Two", Bindings: []key.Binding{
			key.NewBinding(key.WithKeys("esc"), key.WithHelp("Esc", "close")),
			key.NewBinding(key.WithKeys("h"), key.WithHelp("h", "again")),
		}}},
	})
	// Help keys, not binding keys: left is not shown, so it is not a help key.
	require.Equal(t, []string{"ctrl+j", "ctrl+n", "esc", "h", "l"}, slices.Sorted(maps.Keys(found)))
	require.Equal(t, `help section "One"`, found["h"].String())
	require.Equal(t, `help section "Two"`, found["esc"].String())
}

// keyFixtureIndexPage is a minimal usage/index.md with CRLF line endings: the
// global-keys table and the AI Chat Panel section.
const keyFixtureIndexPage = "# Usage\r\n\r\n" +
	"## Common Keybindings\r\n\r\n| Key | Action |\r\n|---|---|\r\n| `?` | Toggle help |\r\n| `q` | Quit |\r\n\r\n" +
	"## AI Chat Panel\r\n\r\n| Key | Action |\r\n|---|---|\r\n| `ctrl+]` | Next tab |\r\n\r\n" +
	"## Editing Issues\r\n"

// keyFixtureDashPage is a minimal dashboard page.
const keyFixtureDashPage = "# Dashboard\n\n## Workflow Table\n\n### Workflow Table Keys\n\n" +
	"| Key | Action |\n|---|---|\n| `s` | Start |\n\n## Coordinator Panel\n"

// keyFixtureDashHelp is a minimal dashboard help overlay showing helpKey.
func keyFixtureDashHelp(helpKey string) func() HelpColumns {
	return func() HelpColumns {
		return HelpColumns{{{Title: "Workflow Actions", Bindings: []key.Binding{
			key.NewBinding(key.WithKeys("s", "?"), key.WithHelp(helpKey, "start, help")),
		}}}}
	}
}

var (
	keyFixtureDashSection  = keyDocSection{Page: "dash.md", Heading: "### Workflow Table Keys", Parent: "## Workflow Table"}
	keyFixtureSearchSecton = keyDocSection{Page: "search.md", Heading: "## Keybindings"}
	keyFixtureTreeSection  = keyDocSection{Page: "tree.md", Heading: "## Keybindings"}
)

// keyFixture returns fixture entries, sources and pages that pass.
func keyFixture() ([]keyDocsEntry, map[string]string, map[string]string) {
	entries := []keyDocsEntry{
		{Name: "dashboard", Files: []string{"dash.go"}, Sections: []keyDocSection{keyFixtureDashSection}, Global: true},
		{Name: "search", Files: []string{"search.go"}, Sections: []keyDocSection{keyFixtureSearchSecton, keyFixtureTreeSection}, Global: true},
		{Name: "chat panel", Files: []string{"chat.go"}, Sections: []keyDocSection{chatPanelSection}},
		{Name: "help: Dashboard Help", Help: keyFixtureDashHelp("s/?"), Sections: []keyDocSection{keyFixtureDashSection}, Global: true},
	}
	files := map[string]string{
		"dash.go":   "package d\n\nvar b = key.NewBinding(key.WithKeys(\"s\", \"?\", \"q\"))\n\nfunc h(msg tea.KeyMsg) {\n\t_ = key.Matches(msg, b)\n}\n",
		"search.go": "package s\n\nvar b = key.NewBinding(key.WithKeys(\"/\", \"u\", \"?\"))\n\nfunc h(msg tea.KeyMsg) {\n\t_ = key.Matches(msg, b)\n}\n",
		"chat.go":   "package c\n\nfunc h(msg tea.KeyMsg) {\n\t_ = key.Matches(msg, key.NewBinding(key.WithKeys(\"ctrl+]\")))\n}\n",
	}
	pages := map[string]string{
		keyDocsGlobalPage: keyFixtureIndexPage,
		"dash.md":         keyFixtureDashPage,
		"search.md":       "# Search\n\n## Keybindings\n\n| Key | Action |\n|---|---|\n| `/` | Focus search |\n",
		"tree.md":         "# Tree\n\n## Keybindings\n\n| Key | Action |\n|---|---|\n| `u` | Previous root |\n",
	}
	return entries, files, pages
}

func TestDocsDrift_Keys_Pass(t *testing.T) {
	entries, files, pages := keyFixture()
	require.Empty(t, checkKeyDocs(entries, files, pages))

	// LF pages pass too.
	pages[keyDocsGlobalPage] = strings.ReplaceAll(keyFixtureIndexPage, "\r\n", "\n")
	require.Empty(t, checkKeyDocs(entries, files, pages))
}

// Negative proof: a fake key zz in a dashboard handler binding fails with the
// page, the sections and the row format.
func TestDocsDrift_Keys_MissingDashboardKey(t *testing.T) {
	entries, files, pages := keyFixture()
	files["dash.go"] = strings.Replace(files["dash.go"], `WithKeys("s",`, `WithKeys("zz", "s",`, 1)
	require.Equal(t, []string{
		`dash.md:5: missing key "zz" (dashboard, dash.go:6): add a row | ` + "`zz`" + ` | Action | to one of: dash.md "### Workflow Table Keys", docs/usage/index.md "## Common Keybindings"`,
	}, checkKeyDocs(entries, files, pages))
}

// Negative proof: a second key.NewBinding(key.WithKeys("zz")) matched through
// key.Matches in a dashboard handler fails at its own match.
func TestDocsDrift_Keys_MissingDashboardBinding(t *testing.T) {
	entries, files, pages := keyFixture()
	files["dash.go"] += "\nvar fake = key.NewBinding(key.WithKeys(\"zz\"))\n\nfunc g(msg tea.KeyMsg) bool {\n\treturn key.Matches(msg, fake)\n}\n"
	require.Equal(t, []string{
		`dash.md:5: missing key "zz" (dashboard, dash.go:12): add a row | ` + "`zz`" + ` | Action | to one of: dash.md "### Workflow Table Keys", docs/usage/index.md "## Common Keybindings"`,
	}, checkKeyDocs(entries, files, pages))
}

// Negative proof (help groups): a fake help key in the dashboard overlay fails
// against the dashboard page.
func TestDocsDrift_Keys_MissingDashboardHelpKey(t *testing.T) {
	entries, files, pages := keyFixture()
	entries[3].Help = keyFixtureDashHelp("s/?/zz")
	require.Equal(t, []string{
		`dash.md:5: missing key "zz" (help: Dashboard Help, help section "Workflow Actions"): add a row | ` + "`zz`" + ` | Action | to one of: dash.md "### Workflow Table Keys", docs/usage/index.md "## Common Keybindings"`,
	}, checkKeyDocs(entries, files, pages))
}

// The user actions row of an overlay with UserActions must be documented.
func TestDocsDrift_Keys_UserActions(t *testing.T) {
	entries, files, pages := keyFixture()
	entries[3].UserActions = true
	require.Equal(t, []string{
		`dash.md:5: missing key "0-9" (help: Dashboard Help, help overlay user actions): add a row | ` + "`0-9`" + ` | Action | to one of: dash.md "### Workflow Table Keys", docs/usage/index.md "## Common Keybindings"`,
	}, checkKeyDocs(entries, files, pages))

	pages["dash.md"] = strings.Replace(keyFixtureDashPage, "| `s` | Start |", "| `s` | Start |\n| `0`-`9` | User action |", 1)
	require.Empty(t, checkKeyDocs(entries, files, pages))
}

// Negative proof: a fake chat-panel key fails against the AI Chat Panel
// section only (no global table, no mode page).
func TestDocsDrift_Keys_MissingChatPanelKey(t *testing.T) {
	entries, files, pages := keyFixture()
	files["chat.go"] = strings.Replace(files["chat.go"], `WithKeys("ctrl+]")`, `WithKeys("ctrl+]", "ctrl+t")`, 1)
	require.Equal(t, []string{
		`docs/usage/index.md:10: missing key "ctrl+t" (chat panel, chat.go:4): add a row | ` + "`ctrl+t`" + ` | Action | to one of: docs/usage/index.md "## AI Chat Panel"`,
	}, checkKeyDocs(entries, files, pages))

	// A chat-panel key in the global table does not count for the chat panel.
	pages[keyDocsGlobalPage] = strings.Replace(keyFixtureIndexPage, "| `q` | Quit |", "| `q` | Quit |\r\n| `ctrl+t` | x |", 1)
	problems := checkKeyDocs(entries, files, pages)
	require.Contains(t, problems,
		`docs/usage/index.md:11: missing key "ctrl+t" (chat panel, chat.go:4): add a row | `+"`ctrl+t`"+` | Action | to one of: docs/usage/index.md "## AI Chat Panel"`)
}

// The global table alone documents ? for every entry with Global set;
// removing its row fails each of them.
func TestDocsDrift_Keys_GlobalTable(t *testing.T) {
	entries, files, pages := keyFixture()
	for _, page := range []string{"dash.md", "search.md", "tree.md"} {
		require.NotContains(t, pages[page], "`?`")
	}
	require.Empty(t, checkKeyDocs(entries, files, pages))

	pages[keyDocsGlobalPage] = strings.Replace(keyFixtureIndexPage, "| `?` | Toggle help |\r\n", "", 1)
	require.Equal(t, []string{
		`dash.md:5: missing key "?" (dashboard, dash.go:6): add a row | ` + "`?`" + ` | Action | to one of: dash.md "### Workflow Table Keys", docs/usage/index.md "## Common Keybindings"`,
		`search.md:3: missing key "?" (search, search.go:6): add a row | ` + "`?`" + ` | Action | to one of: search.md "## Keybindings", tree.md "## Keybindings", docs/usage/index.md "## Common Keybindings"`,
		`dash.md:5: missing key "?" (help: Dashboard Help, help section "Workflow Actions"): add a row | ` + "`?`" + ` | Action | to one of: dash.md "### Workflow Table Keys", docs/usage/index.md "## Common Keybindings"`,
	}, checkKeyDocs(entries, files, pages))
}

// Search union: u, documented only on the tree page, passes; on neither page
// it fails.
func TestDocsDrift_Keys_SearchUnion(t *testing.T) {
	entries, files, pages := keyFixture()
	require.NotContains(t, pages["search.md"], "`u`")
	require.Empty(t, checkKeyDocs(entries, files, pages))

	pages["tree.md"] = strings.Replace(pages["tree.md"], "| `u` | Previous root |", "| `/` | List mode |", 1)
	require.Equal(t, []string{
		`search.md:3: missing key "u" (search, search.go:6): add a row | ` + "`u`" + ` | Action | to one of: search.md "## Keybindings", tree.md "## Keybindings", docs/usage/index.md "## Common Keybindings"`,
	}, checkKeyDocs(entries, files, pages))
}

func TestDocsDrift_Keys_ExtraKey(t *testing.T) {
	entries, files, pages := keyFixture()
	pages["dash.md"] = strings.Replace(keyFixtureDashPage, "| `s` | Start |", "| `s` / `zz` | Start |", 1)
	require.Equal(t, []string{
		`dash.md:9: extra key "zz" in "### Workflow Table Keys": no source of dashboard, help: Dashboard Help handles it; remove it from the row, or add an Extra exclusion with the component that handles it`,
	}, checkKeyDocs(entries, files, pages))

	// An Extra exclusion accepts it.
	sec := keyFixtureDashSection
	sec.Extra = map[string]string{"zz": "handled by a component"}
	entries[0].Sections = []keyDocSection{sec}
	entries[3].Sections = []keyDocSection{sec}
	require.Empty(t, checkKeyDocs(entries, files, pages))
}

func TestDocsDrift_Keys_StaleExtraExclusion(t *testing.T) {
	entries, files, pages := keyFixture()
	sec := keyFixtureDashSection
	sec.Extra = map[string]string{"s": "now handled", "yy": "no longer listed"}
	entries[0].Sections = []keyDocSection{sec}
	entries[3].Sections = []keyDocSection{sec}
	require.Equal(t, []string{
		`stale exclusion "s" in the Extra list of dash.md "### Workflow Table Keys": the section no longer lists it or a source now handles it; delete this exclusion`,
		`stale exclusion "yy" in the Extra list of dash.md "### Workflow Table Keys": the section no longer lists it or a source now handles it; delete this exclusion`,
	}, checkKeyDocs(entries, files, pages))
}

func TestDocsDrift_Keys_MissingExclusion(t *testing.T) {
	entries, files, pages := keyFixture()
	files["dash.go"] = strings.Replace(files["dash.go"], `WithKeys("s",`, `WithKeys("zz", "s",`, 1)
	entries[0].Missing = map[string]string{"zz": "internal"}
	require.Empty(t, checkKeyDocs(entries, files, pages))
}

// Stale exclusion: a temporary exclusion for a key no handler uses fails.
func TestDocsDrift_Keys_StaleMissingExclusion(t *testing.T) {
	entries, files, pages := keyFixture()
	entries[0].Missing = map[string]string{"gone": "was removed"}
	require.Equal(t, []string{
		`stale exclusion "gone" in the Missing list of entry "dashboard": its source no longer has this key; delete this exclusion`,
	}, checkKeyDocs(entries, files, pages))
}

// AM6: a missing or empty ## AI Chat Panel section fails with a clear message.
func TestDocsDrift_Keys_ChatPanelSectionMissingOrEmpty(t *testing.T) {
	entries, files, pages := keyFixture()
	pages[keyDocsGlobalPage] = strings.Replace(keyFixtureIndexPage, "## AI Chat Panel", "## AI Chat", 1)
	require.Equal(t, []string{
		`docs/usage/index.md: section missing: no "## AI Chat Panel" heading`,
	}, checkKeyDocs(entries, files, pages))

	pages[keyDocsGlobalPage] = strings.Replace(keyFixtureIndexPage, "| `ctrl+]` | Next tab |\r\n", "", 1)
	require.Equal(t, []string{
		`docs/usage/index.md:10: section empty: "## AI Chat Panel" has no table rows`,
	}, checkKeyDocs(entries, files, pages))
}

// A section whose rows document no key (only mouse rows) fails as such, not
// as one missing key per source key.
func TestDocsDrift_Keys_SectionWithoutKeyRows(t *testing.T) {
	entries, files, pages := keyFixture()
	pages["dash.md"] = strings.Replace(keyFixtureDashPage, "| `s` | Start |", "| Click `[+]` | Maximize |\n| Start | s |", 1)
	require.Equal(t, []string{
		"dash.md:5: section has no key rows: \"### Workflow Table Keys\" has table rows but none starts with a backticked key; expected | `key` | Action |",
	}, checkKeyDocs(entries, files, pages))
}

func TestDocsDrift_Keys_SectionOutsideParent(t *testing.T) {
	entries, files, pages := keyFixture()
	pages["dash.md"] = "# Dashboard\n\n## Workflow Table\n\nText.\n\n## Coordinator Panel\n\n### Workflow Table Keys\n\n" +
		"| Key | Action |\n|---|---|\n| `s` | Start |\n"
	require.Equal(t, []string{
		`dash.md:9: "### Workflow Table Keys" must be under "## Workflow Table" (line 3)`,
	}, checkKeyDocs(entries, files, pages))

	pages["dash.md"] = strings.Replace(keyFixtureDashPage, "## Workflow Table\n", "## Workflows\n", 1)
	require.Equal(t, []string{
		`dash.md: parent of "### Workflow Table Keys": dash.md: section missing: no "## Workflow Table" heading`,
	}, checkKeyDocs(entries, files, pages))
}

func TestDocsDrift_Keys_ExtractorProblemsReported(t *testing.T) {
	entries, files, pages := keyFixture()
	files["chat.go"] = "package c\n\nfunc h(msg tea.KeyMsg) {\n\tif msg.Type == tea.KeyCtrlCloseBracket {\n\t}\n}\n"
	require.Equal(t, []string{
		"chat.go:4: tea.KeyCtrlCloseBracket key compare: match a key.Binding (keys.Group.Field) with key.Matches instead",
		`docs/usage/index.md:14: extra key "ctrl+]" in "## AI Chat Panel": no source of chat panel handles it; remove it from the row, or add an Extra exclusion with the component that handles it`,
	}, checkKeyDocs(entries, files, pages))
}

// The entries must cover each scanned handler file and every help overlay,
// and an overlay with user actions must say so.
func TestDocsDrift_Keys_EntriesCoverSources(t *testing.T) {
	var files []string
	helps := map[string]bool{}
	for _, e := range keyDocsEntries {
		files = append(files, e.Files...)
		if e.Help != nil {
			helps[e.Name] = e.UserActions
		}
	}
	for _, f := range []string{
		"internal/mode/kanban/handlers.go", "internal/mode/kanban/kanban.go", "internal/mode/search/search.go",
		"internal/mode/dashboard/model.go", "internal/mode/dashboard/epic_tree.go",
		"internal/mode/dashboard/coordinator_panel.go", "internal/mode/dashboard/filter.go",
		"internal/ui/shared/chatpanel/model.go",
	} {
		require.Contains(t, files, f)
	}
	require.Equal(t, map[string]bool{
		"help: KanbanHelp":    true,
		"help: SearchHelp":    true,
		"help: TreeHelp":      true,
		"help: DashboardHelp": false,
	}, helps)
}
