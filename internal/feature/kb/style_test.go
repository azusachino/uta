package kb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
)

func TestCheckStyleText(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []styleProblem
	}{
		{
			name: "conforming prose",
			text: "# Title\n\nOne statement.\nAnother statement.\n",
		},
		{
			name: "wrapped sentence",
			text: "The bot sends\na briefing.\n",
			want: []styleProblem{{Line: 1, Rule: "wrapped-sentence", Detail: "the sentence continues on the next line"}},
		},
		{
			name: "frontmatter is data",
			text: "---\ntitle: sample\ncreated: 2026-12-01T10:00\n---\n\nOne statement.\n",
		},
		{
			name: "code is not prose",
			text: "```text\nan + unclosed line\n```\n",
		},
		{
			name: "a list item may continue on an indented line",
			text: "- label\n  - detail.\n",
		},
		{
			name: "a heading ends the paragraph",
			text: "The rules are\n\n## Next\n",
		},
		{
			name: "a loose list is still one list",
			text: "- one\n\n- two\n",
		},
		{
			name: "two lists under different labels",
			text: "- one\n\nLead-in:\n\n- two\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := checkStyleText(tc.text)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("problem %d: got %v, want %v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestJoinWrappedText(t *testing.T) {
	in := "---\ntitle: x\ncreated: 2026-12-01T10:00\n---\n\nThe bot sends\na briefing.\n\n- item one\n  continued here\n"
	want := "---\ntitle: x\ncreated: 2026-12-01T10:00\n---\n\nThe bot sends a briefing.\n\n- item one continued here\n"
	got, joined := joinWrappedText(in)
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if joined != 2 {
		t.Fatalf("joined %d lines, want 2", joined)
	}
}

func TestJoinWrappedTextLeavesCodeAlone(t *testing.T) {
	in := "```text\nclass Solution:\n    def f(self):\n```\n"
	got, joined := joinWrappedText(in)
	if got != in || joined != 0 {
		t.Fatalf("code was touched: %q (joined %d)", got, joined)
	}
}

func TestStyleCommandCheckAndFix(t *testing.T) {
	root := kbFixture(t)
	path := filepath.Join(root, "docs", "page.md")
	writeFixtureFile(t, path, "The bot sends\na briefing.\n")

	env := &cli.Env{RootDir: root}
	code, _, stderr := runKB(t, env, "style", "docs")
	if code != cli.ExitFail {
		t.Fatalf("check exit = %d, want %d (stderr %q)", code, cli.ExitFail, stderr)
	}
	if !strings.Contains(stderr, "page.md:1: wrapped-sentence") {
		t.Fatalf("stderr = %q, want a wrapped-sentence problem", stderr)
	}

	if code, stdout, _ := runKB(t, env, "style", "--fix", "docs"); code != cli.ExitOK {
		t.Fatalf("fix exit = %d, want 0 (stdout %q)", code, stdout)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(raw) != "The bot sends a briefing.\n" {
		t.Fatalf("fixed text = %q", raw)
	}
	if code, _, _ := runKB(t, env, "style", "docs"); code != cli.ExitOK {
		t.Fatalf("check after fix exit = %d, want 0", code)
	}
}

func TestStyleCommandConformingDocs(t *testing.T) {
	root := kbFixture(t)
	writeFixtureFile(t, filepath.Join(root, "docs", "page.md"), "---\ntitle: x\n---\n\nOne statement.\n")
	env := &cli.Env{RootDir: root}
	code, stdout, stderr := runKB(t, env, "style", "docs")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "conform") {
		t.Fatalf("stdout = %q", stdout)
	}
}

// TestStyleChangedFlag covers `uta kb style --changed`, which every `make check`
// run reaches: the ratchet must read git's own list, check only what it names, and
// tell the operator plainly when git cannot be asked.
func TestStyleChangedFlag(t *testing.T) {
	root := kbFixture(t)
	changedPage := filepath.Join(root, "docs", "changed.md")
	quietPage := filepath.Join(root, "docs", "quiet.md")
	writeFixtureFile(t, changedPage, "The bot sends\na briefing.\n")
	writeFixtureFile(t, quietPage, "The bot still sends\na briefing.\n")

	// One modified page, one staged rename, one deleted page, one untracked page,
	// and one path that is not Markdown at all: only the real files count.
	status := sys.Result{Stdout: "" +
		" M docs/changed.md\n" +
		"R  docs/old.md -> docs/renamed.md\n" +
		" D docs/gone.md\n" +
		"?? docs/new.md\n" +
		" M platform.toml\n" +
		` M "docs/spaced name.md"` + "\n"}
	writeFixtureFile(t, filepath.Join(root, "docs", "renamed.md"), "Clean page.\n")
	writeFixtureFile(t, filepath.Join(root, "docs", "new.md"), "Clean page.\n")
	writeFixtureFile(t, filepath.Join(root, "docs", "spaced name.md"), "Clean page.\n")

	fake := &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Name != "git" || !slices.Equal(cmd.Args, []string{"status", "--porcelain", "--", "*.md"}) {
			return sys.Result{}, fmt.Errorf("unexpected command: %s %v", cmd.Name, cmd.Args)
		}
		if cmd.Dir != root {
			return sys.Result{}, fmt.Errorf("git status ran in %s, want the workstation root", cmd.Dir)
		}
		return status, nil
	}}
	env := &cli.Env{RootDir: root, Runner: fake}

	code, stdout, stderr := runKB(t, env, "style", "--changed")
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d (stdout %q)", code, cli.ExitFail, stdout)
	}
	if !strings.Contains(stderr, "docs/changed.md:1: wrapped-sentence") {
		t.Fatalf("stderr = %q, want the changed page reported", stderr)
	}
	if strings.Contains(stderr, "quiet.md") {
		t.Fatalf("stderr = %q, want the unchanged page left out of the ratchet", stderr)
	}

	code, stdout, _ = runKB(t, env, "style", "--changed", "--fix")
	if code != cli.ExitOK {
		t.Fatalf("fix exit = %d, want 0 (stdout %q)", code, stdout)
	}
	if raw, err := os.ReadFile(quietPage); err != nil || string(raw) != "The bot still sends\na briefing.\n" {
		t.Fatalf("unchanged page was rewritten: %q (%v)", raw, err)
	}

	t.Run("no changed Markdown is not a failure", func(t *testing.T) {
		empty := &sys.FakeRunner{Handler: func(context.Context, sys.Cmd) (sys.Result, error) {
			return sys.Result{}, nil
		}}
		code, stdout, stderr := runKB(t, &cli.Env{RootDir: root, Runner: empty}, "style", "--changed")
		if code != cli.ExitOK || !strings.Contains(stdout, "nothing changed") {
			t.Fatalf("exit = %d stdout = %q stderr = %q, want a quiet success", code, stdout, stderr)
		}
	})

	t.Run("a failed git status is a check failure, not a silent pass", func(t *testing.T) {
		broken := &sys.FakeRunner{Handler: func(context.Context, sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: 128, Stderr: "fatal: not a git repository"}, nil
		}}
		code, _, stderr := runKB(t, &cli.Env{RootDir: root, Runner: broken}, "style", "--changed")
		if code != cli.ExitFail {
			t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitFail, stderr)
		}
		if !strings.Contains(stderr, "not a git repository") {
			t.Fatalf("stderr = %q, want git's own message", stderr)
		}
	})
}

