package loop_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

const jsonSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// A JSON file and the fenced block it stands for parse to the same value.
func TestJSONMatchesFencedBlock(t *testing.T) {
	t.Run("receipt with string and object checks", func(t *testing.T) {
		fenced := loop.ParseReceipt("r", "```receipt\nchanged: a.go, b.go\nchecks: make check => 0; go test ./... => 0\ncommit: "+jsonSHA+"\nverdict: done\nnext: none\nask: none\n```\n")
		js := loop.ParseReceipt("r", `{"kind": "receipt", "changed": ["a.go", "b.go"],
  "checks": ["make check => 0", {"command": "go test ./...", "exit": 0}],
  "commit": "`+jsonSHA+`", "verdict": "done", "next": "none", "ask": "none"}`)
		if len(js.ParseErrors) != 0 {
			t.Fatalf("parse errors: %v", js.ParseErrors)
		}
		if !reflect.DeepEqual(fenced, js) {
			t.Fatalf("fenced %+v\njson   %+v", fenced, js)
		}
	})

	t.Run("report with finding objects", func(t *testing.T) {
		fenced := loop.ParseReport("```report\nverdict: FAIL\nchecked-at: " + jsonSHA + "\nfindings: 1\nnot-checked: none\nchecks: make check => 1\nfinding: own/a.ts:1 — broken — fix it\n```\n")
		js := loop.ParseReport(`{"kind": "report", "verdict": "FAIL", "checked-at": "` + jsonSHA + `",
  "findings": [{"path": "own/a.ts", "line": 1, "what": "broken", "fix": "fix it"}],
  "not-checked": "none", "checks": [{"command": "make check", "exit": 1}]}`)
		if len(js.ParseErrors) != 0 {
			t.Fatalf("parse errors: %v", js.ParseErrors)
		}
		if !reflect.DeepEqual(fenced, js) {
			t.Fatalf("fenced %+v\njson   %+v", fenced, js)
		}
	})

	t.Run("review with no findings and empty gates", func(t *testing.T) {
		js := loop.ParseReview(`{"kind": "review", "decision": "APPROVE", "head": "` + jsonSHA + `",
  "gates": [], "merged": "no", "comment-url": "none"}`)
		if len(js.ParseErrors) != 0 || js.Decision != "APPROVE" || js.Head != jsonSHA || len(js.GateEntries) != 0 {
			t.Fatalf("unexpected review: %+v", js)
		}
	})
}

func TestJSONBlockFailures(t *testing.T) {
	t.Run("invalid JSON names the problem", func(t *testing.T) {
		r := loop.ParseReceipt("r", `{"kind": "receipt",`)
		if len(r.ParseErrors) != 1 || !strings.Contains(r.ParseErrors[0], "invalid JSON") {
			t.Fatalf("errors: %v", r.ParseErrors)
		}
	})
	t.Run("missing kind", func(t *testing.T) {
		r := loop.ParseReview(`{"decision": "APPROVE"}`)
		if len(r.ParseErrors) != 1 || !strings.Contains(r.ParseErrors[0], `"kind"`) {
			t.Fatalf("errors: %v", r.ParseErrors)
		}
	})
	t.Run("a report checked as a receipt is flagged", func(t *testing.T) {
		r := loop.ParseReceipt("r", `{"kind": "report", "verdict": "PASS"}`)
		if !r.HasReportBlock || len(r.ParseErrors) != 1 || !strings.Contains(r.ParseErrors[0], loop.CodeBlockMissing) {
			t.Fatalf("receipt: %+v", r)
		}
	})
	t.Run("same rules apply: bad verdict and unknown key", func(t *testing.T) {
		r := loop.ParseReceipt("r", `{"kind": "receipt", "changed": "a.go", "checks": [], "commit": "none", "verdict": "finished", "next": "none", "ask": "none", "mood": "good"}`)
		joined := strings.Join(r.ParseErrors, "\n")
		if !strings.Contains(joined, "invalid 'verdict'") || !strings.Contains(joined, "unknown key 'mood'") {
			t.Fatalf("errors: %v", r.ParseErrors)
		}
	})
	t.Run("capture reads a JSON pointer file as a fenced block", func(t *testing.T) {
		block, ok := loop.ExtractBlockFromFile(`{"kind": "review", "decision": "APPROVE"}`)
		if !ok || !strings.HasPrefix(block, "```review\ndecision: APPROVE\n") {
			t.Fatalf("block %q ok %v", block, ok)
		}
		if _, ok := loop.ExtractBlockFromFile(`{"kind": "nope"}`); ok {
			t.Fatal("unknown kind extracted")
		}
	})
}

