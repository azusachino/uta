package loop_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/workstation"
)

func TestRoles(t *testing.T) {
	// TS: autoloop-board.test.ts :: "every role template launches with its first message in argv"
	t.Run("every role template launches with its first message in argv", func(t *testing.T) {
		fixtures := []string{
			"---\nname: writer\ncommand: agy --mode auto --model gemini-4-hydrogen-medium\n---\nWrite code.",
			"---\nname: verifier\ncommand: fish -c \"pi --tools read,grep,find,ls,bash --model gateway/opencode-go/deepseek-v4.1-flash\"\n---\nVerify.",
			"---\nname: reader\ncommand: claude --permission-mode auto --model haiku\n---\nRead.",
		}
		for _, raw := range fixtures {
			tpl, err := loop.ParseTemplate(raw)
			if err != nil {
				t.Fatalf("ParseTemplate: %v", err)
			}
			argv, err := loop.LaunchArgv(tpl.Command, tpl.Body+"\n\ntask")
			if err != nil {
				t.Fatalf("LaunchArgv: %v", err)
			}
			if !strings.HasSuffix(argv[len(argv)-1], "task") {
				t.Fatalf("expected last arg to end with task, got %q", argv[len(argv)-1])
			}
		}

		if wsRoot, err := workstation.FindRoot(); err == nil {
			rolesDir := filepath.Join(wsRoot, ".agents", "agents")
			if entries, err := os.ReadDir(rolesDir); err == nil {
				for _, entry := range entries {
					if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
						continue
					}
					data, err := os.ReadFile(filepath.Join(rolesDir, entry.Name()))
					if err != nil {
						t.Fatal(err)
					}
					tpl, err := loop.ParseTemplate(string(data))
					if err != nil {
						t.Fatalf("%s: %v", entry.Name(), err)
					}
					argv, err := loop.LaunchArgv(tpl.Command, tpl.Body+"\n\ntask")
					if err != nil {
						t.Fatalf("%s: %v", entry.Name(), err)
					}
					if !strings.HasSuffix(argv[len(argv)-1], "task") {
						t.Fatalf("%s: last arg = %q", entry.Name(), argv[len(argv)-1])
					}
				}
			}
		}

		gotFish, err := loop.LaunchArgv(`fish -c "pi --tools read --model m"`, `it's "go"`)
		if err != nil || !slices.Equal(gotFish, []string{"fish", "-c", "pi --tools read --model m -- $argv[1]", `it's "go"`}) {
			t.Fatalf("fish LaunchArgv = %#v, err=%v", gotFish, err)
		}
		gotSh, err := loop.LaunchArgv(`sh -c "pi --model m"`, "go")
		if err != nil || !slices.Equal(gotSh, []string{"sh", "-c", `pi --model m -- "$1"`, "sh", "go"}) {
			t.Fatalf("sh LaunchArgv = %#v, err=%v", gotSh, err)
		}
		gotAgy, err := loop.LaunchArgv("agy --mode auto --model m", "go")
		if err != nil || !slices.Equal(gotAgy, []string{"agy", "--mode", "auto", "--model", "m", "-i", "go"}) {
			t.Fatalf("agy LaunchArgv = %#v, err=%v", gotAgy, err)
		}
		gotClaude, err := loop.LaunchArgv("claude --permission-mode plan", "go")
		if err != nil || !slices.Equal(gotClaude, []string{"claude", "--permission-mode", "plan", "go"}) {
			t.Fatalf("claude LaunchArgv = %#v, err=%v", gotClaude, err)
		}
		if _, err := loop.LaunchArgv("codex", "go"); err == nil || !strings.Contains(err.Error(), "no first-message form") {
			t.Fatalf("expected no first-message form error, got %v", err)
		}
	})

	t.Run("role frontmatter block key and prose role detection", func(t *testing.T) {
		tpl, err := loop.ParseTemplate("---\nname: slicer\ncommand: claude --permission-mode auto --model sonnet\nblock: prose\n---\nSlice.")
		if err != nil || tpl.Block != "prose" {
			t.Fatalf("expected block=prose, got %+v err=%v", tpl, err)
		}
		if _, err := loop.ParseTemplate("---\nname: bad\ncommand: claude\nblock: bogus\n---\nBody"); err == nil {
			t.Fatal("expected invalid block error")
		}

		ws := t.TempDir()
		agentsDir := filepath.Join(ws, ".agents", "agents")
		if err := os.MkdirAll(agentsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agentsDir, "slicer.md"), []byte("---\nname: slicer\ncommand: claude --model sonnet\nblock: prose\n---\nSlice."), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agentsDir, "writer.md"), []byte("---\nname: writer\ncommand: agy --model m\nblock: receipt\n---\nWrite."), 0o644); err != nil {
			t.Fatal(err)
		}
		if !loop.IsProseRole(ws, "slicer") {
			t.Fatal("expected slicer with block: prose to be prose")
		}
		if loop.IsProseRole(ws, "writer") {
			t.Fatal("expected writer with block: receipt not to be prose")
		}
		if !loop.IsProseRole(ws, "advisor") || !loop.IsProseRole(ws, "advisor-agy") || !loop.IsProseRole(ws, "reader") {
			t.Fatal("expected advisor/advisor-agy/reader fallback to be prose")
		}
	})

	// TS: autoloop-board.test.ts :: "a reader's <workstation> token becomes the absolute root in the launched message"
	t.Run("a reader's <workstation> token becomes the absolute root in the launched message", func(t *testing.T) {
		root := "/ws/example"
		command := "claude --permission-mode auto --model haiku"
		body := "Over 20 lines, write `<workstation>/.tmp/answers/<slug>.md`."
		if wsRoot, err := workstation.FindRoot(); err == nil {
			if data, err := os.ReadFile(filepath.Join(wsRoot, ".agents", "agents", "reader.md")); err == nil {
				tpl, err := loop.ParseTemplate(string(data))
				if err != nil {
					t.Fatal(err)
				}
				root = wsRoot
				command = tpl.Command
				body = tpl.Body
			}
		}
		message := loop.ExpandRole(body, root)
		if strings.Contains(message, "<workstation>") {
			t.Fatalf("expected <workstation> to be expanded: %q", message)
		}
		wantPath := root + "/.tmp/answers/<slug>.md"
		if !strings.Contains(message, wantPath) {
			t.Fatalf("expected message to contain %q: %q", wantPath, message)
		}
		argv, err := loop.LaunchArgv(command, message)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(argv[len(argv)-1], wantPath) {
			t.Fatalf("expected launched message to contain %q", wantPath)
		}
	})

	// TS: autoloop-lead.test.ts :: "swap the template's model and keep its flags, wrapper included"
	t.Run("swap the template's model and keep its flags, wrapper included", func(t *testing.T) {
		verifier := `fish -c "pi --tools read,grep,find,ls,bash --model gateway/opencode-go/deepseek-v4.1-flash"`
		swapped, err := loop.WithModel(verifier, "gateway/zai/glm-5.3-flash")
		if err != nil || swapped != `fish -c "pi --tools read,grep,find,ls,bash --model gateway/zai/glm-5.3-flash"` {
			t.Fatalf("swapped = %q, err=%v", swapped, err)
		}
		swapped2, err := loop.WithModel(verifier, "gateway/zai/glm-5.4")
		if err != nil {
			t.Fatal(err)
		}
		argv, err := loop.LaunchArgv(swapped2, "go")
		if err != nil || !slices.Equal(argv, []string{"fish", "-c", "pi --tools read,grep,find,ls,bash --model gateway/zai/glm-5.4 -- $argv[1]", "go"}) {
			t.Fatalf("argv = %#v, err=%v", argv, err)
		}
		agySwapped, err := loop.WithModel("agy --mode auto --model gemini-4-hydrogen-medium", "gemini-4-neon-medium")
		if err != nil || agySwapped != "agy --mode auto --model gemini-4-neon-medium" {
			t.Fatalf("agySwapped = %q, err=%v", agySwapped, err)
		}
		if _, err := loop.WithModel("claude --permission-mode plan", "haiku"); err == nil || !strings.Contains(err.Error(), "no --model") {
			t.Fatalf("expected no --model error, got %v", err)
		}
	})

	// TS: autoloop-lead.test.ts :: "every template's primary is the role's primary in models.md"
	t.Run("every template's primary is the role's primary in models.md", func(t *testing.T) {
		wsRoot, err := workstation.FindRoot()
		if err != nil {
			t.Skip("workstation root not present")
		}
		modelsBytes, err := os.ReadFile(filepath.Join(wsRoot, ".agents", "skills", "autoloop", "references", "models.md"))
		if err != nil {
			t.Skip("models.md not present")
		}
		models := string(modelsBytes)
		pairs := [][2]string{
			{"writer", "writer"},
			{"verifier", "verifier"},
			{"reader", "reader"},
			{"advisor", "advisor"},
			{"reviewer", "reviewer"},
		}
		for _, pair := range pairs {
			role, tplName := pair[0], pair[1]
			primary := extractPrimaryModel(models, role)
			if primary == "" {
				t.Fatalf("missing primary model for role %q in models.md", role)
			}
			tplBytes, err := os.ReadFile(filepath.Join(wsRoot, ".agents", "agents", tplName+".md"))
			if err != nil {
				t.Fatal(err)
			}
			tpl, err := loop.ParseTemplate(string(tplBytes))
			if err != nil {
				t.Fatal(err)
			}
			// A template may pin its model behind a routing host
			// (`host/family/model`); models.md lists the id without it. The
			// templates are the workstation's own, so the host cannot be named
			// here: whatever it is, the model id after it must be the primary.
			got := loop.ModelOf(tpl.Command)
			if _, model, ok := strings.Cut(got, "/"); ok && model != "" {
				got = model
			}
			if got != primary {
				t.Fatalf("%s: template model %q != models.md primary %q", tplName, got, primary)
			}
		}
	})
}

