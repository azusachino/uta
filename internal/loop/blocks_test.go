package loop_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

func TestExtractReceipt(t *testing.T) {
	brief := "Reply with these fields:\n\n```receipt\nchanged: <paths, one line>\nchecks: <command> <exit code>; <command> <exit code>\ncommit: <full 40-hex sha or none>\nverdict: done | progress | waiting | blocked\nnext: <the next round's goal, or none>\nask: <the one decision only a person can make, or none>\n```\n"

	// TS: autoloop-blocks.test.ts :: "takes the worker's fenced reply, never the brief's template, and joins wrapped lines"
	t.Run("takes the worker's fenced reply, never the brief's template, and joins wrapped lines", func(t *testing.T) {
		screen := brief + "\n● Working…\n● Done.\n```receipt\nchanged: src/a.ts, src/b.ts\nchecks: bun test 0\ncommit: " + shaA + "\nverdict: progress\nnext: wire the\n      second half\nask: none\n```\n\n> \n"
		block, ok := loop.ExtractReceipt(screen)
		want := "```receipt\nchanged: src/a.ts, src/b.ts\nchecks: bun test 0\ncommit: " + shaA + "\nverdict: progress\nnext: wire the second half\nask: none\n```\n"
		if !ok || block != want {
			t.Fatalf("ExtractReceipt = (%q, %v), want (%q, true)", block, ok, want)
		}
		if got := loop.ParseReceipt("/x/round-1.md", block).Verdict; got != "progress" {
			t.Fatalf("Verdict = %q, want progress", got)
		}
	})

	// TS: autoloop-blocks.test.ts :: "strips TUI side borders around a fenced receipt block"
	t.Run("strips TUI side borders around a fenced receipt block", func(t *testing.T) {
		screen := "╭────────╮\n│ ```receipt │\n│ changed: a.ts │\n│ checks: make check 0 │\n│ commit: none │\n│ verdict: blocked │\n│ next: none │\n│ ask: none │\n│ ``` │\n╰────────╯\n"
		block, ok := loop.ExtractReceipt(screen)
		want := "```receipt\nchanged: a.ts\nchecks: make check 0\ncommit: none\nverdict: blocked\nnext: none\nask: none\n```\n"
		if !ok || block != want {
			t.Fatalf("ExtractReceipt = (%q, %v), want (%q, true)", block, ok, want)
		}
	})

	// TS: autoloop-blocks.test.ts :: "captures a fenced verifier report with finding lines, generics included"
	t.Run("captures a fenced verifier report with finding lines, generics included", func(t *testing.T) {
		screen := "thinking\n\n```report\nverdict: FAIL\nchecked-at: " + shaA + "\nfindings: 1\nnot-checked: e2e, no browser\nfinding: src/a.ts:4 — Map<string, X> leaks — clear it\n```\n"
		block, ok := loop.ExtractReceipt(screen)
		want := "```report\nverdict: FAIL\nchecked-at: " + shaA + "\nfindings: 1\nnot-checked: e2e, no browser\nfinding: src/a.ts:4 — Map<string, X> leaks — clear it\n```\n"
		if !ok || block != want {
			t.Fatalf("ExtractReceipt = (%q, %v), want (%q, true)", block, ok, want)
		}
	})

	// TS: autoloop-blocks.test.ts :: "returns null when only the template or unfenced text is on screen"
	t.Run("returns null when only the template or unfenced text is on screen", func(t *testing.T) {
		for _, screen := range []string{
			brief,
			"nothing here\n",
			"changed: a.ts\nchecks: bun test 0\ncommit: " + shaA + "\nverdict: done\nnext: none\nask: none\n",
		} {
			if block, ok := loop.ExtractReceipt(screen); ok {
				t.Fatalf("ExtractReceipt(%q) = (%q, true), want false", screen, block)
			}
		}
	})

	// TS: autoloop-blocks.test.ts :: "reads a fenced reply claude indented by two spaces (measured under rex, claude 2.1.332)"
	t.Run("reads a fenced reply claude indented by two spaces (measured under rex, claude 2.1.332)", func(t *testing.T) {
		screen := `  - tools/autoloop.ts:353: the "rex" branch is never reached in this case.

  ` + "```receipt" + `
  changed: none
  checks: none
  commit: none
  verdict: progress
  next: "hc" at tools/autoloop.ts:352
  ask: none
  ` + "```" + `

✻ Brewed for 7s · done 2:27 PM
                                                                  30857 tokens
────────────────────────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────────────────────────
  claude-sonnet-5-5 · ~/Projects/workspace · main* · 5…
`
		block, ok := loop.ExtractReceipt(screen)
		want := "```receipt\nchanged: none\nchecks: none\ncommit: none\nverdict: progress\nnext: \"hc\" at tools/autoloop.ts:352\nask: none\n```\n"
		if !ok || block != want {
			t.Fatalf("ExtractReceipt = (%q, %v), want (%q, true)", block, ok, want)
		}
	})

	// TS: autoloop-blocks.test.ts :: "joins agy's hard wrap at the block indent inside a fenced receipt (agy 1.5.18 under rex)"
	t.Run("joins agy's hard wrap at the block indent inside a fenced receipt (agy 1.5.18 under rex)", func(t *testing.T) {
		screen := "  3])).toBe(6) received 5 instead of 6.\n  ```receipt\n  changed: none\n  checks: bun test 1\n  commit: none\n  verdict: progress\n  next: Fix sum so expect(sum([1, 2, 3])).toBe(6) in sum.test.ts passes\n  instead of returning 5.\n  ask: none\n  ```\n────────────────\n> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)\n"
		block, ok := loop.ExtractReceipt(screen)
		want := "```receipt\nchanged: none\nchecks: bun test 1\ncommit: none\nverdict: progress\nnext: Fix sum so expect(sum([1, 2, 3])).toBe(6) in sum.test.ts passes instead of returning 5.\nask: none\n```\n"
		if !ok || block != want {
			t.Fatalf("ExtractReceipt = (%q, %v), want (%q, true)", block, ok, want)
		}
	})

	// TS: autoloop-blocks.test.ts :: "joins pi's hard wrap at a one-space indent inside a fenced report (pi 1.6.1 under rex)"
	t.Run("joins pi's hard wrap at a one-space indent inside a fenced report (pi 1.6.1 under rex)", func(t *testing.T) {
		screen := " failure. Working tree is clean at HEAD.\n ```report\n verdict: PASS\n checked-at: 7cf6f495b068244a0364ec42f50a618648d5f226\n findings: 0\n not-checked: nothing relevant; both required checks ran (bun test, exit 1;\n sum.ts read).\n ```\n────────────────\n~/lane (main)\n"
		block, ok := loop.ExtractReceipt(screen)
		want := "```report\nverdict: PASS\nchecked-at: 7cf6f495b068244a0364ec42f50a618648d5f226\nfindings: 0\nnot-checked: nothing relevant; both required checks ran (bun test, exit 1; sum.ts read).\n```\n"
		if !ok || block != want {
			t.Fatalf("ExtractReceipt = (%q, %v), want (%q, true)", block, ok, want)
		}
	})

	t.Run("captures a fenced review block on screen, skips review template, and joins wrapped lines", func(t *testing.T) {
		reviewTemplate := "Reply with:\n\n```review\ndecision: APPROVE | REQUEST_CHANGES\nhead: <full 40-hex sha>\ngates: <command> => <exit code>\nmerged: yes | no\ncomment-url: <url or none>\n```\n"
		if block, ok := loop.ExtractReceipt(reviewTemplate); ok {
			t.Fatalf("template should not match, got (%q, true)", block)
		}

		screen := reviewTemplate + "\n  ```review\n  decision: APPROVE\n  head: " + shaA + "\n  gates: make check => 0;\n  ./bin/uta --help => 0\n  merged: yes\n  comment-url: https://github.com/o/r/pull/1#comment-1\n  ```\n"
		block, ok := loop.ExtractReceipt(screen)
		want := "```review\ndecision: APPROVE\nhead: " + shaA + "\ngates: make check => 0; ./bin/uta --help => 0\nmerged: yes\ncomment-url: https://github.com/o/r/pull/1#comment-1\n```\n"
		if !ok || block != want {
			t.Fatalf("ExtractReceipt = (%q, %v), want (%q, true)", block, ok, want)
		}
		rev := loop.ParseReview(block)
		if len(rev.ParseErrors) != 0 || rev.Decision != "APPROVE" || len(rev.GateEntries) != 2 {
			t.Fatalf("ParseReview = %+v", rev)
		}
	})
}

func TestExtractBlockFromFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want string
		ok   bool
	}{
		{
			name: "extracts single review block",
			text: "Prose.\n```review\ndecision: APPROVE\nhead: " + shaA + "\ngates: make check => 0\nmerged: yes\ncomment-url: none\n```\n",
			want: "```review\ndecision: APPROVE\nhead: " + shaA + "\ngates: make check => 0\nmerged: yes\ncomment-url: none\n```\n",
			ok:   true,
		},
		{
			name: "rejects mixed receipt and review blocks",
			text: "```receipt\nchanged: none\n```\n```review\ndecision: APPROVE\n```\n",
			ok:   false,
		},
		{
			name: "rejects unclosed review block",
			text: "```review\ndecision: APPROVE\n",
			ok:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := loop.ExtractBlockFromFile(tc.text)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("ExtractBlockFromFile = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestResolveReceipt(t *testing.T) {
	onPath := func(want string) func(string) bool {
		return func(p string) bool { return p == want }
	}
	never := func(string) bool { return false }
	always := func(string) bool { return true }

	cases := []struct {
		name   string
		screen string
		cwd    string
		exists func(string) bool
		want   *loop.ReceiptPointer
	}{
		{
			// TS: autoloop-blocks.test.ts :: "strips backticks and quotes from a pointer inside a TUI border"
			name:   "strips backticks and quotes from a pointer inside a TUI border",
			screen: "╭────╮\n│ RECEIPT: `.tmp/task-1/loop/round-2.md` │\n╰────╯\n",
			cwd:    "/lane",
			exists: onPath("/lane/.tmp/task-1/loop/round-2.md"),
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/task-1/loop/round-2.md", Missing: false},
		},
		{
			// TS: autoloop-blocks.test.ts :: "the last pointer on screen wins"
			name:   "the last pointer on screen wins",
			screen: "RECEIPT: .tmp/old.md\nmore text\nRECEIPT: .tmp/new.md\n",
			cwd:    "/lane",
			exists: onPath("/lane/.tmp/new.md"),
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/new.md", Missing: false},
		},
		{
			// TS: autoloop-blocks.test.ts :: "rejoins a pointer wrapped onto the next line inside a TUI border"
			name:   "rejoins a pointer wrapped onto the next line inside a TUI border",
			screen: "╭──────────────────────────────╮\n│ RECEIPT: .tmp/roles-fix/loop/round-1 │\n│ .md │\n╰──────────────────────────────╯\n",
			cwd:    "/lane",
			exists: onPath("/lane/.tmp/roles-fix/loop/round-1.md"),
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/roles-fix/loop/round-1.md", Missing: false},
		},
		{
			// TS: autoloop-blocks.test.ts :: "rejoins a wrapped pointer with no border, splitting mid-directory"
			name:   "rejoins a wrapped pointer with no border, splitting mid-directory",
			screen: "RECEIPT: /Users/dev/Projects/workspace/.tmp/roles-fix/\nloop/round-3.md\n",
			cwd:    "/elsewhere",
			exists: onPath("/Users/dev/Projects/workspace/.tmp/roles-fix/loop/round-3.md"),
			want:   &loop.ReceiptPointer{Path: "/Users/dev/Projects/workspace/.tmp/roles-fix/loop/round-3.md", Missing: false},
		},
		{
			// pi wrapped the whole path below a bare `RECEIPT:` line (measured 2026-12-04).
			name:   "a bare RECEIPT line takes the wrapped path on the lines below",
			screen: " ```\n\n RECEIPT:\n /home/dev/ws/.worktrees/alv-w1/.tmp/al\n v/report-w1.md\n\n────\n",
			cwd:    "/elsewhere",
			exists: onPath("/home/dev/ws/.worktrees/alv-w1/.tmp/alv/report-w1.md"),
			want:   &loop.ReceiptPointer{Path: "/home/dev/ws/.worktrees/alv-w1/.tmp/alv/report-w1.md", Missing: false},
		},
		{
			// a bare `RECEIPT:` with nothing path-like below is not a pointer.
			name:   "a bare RECEIPT line with no path below is not a pointer",
			screen: "RECEIPT: .tmp/old.md\nRECEIPT:\n\nsome prose here\n",
			cwd:    "/lane",
			exists: onPath("/lane/.tmp/old.md"),
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/old.md", Missing: false},
		},
		{
			// TS: autoloop-blocks.test.ts :: "resolves a relative path against the terminal's own cwd"
			name:   "resolves a relative path against the terminal's own cwd",
			screen: "RECEIPT: loop/round-3.md\n",
			cwd:    "/lane/.tmp/roles-fix",
			exists: onPath("/lane/.tmp/roles-fix/loop/round-3.md"),
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/roles-fix/loop/round-3.md", Missing: false},
		},
		{
			// TS: autoloop-blocks.test.ts :: "keeps an absolute path as written"
			name:   "keeps an absolute path as written",
			screen: "RECEIPT: /abs/round-3.md\n",
			cwd:    "/lane",
			exists: onPath("/abs/round-3.md"),
			want:   &loop.ReceiptPointer{Path: "/abs/round-3.md", Missing: false},
		},
		{
			// TS: autoloop-blocks.test.ts :: "names the resolved path when the pointer's file is gone"
			name:   "names the resolved path when the pointer's file is gone",
			screen: "RECEIPT: loop/round-3.md\n",
			cwd:    "/lane",
			exists: never,
			want:   &loop.ReceiptPointer{Path: "/lane/loop/round-3.md", Missing: true},
		},
		{
			// TS: autoloop-blocks.test.ts :: "a missing wrapped pointer names the line as printed, not a joined guess"
			name:   "a missing wrapped pointer names the line as printed, not a joined guess",
			screen: "RECEIPT: .tmp/roles-fix/loop/round-1\n.md\n",
			cwd:    "/lane",
			exists: never,
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/roles-fix/loop/round-1", Missing: true},
		},
		{
			// TS: autoloop-blocks.test.ts :: "a stale pointer is an error, not a silent fall back to the on-screen receipt"
			name:   "a stale pointer is an error, not a silent fall back to the on-screen receipt",
			screen: makeReceiptBlock(receiptFields{commit: "none"}) + "RECEIPT: .tmp/gone.md\n",
			cwd:    "/lane",
			exists: never,
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/gone.md", Missing: true},
		},
		{
			// TS: autoloop-blocks.test.ts :: "no pointer falls back to the screen, and a template placeholder is not a pointer"
			name:   "no pointer falls back to the screen",
			screen: "changed:  a.ts\nverdict:  done\n",
			cwd:    "/lane",
			exists: always,
			want:   nil,
		},
		{
			// TS: autoloop-blocks.test.ts :: "no pointer falls back to the screen, and a template placeholder is not a pointer"
			name:   "template placeholder is not a pointer",
			screen: "Write the receipt, then print:\nRECEIPT: <path>\n",
			cwd:    "/lane",
			exists: always,
			want:   nil,
		},
		{
			// TS: autoloop-cli.test.ts :: "I5: resolveReceipt handles ~/, ● /⏺ bullets, and backticks split across a wrap"
			name:   "I5: resolveReceipt handles ● bullet",
			screen: "● RECEIPT: .tmp/t/loop/round-1.md\n",
			cwd:    "/lane",
			exists: onPath("/lane/.tmp/t/loop/round-1.md"),
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/t/loop/round-1.md", Missing: false},
		},
		{
			// TS: autoloop-cli.test.ts :: "I5: resolveReceipt handles ~/, ● /⏺ bullets, and backticks split across a wrap"
			name:   "I5: resolveReceipt handles ⏺ bullet",
			screen: "⏺ RECEIPT: .tmp/t/loop/round-1.md\n",
			cwd:    "/lane",
			exists: onPath("/lane/.tmp/t/loop/round-1.md"),
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/t/loop/round-1.md", Missing: false},
		},
		{
			// TS: autoloop-cli.test.ts :: "I5: resolveReceipt handles ~/, ● /⏺ bullets, and backticks split across a wrap"
			name:   "I5: resolveReceipt handles backticks split across a wrap",
			screen: "RECEIPT: `.tmp/very-long-task/loop/\nround-1.md`\n",
			cwd:    "/lane",
			exists: onPath("/lane/.tmp/very-long-task/loop/round-1.md"),
			want:   &loop.ReceiptPointer{Path: "/lane/.tmp/very-long-task/loop/round-1.md", Missing: false},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := loop.ResolveReceipt(tc.screen, tc.cwd, tc.exists)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ResolveReceipt = %+v, want %+v", got, tc.want)
			}
		})
	}

	// TS: autoloop-cli.test.ts :: "I5: resolveReceipt handles ~/, ● /⏺ bullets, and backticks split across a wrap"
	t.Run("I5: resolveReceipt handles ~/", func(t *testing.T) {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(home, ".tmp", "r1.md")
		got := loop.ResolveReceipt("RECEIPT: ~/.tmp/r1.md\n", "/lane", onPath(want))
		if !reflect.DeepEqual(got, &loop.ReceiptPointer{Path: want, Missing: false}) {
			t.Fatalf("ResolveReceipt = %+v, want %q", got, want)
		}
	})
}

