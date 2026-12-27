package bql

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/testutil"
)

const (
	// docsBQLPage is the BQL reference page, as named in failure messages.
	docsBQLPage = "docs/bql/index.md"
	// docsFieldsHeading is the section whose table lists every ValidFields key.
	docsFieldsHeading = "## Fields"
	// docsMetadataHeading is the section whose table documents metadata.$key.
	docsMetadataHeading = "### Metadata Fields"
	// docsMetadataField is how the metadata table names the metadata.$key form
	// that validateMetadataKey accepts.
	docsMetadataField = "metadata.<key>"
)

// docsFieldExclusions lists ValidFields keys that are deliberately not rows of
// the fields table, with the reason as the value. An entry that is not a
// ValidFields key fails the test.
var docsFieldExclusions = map[string]string{}

// checkFieldsTable compares the backticked first cells of the fields table on
// the BQL page with fields and returns one message per problem: a missing or
// empty section, a field with no row, a row for an unknown field, or a stale
// exclusion.
func checkFieldsTable(content string, fields map[string]FieldType, exclusions map[string]string) []string {
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(exclusions)) {
		if _, ok := fields[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"stale exclusion %q in docsFieldExclusions: not a ValidFields key; delete this exclusion", name))
		}
	}

	section, err := testutil.CutDocSection(docsBQLPage, content, docsFieldsHeading)
	if err != nil {
		return append(problems, err.Error())
	}
	rows, err := section.TableRows()
	if err != nil {
		return append(problems, err.Error())
	}

	documented := make(map[string]bool)
	for _, row := range rows {
		name, ok := testutil.BacktickedCell(row.Cells[0])
		if !ok {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: row in %q does not start with a backticked field; expected | `field` | Description | Example Values |",
				docsBQLPage, row.Line, docsFieldsHeading))
			continue
		}
		documented[name] = true
		if _, ok := fields[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: extra field %q in %q: not a BQL field (ValidFields in internal/beads/bql/validator.go); remove the row or add the field",
				docsBQLPage, row.Line, name, docsFieldsHeading))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if documented[name] {
			continue
		}
		if _, excluded := exclusions[name]; excluded {
			continue
		}
		problems = append(problems, fmt.Sprintf(
			"%s:%d: missing field %q: add a row | `%s` | Description | Example Values | to the %q table",
			docsBQLPage, section.Line, name, name, docsFieldsHeading))
	}
	return problems
}

// checkMetadataTable checks that the metadata table documents the
// metadata.$key form.
func checkMetadataTable(content string) []string {
	section, err := testutil.CutDocSection(docsBQLPage, content, docsMetadataHeading)
	if err != nil {
		return []string{err.Error()}
	}
	rows, err := section.TableRows()
	if err != nil {
		return []string{err.Error()}
	}
	for _, row := range rows {
		if name, ok := testutil.BacktickedCell(row.Cells[0]); ok && name == docsMetadataField {
			return nil
		}
	}
	return []string{fmt.Sprintf(
		"%s:%d: missing field %q: add a row | `%s` | Description | Example Values | to the %q table",
		docsBQLPage, section.Line, docsMetadataField, docsMetadataField, docsMetadataHeading)}
}

func TestDocsDrift_Fields(t *testing.T) {
	data, err := os.ReadFile("../../../" + docsBQLPage)
	require.NoError(t, err)
	content := string(data)

	// The metadata row documents the metadata.$key form the validator accepts
	// outside ValidFields.
	query, err := NewParser(`metadata.team = "backend"`).Parse()
	require.NoError(t, err)
	require.NoError(t, Validate(query))

	problems := checkFieldsTable(content, ValidFields, docsFieldExclusions)
	problems = append(problems, checkMetadataTable(content)...)
	for _, problem := range problems {
		t.Error(problem)
	}
}

const docsDriftFieldsPage = "# BQL\r\n\r\n## Fields\r\n\r\n| Field | Description | Example Values |\r\n|-------|-------------|----------------|\r\n| `status` | Issue status | `open` |\r\n| `type` | Issue type | `bug` |\r\n\r\n### Metadata Fields\r\n\r\n| Field | Description | Example Values |\r\n|---|---|---|\r\n| `metadata.<key>` | Custom | any |\r\n"

func TestDocsDrift_Fields_Pass(t *testing.T) {
	fields := map[string]FieldType{"status": FieldEnum, "type": FieldEnum}
	require.Empty(t, checkFieldsTable(docsDriftFieldsPage, fields, nil))
	require.Empty(t, checkMetadataTable(docsDriftFieldsPage))
}

func TestDocsDrift_Fields_MissingField(t *testing.T) {
	fields := map[string]FieldType{"status": FieldEnum, "type": FieldEnum, "fake_field": FieldString}
	require.Equal(t, []string{
		"docs/bql/index.md:3: missing field \"fake_field\": add a row | `fake_field` | Description | Example Values | to the \"## Fields\" table",
	}, checkFieldsTable(docsDriftFieldsPage, fields, nil))
}

func TestDocsDrift_Fields_ExtraField(t *testing.T) {
	fields := map[string]FieldType{"status": FieldEnum}
	require.Equal(t, []string{
		"docs/bql/index.md:8: extra field \"type\" in \"## Fields\": not a BQL field (ValidFields in internal/beads/bql/validator.go); remove the row or add the field",
	}, checkFieldsTable(docsDriftFieldsPage, fields, nil))
}

func TestDocsDrift_Fields_ExclusionSkipsMissingField(t *testing.T) {
	fields := map[string]FieldType{"status": FieldEnum, "type": FieldEnum, "hidden": FieldString}
	require.Empty(t, checkFieldsTable(docsDriftFieldsPage, fields, map[string]string{"hidden": "documented in prose"}))
}

func TestDocsDrift_Fields_StaleExclusion(t *testing.T) {
	fields := map[string]FieldType{"status": FieldEnum, "type": FieldEnum}
	require.Equal(t, []string{
		`stale exclusion "gone" in docsFieldExclusions: not a ValidFields key; delete this exclusion`,
	}, checkFieldsTable(docsDriftFieldsPage, fields, map[string]string{"gone": "was removed"}))
}

func TestDocsDrift_Fields_SectionMissing(t *testing.T) {
	page := "# BQL\n\n## Operators\n\n| `=` | Equals |\n"
	require.Equal(t, []string{`docs/bql/index.md: section missing: no "## Fields" heading`},
		checkFieldsTable(page, ValidFields, nil))
	require.Equal(t, []string{`docs/bql/index.md: section missing: no "### Metadata Fields" heading`},
		checkMetadataTable(page))
}

func TestDocsDrift_Fields_SectionEmpty(t *testing.T) {
	page := "# BQL\n\n## Fields\n\n| Field | Description | Example Values |\n|---|---|---|\n\n### Metadata Fields\n\nNo table.\n"
	require.Equal(t, []string{`docs/bql/index.md:3: section empty: "## Fields" has no table rows`},
		checkFieldsTable(page, ValidFields, nil))
	require.Equal(t, []string{`docs/bql/index.md:8: section empty: "### Metadata Fields" has no table rows`},
		checkMetadataTable(page))
}

func TestDocsDrift_Fields_MetadataRowMissing(t *testing.T) {
	page := "## Fields\n| `status` | x |\n\n### Metadata Fields\n\n| `metadata.team` | x |\n"
	require.Equal(t, []string{
		"docs/bql/index.md:4: missing field \"metadata.<key>\": add a row | `metadata.<key>` | Description | Example Values | to the \"### Metadata Fields\" table",
	}, checkMetadataTable(page))
}
