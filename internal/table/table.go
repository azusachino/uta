// Package table renders column-aligned tables from cells.
package table

import (
	"bytes"
	"strings"
	"text/tabwriter"
)

// Format renders one header row and the data rows as a column-aligned table
// with no trailing newline. Columns are separated by two spaces and every line
// loses its trailing spaces, so the output is stable to diff.
func Format(head []string, rows [][]string) string {
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	_, _ = tw.Write([]byte(strings.Join(head, "\t") + "\n"))
	for _, row := range rows {
		_, _ = tw.Write([]byte(strings.Join(row, "\t") + "\n"))
	}
	_ = tw.Flush()
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	return strings.Join(lines, "\n")
}