func extractPrimaryModel(modelsMD, role string) string {
	for _, line := range strings.Split(modelsMD, "\n") {
		if !strings.HasPrefix(line, "| "+role) {
			continue
		}
		start := strings.Index(line, "`")
		if start < 0 {
			continue
		}
		end := strings.Index(line[start+1:], "`")
		if end < 0 {
			continue
		}
		return line[start+1 : start+1+end]
	}
	return ""
}

// A prompt appended after a list flag's values becomes another value, so a
// template that ends that way is refused instead of silently changing the prompt.
func TestLaunchArgvRefusesATrailingListFlag(t *testing.T) {
	_, err := loop.LaunchArgv("claude --permission-mode auto --disallowedTools Edit,Write", "Read this.")
	if err == nil || !strings.Contains(err.Error(), "--disallowedTools") {
		t.Fatalf("err = %v, want the list flag named", err)
	}

	// Claude's aliases and other list flags are the same hazard.
	for _, flag := range []string{"--allowed-tools", "--mcp-config", "--betas"} {
		if _, err := loop.LaunchArgv("claude --model opus "+flag+" a,b", "Read this."); err == nil {
			t.Fatalf("%s: err = nil, want the template refused", flag)
		}
	}
	// A fixed flag after the list keeps the prompt as the message.
	if _, err := loop.LaunchArgv("claude --disallowedTools Edit,Write --model opus", "Read this."); err != nil {
		t.Fatalf("err = %v, want the template accepted", err)
	}
}

