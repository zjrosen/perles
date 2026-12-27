package testutil

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCutDocSection_EndsAtNextHeadingAndSkipsFences(t *testing.T) {
	page := "# Title\r\n\r\n## Fields\r\n\r\n```sh\r\n# not a heading\r\n```\r\n| A | B |\r\n|---|---|\r\n| `x` | y |\r\n\r\n### Next\r\n| `z` | w |\r\n"
	s, err := CutDocSection("docs/x.md", page, "## Fields")
	require.NoError(t, err)
	require.Equal(t, 3, s.Line)
	rows, err := s.TableRows()
	require.NoError(t, err)
	require.Equal(t, []DocTableRow{{Line: 10, Cells: []string{"`x`", "y"}}}, rows)
}

func TestCutDocSection_RunsToEndOfPage(t *testing.T) {
	s, err := CutDocSection("docs/x.md", "## Fields\n| `x` |\n", "## Fields")
	require.NoError(t, err)
	rows, err := s.TableRows()
	require.NoError(t, err)
	require.Equal(t, []DocTableRow{{Line: 2, Cells: []string{"`x`"}}}, rows)
}

func TestCutDocSection_MissingSection(t *testing.T) {
	_, err := CutDocSection("docs/x.md", "# Title\n\n## Other\n", "## Fields")
	require.EqualError(t, err, `docs/x.md: section missing: no "## Fields" heading`)
}

func TestDocSection_TableRows_EmptySection(t *testing.T) {
	s, err := CutDocSection("docs/x.md", "# Title\n\n## Fields\n\n| A | B |\n|---|---|\n\n## Next\n", "## Fields")
	require.NoError(t, err)
	_, err = s.TableRows()
	require.EqualError(t, err, `docs/x.md:3: section empty: "## Fields" has no table rows`)
}

func TestBacktickedCell(t *testing.T) {
	got, ok := BacktickedCell("`status`")
	require.True(t, ok)
	require.Equal(t, "status", got)
	for _, cell := range []string{"status", "`a` and `b`", "``", "`status"} {
		_, ok := BacktickedCell(cell)
		require.False(t, ok, cell)
	}
}

func TestDocSection_TableRows_EscapedPipe(t *testing.T) {
	page := "## Fields\n| Field | Description |\n|---|---|\n| `a` | one \\| two |\n| `b` | ends with \\| |\n"
	s, err := CutDocSection("docs/x.md", page, "## Fields")
	require.NoError(t, err)
	rows, err := s.TableRows()
	require.NoError(t, err)
	require.Equal(t, []DocTableRow{
		{Line: 4, Cells: []string{"`a`", "one | two"}},
		{Line: 5, Cells: []string{"`b`", "ends with |"}},
	}, rows)
}

func TestCutDocSection_TildeAndLongFences(t *testing.T) {
	page := "## Fields\n" +
		"~~~sh\n# tilde comment\n```\n# still inside: ``` does not close ~~~\n~~~\n" +
		"````md\n```\n# inside a 4-backtick fence\n```\n````\n" +
		"| `x` | y |\n## Next\n"
	s, err := CutDocSection("docs/x.md", page, "## Fields")
	require.NoError(t, err)
	rows, err := s.TableRows()
	require.NoError(t, err)
	require.Equal(t, []DocTableRow{{Line: 12, Cells: []string{"`x`", "y"}}}, rows)
}
