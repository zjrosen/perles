package flags

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/testutil"
)

// The flags drift test checks that every flag name constant in flags.go (a
// string constant whose name starts with Flag) has a `flags.<name>` row in the
// Feature Flags table of docs/configuration/index.md, and that every row of
// that table names a flag. The config drift test (internal/config) covers the
// flags map key itself.

const (
	// docsFlagsPage is the configuration reference page, as named in failure messages.
	docsFlagsPage = "docs/configuration/index.md"
	// docsFlagsHeading is the section whose table lists every flag.
	docsFlagsHeading = "### Feature Flags"
)

// docsFlagExclusions lists flag names that are deliberately not rows of the
// Feature Flags table, with the reason as the value. An entry that is not a
// flag name fails the test.
var docsFlagExclusions = map[string]string{
	// Defined but never read; the cleanup chore (perles-3ij item 4) deletes it.
	FlagSessionResume: "unused flag, to be deleted",
}

// flagNames parses the Go source src and returns its Flag* string constants,
// keyed by flag name with the constant name as the value.
func flagNames(src string) (map[string]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "flags.go", src, 0)
	if err != nil {
		return nil, fmt.Errorf("parsing flags.go: %w", err)
	}
	names := make(map[string]string)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, ident := range value.Names {
				if !strings.HasPrefix(ident.Name, "Flag") || i >= len(value.Values) {
					continue
				}
				lit, ok := value.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				name, err := strconv.Unquote(lit.Value)
				if err != nil {
					return nil, fmt.Errorf("unquoting %s: %w", ident.Name, err)
				}
				names[name] = ident.Name
			}
		}
	}
	return names, nil
}

// checkFlagRows compares the Feature Flags table with names (flag name to
// constant name) and returns one message per problem: a missing or empty
// section, a flag with no row, a row that names no flag, or a stale exclusion.
func checkFlagRows(content string, names, exclusions map[string]string) []string {
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(exclusions)) {
		if _, ok := names[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"stale exclusion %q in docsFlagExclusions: not a flag name in internal/flags/flags.go; delete this exclusion", name))
		}
	}

	section, err := testutil.CutDocSection(docsFlagsPage, content, docsFlagsHeading)
	if err != nil {
		return append(problems, err.Error())
	}
	rows, err := section.TableRows()
	if err != nil {
		return append(problems, err.Error())
	}

	documented := make(map[string]bool)
	for _, row := range rows {
		cell, ok := testutil.BacktickedCell(row.Cells[0])
		name, isFlag := strings.CutPrefix(cell, "flags.")
		if !ok || !isFlag {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: row in %q does not start with a backticked flag; expected | `flags.<name>` | Type | Default | Description |",
				docsFlagsPage, row.Line, docsFlagsHeading))
			continue
		}
		documented[name] = true
		if _, ok := names[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: extra flag %q in %q: not a flag constant in internal/flags/flags.go; remove the row or add the flag",
				docsFlagsPage, row.Line, name, docsFlagsHeading))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if documented[name] {
			continue
		}
		if _, excluded := exclusions[name]; excluded {
			continue
		}
		problems = append(problems, fmt.Sprintf(
			"%s:%d: missing flag %q (%s): add a row | `flags.%s` | Type | Default | Description | to the %q table",
			docsFlagsPage, section.Line, name, names[name], name, docsFlagsHeading))
	}
	return problems
}

func TestDocsDrift_Flags(t *testing.T) {
	src, err := os.ReadFile("flags.go")
	require.NoError(t, err)
	names, err := flagNames(string(src))
	require.NoError(t, err)
	require.Equal(t, "FlagSessionPersistence", names[FlagSessionPersistence], "flagNames must find the flag constants")

	page, err := os.ReadFile("../../" + docsFlagsPage)
	require.NoError(t, err)
	for _, problem := range checkFlagRows(string(page), names, docsFlagExclusions) {
		t.Error(problem)
	}
}

