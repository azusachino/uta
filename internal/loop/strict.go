// Package loop implements pure autoloop receipt/report/scope checking and packet gathering.
package loop

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Failure codes emitted by receipt, scope, and report validation.
const (
	CodeBlockMissing           = "check:block-missing"
	CodeBlockDuplicate         = "check:block-duplicate"
	CodeBlockKey               = "check:block-key"
	CodeBlockValue             = "check:block-value"
	CodeReportAsReceipt        = "check:report-as-receipt"
	CodeFailExitsZero          = "check:fail-exits-zero"
	CodeRenameHidesDeny        = "check:rename-hides-deny"
	CodeEmptyDiffFallback      = "check:empty-diff-fallback"
	CodeMissingBaseNarrow      = "check:missing-base-narrow"
	CodeNoBriefOK              = "check:no-brief-ok"
	CodeVerifierSelfCommit     = "check:verifier-self-commit"
	CodeMissingCommit          = "check:missing-commit"
	CodeMissingChecks          = "check:missing-checks"
	CodeFailedChecks           = "check:failed-checks"
	CodeCommitNotFound         = "check:commit-not-found"
	CodeCommitNotHead          = "check:commit-not-head"
	CodeBaseNotAncestor        = "check:base-not-ancestor"
	CodeOutsideOwns            = "check:outside-owns"
	CodePassWithFindings       = "check:pass-with-findings"
	CodePassUnchecked          = "check:pass-unchecked"
	CodePassNoChecks           = "check:pass-no-checks"
	CodeNotACommit             = "check:not-a-commit"
	CodeNoExpect               = "check:no-expect"
	CodeStalePass              = "check:stale-pass"
	CodeReviewHead             = "check:review-head"
	CodeReviewMergedDecision   = "check:review-merged-decision"
	CodeReviewChangesRequested = "check:review-changes-requested"
)

var (
	fullSHARe        = regexp.MustCompile(`(?i)^(?:[0-9a-f]{40}|[0-9a-f]{64})$`) // SHA-1 or SHA-256 object names
	placeholderValue = regexp.MustCompile(`^<[^<>]+>$`)
	flagIntRe        = regexp.MustCompile(`(?i)(?:^|\s)--?[a-z0-9_-]+\s+\d+$`)
	findingLineRe    = regexp.MustCompile(`^([^\s:]+):(\d+)\s+—\s+(.+?)\s+—\s+(.+)$`)
	strictLineRe     = regexp.MustCompile(`^([a-z][a-z0-9-]*):(.*)$`)
)

var validVerdicts = map[string]bool{
	"done":     true,
	"progress": true,
	"waiting":  true,
	"blocked":  true,
}

func quoteJSONString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func parseStrictLines(kind BlockKind, lines []string, requiredKeys, optionalKeys []string, repeatableKey string) (values map[string]string, repeated []string, errs []string) {
	allowed := make(map[string]bool, len(requiredKeys)+len(optionalKeys)+1)
	for _, k := range requiredKeys {
		allowed[k] = true
	}
	for _, k := range optionalKeys {
		allowed[k] = true
	}
	if repeatableKey != "" {
		allowed[repeatableKey] = true
	}
	values = make(map[string]string, len(requiredKeys)+len(optionalKeys))
	seenRepeatable := false

	for _, line := range lines {
		match := strictLineRe.FindStringSubmatch(line)
		if match == nil {
			errs = append(errs, fmt.Sprintf("%s: invalid line in ```%s block (expected column-0 lowercase 'key: value'): %s", CodeBlockKey, kind, quoteJSONString(line)))
			continue
		}
		key, rest := match[1], match[2]
		if !allowed[key] {
			errs = append(errs, fmt.Sprintf("%s: unknown key '%s' in ```%s block", CodeBlockKey, key, kind))
			continue
		}
		if key == repeatableKey {
			seenRepeatable = true
		} else {
			if seenRepeatable {
				errs = append(errs, fmt.Sprintf("%s: key '%s' cannot appear after '%s' in ```%s block", CodeBlockKey, key, repeatableKey, kind))
				continue
			}
			if _, exists := values[key]; exists {
				errs = append(errs, fmt.Sprintf("%s: duplicate key '%s' in ```%s block", CodeBlockKey, key, kind))
				continue
			}
		}
		if rest == "" || (rest[0] != ' ' && rest[0] != '\t') || strings.TrimSpace(rest) == "" {
			errs = append(errs, fmt.Sprintf("%s: missing or empty value for '%s' in ```%s block", CodeBlockValue, key, kind))
			if key != repeatableKey {
				values[key] = ""
			}
			continue
		}
		val := strings.TrimSpace(rest)
		if key == repeatableKey {
			repeated = append(repeated, val)
		} else {
			values[key] = val
		}
	}

	for _, key := range requiredKeys {
		if _, ok := values[key]; !ok {
			errs = append(errs, fmt.Sprintf("%s: missing required key '%s' in ```%s block", CodeBlockKey, key, kind))
		}
	}
	return values, repeated, errs
}
