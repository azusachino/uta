package loop_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

func TestOpenCommand(t *testing.T) {
	const baseSHA = "0123456789abcdef0123456789abcdef01234567"

	t.Run("open bootstraps worktree, run.jsonl, slice 1, and lint-valid brief-1.md", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		for _, d := range []string{"vendor", "node_modules"} {
			if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(ws); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		wtPath := filepath.Join(ws, ".worktrees", "demo-main")
		fake := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name != "git" {
					return sys.Result{}, nil
				}
				joined := strings.Join(cmd.Args, " ")
				switch {
				case joined == "fetch -q":
					return sys.Result{}, nil
				case joined == "rev-parse --show-toplevel":
					return sys.Result{Stdout: ws + "\n"}, nil
				case joined == "rev-parse --git-dir" || joined == "rev-parse --git-common-dir":
					return sys.Result{Stdout: ".git\n"}, nil
				case joined == "rev-parse --verify origin/main":
					return sys.Result{Stdout: baseSHA + "\n"}, nil
				case joined == "rev-parse HEAD":
					return sys.Result{Stdout: baseSHA + "\n"}, nil
				case joined == "rev-list --count HEAD..origin/main":
					return sys.Result{Stdout: "0\n"}, nil
				case joined == "rev-list --count origin/main..HEAD":
					return sys.Result{Stdout: "0\n"}, nil
				case strings.HasPrefix(joined, "show-ref "):
					return sys.Result{ExitCode: 1}, &sys.ExitError{Name: "git", ExitCode: 1}
				case strings.HasPrefix(joined, "worktree add "):
					if err := os.MkdirAll(wtPath, 0o755); err != nil {
						return sys.Result{}, err
					}
					return sys.Result{}, nil
				default:
					return sys.Result{}, nil
				}
			},
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) },
		}, "open", "demo", "--goal", "Fix widget", "--done-when", "make check", "--owns", "internal/**, cmd/**", "--deny", "docs/**")
		if code != 0 {
			t.Fatalf("open: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "opened run demo (host: rex, workflow: change)") {
			t.Fatalf("stdout = %q", stdout)
		}

		// run.jsonl + tick state populated.
		jsonlPath, mdPath := looppkg.RecordPaths(ws, "demo")
		events, err := looppkg.ReadRecordLog(jsonlPath)
		if err != nil {
			t.Fatalf("ReadRecordLog: %v", err)
		}
		st := looppkg.AggregateTick(events)
		if st.Run != "demo" || len(st.Slices) != 1 || len(st.Lanes) != 1 || len(st.Decisions) != 1 {
			t.Fatalf("unexpected tick state: %+v", st)
		}
		if _, err := os.Stat(mdPath); err != nil {
			t.Fatalf("run.md missing: %v", err)
		}

		// brief-1.md lives inside the worktree's .tmp/ and passes ParseBriefScope.
		briefPath := filepath.Join(wtPath, ".tmp", "brief-1.md")
		briefBytes, err := os.ReadFile(briefPath)
		if err != nil {
			t.Fatalf("read brief: %v", err)
		}
		scope := looppkg.ParseBriefScope(string(briefBytes))
		if len(scope.ParseErrors) > 0 {
			t.Fatalf("ParseBriefScope errors: %v (brief:\n%s)", scope.ParseErrors, string(briefBytes))
		}
		if scope.BaseCommit != baseSHA {
			t.Fatalf("scope.BaseCommit = %q, want %q", scope.BaseCommit, baseSHA)
		}
		if len(scope.Owns) != 2 || scope.Owns[0] != "internal/**" || scope.Owns[1] != "cmd/**" {
			t.Fatalf("scope.Owns = %v", scope.Owns)
		}
		if len(scope.DoNotTouch) != 1 || scope.DoNotTouch[0] != "docs/**" {
			t.Fatalf("scope.DoNotTouch = %v", scope.DoNotTouch)
		}

		// Re-opening an existing run exits with usage error 2.
		code2, _, stderr2 := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws},
			"open", "demo", "--goal", "Fix widget", "--done-when", "make check")
		if code2 != cli.ExitUsage || !strings.Contains(stderr2, "already exists") {
			t.Fatalf("duplicate open: code=%d stderr=%q", code2, stderr2)
		}
	})

	t.Run("open rejects missing required flags", func(t *testing.T) {
		ws := makeFakeWorkstation(t)
		for _, d := range []string{"vendor", "node_modules"} {
			if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "open", "demo")
		if code != cli.ExitUsage || !strings.Contains(stderr, "--goal") {
			t.Fatalf("missing flags: code=%d stderr=%q", code, stderr)
		}
	})
}