// A relative pointer with an unknown pane directory must not resolve against the
// caller's own checkout: a same-named file there would be read as the receipt.
func TestResolveReceiptRefusesAnUnknownCwd(t *testing.T) {
	screen := "RECEIPT: .tmp/run/report.md\n"
	got := loop.ResolveReceipt(screen, "", func(string) bool { return true })
	if got == nil || !got.Unresolved {
		t.Fatalf("pointer = %+v, want an unresolved relative pointer", got)
	}
	if got.Path != ".tmp/run/report.md" {
		t.Fatalf("path = %q, want the raw relative pointer", got.Path)
	}

	// An absolute pointer needs no pane directory.
	abs := loop.ResolveReceipt("RECEIPT: /ws/.tmp/run/report.md\n", "", func(string) bool { return true })
	if abs == nil || abs.Unresolved || abs.Missing {
		t.Fatalf("pointer = %+v, want the absolute path resolved", abs)
	}

	// With a known cwd the relative pointer resolves inside it.
	ok := loop.ResolveReceipt(screen, "/ws", func(string) bool { return true })
	if ok == nil || ok.Unresolved || ok.Path != "/ws/.tmp/run/report.md" {
		t.Fatalf("pointer = %+v, want it resolved under the pane cwd", ok)
	}
}