// An installed skill's Markdown belongs to its upstream repository, and `uta
// skills` overwrites it: the changed-only ratchet must neither report nor fix it,
// while a locally maintained skill is still checked.
func TestStyleChangedSkipsInstalledSkills(t *testing.T) {
	root := kbFixture(t)
	upstream := filepath.Join(root, ".agents", "skills", "upstream-guide", "SKILL.md")
	local := filepath.Join(root, ".agents", "skills", "mine", "SKILL.md")
	writeFixtureFile(t, upstream, "The guide explains\none thing.\n")
	writeFixtureFile(t, local, "My skill explains\none thing.\n")
	writeFixtureFile(t, filepath.Join(root, "platform.toml"), "[skills]\nlocal = [\"mine\"]\n")

	fake := &sys.FakeRunner{Handler: func(context.Context, sys.Cmd) (sys.Result, error) {
		return sys.Result{Stdout: "" +
			" M .agents/skills/upstream-guide/SKILL.md\n" +
			" M .agents/skills/mine/SKILL.md\n"}, nil
	}}
	env := &cli.Env{RootDir: root, Runner: fake}

	code, _, stderr := runKB(t, env, "style", "--changed")
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitFail, stderr)
	}
	if strings.Contains(stderr, "upstream-guide") {
		t.Fatalf("stderr = %q, want the installed skill left to its upstream", stderr)
	}
	if !strings.Contains(stderr, "skills/mine/SKILL.md:1: wrapped-sentence") {
		t.Fatalf("stderr = %q, want the local skill still checked", stderr)
	}

	if code, _, stderr := runKB(t, env, "style", "--changed", "--fix"); code != cli.ExitOK {
		t.Fatalf("fix exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if raw, err := os.ReadFile(upstream); err != nil || string(raw) != "The guide explains\none thing.\n" {
		t.Fatalf("installed skill was rewritten: %q (%v)", raw, err)
	}
}

// A catalog that will not parse must fail the gate: silently treating it as "no
// local skills" would uncheck exactly the files the flag is meant to protect.
func TestStyleChangedFailsOnAMalformedCatalog(t *testing.T) {
	root := kbFixture(t)
	writeFixtureFile(t, filepath.Join(root, "platform.toml"), "[skills\nlocal = [")
	writeFixtureFile(t, filepath.Join(root, ".agents", "skills", "mine", "SKILL.md"), "The skill explains\none thing.\n")

	fake := &sys.FakeRunner{Handler: func(context.Context, sys.Cmd) (sys.Result, error) {
		return sys.Result{Stdout: " M .agents/skills/mine/SKILL.md\n"}, nil
	}}
	code, stdout, stderr := runKB(t, &cli.Env{RootDir: root, Runner: fake}, "style", "--changed")
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d (stdout %q)", code, cli.ExitFail, stdout)
	}
	if !strings.Contains(stderr, "platform.toml") {
		t.Fatalf("stderr = %q, want the catalog named", stderr)
	}
}