// --model swaps a value, not a CLI: a model from another family is refused with
// the reason, rather than failing later inside a rex block.
func TestWithModelRefusesAnotherFamily(t *testing.T) {
	_, err := loop.WithModel("claude --permission-mode auto --model opus", "gpt-5")
	if err == nil || !strings.Contains(err.Error(), "does not switch") {
		t.Fatalf("err = %v, want the family refusal", err)
	}
	got, err := loop.WithModel("claude --permission-mode auto --model opus", "claude-sonnet-4-5")
	if err != nil {
		t.Fatalf("err = %v, want the same-family model accepted", err)
	}
	if !strings.Contains(got, "claude-sonnet-4-5") {
		t.Fatalf("command = %q, want the model replaced", got)
	}
	// pi and agy route to several vendors, so any model is their own business.
	if _, err := loop.WithModel("pi --mode json --model x", "gpt-5"); err != nil {
		t.Fatalf("err = %v, want pi left alone", err)
	}
	if _, err := loop.WithModel("agy --mode auto --model gemini-4", "claude-sonnet-4-5"); err != nil {
		t.Fatalf("err = %v, want agy left alone", err)
	}

	// A CLI whose first-message flag ends the list is not refused either.
	for _, command := range []string{"pi --mode json --tools read", "agy --mode auto --add-dir /ws"} {
		if _, err := loop.LaunchArgv(command, "Read this."); err != nil {
			t.Fatalf("%s: err = %v, want the template accepted", command, err)
		}
	}
}

