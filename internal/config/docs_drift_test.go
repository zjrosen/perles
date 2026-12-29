package config

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/testutil"
)

// The config drift test checks docs/configuration/index.md against the
// mapstructure tags of Config, walked by reflection. The page documents every
// key as a row of the option tables under "## Configuration Options", whose
// first cell is the backticked dotted path (| `ui.vim_mode` | bool | ... |);
// the YAML examples further down are illustrations, not the reference, so the
// test reads only those tables. The path rules:
//
//   - A field tagged "-" or unexported is skipped. A nested struct defined in
//     this package is walked, so a field under orchestration.session_storage
//     is reported as orchestration.session_storage.<tag>. A type defined
//     outside this package (time.Duration, time.Time) is a leaf and is not
//     walked; so is a slice of scalars (community_workflows) and a pointer to
//     a scalar (*bool).
//   - A plain path must be the first cell of a row in one of the option
//     tables (docsOptionSections).
//   - A map field (flags, ui.actions.issue_action, theme.colors, claude*.env,
//     sound.events) is one key; its value type is not walked. Its row is the
//     path itself or a path below it (`theme.colors.*`,
//     `flags.session-persistence`). Flag names are checked against
//     internal/flags in that package's drift test.
//   - The client.Settings field (the AI provider blocks) stands for the config
//     keys the providers registered, client.ConfigKeys.
//   - A slice of structs defined in this package (views, columns,
//     orchestration.workflows) is reported as parent[].leaf, e.g.
//     views[].columns[].query. The slice's own path must have a row like any
//     other key (a nested slice, in its parent's section), and each element
//     path must have a row in the section docsSliceSections maps the slice to.
//     An unmapped slice fails, so a new slice forces a mapping decision.
//   - Every row of an option table must name a key, so a removed or renamed
//     field fails until its row is updated too.

const (
	// docsConfigPage is the configuration reference page, as named in failure messages.
	docsConfigPage = "docs/configuration/index.md"
	// docsConfigOptionsHeading is the heading above the option tables.
	docsConfigOptionsHeading = "## Configuration Options"
	// docsConfigRowFormat is the row format of the option tables.
	docsConfigRowFormat = "| `%s` | Type | Default | Description |"
)

// docsOptionSections are the option table sections under "## Configuration
// Options". Each must exist and have rows.
var docsOptionSections = []string{
	"### General",
	"### UI",
	"### Views",
	"### Theme",
	"### Orchestration",
	"### AI Provider Settings",
	"### Tracing",
	"### Feature Flags",
	"### Sound",
}

// docsSliceSections maps each slice-of-struct path to the option section that
// documents its element rows (path[].field).
var docsSliceSections = map[string]string{
	"views":                   "### Views",
	"views[].columns":         "### Views",
	"orchestration.workflows": "### Orchestration",
}

// docsConfigExclusions lists config key paths that are deliberately not rows
// of the option tables, with the reason as the value. An entry that is not a
// key path fails the test.
var docsConfigExclusions = map[string]string{}

// configKeyKind is how a config key is matched against the option tables.
type configKeyKind int

const (
	configKeyLeaf  configKeyKind = iota // matched by its exact path
	configKeyMap                        // matched by its path or a path below it
	configKeySlice                      // a slice of structs: its path, plus element rows
)

// configKey is one config key path found by walkConfigKeys.
type configKey struct {
	Path  string
	Kind  configKeyKind
	Slice string // the enclosing slice-of-struct path, "" outside any slice
}

// walkConfigKeys walks the mapstructure tags of t, a struct type, into config
// key paths following the rules above. It returns the keys sorted by path and
// one problem per exported field that has no mapstructure tag.
func walkConfigKeys(t reflect.Type) ([]configKey, []string) {
	var keys []configKey
	var problems []string
	walkConfigStruct(t, "", "", &keys, &problems)
	slices.SortFunc(keys, func(a, b configKey) int { return strings.Compare(a.Path, b.Path) })
	return keys, problems
}

