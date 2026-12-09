package kb

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

var fixedNow = time.Date(2026, 12, 1, 12, 0, 0, 0, tokyoLocation())

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func kbFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "platform.toml"), "[group]\n")
	writeFixtureFile(t, filepath.Join(root, "tools", "tags.toml"), `[meta.meta]
description = "About this KB."

[process.audit]
description = "Auditing."

[process.pitfall]
description = "Pitfalls."

[infrastructure.operations]
description = "Operations."
`)
	writeFixtureFile(t, filepath.Join(root, "Makefile"), ".PHONY: check\ncheck:\n\t@echo ok\ninclude extra.mk\n")
	writeFixtureFile(t, filepath.Join(root, "extra.mk"), "VAR := 1\nkb-check:\n\t@echo kb\n")
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatalf("mkdir docs: %v", err)
	}
	return root
}

func runKB(t *testing.T, env *cli.Env, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	if env == nil {
		env = &cli.Env{}
	}
	env.Stdin = strings.NewReader("")
	env.Stdout = &outBuf
	env.Stderr = &errBuf
	if env.Now == nil {
		env.Now = func() time.Time { return fixedNow }
	}
	root := &cobra.Command{Use: "uta", SilenceErrors: true, SilenceUsage: true}
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	root.AddCommand(Command(env))
	root.SetArgs(append([]string{"kb"}, args...))

	err := root.ExecuteContext(context.Background())
	if err != nil && err.Error() != "" {
		_, _ = outBuf.WriteString("")
		_, _ = errBuf.WriteString("uta: " + err.Error() + "\n")
	}
	switch {
	case err == nil:
		code = cli.ExitOK
	case errors.As(err, new(*cli.ExitError)):
		var exitErr *cli.ExitError
		_ = errors.As(err, &exitErr)
		code = exitErr.Code
	default:
		code = cli.ExitUsage
	}
	return code, outBuf.String(), errBuf.String()
}

func validDocText(extraMeta, body string) string {
	return "---\n" +
		"title: sample doc\n" +
		"created: 2026-10-01T10:00\n" +
		"modified: 2026-10-01T10:00\n" +
		"type: documentation\n" +
		"status: maintained\n" +
		"maturity: stable\n" +
		"tags:\n" +
		"  - meta\n" +
		"diataxis: reference\n" +
		extraMeta +
		"---\n\n" +
		body
}

func TestFrontmatterDates(t *testing.T) {
	root := kbFixture(t)
	cenv := CheckEnv{
		Root:    root,
		DocsDir: filepath.Join(root, "docs"),
		Tags:    map[string]bool{"meta": true},
		Now:     fixedNow,
	}

	cases := []struct {
		name      string
		created   string
		modified  string
		fix       bool
		wantErr   string
		wantFixed string
	}{
		{
			name:     "accepts iso local datetime",
			created:  "2026-09-25T17:04",
			modified: "2026-09-25T17:04",
		},
		{
			name:     "rejects legacy space separator",
			created:  "2026-09-25 17:04",
			modified: "2026-09-25T17:04",
			wantErr:  "created must be a valid local ISO 8601 timestamp",
		},
		{
			name:      "fixes legacy space separator",
			created:   "2026-09-25 17:04",
			modified:  "2026-09-25T17:04",
			fix:       true,
			wantFixed: "2026-09-25T17:04",
		},
		{
			name:     "rejects future timestamp",
			created:  "2026-09-25T17:04",
			modified: "2999-01-01T00:00",
			wantErr:  "modified 2999-01-01T00:00 is in the future (Asia/Tokyo time)",
		},
		{
			name:     "rejects impossible calendar date",
			created:  "2026-02-30T17:04",
			modified: "2026-09-25T17:04",
			wantErr:  "created must be a valid local ISO 8601 timestamp",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := parseDocText(root, filepath.Join(root, "docs", "sample.md"), validDocText("", "## sample\n"))
			doc.Meta["created"] = tc.created
			doc.Meta["modified"] = tc.modified
			errs, _, changed := checkDoc(doc, tc.fix, cenv)
			if tc.wantErr != "" {
				if !slices.ContainsFunc(errs, func(s string) bool { return strings.Contains(s, tc.wantErr) }) {
					t.Fatalf("errs = %v, want substring %q", errs, tc.wantErr)
				}
				return
			}
			if len(errs) != 0 {
				t.Fatalf("unexpected errs: %v", errs)
			}
			if tc.wantFixed != "" {
				if !changed || doc.Meta["created"] != tc.wantFixed {
					t.Fatalf("changed=%v created=%v, want %q", changed, doc.Meta["created"], tc.wantFixed)
				}
			}
		})
	}
}

