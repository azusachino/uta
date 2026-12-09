package loop

import "github.com/azusachino/uta/internal/table"

func formatTable(head []string, rows [][]string) string {
	return table.Format(head, rows)
}
