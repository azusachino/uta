package loop_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

func hasPrefix(items []string, prefix string) bool {
	for _, s := range items {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func TestVerifyReceipt(t *testing.T) {
	// TS: autoloop-receipt.test.ts :: "accepts a done receipt with zero exit codes and an existing commit"
	t.Run("accepts a done receipt with zero exit codes and an existing commit", func(t *testing.T) {
		parsed := loop.ParseReceipt("/x/round-1.md", makeReceiptBlock(receiptFields{checks: "make check 0; make test 0", commit: shaA}))
		if len(parsed.ParseErrors) != 0 {
			t.Fatalf("unexpected ParseErrors: %v", parsed.ParseErrors)
		}
		if w := loop.Waiting([]loop.Receipt{parsed}); len(w) != 0 {
			t.Fatalf("Waiting = %+v, want empty", w)
		}
		issues := loop.VerifyReceipt(parsed, loop.VerifyOptions{
			CommitExists: func(sha string) bool { return sha == shaA },
		})
		if len(issues) != 0 {
			t.Fatalf("VerifyReceipt = %v, want empty", issues)
		}
	})

	// TS: autoloop-receipt.test.ts :: "rejects done receipts with missing commit, non-zero checks, comma-separated checks, or flag-ending 0"
	t.Run("rejects done receipts with missing commit, non-zero checks, comma-separated checks, or flag-ending 0", func(t *testing.T) {
		bad := loop.ParseReceipt("/x/round-2.md", makeReceiptBlock(receiptFields{checks: "make check 1", commit: "none"}))
		issues := loop.VerifyReceipt(bad, loop.VerifyOptions{CommitExists: func(string) bool { return false }})
		if len(issues) != 2 || !hasPrefix(issues, "check:missing-commit") || !hasPrefix(issues, "check:failed-checks") {
			t.Fatalf("bad issues = %v", issues)
		}

		semi := loop.ParseReceipt("/x/round-2b.md", makeReceiptBlock(receiptFields{checks: "make check 1; make test 0"}))
		issuesSemi := loop.VerifyReceipt(semi, loop.VerifyOptions{CommitExists: func(string) bool { return true }})
		if !hasPrefix(issuesSemi, "check:failed-checks") {
			t.Fatalf("semi issues = %v, want check:failed-checks", issuesSemi)
		}

		comma := loop.ParseReceipt("/x/round-2d.md", makeReceiptBlock(receiptFields{checks: "make check 1, make test 0"}))
		issuesComma := loop.VerifyReceipt(comma, loop.VerifyOptions{CommitExists: func(string) bool { return true }})
		if !hasPrefix(issuesComma, "check:block-value") {
			t.Fatalf("comma issues = %v, want check:block-value", issuesComma)
		}

		flagZero := loop.ParseReceipt("/x/round-2c.md", makeReceiptBlock(receiptFields{checks: "hc read --lines 0"}))
		issuesFlag := loop.VerifyReceipt(flagZero, loop.VerifyOptions{CommitExists: func(string) bool { return true }})
		if !hasPrefix(issuesFlag, "check:block-value") {
			t.Fatalf("flagZero issues = %v, want check:block-value", issuesFlag)
		}
	})

	// TS: autoloop-receipt.test.ts :: "rejects a commit that does not exist in git"
	t.Run("rejects a commit that does not exist in git", func(t *testing.T) {
		parsed := loop.ParseReceipt("/x/round-3.md", makeReceiptBlock(receiptFields{commit: shaDead}))
		got := loop.VerifyReceipt(parsed, loop.VerifyOptions{CommitExists: func(string) bool { return false }})
		want := []string{loop.CodeCommitNotFound + ": commit does not exist in repo: " + shaDead}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got = %v, want %v", got, want)
		}
	})

	// TS: autoloop-receipt.test.ts :: "allows progress/waiting receipts without a commit"
	t.Run("allows progress/waiting receipts without a commit", func(t *testing.T) {
		parsed := loop.ParseReceipt("/x/round-4.md", makeReceiptBlock(receiptFields{checks: "make check 1", commit: "none", verdict: "waiting", ask: "pick A or B?"}))
		got := loop.VerifyReceipt(parsed, loop.VerifyOptions{CommitExists: func(string) bool { return false }})
		if len(got) != 0 {
			t.Fatalf("got = %v, want empty", got)
		}
	})

	// TS: autoloop-receipt.test.ts :: "enforces owns, deny, multi-segment ** globs, base commit, and strict scope block"
	t.Run("enforces owns, deny, multi-segment ** globs, base commit, and strict scope block", func(t *testing.T) {
		scope := loop.ParseBriefScope("# Brief\n\n## Where\n" + makeScopeBlock(scopeFields{
			base: shaB,
			owns: "tools/**/*.ts",
			deny: ".agents/agents/**, docs/**/*.md",
		}))
		if len(scope.ParseErrors) != 0 {
			t.Fatalf("unexpected scope ParseErrors: %v", scope.ParseErrors)
		}
		if scope.BaseCommit != shaB {
			t.Fatalf("BaseCommit = %q, want %q", scope.BaseCommit, shaB)
		}
		if !reflect.DeepEqual(scope.Owns, []string{"tools/**/*.ts"}) {
			t.Fatalf("Owns = %v", scope.Owns)
		}
		if !reflect.DeepEqual(scope.DoNotTouch, []string{".agents/agents/**", "docs/**/*.md"}) {
			t.Fatalf("DoNotTouch = %v", scope.DoNotTouch)
		}
		for _, tc := range []struct {
			path string
			rule string
		}{
			{"tools/a/b/c.ts", "tools/**/*.ts"},
			{"tools/autoloop.ts", "tools/**/*.ts"},
			{".agents/agents/writer.md", ".agents/agents/**"},
			{"docs/decisions/a/b.md", "docs/**/*.md"},
			{"a/b/c.ts", "**"},
		} {
			if !loop.MatchesScopeRule(tc.path, tc.rule) {
				t.Fatalf("MatchesScopeRule(%q, %q) = false, want true", tc.path, tc.rule)
			}
		}

		parsed := loop.ParseReceipt("/x/round-5.md", makeReceiptBlock(receiptFields{changed: "tools/autoloop.ts"}))
		var seenBase string
		issues := loop.VerifyReceipt(parsed, loop.VerifyOptions{
			CommitExists: func(string) bool { return true },
			CommitFiles: func(_ string, base string) ([]string, bool) {
				seenBase = base
				return []string{"tools/autoloop.ts", "tools/tests/autoloop.test.ts"}, true
			},
			Scope:        &scope,
			RequireScope: true,
		})
		if len(issues) != 0 || seenBase != shaB {
			t.Fatalf("issues = %v, seenBase = %q", issues, seenBase)
		}

		drift := loop.VerifyReceipt(parsed, loop.VerifyOptions{
			CommitExists: func(string) bool { return true },
			CommitFiles: func(string, string) ([]string, bool) {
				return []string{"tools/autoloop.ts", ".agents/agents/writer.md"}, true
			},
			Scope: &scope,
		})
		if !hasPrefix(drift, "check:rename-hides-deny") || !hasPrefix(drift, "check:outside-owns") {
			t.Fatalf("drift = %v", drift)
		}

		badScope := loop.ParseBriefScope(makeScopeBlock(scopeFields{owns: "<paths>", deny: "<none>"}))
		unfilled := loop.VerifyReceipt(parsed, loop.VerifyOptions{
			CommitExists: func(string) bool { return true },
			Scope:        &badScope,
			RequireScope: true,
		})
		if !hasPrefix(unfilled, "check:block-value") {
			t.Fatalf("unfilled = %v, want check:block-value", unfilled)
		}
	})
}

func TestReceiptsAndPacket(t *testing.T) {
	waitingReceipt := makeReceiptBlock(receiptFields{
		changed: "src/a.ts",
		checks:  "make check 0",
		commit:  shaA,
		verdict: "waiting",
		next:    "none",
		ask:     "adopt option B or keep A?",
	})

	// TS: autoloop-receipt.test.ts :: "keeps the ask and the verdict from a strict receipt block"
	t.Run("keeps the ask and the verdict from a strict receipt block", func(t *testing.T) {
		parsed := loop.ParseReceipt("/x/round-3.md", waitingReceipt)
		if len(parsed.ParseErrors) != 0 {
			t.Fatalf("ParseErrors = %v", parsed.ParseErrors)
		}
		if parsed.Verdict != "waiting" || !strings.Contains(parsed.Ask, "option B") {
			t.Fatalf("parsed = %+v", parsed)
		}
	})

	// TS: autoloop-receipt.test.ts :: 'drops an ask that is "none"'
	t.Run("drops an ask that is none", func(t *testing.T) {
		parsed := loop.ParseReceipt("/x/round-1.md", makeReceiptBlock(receiptFields{verdict: "done", ask: "none"}))
		if parsed.Ask != "" {
			t.Fatalf("Ask = %q, want empty", parsed.Ask)
		}
	})

	// TS: autoloop-receipt.test.ts :: "finds receipts under .tmp/<task>/loop and uses latest round per task in waiting() (I6)"
	t.Run("finds receipts under .tmp/<task>/loop and uses latest round per task in waiting() (I6)", func(t *testing.T) {
		root := t.TempDir()
		for _, task := range []string{"beta-15", "beta-16"} {
			if err := os.MkdirAll(filepath.Join(root, ".tmp", task, "loop"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(root, ".tmp", "beta-15", "loop", "round-1.md"), []byte(waitingReceipt), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".tmp", "beta-15", "loop", "round-2.md"), []byte(makeReceiptBlock(receiptFields{verdict: "done", ask: "none"})), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".tmp", "beta-15", "loop", "notes.md"), []byte(waitingReceipt), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".tmp", "beta-16", "loop", "round-1.md"), []byte(waitingReceipt), 0o644); err != nil {
			t.Fatal(err)
		}

		all := loop.Receipts(os.DirFS(root), root, "")
		if len(all) != 3 {
			t.Fatalf("len(all) = %d, want 3", len(all))
		}
		pending := loop.Waiting(all)
		if len(pending) != 1 || !strings.Contains(pending[0].File, "beta-16") {
			t.Fatalf("pending = %+v, want only beta-16", pending)
		}
		if rendered := loop.RenderPacket(pending, root); !strings.Contains(rendered, "option B") {
			t.Fatalf("RenderPacket = %q, want option B", rendered)
		}
	})

	// TS: autoloop-receipt.test.ts :: "finds receipts for one task only"
	t.Run("finds receipts for one task only", func(t *testing.T) {
		root := t.TempDir()
		for _, task := range []string{"a", "b"} {
			if err := os.MkdirAll(filepath.Join(root, ".tmp", task, "loop"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".tmp", task, "loop", "round-1.md"), []byte(makeReceiptBlock(receiptFields{verdict: "waiting", commit: "none", ask: "yes?"})), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if all := loop.Receipts(os.DirFS(root), root, ""); len(all) != 2 {
			t.Fatalf("len(all) = %d, want 2", len(all))
		}
		onlyA := loop.Receipts(os.DirFS(root), root, "a")
		if len(onlyA) != 1 || onlyA[0].File != filepath.Join(root, ".tmp", "a", "loop", "round-1.md") {
			t.Fatalf("onlyA = %+v", onlyA)
		}
		if missing := loop.Receipts(os.DirFS(root), root, "missing"); len(missing) != 0 {
			t.Fatalf("missing = %+v, want empty", missing)
		}
	})
}

func TestBriefScopeStrictParsing(t *testing.T) {
	// TS: autoloop-receipt.test.ts :: "ignores prose outside the ```scope block and rejects briefs without a ```scope block"
	t.Run("ignores prose outside the ```scope block and rejects briefs without a ```scope block", func(t *testing.T) {
		withProse := loop.ParseBriefScope("# Lane brief: task\n\nSlice 2 continues from base commit `69592adabe355f6be82c46ae8c5e90db0da7184b`.\n- Owns: `anything/**`\n- Do not touch: none\n\n" +
			makeScopeBlock(scopeFields{base: "7e951993237aa3a3b71ec851f76c66cea804e57f", owns: "own/**", deny: "deny/**"}) + "\n")
		if len(withProse.ParseErrors) != 0 {
			t.Fatalf("ParseErrors = %v", withProse.ParseErrors)
		}
		if withProse.BaseCommit != "7e951993237aa3a3b71ec851f76c66cea804e57f" ||
			!reflect.DeepEqual(withProse.Owns, []string{"own/**"}) ||
			!reflect.DeepEqual(withProse.DoNotTouch, []string{"deny/**"}) {
			t.Fatalf("withProse = %+v", withProse)
		}

		noBlock := loop.ParseBriefScope("# Brief\nSlice 1 landed; base commit `69592adabe355f6be82c46ae8c5e90db0da7184b`.\n- Owns: `own/**`\n- Do not touch: `deny/**`\n")
		if !hasPrefix(noBlock.ParseErrors, "check:block-missing") {
			t.Fatalf("noBlock.ParseErrors = %v", noBlock.ParseErrors)
		}
	})

	// TS: autoloop-receipt.test.ts :: "rejects bullet lists, blank lines, indented keys, and unicode bullets inside ```scope (verify-1 findings 1-2, verify-2 findings 2-3)"
	t.Run("rejects bullet lists, blank lines, indented keys, and unicode bullets inside ```scope (verify-1 findings 1-2, verify-2 findings 2-3)", func(t *testing.T) {
		for _, text := range []string{
			"```scope\nbase: 69592adabe355f6be82c46ae8c5e90db0da7184b\nowns: own/**\ndeny:\n\n  - own/x.md\n```\n",
			"```scope\nbase: 69592adabe355f6be82c46ae8c5e90db0da7184b\nowns: own/**\n  deny: deny/**\n```\n",
			"```scope\nbase: 69592adabe355f6be82c46ae8c5e90db0da7184b\nowns: own/**\ndeny:\n• deny/**\n```\n",
		} {
			s := loop.ParseBriefScope(text)
			if !hasPrefix(s.ParseErrors, "check:block-key") {
				t.Fatalf("ParseErrors = %v for %q, want check:block-key", s.ParseErrors, text)
			}
		}
	})

	// TS: autoloop-receipt.test.ts :: "rejects placeholders, empty/none owns, short base sha, and duplicate blocks in ```scope"
	t.Run("rejects placeholders, empty/none owns, short base sha, and duplicate blocks in ```scope", func(t *testing.T) {
		mixed := loop.ParseBriefScope(makeScopeBlock(scopeFields{deny: "<sibling>, own/secret.ts, <other>"}))
		if !hasPrefix(mixed.ParseErrors, "check:block-value") {
			t.Fatalf("mixed = %v", mixed.ParseErrors)
		}
		ownsNone := loop.ParseBriefScope(makeScopeBlock(scopeFields{owns: "none"}))
		if !hasPrefix(ownsNone.ParseErrors, "check:block-value") {
			t.Fatalf("ownsNone = %v", ownsNone.ParseErrors)
		}
		shortBase := loop.ParseBriefScope(makeScopeBlock(scopeFields{base: "ef50811"}))
		if !hasPrefix(shortBase.ParseErrors, "check:block-value") {
			t.Fatalf("shortBase = %v", shortBase.ParseErrors)
		}
		dupScope := loop.ParseBriefScope(makeScopeBlock(scopeFields{}) + "\n" + makeScopeBlock(scopeFields{}))
		if !hasPrefix(dupScope.ParseErrors, "check:block-duplicate") {
			t.Fatalf("dupScope = %v", dupScope.ParseErrors)
		}
	})
}

func TestChecksStrictParsing(t *testing.T) {
	okCommit := loop.VerifyOptions{CommitExists: func(string) bool { return true }}

	// TS: autoloop-receipt.test.ts :: "rejects checks: with no command, empty entries, or comma separator with check:block-value"
	t.Run("rejects checks: with no command, empty entries, or comma separator with check:block-value", func(t *testing.T) {
		for _, val := range []string{",", ";", ", ;", "make check 0; ", "; make check 0", "make check 1, make test 0"} {
			r := loop.ParseReceipt("/x/round-1.md", makeReceiptBlock(receiptFields{checks: val}))
			issues := loop.VerifyReceipt(r, okCommit)
			if !hasPrefix(issues, "check:block-value") {
				t.Fatalf("val %q -> issues = %v, want check:block-value", val, issues)
			}
		}
	})

	// TS: autoloop-receipt.test.ts :: "rejects non-key lines after checks: across a blank line or with unknown keys with check:block-key"
	t.Run("rejects non-key lines after checks: across a blank line or with unknown keys with check:block-key", func(t *testing.T) {
		blankLine := loop.ParseReceipt("/x/round-2a.md", "```receipt\nchanged: own/a.ts\nchecks: make check 0\n\n- make validate 2\ncommit: "+shaA+"\nverdict: done\nnext: none\nask: none\n```\n")
		if issues := loop.VerifyReceipt(blankLine, okCommit); !hasPrefix(issues, "check:block-key") {
			t.Fatalf("blankLine = %v", issues)
		}

		colonLine := loop.ParseReceipt("/x/round-2b.md", "```receipt\nchanged: own/a.ts\nchecks: make check 0\nmake-validate: 2\ncommit: "+shaA+"\nverdict: done\nnext: none\nask: none\n```\n")
		if issues := loop.VerifyReceipt(colonLine, okCommit); !hasPrefix(issues, "check:block-key") {
			t.Fatalf("colonLine = %v", issues)
		}
	})

	// TS: autoloop-receipt.test.ts :: "rejects # inside checks: with check:block-value and repeated checks: with check:block-key (verify-1 finding 3)"
	t.Run("rejects # inside checks: with check:block-value and repeated checks: with check:block-key (verify-1 finding 3)", func(t *testing.T) {
		hashInChecks := loop.ParseReceipt("/x/round-2c.md", makeReceiptBlock(receiptFields{checks: "make check 0 # make validate 2"}))
		if issues := loop.VerifyReceipt(hashInChecks, okCommit); !hasPrefix(issues, "check:block-value") {
			t.Fatalf("hashInChecks = %v", issues)
		}

		dupChecks := loop.ParseReceipt("/x/round-dup.md", "```receipt\nchanged: own/a.ts\nchecks: make check 0\nchecks: make validate 2\ncommit: "+shaA+"\nverdict: done\nnext: none\nask: none\n```\n")
		if issues := loop.VerifyReceipt(dupChecks, okCommit); !hasPrefix(issues, "check:block-key") {
			t.Fatalf("dupChecks = %v", issues)
		}
	})
}

func TestMatchesScopeRuleDoublestarEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		rule string
		want bool
	}{
		{name: "double-star matches bare dir", path: "docs", rule: "docs/**", want: true},
		{name: "braces expand", path: "tools/a.ts", rule: "tools/{a,b}.ts", want: true},
		{name: "braces miss non-member", path: "tools/{a,b}.ts", rule: "tools/{a,b}.ts", want: false},
		{name: "question mark glob", path: "tools/a.ts", rule: "tools/?.ts", want: true},
		{name: "unclosed class fails closed", path: "tools/[a.ts", rule: "tools/[a*", want: false},
		{name: "backslash escapes star", path: "tools/*", rule: `tools/\*`, want: true},
		{name: "backslash not literal", path: `tools/\a.ts`, rule: `tools/\*`, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loop.MatchesScopeRule(tc.path, tc.rule); got != tc.want {
				t.Fatalf("MatchesScopeRule(%q, %q) = %v, want %v", tc.path, tc.rule, got, tc.want)
			}
		})
	}
}

