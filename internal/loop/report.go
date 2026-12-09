package loop

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ReportFinding represents one parsed `finding:` line from a verifier report.
type ReportFinding struct {
	Path string
	Line int
	What string
	Fix  string
}

// Report represents a parsed ```report block.
type Report struct {
	Verdict         string
	CheckedAt       string
	FindingsCount   *int
	NotChecked      string
	Checks          string
	CheckEntries    []CheckEntry
	Findings        []ReportFinding
	HasReceiptBlock bool
	ParseErrors     []string
}

var (
	reportVerdictRe    = regexp.MustCompile(`^(PASS|FAIL|UNPROVEN)$`)
	nonNegIntRe        = regexp.MustCompile(`^\d+$`)
	uncheckedEveryRe   = regexp.MustCompile(`(?i)\beverything\b`)
	uncheckedAllRe     = regexp.MustCompile(`(?i)^\s*all\s*(?:[,.;!]|$)`)
	uncheckedNothingRe = regexp.MustCompile(`(?i)\bnothing\s+(?:was\s+)?(?:run|checked)\b`)
)

func isPassUnchecked(notChecked string) bool {
	if notChecked == "" {
		return false
	}
	return uncheckedEveryRe.MatchString(notChecked) ||
		uncheckedAllRe.MatchString(notChecked) ||
		uncheckedNothingRe.MatchString(notChecked)
}

// ParseReport parses a strict ```report fenced block; prose outside the block is ignored.
func ParseReport(text string) Report {
	report := Report{Findings: []ReportFinding{}}
	if HasFencedBlock(text, BlockReceipt) {
		report.HasReceiptBlock = true
	}
	blk, _, _, errMsg := extractBlock(text, BlockReport)
	if errMsg != "" {
		report.ParseErrors = []string{errMsg}
		return report
	}
	values, repeated, parseErrors := parseStrictLines(BlockReport, blk.lines, []string{"verdict", "checked-at", "findings", "not-checked"}, []string{"checks"}, "finding")

	if verdict := values["verdict"]; verdict != "" {
		if !reportVerdictRe.MatchString(verdict) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: invalid 'verdict' '%s' (expected PASS|FAIL|UNPROVEN)", CodeBlockValue, verdict))
		} else {
			report.Verdict = verdict
		}
	}

	if checkedAt := values["checked-at"]; checkedAt != "" {
		if !fullSHARe.MatchString(checkedAt) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'checked-at' must be a full commit sha (40 or 64 hex) (got '%s')", CodeBlockValue, checkedAt))
		} else {
			report.CheckedAt = checkedAt
		}
	}

	if findingsRaw := values["findings"]; findingsRaw != "" {
		if !nonNegIntRe.MatchString(findingsRaw) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'findings' must be a non-negative integer (got '%s')", CodeBlockValue, findingsRaw))
		} else {
			n, err := strconv.Atoi(findingsRaw)
			if err != nil {
				parseErrors = append(parseErrors, fmt.Sprintf("%s: 'findings' must be a non-negative integer (got '%s')", CodeBlockValue, findingsRaw))
			} else {
				report.FindingsCount = &n
			}
		}
	}

	if notChecked := values["not-checked"]; notChecked != "" {
		if placeholderValue.MatchString(notChecked) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'not-checked' contains unfilled placeholder", CodeBlockValue))
		} else {
			report.NotChecked = notChecked
		}
	}

	if checks := values["checks"]; checks != "" {
		entries, errs := checksFor(blk, checks)
		if len(errs) > 0 {
			parseErrors = append(parseErrors, errs...)
		} else {
			report.Checks = checks
			report.CheckEntries = entries
		}
	}

	for _, line := range repeated {
		m := findingLineRe.FindStringSubmatch(line)
		if m == nil {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: malformed 'finding' line (expected '<path>:<line> — <what> — <fix>'): '%s'", CodeBlockValue, line))
			continue
		}
		lineNum, _ := strconv.Atoi(m[2])
		report.Findings = append(report.Findings, ReportFinding{
			Path: m[1],
			Line: lineNum,
			What: strings.TrimSpace(m[3]),
			Fix:  strings.TrimSpace(m[4]),
		})
	}

	if report.FindingsCount != nil && len(repeated) != *report.FindingsCount {
		parseErrors = append(parseErrors, fmt.Sprintf("%s: 'findings' is %d but found %d 'finding:' lines", CodeBlockValue, *report.FindingsCount, len(repeated)))
	}

	if len(parseErrors) > 0 {
		report.ParseErrors = parseErrors
	}
	return report
}