func walkConfigStruct(t reflect.Type, prefix, slice string, keys *[]configKey, problems *[]string) {
	pkg := reflect.TypeFor[Config]().PkgPath()
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		if field.Type == reflect.TypeFor[client.Settings]() {
			for _, k := range client.ConfigKeys() {
				kind := configKeyLeaf
				if k.Map {
					kind = configKeyMap
				}
				*keys = append(*keys, configKey{Path: prefix + "." + k.Path, Kind: kind, Slice: slice})
			}
			continue
		}
		name, opts, _ := strings.Cut(field.Tag.Get("mapstructure"), ",")
		if name == "-" {
			continue
		}
		if opts != "" {
			*problems = append(*problems, fmt.Sprintf(
				"%s.%s has mapstructure options %q: squash/remain tags are not supported by the drift walk; extend walkConfigKeys",
				t.Name(), field.Name, opts))
			continue
		}
		if name == "" {
			*problems = append(*problems, fmt.Sprintf(
				"%s.%s has no mapstructure tag: tag it, or tag it \"-\" if it is not a config key", t.Name(), field.Name))
			continue
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		ft := field.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch {
		case ft.Kind() == reflect.Map:
			*keys = append(*keys, configKey{Path: path, Kind: configKeyMap, Slice: slice})
		case ft.Kind() == reflect.Slice && isConfigStruct(ft.Elem(), pkg):
			*keys = append(*keys, configKey{Path: path, Kind: configKeySlice, Slice: slice})
			elem := ft.Elem()
			if elem.Kind() == reflect.Pointer {
				elem = elem.Elem()
			}
			walkConfigStruct(elem, path+"[]", path, keys, problems)
		case isConfigStruct(ft, pkg):
			walkConfigStruct(ft, path, slice, keys, problems)
		default:
			*keys = append(*keys, configKey{Path: path, Kind: configKeyLeaf, Slice: slice})
		}
	}
}

// isConfigStruct reports whether t (or what it points to) is a struct type
// defined in package pkg. Struct types from other packages are leaves.
func isConfigStruct(t reflect.Type, pkg string) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct && t.PkgPath() == pkg
}

// checkConfigKeys compares keys with the option tables of the configuration
// page and returns one message per problem: a missing or empty section, a key
// with no row, a row that names no key, an unmapped slice, or a stale
// exclusion or mapping, or a mapping to a section not in sections.
func checkConfigKeys(content string, keys []configKey, sections []string, sliceSections, exclusions map[string]string) []string {
	var problems []string
	byPath := make(map[string]configKey, len(keys))
	for _, key := range keys {
		byPath[key.Path] = key
	}
	for _, path := range slices.Sorted(maps.Keys(exclusions)) {
		if _, ok := byPath[path]; !ok {
			problems = append(problems, fmt.Sprintf(
				"stale exclusion %q in docsConfigExclusions: not a config key path; delete this exclusion", path))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(sliceSections)) {
		if key, ok := byPath[path]; !ok || key.Kind != configKeySlice {
			problems = append(problems, fmt.Sprintf(
				"stale mapping %q in docsSliceSections: not a slice-of-struct config field; delete this mapping", path))
		}
		if section := sliceSections[path]; !slices.Contains(sections, section) {
			problems = append(problems, fmt.Sprintf(
				"mapping %q in docsSliceSections names section %q, which is not in docsOptionSections; add the section to docsOptionSections or fix the mapping",
				path, section))
		}
	}

	options, err := testutil.CutDocSection(docsConfigPage, content, docsConfigOptionsHeading)
	if err != nil {
		return append(problems, err.Error())
	}
	sectionLines := make(map[string]int)
	rows := make(map[string][]string) // backticked first cell → the sections it is a row of
	for _, heading := range sections {
		section, err := testutil.CutDocSection(docsConfigPage, content, heading)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		tableRows, err := section.TableRows()
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		sectionLines[heading] = section.Line
		for _, row := range tableRows {
			cell, ok := testutil.BacktickedCell(row.Cells[0])
			if !ok {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: row in %q does not start with a backticked option; expected "+docsConfigRowFormat,
					docsConfigPage, row.Line, heading, "path"))
				continue
			}
			rows[cell] = append(rows[cell], heading)
			if !namesConfigKey(cell, byPath) {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: extra row %q in %q: not a config key (mapstructure tags in internal/config); remove the row or add the field",
					docsConfigPage, row.Line, cell, heading))
			}
		}
	}

	for _, key := range keys {
		if key.Kind == configKeySlice {
			if _, ok := sliceSections[key.Path]; !ok {
				problems = append(problems, fmt.Sprintf(
					"%s: slice-of-struct config field %q has no section mapping: add a section mapping to docsSliceSections for the section that documents its %s[].<field> rows",
					docsConfigPage, key.Path, key.Path))
			}
		}
		if _, excluded := exclusions[key.Path]; excluded {
			continue
		}
		want := ""
		if key.Slice != "" {
			want = sliceSections[key.Slice]
			if _, ok := sectionLines[want]; !ok {
				// Already reported: an unmapped slice, a mapping to a section not in
				// sections, or a mapped section that is missing or empty.
				continue
			}
		}
		if documented(key, rows, want) {
			continue
		}
		if want == "" {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: missing config key %q: add a row "+docsConfigRowFormat+" to the matching table under %q",
				docsConfigPage, options.Line, key.Path, key.Path, docsConfigOptionsHeading))
			continue
		}
		problems = append(problems, fmt.Sprintf(
			"%s:%d: missing config key %q: add a row "+docsConfigRowFormat+" to the %q table",
			docsConfigPage, sectionLines[want], key.Path, key.Path, want))
	}
	return problems
}

