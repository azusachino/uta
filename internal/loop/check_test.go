package loop_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

type fakeGitRepo struct {
	head     string
	types    map[string]string
	resolved map[string]string
	anc      map[string]bool
	files    map[string][]string
}

func (f *fakeGitRepo) CommitType(sha string) string {
	return f.types[sha]
}

func (f *fakeGitRepo) RevParse(ref string) string {
	if ref == "HEAD" {
		return f.head
	}
	return f.resolved[ref]
}

func (f *fakeGitRepo) IsAncestor(base, sha string) bool {
	return f.anc[base+".."+sha]
}

func (f *fakeGitRepo) CommitFiles(sha, base string) ([]string, bool) {
	key := sha
	if base != "" {
		key = base + ".." + sha
	}
	files, ok := f.files[key]
	return files, ok
}

func TestEvaluate(t *testing.T) {
	git := &fakeGitRepo{
		head: shaA,
		types: map[string]string{
			shaA: "commit",
			shaB: "commit",
		},
		resolved: map[string]string{
			shaA: shaA,
			shaB: shaB,
		},
		anc: map[string]bool{
			shaB + ".." + shaA: true,
		},
		files: map[string][]string{
			shaB + ".." + shaA: {"own/a.ts"},
		},
	}

	t.Run("valid receipt passes", func(t *testing.T) {
		ev := loop.Evaluate("/x/round-1.md", makeReceiptBlock(receiptFields{changed: "own/a.ts", commit: shaA}), true, makeScopeBlock(scopeFields{base: shaB, owns: "own/**", deny: "deny/**"}), git, loop.EvaluateOptions{})
		if !ev.Ok || len(ev.Problems) != 0 || ev.Kind != "receipt" || ev.Verdict != "done" || ev.Commit != shaA {
			t.Fatalf("ev = %+v", ev)
		}
	})

	t.Run("valid report passes", func(t *testing.T) {
		ev := loop.Evaluate("/x/report.md", makeReportBlock(reportFields{verdict: "PASS", checkedAt: shaA}), false, "", git, loop.EvaluateOptions{Report: true, Expect: shaA})
		if !ev.Ok || len(ev.Problems) != 0 || ev.Kind != "report" || ev.Verdict != "PASS" || ev.Commit != shaA {
			t.Fatalf("ev = %+v", ev)
		}
	})
}

func TestReceiptJSONShape(t *testing.T) {
	t.Run("checks: none serializes checkEntries as []", func(t *testing.T) {
		r := loop.ParseReceipt("/x/round-1.md", makeReceiptBlock(receiptFields{
			changed: "a.ts",
			checks:  "none",
			commit:  "none",
			verdict: "waiting",
			ask:     "pick?",
		}))
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `"checkEntries":[]`) {
			t.Fatalf("json = %s, want checkEntries:[]", string(b))
		}
	})

	t.Run("Waiting empty slice serializes as [] not null", func(t *testing.T) {
		w := loop.Waiting(nil)
		b, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != "[]" {
			t.Fatalf("json = %s, want []", string(b))
		}
	})
}
