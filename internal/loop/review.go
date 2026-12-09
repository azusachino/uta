package loop

import (
	"fmt"
	"regexp"
	"strings"
)

// Review represents a parsed ```review fenced block.
type Review struct {
	Decision    string
	Head        string
	Gates       string
	GateEntries []CheckEntry
	Merged      string
	CommentURL  string
	ParseErrors []string
}

var (
	reviewDecisionRe = regexp.MustCompile(`^(APPROVE|REQUEST_CHANGES)$`)
	reviewMergedRe   = regexp.MustCompile(`^(yes|no)$`)
)

// ParseReview parses a strict ```review fenced block; prose outside the block is ignored.
func ParseReview(text string) Review {
	var review Review
	blk, _, _, errMsg := extractBlock(text, BlockReview)
	if errMsg != "" {
		review.ParseErrors = []string{errMsg}
		return review
	}
	values, _, parseErrors := parseStrictLines(BlockReview, blk.lines, []string{"decision", "head", "gates", "merged", "comment-url"}, nil, "")

	if decision := values["decision"]; decision != "" {
		if !reviewDecisionRe.MatchString(decision) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: invalid 'decision' '%s' (expected APPROVE|REQUEST_CHANGES)", CodeBlockValue, decision))
		} else {
			review.Decision = decision
		}
	}

	if head := values["head"]; head != "" {
		if !fullSHARe.MatchString(head) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'head' must be a full commit sha (40 or 64 hex) (got '%s')", CodeBlockValue, head))
		} else {
			review.Head = head
		}
	}

	if gates := values["gates"]; gates != "" {
		entries, errs := checksFor(blk, gates)
		if len(errs) > 0 {
			parseErrors = append(parseErrors, errs...)
		} else {
			review.Gates = gates
			review.GateEntries = entries
		}
	}

	if merged := values["merged"]; merged != "" {
		if !reviewMergedRe.MatchString(merged) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: invalid 'merged' '%s' (expected yes|no)", CodeBlockValue, merged))
		} else {
			review.Merged = merged
		}
	}

	if commentURL := values["comment-url"]; commentURL != "" {
		if placeholderValue.MatchString(commentURL) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'comment-url' contains unfilled placeholder", CodeBlockValue))
		} else {
			review.CommentURL = commentURL
		}
	}

	if len(parseErrors) > 0 {
		review.ParseErrors = parseErrors
	}
	return review
}

// VerifyReviewOptions injects Git queries and expected SHA into VerifyReview.
type VerifyReviewOptions struct {
	CommitExists  func(sha string) bool
	CommitType    func(sha string) string
	ResolveCommit func(sha string) string
	Expect        string
	RequireExpect bool
}

// VerifyReview validates a parsed review block against Git, expected head SHA, and merge invariants.
func VerifyReview(review Review, opts VerifyReviewOptions) []string {
	var issues []string
	if len(review.ParseErrors) > 0 {
		issues = append(issues, review.ParseErrors...)
	}
	if opts.RequireExpect && opts.Expect == "" {
		issues = append(issues, fmt.Sprintf("%s: --review requires --expect <sha> (name the expected head)", CodeNoExpect))
	}
	if len(review.ParseErrors) > 0 {
		return issues
	}

	if review.Decision == "REQUEST_CHANGES" {
		issues = append(issues, fmt.Sprintf("%s: review decision is REQUEST_CHANGES", CodeReviewChangesRequested))
	}

	if review.Merged == "yes" && review.Decision != "APPROVE" {
		issues = append(issues, fmt.Sprintf("%s: merged is yes but decision is %s (must be APPROVE)", CodeReviewMergedDecision, review.Decision))
	}

	validHead := false
	if review.Head != "" {
		switch {
		case opts.CommitType != nil:
			objType := opts.CommitType(review.Head)
			if objType == "" {
				issues = append(issues, fmt.Sprintf("%s: head does not exist in repo: %s", CodeCommitNotFound, review.Head))
			} else if objType != "commit" {
				issues = append(issues, fmt.Sprintf("%s: head %s is a %s, not a commit object", CodeNotACommit, review.Head, objType))
			} else {
				validHead = true
			}
		case opts.CommitExists != nil && !opts.CommitExists(review.Head):
			issues = append(issues, fmt.Sprintf("%s: head does not exist in repo: %s", CodeCommitNotFound, review.Head))
		default:
			validHead = true
		}
	}

	if validHead && review.Head != "" && opts.Expect != "" {
		actualSHA := review.Head
		if opts.ResolveCommit != nil {
			if resolved := opts.ResolveCommit(review.Head); resolved != "" {
				actualSHA = resolved
			}
		}
		expectedSHA := opts.Expect
		if opts.ResolveCommit != nil {
			expectedSHA = opts.ResolveCommit(opts.Expect)
		}
		if expectedSHA == "" || !strings.EqualFold(actualSHA, expectedSHA) {
			displayExpected := expectedSHA
			if displayExpected == "" {
				displayExpected = opts.Expect
			}
			issues = append(issues, fmt.Sprintf("%s: head %s does not match expected commit %s", CodeReviewHead, short12(actualSHA), short12(displayExpected)))
		}
	}

	return issues
}
