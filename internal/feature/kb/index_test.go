package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

func indexFixture(t *testing.T, tomlBody string) string {
	t.Helper()
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "platform.toml"), tomlBody)
	if err := os.MkdirAll(filepath.Join(root, "docs", "playbooks"), 0o755); err != nil {
		t.Fatalf("mkdir playbooks: %v", err)
	}
	return root
}

func TestIndexRenderingAndPlaybooks(t *testing.T) {
	t.Run("class marks, default repos group, superseded playbooks, and domain sorting", func(t *testing.T) {
		root := indexFixture(t, `
[repo.zeta]
url = "u1"
branch = "main"
gist = "Last in alpha, first in TOML."
class = "personal"
stack = ["Go", "Cobra"]

[repo.alpha]
url = "u2"
branch = "trunk"
gist = "First in alpha."

[repo.ext]
url = "u3"
branch = "main"
gist = "External repo."
class = "external"

[ref.z-uncat]
url = "r1"
gist = "Uncat ref."
category = ""

[ref.b-go]
url = "r2"
gist = "Go ref."
category = "langs"
domain = "go"

[ref.a-go]
url = "r3"
gist = "Another Go ref."
category = "langs"
domain = "go"
`)
		writeFixtureFile(t, filepath.Join(root, "docs", "playbooks", "index.md"), "## index\n\nSkip.\n")
		writeFixtureFile(t, filepath.Join(root, "docs", "playbooks", "kept.md"), "---\nstatus: active\n---\n\n## kept\n\nStill used.\n")
		writeFixtureFile(t, filepath.Join(root, "docs", "playbooks", "gone.md"), "---\nstatus: superseded\n---\n\n## gone\n\nReplaced.\n")
		writeFixtureFile(t, filepath.Join(root, "AGENTS.md"), "# Authored instructions\n")
		writeFixtureFile(t, filepath.Join(root, "docs", "catalog.md"), "# Authored catalog\n")

		env := &cli.Env{RootDir: root}
		code, stdout, stderr := runKB(t, env, "index")
		if code != cli.ExitOK || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if stdout != "wrote AGENTS.md\nwrote docs/catalog.md\n" {
			t.Fatalf("stdout=%q", stdout)
		}

		agentsData, _ := os.ReadFile(filepath.Join(root, "AGENTS.md"))
		agents := string(agentsData)
		if !strings.HasPrefix(agents, "# Authored instructions\n\n<!-- ws:index:begin -->") {
			t.Fatalf("AGENTS.md did not preserve prose or append cleanly:\n%s", agents)
		}
		for _, want := range []string{
			"- **alpha** — First in alpha.",
			"- **ext** (external) — External repo.",
			"- **zeta** (personal) — Last in alpha, first in TOML.",
			"- **[kept](docs/playbooks/kept.md)** — Still used.",
			"- **repos** — `zeta`, `alpha`, `ext`",
		} {
			if !strings.Contains(agents, want) {
				t.Errorf("AGENTS.md missing %q", want)
			}
		}
		if strings.Contains(agents, "gone") || strings.Contains(agents, "index.md") {
			t.Errorf("AGENTS.md included superseded or index playbook:\n%s", agents)
		}

		catData, _ := os.ReadFile(filepath.Join(root, "docs", "catalog.md"))
		catDoc := string(catData)
		for _, want := range []string{
			"- **Where**: `vendor/zeta/` on `main`",
			"- **Stack**: Go | Cobra",
			"#### go\n\n- **a-go** — Another Go ref.\n- **b-go** — Go ref.",
			"#### uncategorised\n\n- **z-uncat** — Uncat ref.",
		} {
			if !strings.Contains(catDoc, want) {
				t.Errorf("docs/catalog.md missing %q\n%s", want, catDoc)
			}
		}
		if strings.Index(catDoc, "#### go") > strings.Index(catDoc, "#### uncategorised") {
			t.Errorf("uncategorised domain was not placed last:\n%s", catDoc)
		}

		// Idempotent second run writes nothing.
		code2, stdout2, stderr2 := runKB(t, env, "index")
		if code2 != cli.ExitOK || stdout2 != "" || stderr2 != "" {
			t.Fatalf("second run code=%d stdout=%q stderr=%q", code2, stdout2, stderr2)
		}

		// Clean --check passes.
		codeC, stdoutC, stderrC := runKB(t, env, "index", "--check")
		if codeC != cli.ExitOK || stdoutC != "" || stderrC != "" {
			t.Fatalf("clean check code=%d stdout=%q stderr=%q", codeC, stdoutC, stderrC)
		}

		// Mutate platform.toml -> stale --check exits 1 and reports both targets.
		writeFixtureFile(t, filepath.Join(root, "platform.toml"), "[repo.alpha]\nurl=\"u\"\nbranch=\"main\"\ngist=\"Updated.\"\n")
		codeS, stdoutS, stderrS := runKB(t, env, "index", "--check")
		if codeS != cli.ExitFail || stdoutS != "" {
			t.Fatalf("stale check code=%d stdout=%q stderr=%q", codeS, stdoutS, stderrS)
		}
		if stderrS != "AGENTS.md is stale -- run `make index`\ndocs/catalog.md is stale -- run `make index`\n" {
			t.Fatalf("stderrS=%q", stderrS)
		}
	})

	t.Run("marker splice replaces existing block and preserves surrounding prose", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "AGENTS.md")
		writeFixtureFile(t, p, "Top prose.\n\n<!-- ws:index:begin -->\nOLD\n<!-- ws:index:end -->\n\nBottom prose.\n")
		_, next, err := spliceBlock(p, "<!-- ws:index:begin -->\nNEW\n<!-- ws:index:end -->", indexBegin, indexEnd)
		if err != nil {
			t.Fatalf("spliceBlock: %v", err)
		}
		want := "Top prose.\n\n<!-- ws:index:begin -->\nNEW\n<!-- ws:index:end -->\n\nBottom prose.\n"
		if next != want {
			t.Fatalf("got %q, want %q", next, want)
		}
	})

	t.Run("invalid class and bad args exit codes", func(t *testing.T) {
		root := indexFixture(t, "[repo.demo]\nurl=\"u\"\nbranch=\"main\"\ngist=\"d\"\nclass=\"toy\"\n")
		env := &cli.Env{RootDir: root}

		code, _, stderr := runKB(t, env, "index")
		if code != cli.ExitFail || !strings.Contains(stderr, "personal") {
			t.Fatalf("invalid class code=%d stderr=%q", code, stderr)
		}

		codeFlag, _, stderrFlag := runKB(t, env, "index", "--bogus")
		if codeFlag != cli.ExitUsage || !strings.HasPrefix(stderrFlag, "cli:bad-args: ") {
			t.Fatalf("bad flag code=%d stderr=%q", codeFlag, stderrFlag)
		}

		codePos, _, _ := runKB(t, env, "index", "extra-arg")
		if codePos != cli.ExitUsage {
			t.Fatalf("positional arg code=%d want 2", codePos)
		}
	})
}
