// Shared fixtures ported from tools/tests/autoloop-fixtures.ts.
package loop_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	shaA    = "3f2a1b9c4d5e6f708192a3b4c5d6e7f8091a2b3c"
	shaB    = "abc1234567890abcdef1234567890abcdef12345"
	shaDead = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
)

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

type receiptFields struct {
	changed string
	checks  string
	commit  string
	verdict string
	next    string
	ask     string
}

func makeReceiptBlock(f receiptFields) string {
	return strings.Join([]string{
		"```receipt",
		"changed: " + orDefault(f.changed, "a.ts"),
		"checks: " + orDefault(f.checks, "make check 0"),
		"commit: " + orDefault(f.commit, shaA),
		"verdict: " + orDefault(f.verdict, "done"),
		"next: " + orDefault(f.next, "none"),
		"ask: " + orDefault(f.ask, "none"),
		"```",
		"",
	}, "\n")
}

type scopeFields struct {
	base string
	owns string
	deny string
}

func makeScopeBlock(f scopeFields) string {
	return strings.Join([]string{
		"```scope",
		"base: " + orDefault(f.base, shaB),
		"owns: " + orDefault(f.owns, "own/**"),
		"deny: " + orDefault(f.deny, "deny/**"),
		"```",
		"",
	}, "\n")
}

type reportFields struct {
	verdict    string
	checkedAt  string
	findings   string
	notChecked string
	checks     string
	omitChecks bool
}

func makeReportBlock(f reportFields, findingLines ...string) string {
	lines := []string{
		"```report",
		"verdict: " + orDefault(f.verdict, "PASS"),
		"checked-at: " + orDefault(f.checkedAt, shaA),
		"findings: " + orDefault(f.findings, fmt.Sprintf("%d", len(findingLines))),
		"not-checked: " + orDefault(f.notChecked, "none"),
	}
	if !f.omitChecks {
		lines = append(lines, "checks: "+orDefault(f.checks, "make check => 0"))
	}
	for _, fl := range findingLines {
		lines = append(lines, "finding: "+fl)
	}
	lines = append(lines, "```", "")
	return strings.Join(lines, "\n")
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func makeRepo(t *testing.T) (dir string, base string) {
	t.Helper()
	dir = t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
	if err := os.MkdirAll(filepath.Join(dir, "own"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "deny"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deny", "secret.md"), []byte("do not touch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "chore: base")
	base = runGit(t, dir, "rev-parse", "HEAD")
	return dir, base
}

func writeBrief(t *testing.T, dir, base, owns, deny string) string {
	t.Helper()
	p := filepath.Join(dir, "brief.md")
	content := "# Lane brief\n\n## Where\n" + makeScopeBlock(scopeFields{base: base, owns: owns, deny: deny})
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