func TestCheckDocRules(t *testing.T) {
	root := kbFixture(t)
	runner := &sys.FakeRunner{}
	runner.Add(sys.Stub{
		Match: sys.OnCommand("git", "log", "--format=%ad", "--date=format-local:%Y-%m-%dT%H:%M", "--", filepath.Join(root, "docs", "playbooks", "deploy.md")),
		Result: sys.Result{
			Stdout: "2026-11-02T09:30\n2026-10-01T08:00\n",
		},
	})
	cenv := CheckEnv{
		Root:    root,
		DocsDir: filepath.Join(root, "docs"),
		Tags:    map[string]bool{"meta": true, "audit": true, "operations": true},
		Now:     fixedNow,
		Runner:  runner,
	}

	t.Run("missing frontmatter fails in check and backfills in fix", func(t *testing.T) {
		p := filepath.Join(root, "docs", "playbooks", "deploy.md")
		d := parseDocText(root, p, "# Deploy app\n\nSteps.\n")
		errs, _, _ := checkDoc(d, false, cenv)
		if !slices.Contains(errs, "no frontmatter") {
			t.Fatalf("errs = %v, want no frontmatter", errs)
		}
		_, warns, changed := checkDoc(d, true, cenv)
		if !changed || d.Meta["title"] != "Deploy app" || d.Meta["created"] != "2026-10-01T08:00" || d.Meta["modified"] != "2026-11-02T09:30" || d.Meta["type"] != "playbook" {
			t.Fatalf("backfilled doc = %+v, warns=%v", d.Meta, warns)
		}
		if !slices.Contains(warns, "frontmatter added -- review title and tags") {
			t.Fatalf("warns = %v", warns)
		}
	})

	t.Run("required sections for decision and pitfall", func(t *testing.T) {
		p := filepath.Join(root, "docs", "decisions", "0001-choice.md")
		body := "## choice\n\n### decision status\n\n### context\n\n### decision\n\n### alternatives considered\n"
		text := "---\ntitle: choice\ncreated: 2026-10-01T10:00\nmodified: 2026-10-01T10:00\ntype: decision\nstatus: maintained\nmaturity: stable\ntags:\n  - meta\ndiatexis: explanation\n---\n"
		_ = text
		d := parseDocText(root, p, "---\ntitle: choice\ncreated: 2026-10-01T10:00\nmodified: 2026-10-01T10:00\ntype: decision\nstatus: maintained\nmaturity: stable\ntags:\n  - meta\ndiataxis: explanation\n---\n\n"+body)
		errs, _, _ := checkDoc(d, false, cenv)
		if !slices.Contains(errs, "missing required section(s): consequences") {
			t.Fatalf("errs = %v", errs)
		}
		errs, warns, changed := checkDoc(d, true, cenv)
		if len(errs) != 0 || !changed || !strings.Contains(d.Body, "\n### consequences\n") {
			t.Fatalf("after fix errs=%v warns=%v changed=%v body=%q", errs, warns, changed, d.Body)
		}
	})

	t.Run("enum validation, tags canonicalization, unknown keys and order", func(t *testing.T) {
		p := filepath.Join(root, "docs", "Bad_Name.md")
		raw := "---\ntitle: bad\ncreated: 2026-10-01T10:00\nmodified: 2026-10-01T10:00\ntags:\n  - Operations \n  - operations\n  - audit\n  - nope\ntype: audit\nstatus: bogus\nmaturity: stable\ncustom: x\n---\n\nBody\n"
		d := parseDocText(root, p, raw)
		errs, _, _ := checkDoc(d, false, cenv)
		wantSubs := []string{
			"missing required key: diataxis",
			"status: 'bogus' not one of",
			`tags ["Operations","operations","audit","nope"] -> ["operations","nope"]`,
			"unknown tag(s) ['nope']",
			"filename not lowercase kebab-case: Bad_Name",
			"unknown frontmatter key(s): custom",
			"frontmatter keys not in canonical order",
		}
		for _, sub := range wantSubs {
			if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, sub) }) {
				t.Errorf("errs %v missing %q", errs, sub)
			}
		}
	})

	t.Run("dated filename and title prefix", func(t *testing.T) {
		p := filepath.Join(root, "docs", "runbooks", "audits", "2026-10", "2026-10-05-check.md")
		d := parseDocText(root, p, "---\ntitle: check\ncreated: 2026-10-05T10:00\nmodified: 2026-10-05T10:00\ntype: audit\nstatus: resolved\nmaturity: stable\ntags:\n  - operations\ndiataxis: explanation\n---\n\nBody\n")
		errs, _, _ := checkDoc(d, false, cenv)
		if !slices.Contains(errs, "title must be prefixed with its ISO date: 2026-10-05") {
			t.Fatalf("errs = %v", errs)
		}
		errs, _, changed := checkDoc(d, true, cenv)
		if len(errs) != 0 || !changed || d.Meta["title"] != "2026-10-05 check" {
			t.Fatalf("errs=%v changed=%v title=%v", errs, changed, d.Meta["title"])
		}
	})

	t.Run("callouts and self-closing components", func(t *testing.T) {
		p := filepath.Join(root, "docs", "callouts.md")
		body := "> [!ABSTRACT] Summary\n> Line one\n\n> [!NOTE]\n> Second\n\n:::Warning\nbad\n:::\n\n:::custom\nfold me\n:::\n\n<LenExplorer />\n\n<Metronome\n  a=\"1\"\n/>\n\n`<InlineOk />`\n\n```md\n<FencedOk />\n```\n"
		d := parseDocText(root, p, validDocText("", ""))
		d.Body = body
		errs, _, _ := checkDoc(d, false, cenv)
		want := []string{
			"line 1: legacy blockquote callout",
			"line 4: legacy blockquote callout",
			"line 7: callout type must be lowercase: :::Warning",
			"line 11: unknown callout type :::custom",
			"line 15: self-closing <LenExplorer />",
			"line 17: self-closing <Metronome />",
		}
		if len(errs) != len(want) {
			t.Fatalf("got %d errs %v, want %d %v", len(errs), errs, len(want), want)
		}
		for i, sub := range want {
			if !strings.Contains(errs[i], sub) {
				t.Errorf("errs[%d] = %q, want %q", i, errs[i], sub)
			}
		}

		// Verify --fix converts legacy callouts and folds :::custom while keeping adjacent callouts separate.
		dFix := parseDocText(root, p, validDocText("", "> [!ABSTRACT] Summary\n> Line one\n\n> [!NOTE]\n> Second\n\n:::custom\nhi\n:::\n"))
		errs, warns, changed := checkDoc(dFix, true, cenv)
		if len(errs) != 0 || !changed || len(warns) != 3 {
			t.Fatalf("fix errs=%v warns=%v changed=%v", errs, warns, changed)
		}
		if !strings.Contains(dFix.Body, ":::info Summary\nLine one\n:::\n\n:::note\nSecond\n:::") {
			t.Fatalf("converted body = %q", dFix.Body)
		}
		if !strings.Contains(dFix.Body, ":::note\nhi\n:::") {
			t.Fatalf("folded body = %q", dFix.Body)
		}
	})
}