// VerifyReportOptions injects Git queries and expected SHA into VerifyReport.
type VerifyReportOptions struct {
	CommitExists  func(sha string) bool
	CommitType    func(sha string) string
	ResolveCommit func(sha string) string
	Head          string
	Expect        string
	RequireExpect bool
}

// VerifyReport checks whether a verifier report is an actionable PASS at the expected commit and lane head.
func VerifyReport(report Report, opts VerifyReportOptions) []string {
	var issues []string
	if report.HasReceiptBlock {
		issues = append(issues, fmt.Sprintf("%s: verifier report contains a ```receipt block", CodeReportAsReceipt))
	}
	if len(report.ParseErrors) > 0 {
		issues = append(issues, report.ParseErrors...)
	}
	if opts.RequireExpect && opts.Expect == "" {
		issues = append(issues, fmt.Sprintf("%s: --report requires --expect <sha> (name the writer's commit)", CodeNoExpect))
	}
	if len(report.ParseErrors) > 0 {
		return issues
	}

	if report.Verdict != "PASS" {
		issues = append(issues, fmt.Sprintf("%s: verifier verdict is %s (must be PASS)", CodeFailExitsZero, report.Verdict))
	} else {
		if report.FindingsCount != nil && *report.FindingsCount > 0 {
			issues = append(issues, fmt.Sprintf("%s: verifier verdict is PASS with findings: %d", CodePassWithFindings, *report.FindingsCount))
		}
		if isPassUnchecked(report.NotChecked) {
			issues = append(issues, fmt.Sprintf("%s: verifier verdict is PASS but not-checked indicates nothing was checked (%s)", CodePassUnchecked, report.NotChecked))
		}
		if len(report.CheckEntries) == 0 {
			issues = append(issues, fmt.Sprintf("%s: verifier verdict is PASS with no checks", CodePassNoChecks))
		}
	}

	validCheckedAt := false
	if report.CheckedAt != "" {
		switch {
		case opts.CommitType != nil:
			objType := opts.CommitType(report.CheckedAt)
			if objType == "" {
				issues = append(issues, fmt.Sprintf("%s: checked-at does not exist in repo: %s", CodeCommitNotFound, report.CheckedAt))
			} else if objType != "commit" {
				issues = append(issues, fmt.Sprintf("%s: checked-at %s is a %s, not a commit object", CodeNotACommit, report.CheckedAt, objType))
			} else {
				validCheckedAt = true
			}
		case opts.CommitExists != nil && !opts.CommitExists(report.CheckedAt):
			issues = append(issues, fmt.Sprintf("%s: checked-at does not exist in repo: %s", CodeCommitNotFound, report.CheckedAt))
		default:
			validCheckedAt = true
		}
	}

	if validCheckedAt && report.CheckedAt != "" {
		actualSHA := report.CheckedAt
		if opts.ResolveCommit != nil {
			if resolved := opts.ResolveCommit(report.CheckedAt); resolved != "" {
				actualSHA = resolved
			}
		}
		if opts.Expect != "" {
			expectedSHA := opts.Expect
			if opts.ResolveCommit != nil {
				expectedSHA = opts.ResolveCommit(opts.Expect)
			}
			if expectedSHA == "" || !strings.EqualFold(actualSHA, expectedSHA) {
				displayExpected := expectedSHA
				if displayExpected == "" {
					displayExpected = opts.Expect
				}
				issues = append(issues, fmt.Sprintf("%s: checked-at %s does not match expected commit %s", CodeVerifierSelfCommit, short12(actualSHA), short12(displayExpected)))
			}
		}
		if report.Verdict == "PASS" && opts.Head != "" {
			headSHA := opts.Head
			if opts.ResolveCommit != nil {
				if resolved := opts.ResolveCommit(opts.Head); resolved != "" {
					headSHA = resolved
				}
			}
			if !strings.EqualFold(headSHA, actualSHA) {
				issues = append(issues, fmt.Sprintf("%s: PASS is at %s but the lane head is %s: stale, verify again", CodeStalePass, short12(actualSHA), short12(headSHA)))
			}
		}
	}

	return issues
}
