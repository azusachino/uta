package loop_test

import (
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

func TestVerifierReports(t *testing.T) {
	const head = "7cf6f495b068244a0364ec42f50a618648d5f226"
	report := func(verdict, at string) loop.Report {
		return loop.ParseReport(makeReportBlock(reportFields{verdict: verdict, checkedAt: at, findings: "0", notChecked: "none"}))
	}

	// TS: autoloop-report.test.ts :: "a writer receipt is rejected as a report"
	t.Run("a writer receipt is rejected as a report", func(t *testing.T) {
		res := loop.VerifyReport(loop.ParseReport(makeReceiptBlock(receiptFields{commit: head})), loop.VerifyReportOptions{})
		if !hasPrefix(res, "check:report-as-receipt") || !hasPrefix(res, "check:block-missing") {
			t.Fatalf("res = %v", res)
		}
	})

	// TS: autoloop-report.test.ts :: "accepts a PASS at the lane head, rejects stale PASS and non-PASS verdicts"
	t.Run("accepts a PASS at the lane head, rejects stale PASS and non-PASS verdicts", func(t *testing.T) {
		if got := loop.VerifyReport(report("PASS", head), loop.VerifyReportOptions{CommitExists: func(string) bool { return true }, Head: head}); len(got) != 0 {
			t.Fatalf("PASS at head = %v", got)
		}
		if got := loop.VerifyReport(report("PASS", head), loop.VerifyReportOptions{CommitExists: func(string) bool { return true }, Head: strings.Repeat("f", 40)}); len(got) == 0 || !strings.Contains(got[0], "stale") {
			t.Fatalf("stale PASS = %v", got)
		}
		if got := loop.VerifyReport(report("FAIL", head), loop.VerifyReportOptions{CommitExists: func(string) bool { return true }, Head: strings.Repeat("f", 40)}); len(got) == 0 || !strings.HasPrefix(got[0], loop.CodeFailExitsZero) {
			t.Fatalf("FAIL = %v", got)
		}
		if got := loop.VerifyReport(report("UNPROVEN", head), loop.VerifyReportOptions{CommitExists: func(string) bool { return true }, Head: head}); len(got) == 0 || !strings.HasPrefix(got[0], loop.CodeFailExitsZero) {
			t.Fatalf("UNPROVEN = %v", got)
		}
	})

	// TS: autoloop-report.test.ts :: "rejects a short sha, a missing commit and an unknown verdict"
	t.Run("rejects a short sha, a missing commit and an unknown verdict", func(t *testing.T) {
		if got := loop.VerifyReport(report("PASS", "7cf6f49"), loop.VerifyReportOptions{}); len(got) == 0 || !strings.HasPrefix(got[0], "check:block-value") {
			t.Fatalf("short sha = %v", got)
		}
		if got := loop.VerifyReport(report("PASS", head), loop.VerifyReportOptions{CommitExists: func(string) bool { return false }}); len(got) == 0 || !strings.Contains(got[0], "does not exist") {
			t.Fatalf("missing commit = %v", got)
		}
		if got := loop.VerifyReport(report("LGTM", head), loop.VerifyReportOptions{}); len(got) == 0 || !strings.HasPrefix(got[0], "check:block-value") {
			t.Fatalf("unknown verdict = %v", got)
		}
	})
}

func TestVerifierReportStrictBlockIntegrity(t *testing.T) {
	const head = "bee60be58de5eee69f69d2a969059ac468ace75b"
	opts := loop.VerifyReportOptions{CommitExists: func(string) bool { return true }, Head: head}

	// TS: autoloop-report.test.ts :: "rejects duplicate keys, missing keys, uppercase keys, and duplicate blocks with check:block-*"
	t.Run("rejects duplicate keys, missing keys, uppercase keys, and duplicate blocks with check:block-*", func(t *testing.T) {
		twoVerdicts := loop.ParseReport("```report\nverdict: PASS\nverdict: FAIL\nchecked-at: " + head + "\nfindings: 0\nnot-checked: none\n```\n")
		if got := loop.VerifyReport(twoVerdicts, opts); !hasPrefix(got, "check:block-key") {
			t.Fatalf("twoVerdicts = %v", got)
		}
		missingCheckedAt := loop.ParseReport("```report\nverdict: PASS\nfindings: 0\nnot-checked: none\n```\n")
		if got := loop.VerifyReport(missingCheckedAt, opts); !hasPrefix(got, "check:block-key") {
			t.Fatalf("missingCheckedAt = %v", got)
		}
		uppercaseKey := loop.ParseReport("```report\nVERDICT: PASS\nchecked-at: " + head + "\nfindings: 0\nnot-checked: none\n```\n")
		if got := loop.VerifyReport(uppercaseKey, opts); !hasPrefix(got, "check:block-key") {
			t.Fatalf("uppercaseKey = %v", got)
		}
		dupBlocks := loop.ParseReport(makeReportBlock(reportFields{checkedAt: head}) + "\n" + makeReportBlock(reportFields{checkedAt: head}))
		if got := loop.VerifyReport(dupBlocks, opts); !hasPrefix(got, "check:block-duplicate") {
			t.Fatalf("dupBlocks = %v", got)
		}
	})

	// TS: autoloop-report.test.ts :: "rejects numberless findings:, mismatched finding count, and trailing text on checked-at (verify-2 findings 1 & 4)"
	t.Run("rejects numberless findings:, mismatched finding count, and trailing text on checked-at (verify-2 findings 1 & 4)", func(t *testing.T) {
		numberless := loop.ParseReport("```report\nverdict: PASS\nchecked-at: " + head + "\nfindings:\nnot-checked: none\nfinding: own/a.ts:1 — broken — fix it\n```\n")
		if got := loop.VerifyReport(numberless, opts); !hasPrefix(got, "check:block-value") {
			t.Fatalf("numberless = %v", got)
		}
		mismatch := loop.ParseReport(makeReportBlock(reportFields{verdict: "PASS", checkedAt: head, findings: "0", notChecked: "none"}, "own/a.ts:1 — broken — fix it"))
		if got := loop.VerifyReport(mismatch, opts); !hasPrefix(got, "check:block-value") {
			t.Fatalf("mismatch = %v", got)
		}
		trailingSha := loop.ParseReport(makeReportBlock(reportFields{verdict: "PASS", checkedAt: head + " verified by claude", findings: "0", notChecked: "none"}))
		if got := loop.VerifyReport(trailingSha, opts); !hasPrefix(got, "check:block-value") {
			t.Fatalf("trailingSha = %v", got)
		}
	})

	// TS: autoloop-report.test.ts :: "rejects PASS with findings > 0 with check:pass-with-findings"
	t.Run("rejects PASS with findings > 0 with check:pass-with-findings", func(t *testing.T) {
		withFindings := loop.ParseReport(makeReportBlock(
			reportFields{verdict: "PASS", checkedAt: head, findings: "2", notChecked: "none"},
			"a.ts:1 — broken — fix",
			"a.ts:2 — crash — guard",
		))
		if got := loop.VerifyReport(withFindings, opts); !hasPrefix(got, "check:pass-with-findings") {
			t.Fatalf("withFindings = %v", got)
		}
	})

	// TS: autoloop-report.test.ts :: "rejects PASS when not-checked says everything/all/nothing was run with check:pass-unchecked, but allows narrow caveats"
	t.Run("rejects PASS when not-checked says everything/all/nothing was run with check:pass-unchecked, but allows narrow caveats", func(t *testing.T) {
		for _, bad := range []string{"everything, nothing was run", "everything", "all", "nothing was run"} {
			rep := loop.ParseReport(makeReportBlock(reportFields{verdict: "PASS", checkedAt: head, findings: "0", notChecked: bad}))
			if got := loop.VerifyReport(rep, opts); !hasPrefix(got, "check:pass-unchecked") {
				t.Fatalf("bad=%q -> %v, want check:pass-unchecked", bad, got)
			}
		}
		for _, okVal := range []string{"none", "nothing relevant; both required checks ran (bun test, exit 0)", "e2e, no browser", "all browser tests skipped"} {
			rep := loop.ParseReport(makeReportBlock(reportFields{verdict: "PASS", checkedAt: head, findings: "0", notChecked: okVal}))
			if got := loop.VerifyReport(rep, opts); len(got) != 0 {
				t.Fatalf("okVal=%q -> %v, want empty", okVal, got)
			}
		}
	})
}

func TestVerifierReportChecks(t *testing.T) {
	const head = "bee60be58de5eee69f69d2a969059ac468ace75b"
	opts := loop.VerifyReportOptions{CommitExists: func(string) bool { return true }, Head: head}

	for _, tc := range []struct {
		name            string
		fields          reportFields
		finding         string
		wantParseErr    string
		wantVerifyCodes []string
		wantEntries     int
	}{
		{
			name:        "PASS with arrow checks succeeds",
			fields:      reportFields{verdict: "PASS", checkedAt: head, checks: "make check => 0; ./bin/uta --help => 0"},
			wantEntries: 2,
		},
		{
			name:        "PASS with legacy checks succeeds",
			fields:      reportFields{verdict: "PASS", checkedAt: head, checks: "make check 0"},
			wantEntries: 1,
		},
		{
			name:        "PASS with negative test exit in checks succeeds",
			fields:      reportFields{verdict: "PASS", checkedAt: head, checks: "make check => 0; ./bin/uta nope => 2"},
			wantEntries: 2,
		},
		{
			name:            "PASS without checks fails with check:pass-no-checks",
			fields:          reportFields{verdict: "PASS", checkedAt: head, omitChecks: true},
			wantVerifyCodes: []string{loop.CodePassNoChecks},
		},
		{
			name:            "PASS with checks: none fails with check:pass-no-checks",
			fields:          reportFields{verdict: "PASS", checkedAt: head, checks: "none"},
			wantVerifyCodes: []string{loop.CodePassNoChecks},
		},
		{
			name:            "PASS with malformed arrow exit fails with check:block-value",
			fields:          reportFields{verdict: "PASS", checkedAt: head, checks: "make check => bad"},
			wantParseErr:    loop.CodeBlockValue,
			wantVerifyCodes: []string{loop.CodeBlockValue},
		},
		{
			name:            "PASS with legacy flag-ending checks fails with check:block-value",
			fields:          reportFields{verdict: "PASS", checkedAt: head, checks: "./bin/uta --help 0"},
			wantParseErr:    loop.CodeBlockValue,
			wantVerifyCodes: []string{loop.CodeBlockValue},
		},
		{
			name:            "FAIL without checks still parses and emits only check:fail-exits-zero",
			fields:          reportFields{verdict: "FAIL", checkedAt: head, findings: "1", omitChecks: true},
			finding:         "own/a.ts:1 — broken — fix it",
			wantVerifyCodes: []string{loop.CodeFailExitsZero},
		},
		{
			name:            "UNPROVEN without checks still parses and emits only check:fail-exits-zero",
			fields:          reportFields{verdict: "UNPROVEN", checkedAt: head, findings: "1", omitChecks: true},
			finding:         "own/a.ts:1 — unclear — check",
			wantVerifyCodes: []string{loop.CodeFailExitsZero},
		},
		{
			name:            "FAIL with checks parses CheckEntries",
			fields:          reportFields{verdict: "FAIL", checkedAt: head, findings: "1", checks: "make test => 1"},
			finding:         "own/a.ts:1 — broken — fix it",
			wantVerifyCodes: []string{loop.CodeFailExitsZero},
			wantEntries:     1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var findings []string
			if tc.finding != "" {
				findings = append(findings, tc.finding)
			}
			rep := loop.ParseReport(makeReportBlock(tc.fields, findings...))
			if tc.wantParseErr != "" {
				if !hasPrefix(rep.ParseErrors, tc.wantParseErr+":") {
					t.Fatalf("ParseErrors = %v, want prefix %s:", rep.ParseErrors, tc.wantParseErr)
				}
			} else if len(rep.ParseErrors) != 0 {
				t.Fatalf("unexpected ParseErrors: %v", rep.ParseErrors)
			}
			if len(rep.CheckEntries) != tc.wantEntries {
				t.Fatalf("len(CheckEntries) = %d, want %d", len(rep.CheckEntries), tc.wantEntries)
			}
			issues := loop.VerifyReport(rep, opts)
			if len(tc.wantVerifyCodes) == 0 {
				if len(issues) != 0 {
					t.Fatalf("unexpected VerifyReport issues: %v", issues)
				}
				return
			}
			if len(issues) != len(tc.wantVerifyCodes) {
				t.Fatalf("issues = %v, want codes %v", issues, tc.wantVerifyCodes)
			}
			for _, code := range tc.wantVerifyCodes {
				if !hasPrefix(issues, code+":") {
					t.Fatalf("issues = %v, missing code %s:", issues, code)
				}
			}
		})
	}
}
