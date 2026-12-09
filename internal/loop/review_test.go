package loop_test

import (
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

func makeReviewText(decision, head, gates, merged, commentURL string) string {
	return strings.Join([]string{
		"```review",
		"decision: " + decision,
		"head: " + head,
		"gates: " + gates,
		"merged: " + merged,
		"comment-url: " + commentURL,
		"```",
		"",
	}, "\n")
}

func TestParseAndVerifyReview(t *testing.T) {
	const headSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const otherSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	t.Run("valid APPROVE and merged: yes passes", func(t *testing.T) {
		text := makeReviewText("APPROVE", headSHA, "make check 0; make test 0", "yes", "https://github.com/o/r/pull/1#comment-1")
		rev := loop.ParseReview(text)
		if len(rev.ParseErrors) != 0 {
			t.Fatalf("unexpected parse errors: %v", rev.ParseErrors)
		}
		if rev.Decision != "APPROVE" || rev.Head != headSHA || rev.Merged != "yes" || len(rev.GateEntries) != 2 {
			t.Fatalf("unexpected parsed review: %+v", rev)
		}
		issues := loop.VerifyReview(rev, loop.VerifyReviewOptions{
			CommitType:    func(string) string { return "commit" },
			ResolveCommit: func(s string) string { return s },
			Expect:        headSHA,
			RequireExpect: true,
		})
		if len(issues) != 0 {
			t.Fatalf("expected no issues, got %v", issues)
		}
	})

	t.Run("rejects invalid decision, head, gates, and merged values", func(t *testing.T) {
		text := makeReviewText("LGTM", "not-a-sha", "make check ok", "maybe", "<url>")
		rev := loop.ParseReview(text)
		if len(rev.ParseErrors) < 5 {
			t.Fatalf("expected 5 parse errors, got %v", rev.ParseErrors)
		}
	})

	t.Run("head mismatch emits check:review-head", func(t *testing.T) {
		text := makeReviewText("APPROVE", headSHA, "make check 0", "no", "none")
		rev := loop.ParseReview(text)
		issues := loop.VerifyReview(rev, loop.VerifyReviewOptions{
			CommitType:    func(string) string { return "commit" },
			ResolveCommit: func(s string) string { return s },
			Expect:        otherSHA,
			RequireExpect: true,
		})
		if len(issues) != 1 || !strings.HasPrefix(issues[0], loop.CodeReviewHead+":") {
			t.Fatalf("expected %s, got %v", loop.CodeReviewHead, issues)
		}
	})

	t.Run("merged: yes with expected non-zero gate passes when decision is APPROVE", func(t *testing.T) {
		text := makeReviewText("APPROVE", headSHA, "make check 0; ./bin/uta nope 2", "yes", "https://github.com/o/r/pull/1")
		rev := loop.ParseReview(text)
		if len(rev.ParseErrors) != 0 {
			t.Fatalf("unexpected parse errors: %v", rev.ParseErrors)
		}
		issues := loop.VerifyReview(rev, loop.VerifyReviewOptions{
			CommitType:    func(string) string { return "commit" },
			ResolveCommit: func(s string) string { return s },
			Expect:        headSHA,
			RequireExpect: true,
		})
		if len(issues) != 0 {
			t.Fatalf("expected no issues, got %v", issues)
		}
	})

	t.Run("merged: yes requires decision APPROVE", func(t *testing.T) {
		text := makeReviewText("REQUEST_CHANGES", headSHA, "make check 0; make test 1", "yes", "https://github.com/o/r/pull/1")
		rev := loop.ParseReview(text)
		issues := loop.VerifyReview(rev, loop.VerifyReviewOptions{
			CommitType:    func(string) string { return "commit" },
			ResolveCommit: func(s string) string { return s },
			Expect:        headSHA,
			RequireExpect: true,
		})
		joined := strings.Join(issues, "\n")
		for _, code := range []string{loop.CodeReviewChangesRequested, loop.CodeReviewMergedDecision} {
			if !strings.Contains(joined, code+":") {
				t.Fatalf("expected %s in issues:\n%s", code, joined)
			}
		}
		if strings.Contains(joined, "check:review-failed-gates") {
			t.Fatalf("unexpected check:review-failed-gates in issues:\n%s", joined)
		}
	})

	t.Run("REQUEST_CHANGES with merged: no emits check:review-changes-requested", func(t *testing.T) {
		text := makeReviewText("REQUEST_CHANGES", headSHA, "make check 0", "no", "https://github.com/o/r/pull/1")
		rev := loop.ParseReview(text)
		issues := loop.VerifyReview(rev, loop.VerifyReviewOptions{
			CommitType:    func(string) string { return "commit" },
			ResolveCommit: func(s string) string { return s },
			Expect:        headSHA,
			RequireExpect: true,
		})
		if len(issues) != 1 || !strings.HasPrefix(issues[0], loop.CodeReviewChangesRequested+":") {
			t.Fatalf("expected %s, got %v", loop.CodeReviewChangesRequested, issues)
		}
	})

	t.Run("missing --expect emits check:no-expect", func(t *testing.T) {
		text := makeReviewText("APPROVE", headSHA, "make check 0", "no", "none")
		rev := loop.ParseReview(text)
		issues := loop.VerifyReview(rev, loop.VerifyReviewOptions{
			CommitType:    func(string) string { return "commit" },
			ResolveCommit: func(s string) string { return s },
			RequireExpect: true,
		})
		if len(issues) != 1 || !strings.HasPrefix(issues[0], loop.CodeNoExpect+":") {
			t.Fatalf("expected %s, got %v", loop.CodeNoExpect, issues)
		}
	})

	t.Run("gates accept arrow syntax including commands ending in flags", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			gates     string
			wantErr   bool
			wantCount int
		}{
			{name: "valid arrow gates", gates: "./bin/uta --help => 0; ./bin/uta nope => 2", wantCount: 2},
			{name: "invalid arrow exit", gates: "./bin/uta --help => 5", wantErr: true},
			{name: "non-integer arrow exit", gates: "./bin/uta --help => pass", wantErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rev := loop.ParseReview(makeReviewText("APPROVE", headSHA, tc.gates, "yes", "https://github.com/o/r/pull/1"))
				if tc.wantErr {
					if len(rev.ParseErrors) == 0 || !strings.HasPrefix(rev.ParseErrors[0], loop.CodeBlockValue+":") {
						t.Fatalf("expected %s parse error, got %v", loop.CodeBlockValue, rev.ParseErrors)
					}
					return
				}
				if len(rev.ParseErrors) != 0 || len(rev.GateEntries) != tc.wantCount {
					t.Fatalf("errors=%v entries=%+v", rev.ParseErrors, rev.GateEntries)
				}
			})
		}
	})
}
