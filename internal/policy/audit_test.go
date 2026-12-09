package policy

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAppendAuditWritesRedactedJSONL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "audit.jsonl")
	recs := []AuditRecord{
		{Timestamp: "2026-12-07T00:00:00Z", Action: ActionMerge, Repo: "alpha", Verdict: VerdictAsk, Rule: "protected-path", Reason: "a changed path matches the protected pattern **/Makefile"},
		{Timestamp: "2026-12-07T00:01:00Z", Action: ActionPush, Repo: "ext", Verdict: VerdictDeny, Rule: "external-deny", Reason: "external repos take no uta action"},
	}
	for _, rec := range recs {
		if err := AppendAudit(path, rec); err != nil {
			t.Fatalf("AppendAudit: %v", err)
		}
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []map[string]any
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("line %q is not JSON: %v", scanner.Text(), err)
		}
		lines = append(lines, line)
	}
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2 (append, not overwrite)", len(lines))
	}

	wantKeys := []string{"action", "reason", "repo", "rule", "timestamp", "verdict"}
	for i, line := range lines {
		var keys []string
		for k := range line {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, wantKeys) {
			t.Errorf("line %d keys = %v, want exactly %v", i, keys, wantKeys)
		}
	}
	if lines[1]["verdict"] != VerdictDeny || lines[1]["rule"] != "external-deny" {
		t.Errorf("second record = %v", lines[1])
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("audit log mode = %o, want 600", mode)
	}
}
