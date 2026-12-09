package kb

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
)

func syncFixture(t *testing.T) (root string, indexes []string, before []string) {
	t.Helper()
	root = t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "platform.toml"), "[group]\n")
	family := filepath.Join(root, "docs", "runbooks", "audits")
	bucket := filepath.Join(family, "2026-10")
	writeFixtureFile(t, filepath.Join(bucket, "2026-10-13-new-audit.md"),
		"---\ntitle: 2026-10-13 new audit\n---\n\n## new audit\n\nSynthetic finding.\n")
	indexes = []string{
		filepath.Join(bucket, "index.md"),
		filepath.Join(family, "index.md"),
	}
	for _, p := range indexes {
		target := "2026-10/2026-10-12-existing.md"
		if strings.HasPrefix(p, bucket) {
			target = "2026-10-12-existing.md"
		}
		writeFixtureFile(t, p, "---\nmodified: 2026-10-12T12:00\n---\n\n## audits\n\n| Date | Audit | Verdict |\n| --- | --- | --- |\n| 2026-10-12 | [existing]("+target+") | Keep manual summary. |\n")
	}
	for _, p := range indexes {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		before = append(before, string(data))
	}
	return root, indexes, before
}

func TestFormatRowFamiliesAndLinks(t *testing.T) {
	root := t.TempDir()

	cases := []struct {
		name     string
		family   string
		rel      string
		content  string
		isRoot   bool
		existing *indexRow
		want     string
	}{
		{
			name:    "research strips markdown links from body fallback",
			family:  "research",
			rel:     "2026-10/2026-10-16-note.md",
			content: "---\ntitle: 2026-10-16 note\ntype: research\n---\n\n## 2026-10-16 note\n\nIt informs [the track](2026-10-13-track.md) and [docs](https://example.com).\n",
			isRoot:  true,
			want:    "| 2026-10-16 | [2026-10-16 note](2026-10/2026-10-16-note.md) | It informs the track and docs. |",
		},
		{
			name:     "borrowed row strips markdown links too",
			family:   "research",
			rel:      "2026-10/2026-10-16-note.md",
			content:  "---\ntitle: unused\n---\n",
			isRoot:   true,
			existing: &indexRow{LinkText: "note", Extra: "See [the track](2026-10-13-track.md)."},
			want:     "| 2026-10-16 | [note](2026-10/2026-10-16-note.md) | See the track. |",
		},
		{
			name:    "audit prefers authored summary over opening prose",
			family:  "audits",
			rel:     "2026-11/2026-11-06-check.md",
			content: "---\ntitle: 2026-11-06 check\ntype: audit\nsummary: \"3 of 9 claims were wrong and fixed\"\n---\n\n## 2026-11-06 check\n\nOpening premise.\n",
			isRoot:  false,
			want:    "| 2026-11-06 | [2026-11-06 check](2026-11-06-check.md) | 3 of 9 claims were wrong and fixed |",
		},
		{
			name:    "audit uses Verdict bold line over summary",
			family:  "audits",
			rel:     "2026-11/2026-11-06-verdict.md",
			content: "---\ntitle: 2026-11-06 verdict\nsummary: summary text\n---\n\n**Verdict**: PASS: all green\n",
			isRoot:  false,
			want:    "| 2026-11-06 | [2026-11-06 verdict](2026-11-06-verdict.md) | PASS: all green |",
		},
		{
			name:    "pitfall strips leading date from title and takes rule from ### why",
			family:  "pitfalls",
			rel:     "2026-10/2026-10-01-trap.md",
			content: "---\ntitle: 2026-10-01 trap\n---\n\n### tried\n\nx\n\n### why it failed\n\n- Never trust silent defaults.\n",
			isRoot:  false,
			want:    "| 2026-10-01 | [trap](2026-10-01-trap.md) | Never trust silent defaults. |",
		},
		{
			name:    "incident combines severity and root cause with defaults",
			family:  "incidents",
			rel:     "2026-10/2026-10-02-outage.md",
			content: "---\ntitle: 2026-10-02 outage\n---\n\n**Severity** P1 — brief\n**Root cause** Disk full\n",
			isRoot:  false,
			want:    "| 2026-10-02 | [2026-10-02 outage](2026-10-02-outage.md) | P1 | Disk full |",
		},
		{
			name:    "incident defaults when severity and root cause absent",
			family:  "incidents",
			rel:     "2026-10/2026-10-03-minor.md",
			content: "---\ntitle: 2026-10-03 minor\n---\n\nDetails.\n",
			isRoot:  false,
			want:    "| 2026-10-03 | [2026-10-03 minor](2026-10-03-minor.md) | P2 | Unconfirmed |",
		},
		{
			name:    "plans omit third column",
			family:  "plans",
			rel:     "2026-10/2026-10-04-plan.md",
			content: "---\ntitle: 2026-10-04 plan\n---\n",
			isRoot:  false,
			want:    "| 2026-10-04 | [2026-10-04 plan](2026-10-04-plan.md) |",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(root, tc.rel)
			writeFixtureFile(t, p, tc.content)
			got, err := formatRow(p, tc.family, tc.isRoot, tc.existing)
			if err != nil {
				t.Fatalf("formatRow: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseIndexAndTimestamp(t *testing.T) {
	t.Run("drops non-row pipe lines quirk", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "index.md")
		writeFixtureFile(t, p, "| Date | Title | Summary |\n| --- | --- | --- |\n| 2026-10-02 | [ok](2026-10-02-ok.md) | fine |\n| malformed pipe row |\n\nAfter.\n")
		parsed, err := parseIndexFile(p)
		if err != nil || parsed == nil {
			t.Fatalf("parseIndexFile: %v", err)
		}
		if len(parsed.Rows) != 1 || parsed.Rows[0].Filename != "2026-10-02-ok.md" {
			t.Fatalf("rows = %+v", parsed.Rows)
		}
		if !slices.Equal(parsed.Post, []string{"", "After."}) {
			t.Fatalf("post = %q", parsed.Post)
		}
	})

	t.Run("updateModifiedTimestamp only touches frontmatter", func(t *testing.T) {
		sample := "---\ntitle: test\nmodified: 2026-10-01T10:00\n---\n\nmodified: keep-me\n"
		got := updateModifiedTimestamp(sample, "2026-10-11T23:59")
		if !strings.Contains(got, "modified: 2026-10-11T23:59") || !strings.Contains(got, "modified: keep-me") {
			t.Fatalf("got = %q", got)
		}
	})
}

func TestSyncIndexesAndMisplaced(t *testing.T) {
	t.Run("dry run reports missing rows without writing", func(t *testing.T) {
		root, indexes, before := syncFixture(t)
		changed, updated, err := syncIndexes(true, filepath.Join(root, "docs"), root, "2026-12-01T12:00")
		if err != nil {
			t.Fatalf("syncIndexes: %v", err)
		}
		wantUpdated := []string{"docs/runbooks/audits/2026-10/index.md", "docs/runbooks/audits/index.md"}
		if changed != 2 || !slices.Equal(updated, wantUpdated) {
			t.Fatalf("changed=%d updated=%v", changed, updated)
		}
		for i, p := range indexes {
			data, _ := os.ReadFile(p)
			if string(data) != before[i] {
				t.Errorf("dry run modified %s", p)
			}
		}
	})

	t.Run("sync inserts newest-first, keeps existing rows, updates modified, then is idempotent", func(t *testing.T) {
		root, indexes, _ := syncFixture(t)
		changed, updated, err := syncIndexes(false, filepath.Join(root, "docs"), root, "2026-12-01T12:00")
		if err != nil {
			t.Fatalf("syncIndexes: %v", err)
		}
		if changed != 2 || len(updated) != 2 {
			t.Fatalf("changed=%d updated=%v", changed, updated)
		}
		for i, p := range indexes {
			parsed, err := parseIndexFile(p)
			if err != nil {
				t.Fatalf("parseIndexFile: %v", err)
			}
			if len(parsed.Rows) != 2 || parsed.Rows[0].Date != "2026-10-13" || parsed.Rows[1].Date != "2026-10-12" {
				t.Fatalf("rows[%d] = %+v", i, parsed.Rows)
			}
			if parsed.Rows[1].Extra != "Keep manual summary." {
				t.Fatalf("existing row mutated: %+v", parsed.Rows[1])
			}
			data, _ := os.ReadFile(p)
			if !strings.Contains(string(data), "modified: 2026-12-01T12:00") {
				t.Fatalf("missing updated timestamp in %s: %s", p, string(data))
			}
		}
		changed2, updated2, _ := syncIndexes(false, filepath.Join(root, "docs"), root, "2026-12-01T12:05")
		if changed2 != 0 || len(updated2) != 0 {
			t.Fatalf("second sync changed=%d updated=%v", changed2, updated2)
		}
	})

	t.Run("misplaced records rule", func(t *testing.T) {
		root := t.TempDir()
		family := filepath.Join(root, "docs", "runbooks", "audits")
		files := map[string]bool{
			"index.md":                          false,
			"2026-11/index.md":                  false,
			"2026-11/2026-11-06-ok.md":          false,
			"_drafts/2026-11-06-wip.md":         false,
			"2026-11/notes.txt":                 false,
			"2026-11-06-at-root.md":             true,
			"old/2026-01-01-legacy.md":          true,
			"2026-11/deeper/2026-11-06-nest.md": true,
		}
		var want []string
		for rel, bad := range files {
			writeFixtureFile(t, filepath.Join(family, rel), "---\ntitle: x\n---\n")
			if bad {
				want = append(want, "docs/runbooks/audits/"+rel)
			}
		}
		slices.Sort(want)
		got, err := misplacedRecords(filepath.Join(root, "docs"), root)
		if err != nil {
			t.Fatalf("misplacedRecords: %v", err)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestSyncIndexesCLI(t *testing.T) {
	t.Run("check, write, idempotent, and unknown args ignored", func(t *testing.T) {
		root, _, _ := syncFixture(t)
		env := &cli.Env{RootDir: root, Now: func() time.Time { return fixedNow }}

		code, stdout, stderr := runKB(t, env, "sync-indexes", "--check", "--unknown-flag", "positional")
		if code != cli.ExitFail || stdout != "" {
			t.Fatalf("check stale code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "2 index file(s) missing document rows -- run `uta kb sync-indexes`:") {
			t.Fatalf("stderr=%q", stderr)
		}

		// Write mode (with unknown args still ignored).
		codeW, stdoutW, stderrW := runKB(t, env, "sync-indexes", "--bogus", "extra")
		if codeW != cli.ExitOK || stderrW != "" || !strings.Contains(stdoutW, "synced 2 index file(s):") {
			t.Fatalf("write code=%d stdout=%q stderr=%q", codeW, stdoutW, stderrW)
		}

		// Clean check.
		codeC, stdoutC, stderrC := runKB(t, env, "sync-indexes", "--check")
		if codeC != cli.ExitOK || stderrC != "" || stdoutC != "kb indexes: all listing tables up to date\n" {
			t.Fatalf("clean check code=%d stdout=%q stderr=%q", codeC, stdoutC, stderrC)
		}

		// Clean write.
		codeW2, stdoutW2, _ := runKB(t, env, "sync-indexes")
		if codeW2 != cli.ExitOK || stdoutW2 != "kb indexes: already up to date\n" {
			t.Fatalf("clean write code=%d stdout=%q", codeW2, stdoutW2)
		}
	})

	t.Run("layout mode clean and misplaced", func(t *testing.T) {
		root, _, _ := syncFixture(t)
		env := &cli.Env{RootDir: root}

		code, stdout, stderr := runKB(t, env, "sync-indexes", "--layout")
		if code != cli.ExitOK || stderr != "" || stdout != "kb layout: every dated record sits in a YYYY-MM folder\n" {
			t.Fatalf("clean layout code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		writeFixtureFile(t, filepath.Join(root, "docs", "conversations", "2026-10-01-lost.md"), "---\ntitle: lost\n---\n")
		codeBad, stdoutBad, stderrBad := runKB(t, env, "sync-indexes", "--layout")
		if codeBad != cli.ExitFail || stdoutBad != "" {
			t.Fatalf("bad layout code=%d stdout=%q stderr=%q", codeBad, stdoutBad, stderrBad)
		}
		if !strings.Contains(stderrBad, "1 dated record(s) outside a YYYY-MM folder") ||
			!strings.Contains(stderrBad, "  docs/conversations/2026-10-01-lost.md\n") {
			t.Fatalf("stderrBad=%q", stderrBad)
		}
	})
}
