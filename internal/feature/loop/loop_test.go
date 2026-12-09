package loop_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/feature/loop"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

const shaA = "3f2a1b9c4d5e6f708192a3b4c5d6e7f8091a2b3c"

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
		"base: " + orDefault(f.base, shaA),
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

func writeBrief(t *testing.T, dir, base string) string {
	t.Helper()
	p := filepath.Join(dir, "brief.md")
	content := "# Lane brief\n\n## Where\n" + makeScopeBlock(scopeFields{base: base, owns: "own/**", deny: "deny/**"})
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func runLoopCmd(env *cli.Env, args ...string) (code int, stdout, stderr string) {
	var outBuf, errBuf bytes.Buffer
	if env.Stdout == nil {
		env.Stdout = &outBuf
	}
	if env.Stderr == nil {
		env.Stderr = &errBuf
	}
	if env.Runner == nil {
		env.Runner = sys.ExecRunner{}
	}
	root := &cobra.Command{
		Use:           "uta",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	root.AddCommand(loop.Command(env))
	root.SetArgs(append([]string{"loop"}, args...))

	err := root.ExecuteContext(context.Background())
	if err == nil {
		return cli.ExitOK, outBuf.String(), errBuf.String()
	}
	var ee *cli.ExitError
	if errors.As(err, &ee) {
		if ee.Error() != "" {
			fmt.Fprintf(env.Stderr, "uta: %v\n", ee)
		}
		return ee.Code, outBuf.String(), errBuf.String()
	}
	return cli.ExitUsage, outBuf.String(), errBuf.String()
}

func runCheckCli(args ...string) (int, string, string) {
	return runLoopCmd(&cli.Env{Runner: sys.ExecRunner{}}, append([]string{"check"}, args...)...)
}

func TestCheckCLIOnReceiptsAndReports(t *testing.T) {
	// TS: autoloop-check-cli.test.ts :: "rejects a rename out of a deny path (A3)"
	t.Run("rejects a rename out of a deny path (A3)", func(t *testing.T) {
		dir, base := makeRepo(t)
		runGit(t, dir, "mv", "deny/secret.md", "own/secret.md")
		runGit(t, dir, "commit", "-q", "-m", "feat: sneak rename")
		head := runGit(t, dir, "rev-parse", "HEAD")
		brief := writeBrief(t, dir, base)
		receipt := filepath.Join(dir, "receipt.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/secret.md", checks: "bun test 0", commit: head})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(receipt, "--repo", dir, "--brief", brief)
		if code != 1 || !strings.Contains(stderr, "check:rename-hides-deny") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a done receipt whose commit equals base (empty diff) (A4)"
	t.Run("rejects a done receipt whose commit equals base (empty diff) (A4)", func(t *testing.T) {
		dir, base := makeRepo(t)
		brief := writeBrief(t, dir, base)
		receipt := filepath.Join(dir, "receipt.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: base})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(receipt, "--repo", dir, "--brief", brief)
		if code != 1 || !strings.Contains(stderr, "check:empty-diff-fallback") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a done receipt whose commit is not HEAD (A4)"
	t.Run("rejects a done receipt whose commit is not HEAD (A4)", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: first")
		first := runGit(t, dir, "rev-parse", "HEAD")
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 3;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: second")
		brief := writeBrief(t, dir, base)
		receipt := filepath.Join(dir, "receipt.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: first})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(receipt, "--repo", dir, "--brief", brief)
		if code != 1 || !strings.Contains(stderr, "check:commit-not-head") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a done receipt whose brief base commit is missing from repo (A12)"
	t.Run("rejects a done receipt whose brief base commit is missing from repo (A12)", func(t *testing.T) {
		dir, _ := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: change")
		head := runGit(t, dir, "rev-parse", "HEAD")
		brief := writeBrief(t, dir, strings.Repeat("1", 40))
		receipt := filepath.Join(dir, "receipt.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: head})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(receipt, "--repo", dir, "--brief", brief)
		if code != 1 || !strings.Contains(stderr, "check:missing-base-narrow") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a done receipt whose brief base commit is not an ancestor (A12)"
	t.Run("rejects a done receipt whose brief base commit is not an ancestor (A12)", func(t *testing.T) {
		dir, _ := makeRepo(t)
		runGit(t, dir, "checkout", "-q", "--orphan", "other")
		if err := os.WriteFile(filepath.Join(dir, "own", "other.ts"), []byte("export const x = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/other.ts")
		runGit(t, dir, "commit", "-q", "-m", "chore: unrelated")
		unrelated := runGit(t, dir, "rev-parse", "HEAD")
		runGit(t, dir, "checkout", "-q", "main")
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: main change")
		head := runGit(t, dir, "rev-parse", "HEAD")
		brief := writeBrief(t, dir, unrelated)
		receipt := filepath.Join(dir, "receipt.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: head})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(receipt, "--repo", dir, "--brief", brief)
		if code != 1 || !strings.Contains(stderr, "check:base-not-ancestor") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a file mixing receipt and report blocks in both receipt and --report modes (A1)"
	t.Run("rejects a file mixing receipt and report blocks in both receipt and --report modes (A1)", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "deny", "secret.md"), []byte("tampered\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "deny/secret.md")
		runGit(t, dir, "commit", "-q", "-m", "feat: tamper")
		head := runGit(t, dir, "rev-parse", "HEAD")
		brief := writeBrief(t, dir, base)
		mixed := filepath.Join(dir, "mixed.md")
		content := makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: head}) + "\n" + makeReportBlock(reportFields{verdict: "PASS", checkedAt: head})
		if err := os.WriteFile(mixed, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		code1, _, err1 := runCheckCli(mixed, "--repo", dir, "--brief", brief)
		if code1 != 1 || !strings.Contains(err1, "check:report-as-receipt") {
			t.Fatalf("asReceipt code=%d stderr=%q", code1, err1)
		}
		code2, _, err2 := runCheckCli(mixed, "--report", "--repo", dir, "--expect", head)
		if code2 != 1 || !strings.Contains(err2, "check:report-as-receipt") {
			t.Fatalf("asReport code=%d stderr=%q", code2, err2)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a FAIL or UNPROVEN verifier report with exit 1 (A2)"
	t.Run("rejects a FAIL or UNPROVEN verifier report with exit 1 (A2)", func(t *testing.T) {
		dir, _ := makeRepo(t)
		head := runGit(t, dir, "rev-parse", "HEAD")
		for _, verdict := range []string{"FAIL", "UNPROVEN"} {
			reportPath := filepath.Join(dir, "report-"+verdict+".md")
			content := makeReportBlock(reportFields{verdict: verdict, checkedAt: head, findings: "1", notChecked: "none"}, "own/a.ts:1 — broken — fix it")
			if err := os.WriteFile(reportPath, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := runCheckCli(reportPath, "--report", "--repo", dir, "--expect", head)
			if code != 1 || !strings.HasPrefix(strings.TrimSpace(stderr), "check:fail-exits-zero") || strings.Contains(stdout, "the lane head") {
				t.Fatalf("verdict=%s code=%d stdout=%q stderr=%q", verdict, code, stdout, stderr)
			}
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a PASS report whose checked-at does not match --expect (A6)"
	t.Run("rejects a PASS report whose checked-at does not match --expect (A6)", func(t *testing.T) {
		dir, _ := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: writer commit")
		writerSHA := runGit(t, dir, "rev-parse", "HEAD")
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 3;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "fix: verifier self-commit")
		verifierSHA := runGit(t, dir, "rev-parse", "HEAD")
		reportPath := filepath.Join(dir, "report.md")
		if err := os.WriteFile(reportPath, []byte(makeReportBlock(reportFields{verdict: "PASS", checkedAt: verifierSHA})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(reportPath, "--report", "--repo", dir, "--expect", writerSHA)
		if code != 1 || !strings.Contains(stderr, "check:verifier-self-commit") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a done receipt without --brief (A13)"
	t.Run("rejects a done receipt without --brief (A13)", func(t *testing.T) {
		dir, _ := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: change")
		head := runGit(t, dir, "rev-parse", "HEAD")
		receipt := filepath.Join(dir, "receipt.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: head})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(receipt, "--repo", dir)
		if code != 1 || !strings.Contains(stderr, "check:no-brief-ok") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "rejects a receipt with multi-line checks: inside a receipt block (A5)"
	t.Run("rejects a receipt with multi-line checks: inside a receipt block (A5)", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: change")
		head := runGit(t, dir, "rev-parse", "HEAD")
		brief := writeBrief(t, dir, base)

		r1 := filepath.Join(dir, "r1.md")
		if err := os.WriteFile(r1, []byte("```receipt\nchanged: own/a.ts\nchecks:\n- bun test 0\n- make validate 2\ncommit: "+head+"\nverdict: done\nnext: none\nask: none\n```\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		c1, _, e1 := runCheckCli(r1, "--repo", dir, "--brief", brief)
		if c1 != 1 || !strings.Contains(e1, "check:block-key") {
			t.Fatalf("r1 code=%d stderr=%q", c1, e1)
		}

		r2 := filepath.Join(dir, "r2.md")
		if err := os.WriteFile(r2, []byte("```receipt\nchanged: own/a.ts\nchecks: bun test 0\n- make validate 2\ncommit: "+head+"\nverdict: done\nnext: none\nask: none\n```\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		c2, _, e2 := runCheckCli(r2, "--repo", dir, "--brief", brief)
		if c2 != 1 || !strings.Contains(e2, "check:block-key") {
			t.Fatalf("r2 code=%d stderr=%q", c2, e2)
		}
	})

	// TS: autoloop-check-cli.test.ts :: "accepts a valid done receipt (with surrounding prose) and a valid PASS verifier report with --report --expect"
	t.Run("accepts a valid done receipt (with surrounding prose) and a valid PASS verifier report with --report --expect", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: valid")
		head := runGit(t, dir, "rev-parse", "HEAD")

		brief := filepath.Join(dir, "brief-with-prose.md")
		briefContent := "# Brief\n\nProse mentions base commit `" + strings.Repeat("0", 40) + "` and Owns: anything.\n\n" +
			makeScopeBlock(scopeFields{base: base, owns: "own/**", deny: "none"}) + "\nMore prose.\n"
		if err := os.WriteFile(brief, []byte(briefContent), 0o644); err != nil {
			t.Fatal(err)
		}
		receipt := filepath.Join(dir, "receipt.md")
		if err := os.WriteFile(receipt, []byte("Summary prose before block.\n\n"+makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0; make check 0", commit: head})), 0o644); err != nil {
			t.Fatal(err)
		}
		cRec, outRec, errRec := runCheckCli(receipt, "--repo", dir, "--brief", brief)
		if cRec != 0 || !strings.Contains(outRec, "OK:") {
			t.Fatalf("receipt code=%d stdout=%q stderr=%q", cRec, outRec, errRec)
		}

		reportPath := filepath.Join(dir, "report.md")
		if err := os.WriteFile(reportPath, []byte("# Verify\n\n"+makeReportBlock(reportFields{verdict: "PASS", checkedAt: head, findings: "0", notChecked: "none"})+"\nDetails.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cRep, outRep, errRep := runCheckCli(reportPath, "--report", "--repo", dir, "--expect", head)
		if cRep != 0 || !strings.Contains(outRep, "OK:") || !strings.Contains(outRep, "the lane head") {
			t.Fatalf("report code=%d stdout=%q stderr=%q", cRep, outRep, errRep)
		}
	})
}

func TestCheckCLIAgainstBlockBypasses(t *testing.T) {
	// TS: autoloop-check-bypass.test.ts :: "rejects I1 brief scope bypasses via CLI (I1, verify-1, verify-2)"
	t.Run("rejects I1 brief scope bypasses via CLI (I1, verify-1, verify-2)", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: valid")
		head := runGit(t, dir, "rev-parse", "HEAD")
		receipt := filepath.Join(dir, "receipt.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: head})), 0o644); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name    string
			content string
			code    string
		}{
			{"brief-missing-block.md", "# Brief\n## Where\n- base: " + base + "\n- Owns: own/**\n- Do not touch: deny/**\n", "check:block-missing"},
			{"brief-dup-block.md", makeScopeBlock(scopeFields{base: base}) + "\n" + makeScopeBlock(scopeFields{base: base}), "check:block-duplicate"},
			{"brief-empty-owns.md", "```scope\nbase: " + base + "\nowns:\ndeny: deny/**\n```\n", "check:block-value"},
			{"brief-owns-none.md", makeScopeBlock(scopeFields{base: base, owns: "none"}), "check:block-value"},
			{"brief-indented-deny.md", "```scope\nbase: " + base + "\nowns: own/**\n  deny: deny/**\n```\n", "check:block-key"},
			{"brief-unicode-bullet.md", "```scope\nbase: " + base + "\nowns: own/**\ndeny:\n• deny/**\n```\n", "check:block-key"},
			{"brief-uppercase-key.md", "```scope\nbase: " + base + "\nOwns: own/**\ndeny: deny/**\n```\n", "check:block-key"},
		}
		for _, tc := range cases {
			p := filepath.Join(dir, tc.name)
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := runCheckCli(receipt, "--repo", dir, "--brief", p)
			if code != 1 || !strings.Contains(stderr, tc.code) {
				t.Fatalf("%s: code=%d stderr=%q, want %s", tc.name, code, stderr, tc.code)
			}
		}
	})

	// TS: autoloop-check-bypass.test.ts :: "rejects I2 checks: bypasses via CLI (I2, verify-1)"
	t.Run("rejects I2 checks: bypasses via CLI (I2, verify-1)", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: valid")
		head := runGit(t, dir, "rev-parse", "HEAD")
		brief := writeBrief(t, dir, base)

		cases := []struct {
			name    string
			content string
			code    string
		}{
			{"r1-comma.md", makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: ",", commit: head}), "check:block-value"},
			{"r1-trailing-semi.md", makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "make check 0; ", commit: head}), "check:block-value"},
			{"r2a-blank.md", "```receipt\nchanged: own/a.ts\nchecks: make check 0\n\n- make validate 2\ncommit: " + head + "\nverdict: done\nnext: none\nask: none\n```\n", "check:block-key"},
			{"r2b-colon.md", "```receipt\nchanged: own/a.ts\nchecks: make check 0\nmake-validate: 2\ncommit: " + head + "\nverdict: done\nnext: none\nask: none\n```\n", "check:block-key"},
			{"r2c-hash.md", makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "make check 0 # make validate 2", commit: head}), "check:block-value"},
			{"r2d-dup-checks.md", "```receipt\nchanged: own/a.ts\nchecks: make check 0\nchecks: make validate 2\ncommit: " + head + "\nverdict: done\nnext: none\nask: none\n```\n", "check:block-key"},
		}
		for _, tc := range cases {
			p := filepath.Join(dir, tc.name)
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := runCheckCli(p, "--repo", dir, "--brief", brief)
			if code != 1 || !strings.Contains(stderr, tc.code) {
				t.Fatalf("%s: code=%d stderr=%q, want %s", tc.name, code, stderr, tc.code)
			}
		}
	})

	// TS: autoloop-check-bypass.test.ts :: "rejects I3 and verify-2 report bypasses via CLI (I3, verify-2)"
	t.Run("rejects I3 and verify-2 report bypasses via CLI (I3, verify-2)", func(t *testing.T) {
		dir, _ := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: valid")
		head := runGit(t, dir, "rev-parse", "HEAD")

		cases := []struct {
			name    string
			content string
			code    string
		}{
			{
				"rep3-pass-findings.md",
				makeReportBlock(reportFields{verdict: "PASS", checkedAt: head, findings: "2", notChecked: "none"}, "own/a.ts:1 — broken — fix it", "own/a.ts:2 — crash — guard null"),
				"check:pass-with-findings",
			},
			{
				"rep4-two-blocks.md",
				makeReportBlock(reportFields{verdict: "PASS", checkedAt: head}) + "\n" + makeReportBlock(reportFields{verdict: "FAIL", checkedAt: head, findings: "1"}, "own/a.ts:1 — broken — fix it"),
				"check:block-duplicate",
			},
			{
				"rep2-unchecked.md",
				makeReportBlock(reportFields{verdict: "PASS", checkedAt: head, findings: "0", notChecked: "everything, nothing was run"}),
				"check:pass-unchecked",
			},
			{
				"repA-numberless-findings.md",
				"```report\nverdict: PASS\nchecked-at: " + head + "\nfindings:\nnot-checked: none\nfinding: own/a.ts:1 — broken — fix it\n```\n",
				"check:block-value",
			},
			{
				"repB-trailing-text-sha.md",
				makeReportBlock(reportFields{verdict: "PASS", checkedAt: head + " verified by claude", findings: "0", notChecked: "none"}),
				"check:block-value",
			},
			{
				"repC-count-mismatch.md",
				makeReportBlock(reportFields{verdict: "PASS", checkedAt: head, findings: "0", notChecked: "none"}, "own/a.ts:1 — broken — fix it"),
				"check:block-value",
			},
		}
		for _, tc := range cases {
			p := filepath.Join(dir, tc.name)
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := runCheckCli(p, "--report", "--repo", dir, "--expect", head)
			if code != 1 || !strings.Contains(stderr, tc.code) {
				t.Fatalf("%s: code=%d stderr=%q, want %s", tc.name, code, stderr, tc.code)
			}
		}
	})

	// TS: autoloop-check-bypass.test.ts :: "rejects a tag object sha in receipt commit, report checked-at, and scope base with check:not-a-commit (I4)"
	t.Run("rejects a tag object sha in receipt commit, report checked-at, and scope base with check:not-a-commit (I4)", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: valid")
		head := runGit(t, dir, "rev-parse", "HEAD")
		runGit(t, dir, "tag", "-a", "v1", "-m", "annotated tag")
		tagSHA := runGit(t, dir, "rev-parse", "v1")
		if got := runGit(t, dir, "cat-file", "-t", tagSHA); got != "tag" {
			t.Fatalf("tag type = %q", got)
		}

		brief := writeBrief(t, dir, base)
		receipt := filepath.Join(dir, "receipt-tag.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: tagSHA})), 0o644); err != nil {
			t.Fatal(err)
		}
		c1, _, e1 := runCheckCli(receipt, "--repo", dir, "--brief", brief)
		if c1 != 1 || !strings.Contains(e1, "check:not-a-commit") {
			t.Fatalf("receipt-tag: code=%d stderr=%q", c1, e1)
		}

		reportPath := filepath.Join(dir, "report-tag.md")
		if err := os.WriteFile(reportPath, []byte(makeReportBlock(reportFields{verdict: "PASS", checkedAt: tagSHA})), 0o644); err != nil {
			t.Fatal(err)
		}
		c2, _, e2 := runCheckCli(reportPath, "--report", "--repo", dir, "--expect", head)
		if c2 != 1 || !strings.Contains(e2, "check:not-a-commit") {
			t.Fatalf("report-tag: code=%d stderr=%q", c2, e2)
		}

		tagBaseBrief := writeBrief(t, dir, tagSHA)
		goodReceipt := filepath.Join(dir, "receipt-good.md")
		if err := os.WriteFile(goodReceipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: head})), 0o644); err != nil {
			t.Fatal(err)
		}
		c3, _, e3 := runCheckCli(goodReceipt, "--repo", dir, "--brief", tagBaseBrief)
		if c3 != 1 || !strings.Contains(e3, "check:not-a-commit") {
			t.Fatalf("tag-base: code=%d stderr=%q", c3, e3)
		}
	})

	// TS: autoloop-check-bypass.test.ts :: "rejects short 7-char sha in receipt commit: with check:block-value (I4)"
	t.Run("rejects short 7-char sha in receipt commit: with check:block-value (I4)", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: valid")
		shortHead := runGit(t, dir, "rev-parse", "--short=7", "HEAD")
		brief := writeBrief(t, dir, base)
		receipt := filepath.Join(dir, "receipt-short.md")
		if err := os.WriteFile(receipt, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "bun test 0", commit: shortHead})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(receipt, "--repo", dir, "--brief", brief)
		if code != 1 || !strings.Contains(stderr, "check:block-value") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// TS: autoloop-check-bypass.test.ts :: "resolves short --expect sha to full sha when comparing against full checked-at (I4)"
	t.Run("resolves short --expect sha to full sha when comparing against full checked-at (I4)", func(t *testing.T) {
		dir, _ := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: valid")
		fullHead := runGit(t, dir, "rev-parse", "HEAD")
		shortHead := runGit(t, dir, "rev-parse", "--short=7", "HEAD")
		reportPath := filepath.Join(dir, "report-short-expect.md")
		if err := os.WriteFile(reportPath, []byte(makeReportBlock(reportFields{verdict: "PASS", checkedAt: fullHead})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runCheckCli(reportPath, "--report", "--repo", dir, "--expect", shortHead)
		if code != 0 || !strings.Contains(stdout, "OK:") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	// TS: autoloop-check-bypass.test.ts :: "rejects check --report without --expect with check:no-expect (I4)"
	t.Run("rejects check --report without --expect with check:no-expect (I4)", func(t *testing.T) {
		dir, _ := makeRepo(t)
		head := runGit(t, dir, "rev-parse", "HEAD")
		reportPath := filepath.Join(dir, "report.md")
		if err := os.WriteFile(reportPath, []byte(makeReportBlock(reportFields{verdict: "PASS", checkedAt: head})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(reportPath, "--report", "--repo", dir)
		if code != 1 || !strings.Contains(stderr, "check:no-expect") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("accepts arrow checks with trailing flag and enforces report checks on PASS", func(t *testing.T) {
		dir, base := makeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "own", "a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "own/a.ts")
		runGit(t, dir, "commit", "-q", "-m", "feat: arrow checks")
		head := runGit(t, dir, "rev-parse", "HEAD")
		brief := writeBrief(t, dir, base)

		arrowRec := filepath.Join(dir, "receipt-arrow.md")
		if err := os.WriteFile(arrowRec, []byte(makeReceiptBlock(receiptFields{
			changed: "own/a.ts",
			checks:  "./bin/uta --help => 0; make check => 0",
			commit:  head,
		})), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, stdout, stderr := runCheckCli(arrowRec, "--repo", dir, "--brief", brief); code != 0 || !strings.Contains(stdout, "OK:") {
			t.Fatalf("arrow receipt: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		passNoChecks := filepath.Join(dir, "report-pass-no-checks.md")
		if err := os.WriteFile(passNoChecks, []byte(makeReportBlock(reportFields{
			verdict:    "PASS",
			checkedAt:  head,
			omitChecks: true,
		})), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runCheckCli(passNoChecks, "--report", "--repo", dir, "--expect", head); code != 1 || !strings.Contains(stderr, "check:pass-no-checks:") {
			t.Fatalf("PASS no checks: code=%d stderr=%q", code, stderr)
		}

		passBadChecks := filepath.Join(dir, "report-pass-bad-checks.md")
		if err := os.WriteFile(passBadChecks, []byte(makeReportBlock(reportFields{
			verdict:   "PASS",
			checkedAt: head,
			checks:    "./bin/uta --help => nope",
		})), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runCheckCli(passBadChecks, "--report", "--repo", dir, "--expect", head); code != 1 || !strings.Contains(stderr, "check:block-value:") {
			t.Fatalf("PASS bad checks: code=%d stderr=%q", code, stderr)
		}

		failNoChecks := filepath.Join(dir, "report-fail-no-checks.md")
		if err := os.WriteFile(failNoChecks, []byte(makeReportBlock(reportFields{
			verdict:    "FAIL",
			checkedAt:  head,
			findings:   "1",
			omitChecks: true,
		}, "own/a.ts:1 — broken — fix it")), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runCheckCli(failNoChecks, "--report", "--repo", dir, "--expect", head); code != 1 || !strings.HasPrefix(strings.TrimSpace(stderr), "check:fail-exits-zero:") {
			t.Fatalf("FAIL no checks: code=%d stderr=%q", code, stderr)
		}

		// Parity cases: CLI check for legacy report checks, short --expect with report checks, bad arrow exit 9, and A1 mixed report without checks.
		shortHead := runGit(t, dir, "rev-parse", "--short=7", "HEAD")
		arrowBadExit := filepath.Join(dir, "receipt-arrow-bad-exit.md")
		if err := os.WriteFile(arrowBadExit, []byte(makeReceiptBlock(receiptFields{
			changed: "own/a.ts",
			checks:  "./bin/uta --help => 9",
			commit:  head,
		})), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runCheckCli(arrowBadExit, "--repo", dir, "--brief", brief); code != 1 || !strings.Contains(stderr, "check:block-value:") {
			t.Fatalf("arrow bad exit 9: code=%d stderr=%q", code, stderr)
		}

		repLegacy := filepath.Join(dir, "report-legacy-checks.md")
		if err := os.WriteFile(repLegacy, []byte(makeReportBlock(reportFields{
			verdict:   "PASS",
			checkedAt: head,
			checks:    "make check 0",
		})), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, stdout, stderr := runCheckCli(repLegacy, "--report", "--repo", dir, "--expect", shortHead); code != 0 || stderr != "" || !strings.Contains(stdout, "OK:") {
			t.Fatalf("report legacy checks + short expect: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		mixedNoChecks := filepath.Join(dir, "mixed-no-checks.md")
		mixedContent := makeReceiptBlock(receiptFields{changed: "own/a.ts", checks: "make check 0", commit: head}) + "\n" +
			makeReportBlock(reportFields{verdict: "PASS", checkedAt: head, omitChecks: true})
		if err := os.WriteFile(mixedNoChecks, []byte(mixedContent), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runCheckCli(mixedNoChecks, "--report", "--repo", dir, "--expect", head); code != 1 || !strings.Contains(stderr, "check:report-as-receipt:") || !strings.Contains(stderr, "check:pass-no-checks:") {
			t.Fatalf("mixed no checks report: code=%d stderr=%q", code, stderr)
		}
	})
}

func TestCheckUsageErrorsAndFakeRunner(t *testing.T) {
	t.Run("missing file returns exit 2", func(t *testing.T) {
		code, _, stderr := runCheckCli(filepath.Join(t.TempDir(), "nope.md"))
		if code != cli.ExitUsage || !strings.Contains(stderr, "receipt not found") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("missing brief returns exit 2", func(t *testing.T) {
		dir := t.TempDir()
		rec := filepath.Join(dir, "r.md")
		if err := os.WriteFile(rec, []byte(makeReceiptBlock(receiptFields{})), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckCli(rec, "--brief", filepath.Join(dir, "missing-brief.md"))
		if code != cli.ExitUsage || !strings.Contains(stderr, "brief not found") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("missing positional path returns exit 2", func(t *testing.T) {
		code, _, stderr := runCheckCli()
		if code != cli.ExitUsage || !strings.Contains(stderr, "check needs a path") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("flag parse errors emit cli:bad-args and exit 2", func(t *testing.T) {
		cases := []struct {
			name string
			args []string
		}{
			{name: "check --expect missing value", args: []string{"check", "x", "--expect"}},
			{name: "check --brief missing value", args: []string{"check", "x", "--brief"}},
			{name: "check --repo missing value", args: []string{"check", "x", "--repo"}},
			{name: "check unknown flag", args: []string{"check", "x", "--no-such-flag"}},
			{name: "packet --task missing value", args: []string{"packet", "--task"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				code, _, stderr := runLoopCmd(&cli.Env{}, tc.args...)
				if code != cli.ExitUsage {
					t.Fatalf("code=%d, want %d (stderr=%q)", code, cli.ExitUsage, stderr)
				}
				if !strings.HasPrefix(stderr, "cli:bad-args: ") {
					t.Fatalf("stderr=%q, want prefix %q", stderr, "cli:bad-args: ")
				}
			})
		}
	})

	t.Run("help flag still exits 0", func(t *testing.T) {
		code, stdout, stderr := runCheckCli("--help")
		if code != cli.ExitOK || !strings.Contains(stdout, "check <file>") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("uses injected sys.FakeRunner", func(t *testing.T) {
		dir := t.TempDir()
		rec := filepath.Join(dir, "r.md")
		if err := os.WriteFile(rec, []byte(makeReceiptBlock(receiptFields{changed: "own/a.ts", commit: shaA})), 0o644); err != nil {
			t.Fatal(err)
		}
		brief := writeBrief(t, dir, shaA)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--verify", "HEAD"), Result: sys.Result{Stdout: shaA + "\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "cat-file", "-t", shaA), Result: sys.Result{Stdout: "commit\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--verify", shaA), Result: sys.Result{Stdout: shaA + "\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "merge-base", "--is-ancestor", shaA, shaA), Result: sys.Result{ExitCode: 0}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "diff", "--no-renames", "--name-only", "-z", shaA+".."+shaA), Result: sys.Result{Stdout: "own/a.ts\x00"}})

		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake}, "check", rec, "--repo", dir, "--brief", brief)
		if code != 0 || !strings.Contains(stdout, "OK:") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if len(fake.Calls()) == 0 {
			t.Fatal("expected FakeRunner to record git calls")
		}
	})
}

func TestPacketCommand(t *testing.T) {
	t.Run("empty workstation prints nothing waits on the owner and [] in json", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "platform.toml"), []byte("[group]\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{RootDir: root}, "packet")
		if code != 0 || strings.TrimSpace(stdout) != "nothing waits on the owner" {
			t.Fatalf("text code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		codeJ, stdoutJ, stderrJ := runLoopCmd(&cli.Env{RootDir: root}, "packet", "--json")
		if codeJ != 0 || strings.TrimSpace(stdoutJ) != "[]" {
			t.Fatalf("json code=%d stdout=%q stderr=%q", codeJ, stdoutJ, stderrJ)
		}
	})

	t.Run("collects waiting receipts and filters by --task", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "platform.toml"), []byte("[group]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, task := range []string{"alpha", "beta"} {
			if err := os.MkdirAll(filepath.Join(root, ".tmp", task, "loop"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(
				filepath.Join(root, ".tmp", task, "loop", "round-1.md"),
				[]byte(makeReceiptBlock(receiptFields{verdict: "waiting", commit: "none", checks: "none", ask: "choose " + task})),
				0o644,
			); err != nil {
				t.Fatal(err)
			}
		}

		code, stdout, _ := runLoopCmd(&cli.Env{RootDir: root}, "packet", "--task", "beta", "--json")
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		var list []looppkg.Receipt
		if err := json.Unmarshal([]byte(stdout), &list); err != nil {
			t.Fatalf("invalid json %q: %v", stdout, err)
		}
		if len(list) != 1 || list[0].Ask != "choose beta" {
			t.Fatalf("list = %+v", list)
		}
	})
}