// documented reports whether key has a row, in section want when it is set.
func documented(key configKey, rows map[string][]string, want string) bool {
	for cell, found := range rows {
		if cell != key.Path && (key.Kind != configKeyMap || !strings.HasPrefix(cell, key.Path+".")) {
			continue
		}
		for _, section := range found {
			if want == "" || section == want {
				return true
			}
		}
	}
	return false
}

// namesConfigKey reports whether a row's backticked cell names a config key:
// a path, or a path below a map key.
func namesConfigKey(cell string, byPath map[string]configKey) bool {
	if _, ok := byPath[cell]; ok {
		return true
	}
	for path, key := range byPath {
		if key.Kind == configKeyMap && strings.HasPrefix(cell, path+".") {
			return true
		}
	}
	return false
}

func TestDocsDrift_ConfigKeys(t *testing.T) {
	data, err := os.ReadFile("../../" + docsConfigPage)
	require.NoError(t, err)

	keys, problems := walkConfigKeys(reflect.TypeFor[Config]())
	problems = append(problems, checkConfigKeys(string(data), keys, docsOptionSections, docsSliceSections, docsConfigExclusions)...)
	for _, problem := range problems {
		t.Error(problem)
	}
}

// Fake config types for the unit tests below.

type fakeDriftStorage struct {
	BaseDir string `mapstructure:"base_dir"`
}

type fakeDriftItem struct {
	Name    string `mapstructure:"name"`
	Enabled *bool  `mapstructure:"enabled"`
}

type fakeDriftConfig struct {
	Backend  string            `mapstructure:"backend"`
	Storage  fakeDriftStorage  `mapstructure:"storage"`
	Timeout  time.Duration     `mapstructure:"timeout"`
	Since    time.Time         `mapstructure:"since"`
	Tags     []string          `mapstructure:"tags"`
	Items    []fakeDriftItem   `mapstructure:"items"`
	Env      map[string]string `mapstructure:"env"`
	Resolved string            `mapstructure:"-"`
	internal string
}

const docsDriftConfigPage = "# Configuration\r\n\r\n## Configuration Options\r\n\r\n### General\r\n\r\n" +
	"| Option | Type | Default | Description |\r\n|---|---|---|---|\r\n" +
	"| `backend` | string | `\"beads\"` | Backend |\r\n" +
	"| `storage.base_dir` | string | `\"\"` | Base dir |\r\n" +
	"| `timeout` | duration | `\"30s\"` | Timeout |\r\n" +
	"| `since` | time | `\"\"` | Since |\r\n" +
	"| `tags` | list | `[]` | Tags |\r\n" +
	"| `env.*` | map | `{}` | Env |\r\n\r\n" +
	"### Items\r\n\r\n" +
	"| Option | Type | Default | Description |\r\n|---|---|---|---|\r\n" +
	"| `items` | list | `[]` | Items |\r\n" +
	"| `items[].name` | string | required | Name |\r\n" +
	"| `items[].enabled` | bool | `true` | Enabled |\r\n"

var (
	docsDriftSections      = []string{"### General", "### Items"}
	docsDriftSliceSections = map[string]string{"items": "### Items"}
)

func fakeDriftKeys(t *testing.T) []configKey {
	t.Helper()
	keys, problems := walkConfigKeys(reflect.TypeFor[fakeDriftConfig]())
	require.Empty(t, problems)
	return keys
}

func TestDocsDrift_ConfigKeys_Walk(t *testing.T) {
	require.Equal(t, []configKey{
		{Path: "backend", Kind: configKeyLeaf},
		{Path: "env", Kind: configKeyMap},
		{Path: "items", Kind: configKeySlice},
		{Path: "items[].enabled", Kind: configKeyLeaf, Slice: "items"},
		{Path: "items[].name", Kind: configKeyLeaf, Slice: "items"},
		{Path: "since", Kind: configKeyLeaf},
		{Path: "storage.base_dir", Kind: configKeyLeaf},
		{Path: "tags", Kind: configKeyLeaf},
		{Path: "timeout", Kind: configKeyLeaf},
	}, fakeDriftKeys(t))
}