func TestWikilinksAndGuards(t *testing.T) {
	root := kbFixture(t)
	docsDir := filepath.Join(root, "docs")
	writeFixtureFile(t, filepath.Join(root, "tools", "existing.ts"), "// ok\n")

	t.Run("wikilinks ignore code spans and fences", func(t *testing.T) {
		body := "See [[known]], [[known|alias]], `[[inline]]`, `` `[[backtick]]` ``, [[missing]], [[missing|dup]].\n\n````md\n[[fenced]]\n```\n[[nested-fence]]\n````\n"
		got := unresolvedWikilinks(body, map[string]bool{"known": true})
		if !slices.Equal(got, []string{"missing"}) {
			t.Fatalf("got %v, want [missing]", got)
		}
	})

	t.Run("makeTargets resolves includes and ignores assignments", func(t *testing.T) {
		targets := makeTargets(filepath.Join(root, "Makefile"), nil)
		for _, want := range []string{"check", "kb-check"} {
			if !targets[want] {
				t.Errorf("missing target %q in %v", want, targets)
			}
		}
		for _, unwant := range []string{".PHONY", "VAR"} {
			if targets[unwant] {
				t.Errorf("unexpected target %q", unwant)
			}
		}
	})

	t.Run("checkMakeTargets and checkToolPaths", func(t *testing.T) {
		living := parseDocText(root, filepath.Join(docsDir, "workstation.md"),
			validDocText("", "Run `make check` and `make missing-t` and `make -C vendor/x other`.\n\n```bash\nbun tools/existing.ts\nbun tools/gone.ts\n```\n\n`vendor/a/tools/gone.ts` and `tools/*.ts`.\n"))
		frozen := parseDocText(root, filepath.Join(docsDir, "runbooks", "audits", "2026-10", "2026-10-01-old.md"),
			validDocText("", "Was `make retired` and `tools/old.py`.\n"))
		superseded := parseDocText(root, filepath.Join(docsDir, "playbooks", "old.md"),
			"---\ntitle: old\ncreated: 2026-10-01T10:00\nmodified: 2026-10-01T10:00\ntype: playbook\nstatus: superseded\nmaturity: stable\ntags:\n  - meta\ndiataxis: how-to\n---\n\nWas `tools/old.py`.\n")
		project := parseDocText(root, filepath.Join(docsDir, "projects", "demo.md"),
			validDocText("", "Uses `tools/own.py`.\n"))

		docs := []*Doc{living, frozen, superseded, project}
		makeErrs := checkMakeTargets(docs, makeTargets(filepath.Join(root, "Makefile"), nil), docsDir)
		if len(makeErrs) != 1 || !strings.Contains(makeErrs[0], "docs/workstation.md:13: make missing-t") {
			t.Fatalf("makeErrs = %v", makeErrs)
		}
		toolErrs := checkToolPaths(docs, root, docsDir)
		if len(toolErrs) != 1 || !strings.Contains(toolErrs[0], "docs/workstation.md:17: tools/gone.ts does not exist") {
			t.Fatalf("toolErrs = %v", toolErrs)
		}
	})

	t.Run("frozen families skip index pages, live locations still fail", func(t *testing.T) {
		text := validDocText("", "Was `make retired` and `tools/gone.ts`.\n")
		auditRecord := parseDocText(root, filepath.Join(docsDir, "runbooks", "audits", "2026-11", "2026-11-30-x.md"), text)
		auditBucket := parseDocText(root, filepath.Join(docsDir, "runbooks", "audits", "2026-11", "index.md"), text)
		auditFamily := parseDocText(root, filepath.Join(docsDir, "runbooks", "audits", "index.md"), text)
		decision := parseDocText(root, filepath.Join(docsDir, "decisions", "0002-x.md"), text)
		liveIndex := parseDocText(root, filepath.Join(docsDir, "playbooks", "index.md"), text)

		// decisions/ is frozen too (see frozenFamilies), so only the live index fails.
		docs := []*Doc{auditRecord, auditBucket, auditFamily, decision, liveIndex}
		makeErrs := checkMakeTargets(docs, makeTargets(filepath.Join(root, "Makefile"), nil), docsDir)
		if len(makeErrs) != 1 || !strings.Contains(makeErrs[0], "docs/playbooks/index.md:13: make retired") {
			t.Fatalf("makeErrs = %v, want only the live index", makeErrs)
		}
		toolErrs := checkToolPaths(docs, root, docsDir)
		if len(toolErrs) != 1 || !strings.Contains(toolErrs[0], "docs/playbooks/index.md:13: tools/gone.ts does not exist") {
			t.Fatalf("toolErrs = %v, want only the live index", toolErrs)
		}
	})
}

