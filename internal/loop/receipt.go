package loop

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// CheckEntry represents one `<command> => <exit>` (or legacy `<command> <exit>`) item in a checks: or gates: line.
type CheckEntry struct {
	Command  string `json:"command"`
	ExitCode int    `json:"exitCode"`
}

// Receipt represents a parsed ```receipt block.
type Receipt struct {
	File           string       `json:"file"`
	HasReportBlock bool         `json:"hasReportBlock,omitempty"`
	Changed        string       `json:"changed,omitempty"`
	Verdict        string       `json:"verdict,omitempty"`
	Commit         string       `json:"commit,omitempty"`
	Checks         string       `json:"checks,omitempty"`
	CheckEntries   []CheckEntry `json:"checkEntries,omitzero"`
	Next           string       `json:"next,omitempty"`
	Ask            string       `json:"ask,omitempty"`
	ParseErrors    []string     `json:"parseErrors,omitempty"`
}

var (
	commaSepChecksRe = regexp.MustCompile(`(?:^|\s)\d+,`)
	checkEntryRe     = regexp.MustCompile(`^(.+?)\s+(\d+)$`)
	arrowExitRe      = regexp.MustCompile(`^[0-3]$`)
	pathSepSplitRe   = regexp.MustCompile(`[,\s]+`)
)

func splitArrowCheck(entry string) (cmd, exit string, ok bool) {
	if idx := strings.LastIndex(entry, " => "); idx >= 0 {
		return strings.TrimSpace(entry[:idx]), strings.TrimSpace(entry[idx+4:]), true
	}
	if strings.HasSuffix(entry, " =>") || entry == "=>" {
		return strings.TrimSpace(strings.TrimSuffix(entry, "=>")), "", true
	}
	if strings.HasPrefix(entry, "=> ") {
		return "", strings.TrimSpace(entry[3:]), true
	}
	return "", "", false
}

// ParseChecks validates and parses `<command> => <exit>` (or legacy `<command> <exit>` / `none`).
func ParseChecks(raw string) ([]CheckEntry, string) {
	return parseStrictChecks(raw)
}

// checkExit accepts the exit code half of a checks entry: an integer 0-3. A fenced
// `<command> => <exit>` entry and a JSON item's "exit" field share this one rule.
func checkExit(exit string) (int, bool) {
	if !arrowExitRe.MatchString(exit) {
		return 0, false
	}
	code, err := strconv.Atoi(exit)
	if err != nil {
		return 0, false
	}
	return code, true
}

// checksFor returns the entries a `checks:` or `gates:` value holds: the entries a JSON
// document already spells out, or the `; `-separated line of a fenced block.
func checksFor(blk block, value string) ([]CheckEntry, []string) {
	if blk.hasChecks {
		return blk.checks, blk.checkErrs
	}
	entries, err := parseStrictChecks(value)
	if err != "" {
		return nil, []string{err}
	}
	return entries, nil
}

// hasCommentHash reports whether a trimmed entry contains a shell-style '#' comment:
// an unquoted '#' at the start of the entry or immediately preceded by whitespace.
func hasCommentHash(s string) bool {
	inSingle := false
	inDouble := false
	escaped := false
	var prev rune
	for i, r := range s {
		if escaped {
			escaped = false
			prev = r
			continue
		}
		if !inSingle && r == '\\' {
			escaped = true
			prev = r
			continue
		}
		if !inDouble && r == '\'' {
			inSingle = !inSingle
			prev = r
			continue
		}
		if !inSingle && r == '"' {
			inDouble = !inDouble
			prev = r
			continue
		}
		if !inSingle && !inDouble && r == '#' && (i == 0 || unicode.IsSpace(prev)) {
			return true
		}
		prev = r
	}
	return false
}

func parseStrictChecks(raw string) ([]CheckEntry, string) {
	if raw == "none" {
		return []CheckEntry{}, ""
	}
	parts := strings.Split(raw, ";")
	entries := make([]CheckEntry, 0, len(parts))
	for i, part := range parts {
		if i > 0 && !strings.HasPrefix(part, " ") {
			return nil, fmt.Sprintf("%s: 'checks' entries must be separated by '; '", CodeBlockValue)
		}
		entry := strings.TrimSpace(part)
		if entry == "" {
			return nil, fmt.Sprintf("%s: empty entry in 'checks'", CodeBlockValue)
		}
		if hasCommentHash(entry) {
			return nil, fmt.Sprintf("%s: 'checks' entry must not contain a '#' comment (at entry start or preceded by whitespace): '%s'", CodeBlockValue, entry)
		}
		if commaSepChecksRe.MatchString(entry) {
			return nil, fmt.Sprintf("%s: 'checks' entries must be separated by '; ', not ','", CodeBlockValue)
		}
		if cmdPart, exitPart, hasArrow := splitArrowCheck(entry); hasArrow {
			if cmdPart == "" {
				return nil, fmt.Sprintf("%s: 'checks' entry is missing command before '=>': '%s'", CodeBlockValue, entry)
			}
			code, ok := checkExit(exitPart)
			if !ok {
				return nil, fmt.Sprintf("%s: 'checks' entry exit code after '=>' must be an integer 0-3: '%s'", CodeBlockValue, entry)
			}
			entries = append(entries, CheckEntry{
				Command:  cmdPart,
				ExitCode: code,
			})
			continue
		}
		if flagIntRe.MatchString(entry) {
			return nil, fmt.Sprintf("%s: 'checks' entry ends with a flag argument, not an exit code: '%s'", CodeBlockValue, entry)
		}
		m := checkEntryRe.FindStringSubmatch(entry)
		if m == nil {
			return nil, fmt.Sprintf("%s: 'checks' entry must end in an integer exit code: '%s'", CodeBlockValue, entry)
		}
		code, err := strconv.Atoi(m[2])
		if err != nil {
			return nil, fmt.Sprintf("%s: 'checks' entry must end in an integer exit code: '%s'", CodeBlockValue, entry)
		}
		entries = append(entries, CheckEntry{
			Command:  strings.TrimSpace(m[1]),
			ExitCode: code,
		})
	}
	return entries, ""
}