func TestDocsDrift_ConfigKeys_WalkConfig(t *testing.T) {
	keys, problems := walkConfigKeys(reflect.TypeFor[Config]())
	require.Empty(t, problems)
	paths := make(map[string]configKey)
	for _, key := range keys {
		paths[key.Path] = key
	}
	require.Equal(t, configKey{Path: "orchestration.session_storage.base_dir", Kind: configKeyLeaf},
		paths["orchestration.session_storage.base_dir"])
	require.Equal(t, configKey{Path: "views[].columns[].query", Kind: configKeyLeaf, Slice: "views[].columns"},
		paths["views[].columns[].query"])
	require.Equal(t, configKey{Path: "views[].columns", Kind: configKeySlice, Slice: "views"},
		paths["views[].columns"])
	require.Equal(t, configKey{Path: "orchestration.claude_observer.env", Kind: configKeyMap},
		paths["orchestration.claude_observer.env"])
	require.Equal(t, configKey{Path: "orchestration.turn_idle_timeout", Kind: configKeyLeaf},
		paths["orchestration.turn_idle_timeout"])
	require.NotContains(t, paths, "resolved_beads_dir")
	require.NotContains(t, paths, "ResolvedBeadsDir")
}

func TestDocsDrift_ConfigKeys_WalkUntaggedField(t *testing.T) {
	type untagged struct {
		Name string
	}
	_, problems := walkConfigKeys(reflect.TypeFor[untagged]())
	require.Equal(t, []string{`untagged.Name has no mapstructure tag: tag it, or tag it "-" if it is not a config key`}, problems)

	type squashed struct {
		Storage fakeDriftStorage `mapstructure:",squash"`
	}
	_, problems = walkConfigKeys(reflect.TypeFor[squashed]())
	require.Equal(t, []string{`squashed.Storage has mapstructure options "squash": squash/remain tags are not supported by the drift walk; extend walkConfigKeys`}, problems)
}

func TestDocsDrift_ConfigKeys_Pass(t *testing.T) {
	require.Empty(t, checkConfigKeys(docsDriftConfigPage, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))
}

func TestDocsDrift_ConfigKeys_MissingNestedKey(t *testing.T) {
	keys := append(fakeDriftKeys(t), configKey{Path: "storage.fake_field", Kind: configKeyLeaf})
	require.Equal(t, []string{
		"docs/configuration/index.md:3: missing config key \"storage.fake_field\": add a row | `storage.fake_field` | Type | Default | Description | to the matching table under \"## Configuration Options\"",
	}, checkConfigKeys(docsDriftConfigPage, keys, docsDriftSections, docsDriftSliceSections, nil))
}

func TestDocsDrift_ConfigKeys_MissingSliceElement(t *testing.T) {
	keys := append(fakeDriftKeys(t), configKey{Path: "items[].fake_field", Kind: configKeyLeaf, Slice: "items"})
	require.Equal(t, []string{
		"docs/configuration/index.md:16: missing config key \"items[].fake_field\": add a row | `items[].fake_field` | Type | Default | Description | to the \"### Items\" table",
	}, checkConfigKeys(docsDriftConfigPage, keys, docsDriftSections, docsDriftSliceSections, nil))
}

func TestDocsDrift_ConfigKeys_SliceElementInWrongSection(t *testing.T) {
	page := strings.Replace(docsDriftConfigPage, "| `items[].name` | string | required | Name |\r\n", "", 1)
	page = strings.Replace(page, "| `tags` |", "| `items[].name` | string | required | Name |\r\n| `tags` |", 1)
	require.Equal(t, []string{
		"docs/configuration/index.md:17: missing config key \"items[].name\": add a row | `items[].name` | Type | Default | Description | to the \"### Items\" table",
	}, checkConfigKeys(page, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))
}

func TestDocsDrift_ConfigKeys_UnmappedSlice(t *testing.T) {
	type fakeNewSlice struct {
		Rules []fakeDriftItem `mapstructure:"rules"`
	}
	keys, problems := walkConfigKeys(reflect.TypeFor[fakeNewSlice]())
	require.Empty(t, problems)
	page := "## Configuration Options\n\n### General\n\n| `rules` | list | `[]` | Rules |\n"
	require.Equal(t, []string{
		"docs/configuration/index.md: slice-of-struct config field \"rules\" has no section mapping: add a section mapping to docsSliceSections for the section that documents its rules[].<field> rows",
	}, checkConfigKeys(page, keys, []string{"### General"}, nil, nil))
}