func TestIndexCoverageAndOrder(t *testing.T) {
	root := kbFixture(t)
	docsDir := filepath.Join(root, "docs")
	bucketIdx := parseDocText(root, filepath.Join(docsDir, "runbooks", "audits", "2026-10", "index.md"),
		"---\ntitle: 2026-10\ncreated: 2026-10-01T10:00\nmodified: 2026-10-01T10:00\ntype: index\nstatus: maintained\nmaturity: stable\ntags:\n  - meta\n---\n\n| Date | Audit | Verdict |\n| --- | --- | --- |\n| 2026-10-01 | [first](2026-10-01-a.md) | ok |\n| 2026-10-02 | [second](2026-10-02-b.md) | ok |\n")
	page := parseDocText(root, filepath.Join(docsDir, "runbooks", "audits", "2026-10", "2026-10-03-c.md"),
		"---\ntitle: 2026-10-03 c\ncreated: 2026-10-03T10:00\nmodified: 2026-10-03T10:00\ntype: audit\nstatus: resolved\nmaturity: stable\ntags:\n  - audit\ndiataxis: explanation\n---\n\nBody\n")

	covErrs, covWarns := checkIndexCoverage([]*Doc{bucketIdx, page}, root, docsDir)
	if len(covErrs) != 0 || len(covWarns) != 1 || !strings.Contains(covWarns[0], "missing from docs/runbooks/audits/2026-10/index.md") {
		t.Fatalf("covErrs=%v covWarns=%v", covErrs, covWarns)
	}
	ordErrs := checkIndexOrder([]*Doc{bucketIdx, page}, docsDir)
	if len(ordErrs) != 1 || !strings.Contains(ordErrs[0], "not newest-first (2026-10-01 listed above 2026-10-02)") {
		t.Fatalf("ordErrs=%v", ordErrs)
	}

	covErrs2, _ := checkIndexCoverage([]*Doc{page}, root, docsDir)
	if len(covErrs2) != 1 || !strings.Contains(covErrs2[0], "dated bucket has no index.md") {
		t.Fatalf("covErrs2=%v", covErrs2)
	}
}