// A JSON checks array is already structured, so its items are read as entries: a command
// may hold the ';' that a fenced `checks:` line reserves as its entry separator.
func TestJSONChecksKeepACommandSemicolon(t *testing.T) {
	receiptJSON := `{"kind": "receipt", "changed": "own/a.ts", "commit": "` + shaA + `", "verdict": "done",
  "next": "none", "ask": "none",
  "checks": [{"command": "for k in a b; do echo $k; done", "exit": 0}, {"command": "make check", "exit": 0}]}`
	want := []loop.CheckEntry{
		{Command: "for k in a b; do echo $k; done", ExitCode: 0},
		{Command: "make check", ExitCode: 0},
	}

	receipt := loop.ParseReceipt("r", receiptJSON)
	if len(receipt.ParseErrors) != 0 {
		t.Fatalf("receipt parse errors: %v", receipt.ParseErrors)
	}
	if !reflect.DeepEqual(receipt.CheckEntries, want) {
		t.Fatalf("receipt entries %+v", receipt.CheckEntries)
	}

	git := &fakeGitRepo{
		head:     shaA,
		types:    map[string]string{shaA: "commit", shaB: "commit"},
		resolved: map[string]string{shaA: shaA, shaB: shaB},
		anc:      map[string]bool{shaB + ".." + shaA: true},
		files:    map[string][]string{shaB + ".." + shaA: {"own/a.ts"}},
	}
	brief := makeScopeBlock(scopeFields{base: shaB, owns: "own/**", deny: "deny/**"})
	if ev := loop.Evaluate("r", receiptJSON, true, brief, git, loop.EvaluateOptions{}); !ev.Ok {
		t.Fatalf("check problems: %v", ev.Problems)
	}

	// capture prints the fenced form, and the command reaches it whole.
	block, ok := loop.ExtractBlockFromFile(receiptJSON)
	if !ok || !strings.Contains(block, "checks: for k in a b; do echo $k; done => 0; make check => 0") {
		t.Fatalf("capture block %q ok %v", block, ok)
	}

	report := loop.ParseReport(`{"kind": "report", "verdict": "PASS", "checked-at": "` + shaA + `",
  "findings": 0, "not-checked": "none",
  "checks": [{"command": "for k in a b; do echo $k; done", "exit": 0}]}`)
	if len(report.ParseErrors) != 0 {
		t.Fatalf("report parse errors: %v", report.ParseErrors)
	}
	if !reflect.DeepEqual(report.CheckEntries, want[:1]) {
		t.Fatalf("report entries %+v", report.CheckEntries)
	}
}

// A JSON review's gates are structured too: a gate command may hold the ';' that a fenced
// `gates:` line reserves as its entry separator.
func TestJSONReviewGatesKeepACommandSemicolon(t *testing.T) {
	reviewJSON := `{"kind": "review", "decision": "APPROVE", "head": "` + shaA + `",
  "gates": [{"command": "for k in a b; do echo $k; done", "exit": 0}, {"command": "make check", "exit": 0}],
  "merged": "no", "comment-url": "none"}`
	want := []loop.CheckEntry{
		{Command: "for k in a b; do echo $k; done", ExitCode: 0},
		{Command: "make check", ExitCode: 0},
	}

	review := loop.ParseReview(reviewJSON)
	if len(review.ParseErrors) != 0 {
		t.Fatalf("review parse errors: %v", review.ParseErrors)
	}
	if !reflect.DeepEqual(review.GateEntries, want) {
		t.Fatalf("review gates %+v", review.GateEntries)
	}
	if review.Decision != "APPROVE" || review.Head != shaA || review.Merged != "no" {
		t.Fatalf("review %+v", review)
	}

	git := &fakeGitRepo{head: shaA, types: map[string]string{shaA: "commit"}, resolved: map[string]string{shaA: shaA}}
	if ev := loop.Evaluate("r", reviewJSON, false, "", git, loop.EvaluateOptions{Review: true, Expect: shaA}); !ev.Ok {
		t.Fatalf("check problems: %v", ev.Problems)
	}

	// capture prints the fenced form, and the gate command reaches it whole.
	block, ok := loop.ExtractBlockFromFile(reviewJSON)
	if !ok || !strings.Contains(block, "gates: for k in a b; do echo $k; done => 0; make check => 0") {
		t.Fatalf("capture block %q ok %v", block, ok)
	}

	// A review gate item still obeys the rules a fenced entry does: a command and an exit 0-3.
	bad := loop.ParseReview(`{"kind": "review", "decision": "APPROVE", "head": "` + shaA + `", "gates": [{"command": "make check", "exit": 9}]}`)
	if joined := strings.Join(bad.ParseErrors, "\n"); !strings.Contains(joined, loop.CodeBlockValue) {
		t.Fatalf("review gate rules: %v", bad.ParseErrors)
	}
}

// A JSON checks item still obeys the rules a fenced entry does: a command and an exit 0-3.
func TestJSONChecksRejectBadItems(t *testing.T) {
	for name, checks := range map[string]string{
		"missing command":   `[{"exit": 0}]`,
		"missing exit":      `[{"command": "make check"}]`,
		"exit out of range": `[{"command": "make check", "exit": 9}]`,
		"exit not integer":  `[{"command": "make check", "exit": "nope"}]`,
	} {
		r := loop.ParseReceipt("r", `{"kind": "receipt", "changed": "a.go", "commit": "none", "verdict": "progress",
  "next": "none", "ask": "none", "checks": `+checks+`}`)
		if len(r.ParseErrors) == 0 || !strings.Contains(r.ParseErrors[0], loop.CodeBlockValue) {
			t.Fatalf("%s: errors %v", name, r.ParseErrors)
		}
	}
}

// A SHA-256 repository names commits with 64 hex digits; anything between is rejected.
func TestFullSHAAcceptsSHA256(t *testing.T) {
	sha256 := strings.Repeat("ab", 32)
	r := loop.ParseReview(`{"kind": "review", "decision": "APPROVE", "head": "` + sha256 + `", "gates": [], "merged": "no", "comment-url": "none"}`)
	if len(r.ParseErrors) != 0 || r.Head != sha256 {
		t.Fatalf("64-hex head rejected: %+v", r)
	}
	r = loop.ParseReview(`{"kind": "review", "decision": "APPROVE", "head": "` + strings.Repeat("a", 50) + `", "gates": [], "merged": "no", "comment-url": "none"}`)
	if len(r.ParseErrors) == 0 {
		t.Fatal("50-hex head accepted")
	}
}
