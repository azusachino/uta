package loop

import "strings"

// GitRepo provides the Git queries needed to verify a receipt or report.
type GitRepo interface {
	CommitType(sha string) string
	RevParse(ref string) string
	IsAncestor(base, sha string) bool
	CommitFiles(sha, baseCommit string) ([]string, bool)
}

// EvaluateOptions configures receipt/report/review evaluation.
type EvaluateOptions struct {
	Report bool
	Review bool
	Expect string
}

// Evaluation holds the outcome of evaluating one receipt or report.
type Evaluation struct {
	Kind     string
	Ok       bool
	Problems []string
	Verdict  string
	Commit   string
	Head     string
	Checks   []CheckEntry
	Findings *int
	Base     string
}

// Evaluate validates a receipt or report against brief scope and git.
func Evaluate(file, text string, hasBrief bool, briefText string, git GitRepo, opts EvaluateOptions) Evaluation {
	commitType := func(sha string) string {
		if git == nil {
			return ""
		}
		return git.CommitType(sha)
	}
	commitExists := func(sha string) bool {
		return commitType(sha) == "commit"
	}
	revParse := func(ref string) string {
		if git == nil {
			return ""
		}
		return git.RevParse(ref)
	}
	resolveCommit := func(sha string) string {
		if commitType(sha) == "commit" {
			return revParse(sha)
		}
		return ""
	}
	head := revParse("HEAD")

	if opts.Review {
		review := ParseReview(text)
		problems := VerifyReview(review, VerifyReviewOptions{
			CommitExists:  commitExists,
			CommitType:    commitType,
			ResolveCommit: resolveCommit,
			Expect:        opts.Expect,
			RequireExpect: true,
		})
		checks := review.GateEntries
		if checks == nil {
			checks = []CheckEntry{}
		}
		return Evaluation{
			Kind:     "review",
			Ok:       len(problems) == 0,
			Problems: problems,
			Verdict:  review.Decision,
			Commit:   review.Head,
			Head:     head,
			Checks:   checks,
		}
	}

	if opts.Report {
		report := ParseReport(text)
		problems := VerifyReport(report, VerifyReportOptions{
			CommitExists:  commitExists,
			CommitType:    commitType,
			ResolveCommit: resolveCommit,
			Head:          head,
			Expect:        opts.Expect,
			RequireExpect: true,
		})
		findings := len(report.Findings)
		if report.FindingsCount != nil {
			findings = *report.FindingsCount
		}
		checks := report.CheckEntries
		if checks == nil {
			checks = []CheckEntry{}
		}
		return Evaluation{
			Kind:     "report",
			Ok:       len(problems) == 0,
			Problems: problems,
			Verdict:  report.Verdict,
			Commit:   report.CheckedAt,
			Head:     head,
			Checks:   checks,
			Findings: &findings,
		}
	}

	receipt := ParseReceipt(file, text)
	isHead := func(sha string) bool {
		return head != "" && strings.EqualFold(resolveCommit(sha), head)
	}
	isAncestor := func(base, sha string) bool {
		if git == nil {
			return false
		}
		return git.IsAncestor(base, sha)
	}
	commitFiles := func(sha, baseCommit string) ([]string, bool) {
		if git == nil {
			return nil, false
		}
		return git.CommitFiles(sha, baseCommit)
	}

	var scope *BriefScope
	if hasBrief {
		parsed := ParseBriefScope(briefText)
		scope = &parsed
	}
	problems := VerifyReceipt(receipt, VerifyOptions{
		CommitExists: commitExists,
		CommitType:   commitType,
		CommitFiles:  commitFiles,
		IsAncestor:   isAncestor,
		IsHead:       isHead,
		Head:         head,
		Scope:        scope,
		RequireScope: hasBrief,
		RequireBrief: true,
	})
	base := ""
	if scope != nil {
		base = scope.BaseCommit
	}
	return Evaluation{
		Kind:     "receipt",
		Ok:       len(problems) == 0,
		Problems: problems,
		Verdict:  receipt.Verdict,
		Commit:   receipt.Commit,
		Head:     head,
		Checks:   receipt.CheckEntries,
		Base:     base,
	}
}