const docsDriftFlagsPage = "# Configuration\r\n\r\n### Feature Flags\r\n\r\n" +
	"| Option | Type | Default | Description |\r\n|---|---|---|---|\r\n" +
	"| `flags.alpha` | bool | `false` | Alpha |\r\n\r\n### Environment Variables\r\n"

func TestDocsDrift_Flags_Names(t *testing.T) {
	src := "package flags\n\nconst (\n\tFlagAlpha = \"alpha\"\n\tFlagBeta, FlagGamma = \"beta\", \"gamma\"\n\tother = \"other\"\n)\n\nconst FlagCount = 2\n"
	names, err := flagNames(src)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"alpha": "FlagAlpha", "beta": "FlagBeta", "gamma": "FlagGamma"}, names)

	_, err = flagNames("package flags\nconst (")
	require.Error(t, err)
}

func TestDocsDrift_Flags_Pass(t *testing.T) {
	require.Empty(t, checkFlagRows(docsDriftFlagsPage, map[string]string{"alpha": "FlagAlpha"}, nil))
}

func TestDocsDrift_Flags_MissingFlag(t *testing.T) {
	names := map[string]string{"alpha": "FlagAlpha", "fake-flag": "FlagFake"}
	require.Equal(t, []string{
		"docs/configuration/index.md:3: missing flag \"fake-flag\" (FlagFake): add a row | `flags.fake-flag` | Type | Default | Description | to the \"### Feature Flags\" table",
	}, checkFlagRows(docsDriftFlagsPage, names, nil))
}

func TestDocsDrift_Flags_ExtraFlag(t *testing.T) {
	require.Equal(t, []string{
		"docs/configuration/index.md:7: extra flag \"alpha\" in \"### Feature Flags\": not a flag constant in internal/flags/flags.go; remove the row or add the flag",
	}, checkFlagRows(docsDriftFlagsPage, map[string]string{}, nil))
}

func TestDocsDrift_Flags_RowNotAFlag(t *testing.T) {
	page := strings.Replace(docsDriftFlagsPage, "`flags.alpha`", "`alpha`", 1)
	require.Equal(t, []string{
		"docs/configuration/index.md:7: row in \"### Feature Flags\" does not start with a backticked flag; expected | `flags.<name>` | Type | Default | Description |",
		"docs/configuration/index.md:3: missing flag \"alpha\" (FlagAlpha): add a row | `flags.alpha` | Type | Default | Description | to the \"### Feature Flags\" table",
	}, checkFlagRows(page, map[string]string{"alpha": "FlagAlpha"}, nil))
}

func TestDocsDrift_Flags_ExclusionSkipsMissingFlag(t *testing.T) {
	names := map[string]string{"alpha": "FlagAlpha", "hidden": "FlagHidden"}
	require.Empty(t, checkFlagRows(docsDriftFlagsPage, names, map[string]string{"hidden": "unused"}))
}

func TestDocsDrift_Flags_StaleExclusion(t *testing.T) {
	require.Equal(t, []string{
		`stale exclusion "gone" in docsFlagExclusions: not a flag name in internal/flags/flags.go; delete this exclusion`,
	}, checkFlagRows(docsDriftFlagsPage, map[string]string{"alpha": "FlagAlpha"}, map[string]string{"gone": "was removed"}))
}

func TestDocsDrift_Flags_SectionMissing(t *testing.T) {
	require.Equal(t, []string{`docs/configuration/index.md: section missing: no "### Feature Flags" heading`},
		checkFlagRows("# Configuration\n", map[string]string{"alpha": "FlagAlpha"}, nil))
}

func TestDocsDrift_Flags_SectionEmpty(t *testing.T) {
	page := "### Feature Flags\n\n| Option | Type | Default | Description |\n|---|---|---|---|\n\n### Environment Variables\n"
	require.Equal(t, []string{`docs/configuration/index.md:1: section empty: "### Feature Flags" has no table rows`},
		checkFlagRows(page, map[string]string{"alpha": "FlagAlpha"}, nil))
}
