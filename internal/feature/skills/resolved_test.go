package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The resolved file is committed, so its header names the command that writes it
// and a re-run with the same records must leave the file unchanged.
func TestWriteResolvedNamesTheCommandAndIsStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skills.resolved.toml")
	records := []resolvedRecord{
		{URL: "https://example.com/one.git", Commit: strings.Repeat("a", 40), Resolved: "HEAD @ aaaaaaaaaaaa"},
		{URL: "local:two", Resolved: "local path"},
	}

	if err := writeResolved(records, path); err != nil {
		t.Fatalf("first write: %v", err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if !strings.HasPrefix(string(first), "# Written by `uta skills`: ") {
		t.Fatalf("header does not name uta skills:\n%s", first)
	}

	if err := writeResolved(records, path); err != nil {
		t.Fatalf("second write: %v", err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("re-run changed the file:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}