func TestKBCLI(t *testing.T) {
	t.Run("conforming KB exits 0 and skips underscore files", func(t *testing.T) {
		root := kbFixture(t)
		writeFixtureFile(t, filepath.Join(root, "docs", "_templates", "bad.md"), "no frontmatter at all\n")
		writeFixtureFile(t, filepath.Join(root, "docs", "spec.md"), validDocText("", "## spec\n\nRun `make check`.\n"))

		code, stdout, stderr := runKB(t, &cli.Env{RootDir: root}, "check")
		if code != cli.ExitOK || stdout != "kb: 1 document(s) conform\n" || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("warnings do not fail check", func(t *testing.T) {
		root := kbFixture(t)
		writeFixtureFile(t, filepath.Join(root, "docs", "runbooks", "audits", "2026-10", "index.md"),
			"---\ntitle: 2026-10\ncreated: 2026-10-01T10:00\nmodified: 2026-10-01T10:00\ntype: index\nstatus: maintained\nmaturity: stable\ntags:\n  - meta\n---\n\n| Date | Audit | Verdict |\n| --- | --- | --- |\n")
		writeFixtureFile(t, filepath.Join(root, "docs", "runbooks", "audits", "2026-10", "2026-10-02-a.md"),
			"---\ntitle: 2026-10-02 a\ncreated: 2026-10-02T10:00\nmodified: 2026-10-02T10:00\ntype: audit\nstatus: resolved\nmaturity: stable\ntags:\n  - operations\ndiataxis: explanation\n---\n\nBody\n")

		code, stdout, stderr := runKB(t, &cli.Env{RootDir: root}, "check")
		if code != cli.ExitOK {
			t.Fatalf("code=%d want 0, stderr=%q", code, stderr)
		}
		if !strings.HasPrefix(stderr, "warn   docs/runbooks/audits/2026-10/2026-10-02-a.md: missing from") {
			t.Fatalf("stderr=%q", stderr)
		}
		if stdout != "kb: 2 document(s) conform\n" {
			t.Fatalf("stdout=%q", stdout)
		}
	})

	t.Run("fix rewrites changed files and emits fixed and warn", func(t *testing.T) {
		root := kbFixture(t)
		target := filepath.Join(root, "docs", "note.md")
		writeFixtureFile(t, target, "---\ntitle: note\ncreated: 2026-10-01 10:00\nmodified: 2026-10-01T10:00\ntype: documentation\nstatus: maintained\nmaturity: stable\ntags: [meta]\n---\n\nBody\n")

		code, stdout, stderr := runKB(t, &cli.Env{RootDir: root}, "fix")
		if code != cli.ExitOK {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if !strings.Contains(stdout, "fixed  docs/note.md\n") || !strings.Contains(stdout, "kb: 1 document(s) conform\n") {
			t.Fatalf("stdout=%q", stdout)
		}
		if !strings.Contains(stderr, "warn   docs/note.md: diataxis added by default") {
			t.Fatalf("stderr=%q", stderr)
		}

		// Second fix run writes nothing.
		code2, stdout2, stderr2 := runKB(t, &cli.Env{RootDir: root}, "fix")
		if code2 != cli.ExitOK || stdout2 != "kb: 1 document(s) conform\n" || stderr2 != "" {
			t.Fatalf("second run code=%d stdout=%q stderr=%q", code2, stdout2, stderr2)
		}
	})

	t.Run("path narrowing resolves wikilinks across full docs tree and errors exit 1", func(t *testing.T) {
		root := kbFixture(t)
		writeFixtureFile(t, filepath.Join(root, "docs", "target.md"), validDocText("", "## target\n"))
		writeFixtureFile(t, filepath.Join(root, "docs", "good.md"), validDocText("", "See [[target]].\n"))
		writeFixtureFile(t, filepath.Join(root, "docs", "broken.md"), validDocText("", "See [[unknown-note]].\n"))

		code, stdout, stderr := runKB(t, &cli.Env{RootDir: root}, "check", filepath.Join(root, "docs", "good.md"))
		if code != cli.ExitOK || stdout != "kb: 1 document(s) conform\n" || stderr != "" {
			t.Fatalf("narrowed good code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		codeBad, _, stderrBad := runKB(t, &cli.Env{RootDir: root}, "check", filepath.Join(root, "docs", "broken.md"))
		if codeBad != cli.ExitFail {
			t.Fatalf("codeBad=%d want 1", codeBad)
		}
		if !strings.Contains(stderrBad, "error  docs/broken.md: unresolved wikilink [[unknown-note]]") ||
			!strings.Contains(stderrBad, "\n1 convention error(s) -- run `make kb-fix`, or see docs/kb-conventions.md\n") {
			t.Fatalf("stderrBad=%q", stderrBad)
		}
	})

	t.Run("unknown flag exits 2", func(t *testing.T) {
		root := kbFixture(t)
		code, _, stderr := runKB(t, &cli.Env{RootDir: root}, "check", "--bogus")
		if code != cli.ExitUsage || !strings.HasPrefix(stderr, "cli:bad-args: ") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}
