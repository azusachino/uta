package loop_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

// preflightRunner answers the sign-in probes and rex runs, and counts rex
// starts so a refusal can prove no block was started.
type preflightRunner struct {
	*sys.FakeRunner
	mu       sync.Mutex
	runCount int
	handler  func(sys.Cmd) (sys.Result, bool)
}

func (p *preflightRunner) Run(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
	if cmd.Name == "rex" && len(cmd.Args) > 0 && cmd.Args[0] == "run" {
		p.mu.Lock()
		p.runCount++
		p.mu.Unlock()
		return sys.Result{Stdout: `{"block_ids":["b1"]}`}, nil
	}
	if p.handler != nil {
		if res, ok := p.handler(cmd); ok {
			return res, nil
		}
	}
	return p.FakeRunner.Run(ctx, cmd)
}

func (p *preflightRunner) runs() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runCount
}

func preflightEnv(fake *preflightRunner, ws, home string) *cli.Env {
	return &cli.Env{
		Runner:  fake,
		RootDir: ws,
		EnvVar: func(key string) string {
			if key == "HOME" {
				return home
			}
			return os.Getenv(key)
		},
	}
}

func writeReviewerFixture(t *testing.T, ws, command string) {
	t.Helper()
	dir := filepath.Join(ws, ".agents", "agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cliName := looppkg.CliOf(command)
	if cliName == "" {
		cliName = "default"
	}
	content := fmt.Sprintf("---\nname: reviewer\ndefault: %s\nreviews: writer\nrunners:\n  %s:\n    command: %q\n---\n\nReview carefully.\n", cliName, cliName, command)
	if err := os.WriteFile(filepath.Join(dir, "reviewer.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchRefusesSignedOutCLI(t *testing.T) {
	cases := []struct {
		name    string
		role    string
		command string
		probe   func(sys.Cmd) (sys.Result, bool)
		want    string
	}{
		{
			name:    "claude",
			role:    "writer-claude",
			command: "claude --permission-mode auto --model sonnet",
			probe: func(cmd sys.Cmd) (sys.Result, bool) {
				if cmd.Name == "claude" {
					return sys.Result{Stdout: "{\n  \"loggedIn\": false,\n  \"authMethod\": \"none\"\n}", ExitCode: 1}, true
				}
				return sys.Result{}, false
			},
			want: "loop:signed-out claude",
		},
		{
			name:    "pi",
			role:    "writer-pi",
			command: "pi --model magpie/opencode-go/glm-5.3-flash",
			probe: func(cmd sys.Cmd) (sys.Result, bool) {
				if cmd.Name == "pi" {
					return sys.Result{Stdout: "invalid\n", ExitCode: 2}, true
				}
				return sys.Result{}, false
			},
			want: "loop:signed-out pi",
		},
		{
			name:    "agy",
			role:    "writer",
			command: "agy --mode auto --model gemini-4-hydrogen-medium",
			probe: func(cmd sys.Cmd) (sys.Result, bool) {
				if cmd.Name == "agy" {
					return sys.Result{Stderr: "Error: Please sign in to view account usage.", ExitCode: 1}, true
				}
				return sys.Result{}, false
			},
			want: "loop:signed-out agy",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REX_BLOCK", "lead")
			ws := makeFakeWorkstation(t)
			writeRoleFixture(t, ws, tc.role, tc.command, "Work.")
			fake := &preflightRunner{FakeRunner: &sys.FakeRunner{}, handler: tc.probe}
			code, _, stderr := runLoopCmd(preflightEnv(fake, ws, t.TempDir()), "dispatch", tc.role, "do x", "--run", "preflight-"+tc.name, "--name", "w1", "--cwd", ws)
			if code != cli.ExitStop {
				t.Fatalf("code=%d, want %d (stderr %q)", code, cli.ExitStop, stderr)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("stderr=%q, want %q", stderr, tc.want)
			}
			if fake.runs() != 0 {
				t.Fatalf("rex runs=%d, want 0: a signed-out dispatch must not start a block", fake.runs())
			}
		})
	}
}

func TestDispatchRefusesSameFamilyReviewer(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	// The writer ran on Anthropic; the reviewer resolves to Anthropic too.
	writeReviewerFixture(t, ws, "pi --model claude-opus-4")
	slug := "family-refuse"
	if err := looppkg.RecordBlock(ws, slug, looppkg.BlockRecord{ID: "b0", Label: slug + "-w1", Role: "writer", Model: "sonnet", At: "2026-12-10T00:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	fake := &preflightRunner{FakeRunner: &sys.FakeRunner{}}
	code, _, stderr := runLoopCmd(preflightEnv(fake, ws, t.TempDir()), "dispatch", "reviewer", "review it", "--run", slug, "--name", "r1", "--cwd", ws)
	if code != cli.ExitUsage {
		t.Fatalf("code=%d, want %d (stderr %q)", code, cli.ExitUsage, stderr)
	}
	if !strings.Contains(stderr, "must not share the writer's family") {
		t.Fatalf("stderr=%q, want the family refusal", stderr)
	}
	if fake.runs() != 0 {
		t.Fatalf("rex runs=%d, want 0", fake.runs())
	}
}

func TestDispatchAllowsDifferentFamilyReviewer(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	writeReviewerFixture(t, ws, "pi --model gemini-2.5-pro")
	slug := "family-allow"
	if err := looppkg.RecordBlock(ws, slug, looppkg.BlockRecord{ID: "b0", Label: slug + "-w1", Role: "writer", Model: "sonnet", At: "2026-12-10T00:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	fake := &preflightRunner{FakeRunner: &sys.FakeRunner{}, handler: func(cmd sys.Cmd) (sys.Result, bool) {
		if cmd.Name == "pi" {
			return sys.Result{Stdout: "ready\n"}, true // signed in: dispatch proceeds
		}
		if cmd.Name == "git" {
			return sys.Result{ExitCode: 1}, true // freshness unknown, never stale
		}
		return sys.Result{}, false
	}}
	code, stdout, stderr := runLoopCmd(preflightEnv(fake, ws, t.TempDir()), "dispatch", "reviewer", "review it", "--run", slug, "--name", "r1", "--cwd", ws)
	if code != 0 || !strings.Contains(stdout, "started as") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want a started block", code, stdout, stderr)
	}
	if fake.runs() != 1 {
		t.Fatalf("rex runs=%d, want 1", fake.runs())
	}
}