func TestDocsDrift_ConfigKeys_ExtraRow(t *testing.T) {
	page := docsDriftConfigPage + "| `items[].gone` | string | `\"\"` | Removed |\r\n"
	require.Equal(t, []string{
		"docs/configuration/index.md:23: extra row \"items[].gone\" in \"### Items\": not a config key (mapstructure tags in internal/config); remove the row or add the field",
	}, checkConfigKeys(page, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))
}

func TestDocsDrift_ConfigKeys_RowNotBackticked(t *testing.T) {
	page := docsDriftConfigPage + "| items.other | string | `\"\"` | Plain |\r\n"
	require.Equal(t, []string{
		"docs/configuration/index.md:23: row in \"### Items\" does not start with a backticked option; expected | `path` | Type | Default | Description |",
	}, checkConfigKeys(page, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))
}

func TestDocsDrift_ConfigKeys_MapMatchesPathOrBelow(t *testing.T) {
	page := strings.Replace(docsDriftConfigPage, "`env.*`", "`env`", 1)
	require.Empty(t, checkConfigKeys(page, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))

	page = strings.Replace(docsDriftConfigPage, "| `env.*` | map | `{}` | Env |\r\n", "", 1)
	require.Equal(t, []string{
		"docs/configuration/index.md:3: missing config key \"env\": add a row | `env` | Type | Default | Description | to the matching table under \"## Configuration Options\"",
	}, checkConfigKeys(page, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))
}

func TestDocsDrift_ConfigKeys_ExclusionSkipsMissingKey(t *testing.T) {
	keys := append(fakeDriftKeys(t), configKey{Path: "hidden", Kind: configKeyLeaf})
	require.Empty(t, checkConfigKeys(docsDriftConfigPage, keys, docsDriftSections, docsDriftSliceSections,
		map[string]string{"hidden": "documented in prose"}))
}

func TestDocsDrift_ConfigKeys_StaleExclusion(t *testing.T) {
	require.Equal(t, []string{
		`stale exclusion "gone" in docsConfigExclusions: not a config key path; delete this exclusion`,
	}, checkConfigKeys(docsDriftConfigPage, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections,
		map[string]string{"gone": "was removed"}))
}

func TestDocsDrift_ConfigKeys_StaleSliceMapping(t *testing.T) {
	sliceSections := map[string]string{"items": "### Items", "backend": "### General"}
	require.Equal(t, []string{
		`stale mapping "backend" in docsSliceSections: not a slice-of-struct config field; delete this mapping`,
	}, checkConfigKeys(docsDriftConfigPage, fakeDriftKeys(t), docsDriftSections, sliceSections, nil))
}

func TestDocsDrift_ConfigKeys_MappingToUnlistedSection(t *testing.T) {
	keys := append(fakeDriftKeys(t), configKey{Path: "items[].fake_field", Kind: configKeyLeaf, Slice: "items"})
	require.Equal(t, []string{
		`mapping "items" in docsSliceSections names section "### Itemz", which is not in docsOptionSections; add the section to docsOptionSections or fix the mapping`,
	}, checkConfigKeys(docsDriftConfigPage, keys, docsDriftSections, map[string]string{"items": "### Itemz"}, nil))
}

func TestDocsDrift_ConfigKeys_SectionMissing(t *testing.T) {
	page := strings.Replace(docsDriftConfigPage, "### Items", "### Lists", 1)
	require.Equal(t, []string{
		`docs/configuration/index.md: section missing: no "### Items" heading`,
		"docs/configuration/index.md:3: missing config key \"items\": add a row | `items` | Type | Default | Description | to the matching table under \"## Configuration Options\"",
	}, checkConfigKeys(page, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))

	require.Equal(t, []string{
		`docs/configuration/index.md: section missing: no "## Configuration Options" heading`,
	}, checkConfigKeys("# Configuration\n", fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))
}

func TestDocsDrift_ConfigKeys_SectionEmpty(t *testing.T) {
	page := docsDriftConfigPage[:strings.Index(docsDriftConfigPage, "| `items` |")]
	require.Equal(t, []string{
		`docs/configuration/index.md:16: section empty: "### Items" has no table rows`,
		"docs/configuration/index.md:3: missing config key \"items\": add a row | `items` | Type | Default | Description | to the matching table under \"## Configuration Options\"",
	}, checkConfigKeys(page, fakeDriftKeys(t), docsDriftSections, docsDriftSliceSections, nil))
}