// ParseReceipt parses a strict ```receipt fenced block; prose outside the block is ignored.
func ParseReceipt(file, text string) Receipt {
	receipt := Receipt{File: file}
	if HasFencedBlock(text, BlockReport) {
		receipt.HasReportBlock = true
	}
	blk, _, _, errMsg := extractBlock(text, BlockReceipt)
	if errMsg != "" {
		receipt.ParseErrors = []string{errMsg}
		return receipt
	}
	values, _, parseErrors := parseStrictLines(BlockReceipt, blk.lines, []string{"changed", "checks", "commit", "verdict", "next", "ask"}, nil, "")

	if changed := values["changed"]; changed != "" {
		if placeholderValue.MatchString(changed) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'changed' contains unfilled placeholder", CodeBlockValue))
		} else {
			receipt.Changed = changed
		}
	}

	if verdict := values["verdict"]; verdict != "" {
		if !validVerdicts[verdict] {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: invalid 'verdict' '%s' (expected done|progress|waiting|blocked)", CodeBlockValue, verdict))
		} else {
			receipt.Verdict = verdict
		}
	}

	if commit := values["commit"]; commit != "" {
		if commit == "none" || fullSHARe.MatchString(commit) {
			receipt.Commit = commit
		} else {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'commit' must be a full commit sha (40 or 64 hex) or 'none' (got '%s')", CodeBlockValue, commit))
		}
	}

	if checks := values["checks"]; checks != "" {
		entries, errs := checksFor(blk, checks)
		if len(errs) > 0 {
			parseErrors = append(parseErrors, errs...)
		} else {
			receipt.Checks = checks
			receipt.CheckEntries = entries
		}
	}

	if next := values["next"]; next != "" {
		if placeholderValue.MatchString(next) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'next' contains unfilled placeholder", CodeBlockValue))
		} else {
			receipt.Next = next
		}
	}

	if ask := values["ask"]; ask != "" {
		if placeholderValue.MatchString(ask) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'ask' contains unfilled placeholder", CodeBlockValue))
		} else if ask != "none" {
			receipt.Ask = ask
		}
	}

	if len(parseErrors) > 0 {
		receipt.ParseErrors = parseErrors
	}
	return receipt
}