func TestChecksArrowAndLegacySyntax(t *testing.T) {
	okCommit := loop.VerifyOptions{CommitExists: func(string) bool { return true }}

	for _, tc := range []struct {
		name        string
		checks      string
		verdict     string
		wantEntries []loop.CheckEntry
		wantCode    string
	}{
		{
			name:        "legacy entry passes",
			checks:      "make check 0; make test 0",
			wantEntries: []loop.CheckEntry{{Command: "make check", ExitCode: 0}, {Command: "make test", ExitCode: 0}},
		},
		{
			name:        "arrow entry passes",
			checks:      "make check => 0; make test => 0",
			wantEntries: []loop.CheckEntry{{Command: "make check", ExitCode: 0}, {Command: "make test", ExitCode: 0}},
		},
		{
			name:        "arrow entry ending in flag passes",
			checks:      "./bin/uta --help => 0",
			wantEntries: []loop.CheckEntry{{Command: "./bin/uta --help", ExitCode: 0}},
		},
		{
			name:        "arrow entry ending in flag and integer arg passes",
			checks:      "hc read --lines 5 => 0",
			wantEntries: []loop.CheckEntry{{Command: "hc read --lines 5", ExitCode: 0}},
		},
		{
			name:        "mixed legacy and arrow entries pass",
			checks:      "make check 0; ./bin/uta --help => 0",
			wantEntries: []loop.CheckEntry{{Command: "make check", ExitCode: 0}, {Command: "./bin/uta --help", ExitCode: 0}},
		},
		{
			name:     "legacy entry ending in flag arg still fails",
			checks:   "./bin/uta --help 0",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "arrow entry with non-integer exit fails",
			checks:   "./bin/uta --help => ok",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "arrow entry with exit code above 3 fails",
			checks:   "./bin/uta --help => 4",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "arrow entry with negative exit code fails",
			checks:   "./bin/uta --help => -1",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "arrow entry missing exit code fails",
			checks:   "./bin/uta --help => ",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "arrow entry missing command fails",
			checks:   "=> 0",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "arrow entry with non-zero exit fails done verdict",
			checks:   "./bin/uta --help => 2",
			verdict:  "done",
			wantCode: loop.CodeFailedChecks,
		},
		{
			name:        "arrow entry with non-zero exit passes waiting verdict",
			checks:      "./bin/uta --help => 3",
			verdict:     "waiting",
			wantEntries: []loop.CheckEntry{{Command: "./bin/uta --help", ExitCode: 3}},
		},
		{
			name:        "arrow entry with # inside quoted subtest selector passes and preserves literal command",
			checks:      "go test -run 'TestX/case#27a' ./p => 0",
			wantEntries: []loop.CheckEntry{{Command: "go test -run 'TestX/case#27a' ./p", ExitCode: 0}},
		},
		{
			name:        "arrow entry with # inside unquoted token passes",
			checks:      "go test -run TestX/case#27a ./p => 0",
			wantEntries: []loop.CheckEntry{{Command: "go test -run TestX/case#27a ./p", ExitCode: 0}},
		},
		{
			name:        "legacy entry with # inside quoted subtest selector passes",
			checks:      "go test -run 'TestX/case#27a' ./p 0",
			wantEntries: []loop.CheckEntry{{Command: "go test -run 'TestX/case#27a' ./p", ExitCode: 0}},
		},
		{
			name:        "quoted # preceded by whitespace passes in double quotes",
			checks:      `echo "a # b" => 0`,
			wantEntries: []loop.CheckEntry{{Command: `echo "a # b"`, ExitCode: 0}},
		},
		{
			name:        "quoted # preceded by whitespace passes in single quotes",
			checks:      `echo 'a # b' => 0`,
			wantEntries: []loop.CheckEntry{{Command: `echo 'a # b'`, ExitCode: 0}},
		},
		{
			name:     "arrow entry with trailing # comment fails with check:block-value",
			checks:   "make check => 0 # note",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "# at start of entry fails with check:block-value",
			checks:   "# note",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "# at start of second entry fails with check:block-value",
			checks:   "make check => 0; # note",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "arrow entry cannot smuggle # after exit code without space",
			checks:   "make check => 0#note",
			wantCode: loop.CodeBlockValue,
		},
		{
			name:     "legacy entry cannot smuggle # after exit code without space",
			checks:   "make check 0#note",
			wantCode: loop.CodeBlockValue,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict := orDefault(tc.verdict, "done")
			commit := shaA
			ask := "none"
			if verdict == "waiting" {
				commit = "none"
				ask = "pick one?"
			}
			r := loop.ParseReceipt("/x/round-1.md", makeReceiptBlock(receiptFields{
				checks:  tc.checks,
				commit:  commit,
				verdict: verdict,
				ask:     ask,
			}))
			issues := loop.VerifyReceipt(r, okCommit)
			if tc.wantCode != "" {
				if !hasPrefix(issues, tc.wantCode+":") {
					t.Fatalf("issues = %v, want prefix %s:", issues, tc.wantCode)
				}
				return
			}
			if len(issues) != 0 {
				t.Fatalf("unexpected issues: %v", issues)
			}
			if !reflect.DeepEqual(r.CheckEntries, tc.wantEntries) {
				t.Fatalf("CheckEntries = %+v, want %+v", r.CheckEntries, tc.wantEntries)
			}
		})
	}
}
