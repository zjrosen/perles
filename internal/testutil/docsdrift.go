package testutil

import (
	"fmt"
	"strings"
)

// DocSection is one section of a markdown docs page, as cut by CutDocSection
// for the docs drift tests.
type DocSection struct {
	Page    string   // page path shown in failure messages, e.g. docs/bql/index.md
	Heading string   // the heading line, e.g. "## Fields"
	Line    int      // 1-based line of the heading on the page
	Lines   []string // the lines after the heading, up to the next heading
}

// DocTableRow is one data row of a markdown table: not a header row and not
// the |---| separator.
type DocTableRow struct {
	Line  int      // 1-based line on the page
	Cells []string // trimmed cell contents
}

// DocHeading is one heading line of a markdown docs page, as listed by
// DocHeadings.
type DocHeading struct {
	Line  int    // 1-based line on the page
	Level int    // number of leading #, e.g. 2 for "## Fields"
	Text  string // the trimmed heading line, e.g. "## Fields"
}

// DocHeadings returns the headings of content in page order. "#" lines inside
// fenced code blocks (``` or ~~~, three or more) are not headings. CRLF line
// endings are normalized first.
func DocHeadings(content string) []DocHeading {
	var headings []DocHeading
	fence := "" // the opening fence run while inside a fenced code block
	for i, line := range docLines(content) {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if run := fenceRun(trimmed); run != "" && run[0] == fence[0] && len(run) >= len(fence) &&
				strings.TrimSpace(trimmed[len(run):]) == "" {
				fence = ""
			}
			continue
		}
		if run := fenceRun(trimmed); run != "" {
			fence = run
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			level := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
			headings = append(headings, DocHeading{Line: i + 1, Level: level, Text: trimmed})
		}
	}
	return headings
}

// CutDocSection returns the section of content that starts at the heading
// equal to heading (after trimming) and ends before the next heading of any
// level, so a "##" section stops at its first "###" subsection; cut a
// subsection by its own heading. Headings are found by DocHeadings, so "#"
// lines inside fenced code blocks are skipped and CRLF line endings are
// normalized. It fails when the heading is not on the page.
func CutDocSection(page, content, heading string) (DocSection, error) {
	lines := docLines(content)
	headings := DocHeadings(content)
	for i, h := range headings {
		if h.Text != heading {
			continue
		}
		end := len(lines)
		if i+1 < len(headings) {
			end = headings[i+1].Line - 1
		}
		return DocSection{Page: page, Heading: heading, Line: h.Line, Lines: lines[h.Line:end]}, nil
	}
	return DocSection{}, fmt.Errorf("%s: section missing: no %q heading", page, heading)
}

// docLines splits content into lines after normalizing CRLF line endings.
func docLines(content string) []string {
	return strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
}

// TableRows returns the data rows of the markdown tables in the section. A
// row directly followed by a |---| separator is a header and is skipped. It
// fails when the section has no data rows.
func (s DocSection) TableRows() ([]DocTableRow, error) {
	var rows []DocTableRow
	for i, line := range s.Lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") || isTableSeparator(trimmed) {
			continue
		}
		if i+1 < len(s.Lines) && isTableSeparator(strings.TrimSpace(s.Lines[i+1])) {
			continue
		}
		rows = append(rows, DocTableRow{Line: s.Line + 1 + i, Cells: splitTableRow(trimmed)})
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s:%d: section empty: %q has no table rows", s.Page, s.Line, s.Heading)
	}
	return rows, nil
}

// fenceRun returns the leading run of backticks or tildes of line when it is
// at least three long (a code fence marker), or "".
func fenceRun(line string) string {
	if line == "" || (line[0] != '`' && line[0] != '~') {
		return ""
	}
	n := 0
	for n < len(line) && line[n] == line[0] {
		n++
	}
	if n < 3 {
		return ""
	}
	return line[:n]
}

// splitTableRow splits a markdown table row into trimmed cells. An escaped
// \| does not split a cell and is returned as a plain |.
func splitTableRow(row string) []string {
	row = strings.TrimPrefix(row, "|")
	if strings.HasSuffix(row, "|") && !strings.HasSuffix(row, `\|`) {
		row = strings.TrimSuffix(row, "|")
	}
	var cells []string
	var cell strings.Builder
	for i := 0; i < len(row); i++ {
		switch {
		case row[i] == '\\' && i+1 < len(row) && row[i+1] == '|':
			cell.WriteByte('|')
			i++
		case row[i] == '|':
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteByte(row[i])
		}
	}
	return append(cells, strings.TrimSpace(cell.String()))
}

// isTableSeparator reports whether line is a markdown table separator row
// such as |---|:---:|.
func isTableSeparator(line string) bool {
	if !strings.HasPrefix(line, "|") {
		return false
	}
	return strings.Trim(line, "|-: ") == ""
}

// BacktickedCell returns the text of a cell that is exactly one backticked
// code span, such as `status`, and whether it is one.
func BacktickedCell(cell string) (string, bool) {
	if len(cell) < 3 || cell[0] != '`' || cell[len(cell)-1] != '`' {
		return "", false
	}
	inner := cell[1 : len(cell)-1]
	if strings.Contains(inner, "`") {
		return "", false
	}
	return inner, true
}