func parseChangedPaths(changed string) []string {
	cleaned := strings.TrimSpace(changed)
	if cleaned == "" || cleaned == "none" {
		return nil
	}
	parts := pathSepSplitRe.Split(cleaned, -1)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimPrefix(strings.TrimSpace(p), "./")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// VerifyOptions injects Git queries and brief scope into VerifyReceipt.
type VerifyOptions struct {
	CommitExists func(sha string) bool
	CommitType   func(sha string) string
	CommitFiles  func(sha, baseCommit string) ([]string, bool)
	IsAncestor   func(base, sha string) bool
	IsHead       func(sha string) bool
	Head         string
	Scope        *BriefScope
	RequireScope bool
	RequireBrief bool
}

func short12(sha string) string {
	if len(sha) <= 12 {
		return sha
	}
	return sha[:12]
}

// VerifyReceipt validates strict block fields, zero exit codes on done, commit existence, and brief scope.
func VerifyReceipt(receipt Receipt, opts VerifyOptions) []string {
	var issues []string
	if receipt.HasReportBlock {
		issues = append(issues, fmt.Sprintf("%s: writer receipt contains a ```report block (pass --report to check a verifier report)", CodeReportAsReceipt))
	}
	if len(receipt.ParseErrors) > 0 {
		issues = append(issues, receipt.ParseErrors...)
		return issues
	}

	verdict := receipt.Verdict
	hasCommit := receipt.Commit != "" && receipt.Commit != "none"
	if verdict == "done" {
		if !hasCommit {
			issues = append(issues, fmt.Sprintf("%s: verdict is done but commit is none", CodeMissingCommit))
		}
		if len(receipt.CheckEntries) == 0 {
			issues = append(issues, fmt.Sprintf("%s: verdict is done but checks are none", CodeMissingChecks))
		} else {
			var failing []string
			for _, e := range receipt.CheckEntries {
				if e.ExitCode != 0 {
					failing = append(failing, fmt.Sprintf("%s %d", e.Command, e.ExitCode))
				}
			}
			if len(failing) > 0 {
				issues = append(issues, fmt.Sprintf("%s: verdict is done but non-zero checks remain: %s", CodeFailedChecks, strings.Join(failing, "; ")))
			}
		}
		if opts.RequireBrief && opts.Scope == nil {
			issues = append(issues, fmt.Sprintf("%s: verdict is done but --brief was not provided", CodeNoBriefOK))
		}
	}

	validCommit := false
	if hasCommit {
		switch {
		case opts.CommitType != nil:
			objType := opts.CommitType(receipt.Commit)
			if objType == "" {
				issues = append(issues, fmt.Sprintf("%s: commit does not exist in repo: %s", CodeCommitNotFound, receipt.Commit))
			} else if objType != "commit" {
				issues = append(issues, fmt.Sprintf("%s: commit %s is a %s, not a commit object", CodeNotACommit, receipt.Commit, objType))
			} else {
				validCommit = true
			}
		case opts.CommitExists != nil && !opts.CommitExists(receipt.Commit):
			issues = append(issues, fmt.Sprintf("%s: commit does not exist in repo: %s", CodeCommitNotFound, receipt.Commit))
		default:
			validCommit = true
		}

		if validCommit && verdict == "done" && opts.IsHead != nil && !opts.IsHead(receipt.Commit) {
			headNote := ""
			if opts.Head != "" {
				headNote = fmt.Sprintf(" (%s)", short12(opts.Head))
			}
			issues = append(issues, fmt.Sprintf("%s: commit %s is not the repo HEAD%s", CodeCommitNotHead, receipt.Commit, headNote))
		}
	}

	if opts.Scope != nil && len(opts.Scope.ParseErrors) > 0 {
		issues = append(issues, opts.Scope.ParseErrors...)
		return issues
	}

	if opts.Scope != nil {
		checkPaths := func(paths []string) {
			for _, p := range paths {
				for _, rule := range opts.Scope.DoNotTouch {
					if MatchesScopeRule(p, rule) {
						issues = append(issues, fmt.Sprintf("%s: changed path %s violates deny (%s)", CodeRenameHidesDeny, p, rule))
						break
					}
				}
				if len(opts.Scope.Owns) > 0 {
					owned := false
					for _, rule := range opts.Scope.Owns {
						if MatchesScopeRule(p, rule) {
							owned = true
							break
						}
					}
					if !owned {
						issues = append(issues, fmt.Sprintf("%s: changed path %s is outside owns (%s)", CodeOutsideOwns, p, strings.Join(opts.Scope.Owns, ", ")))
					}
				}
			}
		}

		checkBase := func(base string) bool {
			if opts.CommitType != nil {
				objType := opts.CommitType(base)
				if objType == "" {
					issues = append(issues, fmt.Sprintf("%s: brief base commit %s not in repo", CodeMissingBaseNarrow, base))
					return false
				}
				if objType != "commit" {
					issues = append(issues, fmt.Sprintf("%s: brief base %s is a %s, not a commit object", CodeNotACommit, base, objType))
					return false
				}
				return true
			}
			if opts.CommitExists != nil && !opts.CommitExists(base) {
				issues = append(issues, fmt.Sprintf("%s: brief base commit %s not in repo", CodeMissingBaseNarrow, base))
				return false
			}
			return true
		}

		if verdict == "done" {
			if validCommit && hasCommit && opts.Scope.BaseCommit != "" {
				if checkBase(opts.Scope.BaseCommit) {
					if opts.IsAncestor != nil && !opts.IsAncestor(opts.Scope.BaseCommit, receipt.Commit) {
						issues = append(issues, fmt.Sprintf("%s: brief base commit %s is not an ancestor of %s", CodeBaseNotAncestor, opts.Scope.BaseCommit, receipt.Commit))
					} else if opts.CommitFiles != nil {
						gitFiles, ok := opts.CommitFiles(receipt.Commit, opts.Scope.BaseCommit)
						if !ok || len(gitFiles) == 0 {
							issues = append(issues, fmt.Sprintf("%s: git diff %s..%s is empty or failed (will not fall back to changed:)", CodeEmptyDiffFallback, opts.Scope.BaseCommit, receipt.Commit))
						} else {
							checkPaths(gitFiles)
						}
					}
				}
			}
		} else if validCommit && hasCommit && opts.Scope.BaseCommit != "" {
			if checkBase(opts.Scope.BaseCommit) {
				var paths []string
				if opts.CommitFiles != nil {
					if gitFiles, ok := opts.CommitFiles(receipt.Commit, opts.Scope.BaseCommit); ok && len(gitFiles) > 0 {
						paths = gitFiles
					}
				}
				if len(paths) == 0 {
					paths = parseChangedPaths(receipt.Changed)
				}
				checkPaths(paths)
			}
		} else {
			checkPaths(parseChangedPaths(receipt.Changed))
		}
	}

	return issues
}
