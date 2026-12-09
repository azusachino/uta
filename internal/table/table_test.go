package table

import "testing"

func TestFormat(t *testing.T) {
	cases := []struct {
		name string
		head []string
		rows [][]string
		want string
	}{
		{
			name: "columns are two spaces apart and padded to the widest cell",
			head: []string{"entry", "branch", "worktree", "vs upstream"},
			rows: [][]string{
				{"----------", "--------", "----------------------", "-----------"},
				{"clean", "main", "clean", "in sync"},
				{"detached", "detached", "1 changed, 1 untracked", "+1/-0"},
				{"missing", "-", "not vendored", ""},
			},
			want: "" +
				"entry       branch    worktree                vs upstream\n" +
				"----------  --------  ----------------------  -----------\n" +
				"clean       main      clean                   in sync\n" +
				"detached    detached  1 changed, 1 untracked  +1/-0\n" +
				"missing     -         not vendored",
		},
		{
			name: "a header alone still renders",
			head: []string{"run", "wal", "keys"},
			rows: nil,
			want: "run  wal  keys",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Format(tc.head, tc.rows); got != tc.want {
				t.Fatalf("Format =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}