func TestRunnersMapAndResolve(t *testing.T) {
	raw := `---
name: writer
description: Implement one bounded slice.
default: agy
runners:
  agy:
    model: gemini-4-hydrogen-medium
    mode: auto
  pi:
    model: magpie/opencode-go/deepseek-v4.1-flash
  claude:
    model: haiku
    effort: medium
    permission-mode: auto
    disallowed-tools: NotebookEdit
---
# Writer

Write carefully.`

	tpl, err := loop.ParseTemplate(raw)
	if err != nil {
		t.Fatalf("ParseTemplate: %v", err)
	}
	if tpl.Default != "agy" {
		t.Fatalf("Default = %q, want agy", tpl.Default)
	}
	if tpl.Command != "agy --mode auto --model gemini-4-hydrogen-medium" {
		t.Fatalf("Command = %q", tpl.Command)
	}

	// Default resolution.
	cmd, err := tpl.Resolve(loop.ResolveOptions{})
	if err != nil || cmd != "agy --mode auto --model gemini-4-hydrogen-medium" {
		t.Fatalf("Resolve default = %q, err=%v", cmd, err)
	}

	// Switch CLI + override model and effort (pi translates effort to --thinking).
	cmd, err = tpl.Resolve(loop.ResolveOptions{Runner: "pi", Model: "magpie/opencode-go/glm-5.3-flash", Effort: "high"})
	if err != nil || cmd != "pi --model magpie/opencode-go/glm-5.3-flash --thinking high" {
		t.Fatalf("Resolve pi = %q, err=%v", cmd, err)
	}

	// Claude places variadic --disallowedTools before --model and --effort so LaunchArgv accepts it.
	cmd, err = tpl.Resolve(loop.ResolveOptions{Runner: "claude", Effort: "high"})
	if err != nil || cmd != "claude --permission-mode auto --disallowedTools NotebookEdit --model haiku --effort high" {
		t.Fatalf("Resolve claude = %q, err=%v", cmd, err)
	}
	if _, err := loop.LaunchArgv(cmd, "Go."); err != nil {
		t.Fatalf("LaunchArgv(claude) = %v", err)
	}

	// Unknown runner lists sorted available runners.
	if _, err := tpl.Resolve(loop.ResolveOptions{Runner: "codex"}); err == nil || !strings.Contains(err.Error(), "agy, claude, pi") {
		t.Fatalf("expected available runners error, got %v", err)
	}

	// Family mismatch refused on override.
	if _, err := tpl.Resolve(loop.ResolveOptions{Runner: "claude", Model: "gpt-5"}); err == nil || !strings.Contains(err.Error(), "does not switch") {
		t.Fatalf("expected family mismatch error, got %v", err)
	}

	// Single runner without explicit default uses that runner.
	single, err := loop.ParseTemplate("---\nname: one\nrunners:\n  pi:\n    model: magpie/opencode-go/deepseek-v4.1-flash\n---\nBody")
	if err != nil || single.Default != "pi" {
		t.Fatalf("single runner: tpl=%+v err=%v", single, err)
	}

	// Multiple runners without default fails fast.
	if _, err := loop.ParseTemplate("---\nname: two\nrunners:\n  agy:\n    model: m\n  pi:\n    model: m\n---\nBody"); err == nil || !strings.Contains(err.Error(), "no default") {
		t.Fatalf("expected no default error, got %v", err)
	}

	// Missing default key fails fast.
	if _, err := loop.ParseTemplate("---\nname: bad\ndefault: claude\nrunners:\n  agy:\n    model: m\n---\nBody"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected missing default error, got %v", err)
	}

	// Legacy command template with --effort and --cli checks.
	legacy, err := loop.ParseTemplate("---\nname: old\ncommand: claude --permission-mode auto --model sonnet\n---\nBody")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := legacy.Resolve(loop.ResolveOptions{Runner: "claude", Effort: "high"}); err != nil || got != "claude --permission-mode auto --model sonnet --effort high" {
		t.Fatalf("legacy resolve = %q, err=%v", got, err)
	}
	if _, err := legacy.Resolve(loop.ResolveOptions{Runner: "pi"}); err == nil || !strings.Contains(err.Error(), "no runner") {
		t.Fatalf("expected legacy runner mismatch error, got %v", err)
	}
}

