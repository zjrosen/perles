package beadsrust

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/beads/bql"
	"github.com/zjrosen/perles/internal/testutil"
)

const (
	// docsBQLPage is the BQL reference page, as named in failure messages.
	docsBQLPage = "docs/bql/index.md"
	// docsFieldsHeading is the section whose table lists every BQL field.
	docsFieldsHeading = "## Fields"
	// docsBRLimitNote marks, in a field's Description cell, a field that
	// brValidFields does not accept.
	docsBRLimitNote = "(not available with `backend: beads_rust`)"
)

// checkBRLimits checks the beads_rust note of each row of the fields table: a
// field in beadsFields but not in brFields must carry docsBRLimitNote, and a
// field in brFields must not. A beads_rust-only field must have a row. It
// returns one message per problem.
func checkBRLimits(content string, beadsFields, brFields map[string]bql.FieldType) []string {
	section, err := testutil.CutDocSection(docsBQLPage, content, docsFieldsHeading)
	if err != nil {
		return []string{err.Error()}
	}
	rows, err := section.TableRows()
	if err != nil {
		return []string{err.Error()}
	}

	var problems []string
	documented := make(map[string]bool)
	for _, row := range rows {
		name, ok := testutil.BacktickedCell(row.Cells[0])
		if !ok {
			continue // the bql package's drift test reports malformed rows
		}
		documented[name] = true
		noted := len(row.Cells) > 1 && strings.Contains(row.Cells[1], docsBRLimitNote)
		_, inBR := brFields[name]
		_, inBeads := beadsFields[name]
		switch {
		case inBR && noted:
			problems = append(problems, fmt.Sprintf(
				"%s:%d: field %q in %q is accepted by beads_rust (brValidFields in internal/beadsrust/bql_executor.go); remove %s from its Description",
				docsBQLPage, row.Line, name, docsFieldsHeading, docsBRLimitNote))
		case !inBR && inBeads && !noted:
			problems = append(problems, fmt.Sprintf(
				"%s:%d: missing beads_rust limit for field %q in %q: append %s to its Description, as in | `%s` | Description %s | Example Values |",
				docsBQLPage, row.Line, name, docsFieldsHeading, docsBRLimitNote, name, docsBRLimitNote))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(brFields)) {
		if _, inBeads := beadsFields[name]; inBeads || documented[name] {
			continue
		}
		problems = append(problems, fmt.Sprintf(
			"%s:%d: missing beads_rust field %q: add a row | `%s` | Description | Example Values | to the %q table",
			docsBQLPage, section.Line, name, name, docsFieldsHeading))
	}
	return problems
}

func TestDocsDrift_BRLimits(t *testing.T) {
	data, err := os.ReadFile("../../" + docsBQLPage)
	require.NoError(t, err)
	for _, problem := range checkBRLimits(string(data), bql.ValidFields, brValidFields) {
		t.Error(problem)
	}
}

const docsDriftBRPage = "## Fields\r\n\r\n| Field | Description | Example Values |\r\n|---|---|---|\r\n| `status` | Issue status | `open` |\r\n| `due` | Due date (not available with `backend: beads_rust`) | `now` |\r\n"

func TestDocsDrift_BRLimits_Pass(t *testing.T) {
	beads := map[string]bql.FieldType{"status": bql.FieldEnum, "due": bql.FieldDate}
	br := map[string]bql.FieldType{"status": bql.FieldEnum}
	require.Empty(t, checkBRLimits(docsDriftBRPage, beads, br))
}

func TestDocsDrift_BRLimits_MissingNote(t *testing.T) {
	beads := map[string]bql.FieldType{"status": bql.FieldEnum, "due": bql.FieldDate}
	require.Equal(t, []string{
		"docs/bql/index.md:5: missing beads_rust limit for field \"status\" in \"## Fields\": append (not available with `backend: beads_rust`) to its Description, as in | `status` | Description (not available with `backend: beads_rust`) | Example Values |",
	}, checkBRLimits(docsDriftBRPage, beads, map[string]bql.FieldType{}))
}

func TestDocsDrift_BRLimits_ExtraNote(t *testing.T) {
	both := map[string]bql.FieldType{"status": bql.FieldEnum, "due": bql.FieldDate}
	require.Equal(t, []string{
		"docs/bql/index.md:6: field \"due\" in \"## Fields\" is accepted by beads_rust (brValidFields in internal/beadsrust/bql_executor.go); remove (not available with `backend: beads_rust`) from its Description",
	}, checkBRLimits(docsDriftBRPage, both, both))
}

func TestDocsDrift_BRLimits_BROnlyFieldMissing(t *testing.T) {
	beads := map[string]bql.FieldType{"status": bql.FieldEnum, "due": bql.FieldDate}
	br := map[string]bql.FieldType{"status": bql.FieldEnum, "br_only": bql.FieldString}
	require.Equal(t, []string{
		"docs/bql/index.md:1: missing beads_rust field \"br_only\": add a row | `br_only` | Description | Example Values | to the \"## Fields\" table",
	}, checkBRLimits(docsDriftBRPage, beads, br))
}

func TestDocsDrift_BRLimits_SectionMissingOrEmpty(t *testing.T) {
	require.Equal(t, []string{`docs/bql/index.md: section missing: no "## Fields" heading`},
		checkBRLimits("# BQL\n", bql.ValidFields, brValidFields))
	require.Equal(t, []string{`docs/bql/index.md:1: section empty: "## Fields" has no table rows`},
		checkBRLimits("## Fields\n\n## Next\n", bql.ValidFields, brValidFields))
}
