package loop

import (
	"slices"
	"testing"
)

// parseChangedPaths turns a receipt's changed field into the paths scope is
// checked against, so its edge cases decide whether a lane is judged in scope.
func TestParseChangedPaths(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  []string
	}{
		{name: "comma separated", input: "a.go, b.go", want: []string{"a.go", "b.go"}},
		{name: "newline separated", input: "a.go\nb.go\n", want: []string{"a.go", "b.go"}},
		{name: "mixed separators and blank runs", input: " a.go ,\n\n  b.go\t", want: []string{"a.go", "b.go"}},
		{name: "a leading ./ is dropped", input: "./docs/a.md, ./internal/b.go", want: []string{"docs/a.md", "internal/b.go"}},
		{name: "none means no change", input: "none", want: nil},
		{name: "empty means no change", input: "   ", want: nil},
		{name: "a bare ./ leaves no path", input: "./", want: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseChangedPaths(tc.input)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("parseChangedPaths(%q) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}