func TestLaunchArgvWithShellAndFallback(t *testing.T) {
	// Wraps bare command in fish -c when defaultShell is "fish".
	got, err := loop.LaunchArgvWithShell("agy --mode auto --model m", `it's "go"`, "fish")
	if err != nil || !slices.Equal(got, []string{"fish", "-c", "agy --mode auto --model m -i $argv[1]", `it's "go"`}) {
		t.Fatalf("fish wrap = %#v, err=%v", got, err)
	}

	// Preserves existing explicit shell wrapper without double-wrapping.
	got, err = loop.LaunchArgvWithShell(`sh -c "pi --model m"`, "go", "fish")
	if err != nil || !slices.Equal(got, []string{"sh", "-c", `pi --model m -- "$1"`, "sh", "go"}) {
		t.Fatalf("explicit sh wrap = %#v, err=%v", got, err)
	}

	// Falls back to direct exec when defaultShell is empty (e.g. fish not installed).
	got, err = loop.LaunchArgvWithShell("claude --permission-mode auto --model haiku", "go", "")
	if err != nil || !slices.Equal(got, []string{"claude", "--permission-mode", "auto", "--model", "haiku", "go"}) {
		t.Fatalf("direct fallback = %#v, err=%v", got, err)
	}

	// DefaultShell returns "fish" when found and "" when missing.
	if got := loop.DefaultShell(func(string) (string, error) { return "/usr/bin/fish", nil }); got != "fish" {
		t.Fatalf("DefaultShell(found) = %q, want fish", got)
	}
	if got := loop.DefaultShell(func(string) (string, error) { return "", os.ErrNotExist }); got != "" {
		t.Fatalf("DefaultShell(missing) = %q, want empty fallback", got)
	}
}

func TestFamilyForModelPiFamilies(t *testing.T) {
	blocks := []loop.BlockRecord{
		{ID: "b1", Role: "writer", Model: "magpie/opencode-go/deepseek-v4.1-flash"},
	}
	// Same pi model family is refused.
	if err := loop.CheckReviewsFamily("", blocks, "verifier", "pi --model magpie/opencode-go/deepseek-v4.1-flash", []string{"writer"}); err == nil {
		t.Fatal("expected same-family deepseek refusal")
	}
	// Different pi model family is allowed.
	if err := loop.CheckReviewsFamily("", blocks, "verifier", "pi --model magpie/opencode-go/glm-5.3-flash", []string{"writer"}); err != nil {
		t.Fatalf("expected different-family glm allowed, got %v", err)
	}
}
