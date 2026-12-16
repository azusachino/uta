package loop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/feature/loop"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

// TestMain shortens the folder-trust window for the whole package: a fake block never shows a
// dialog or a status, so every dispatch of an agent would otherwise wait out the real 10 s.
// Tests that exercise the window set their own timing.
func TestMain(m *testing.M) {
	restore := loop.SetTimingForTest(50*time.Millisecond, 5*time.Millisecond, 5*time.Second)
	code := m.Run()
	restore()
	os.Exit(code)
}

type scriptedStreamRunner struct {
	*sys.FakeRunner
	stream func(ctx context.Context, cmd sys.Cmd) (io.ReadCloser, func() error, error)
}

func (s *scriptedStreamRunner) Stream(ctx context.Context, cmd sys.Cmd) (io.ReadCloser, func() error, error) {
	_, _ = s.FakeRunner.Run(context.Background(), cmd)
	return s.stream(ctx, cmd)
}

func writeRoleFixture(t *testing.T, ws, name, command, body string) {
	t.Helper()
	dir := filepath.Join(ws, ".agents", "agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cliName := looppkg.CliOf(command)
	if cliName == "" {
		cliName = "default"
	}
	content := fmt.Sprintf("---\nname: %s\ndefault: %s\nrunners:\n  %s:\n    command: %q\n---\n\n%s\n", name, cliName, cliName, command, body)
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBoardAndDispatchCLI(t *testing.T) {
	// TS: autoloop-cli.test.ts :: "I8: board --run records block ids at dispatch, lists hyphenated lane w-1, and excludes fix-2"
	t.Run("I8: board --run records block ids at dispatch, lists hyphenated lane w-1, and excludes fix-2", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		writeRoleFixture(t, ws, "writer", "agy --mode auto --model gemini-4-hydrogen-medium", "Write carefully in <workstation>.")

		slug := fmt.Sprintf("fix-i8-%d", os.Getpid())
		slug2 := slug + "-2"

		var mu sync.Mutex
		runCount := 0
		fake := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name != "rex" || len(cmd.Args) == 0 {
					return sys.Result{ExitCode: 1}, nil
				}
				switch cmd.Args[0] {
				case "run":
					mu.Lock()
					runCount++
					id := fmt.Sprintf("b%d", runCount)
					mu.Unlock()
					return sys.Result{Stdout: fmt.Sprintf(`{"block_ids":[%q]}`, id)}, nil
				case "block":
					if len(cmd.Args) >= 2 && cmd.Args[1] == "ls" {
						return sys.Result{Stdout: fmt.Sprintf(`{"blocks":[{"block_id":"b1","label":"%s-w-1"},{"block_id":"b2","label":"%s-a"}]}`, slug, slug2)}, nil
					}
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "process" {
						return sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/claude","cwd":"/ws"}}`}, nil
					}
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "program_status" {
						return sys.Result{Stdout: `{"records":[]}`}, nil
					}
				case "window":
					if len(cmd.Args) >= 2 && cmd.Args[1] == "ls" {
						return sys.Result{Stdout: `{"windows":[]}`}, nil
					}
				}
				return sys.Result{}, nil
			},
		}

		c1, _, e1 := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "dispatch", "writer", "do x", "--run", slug, "--name", "w-1", "--cwd", ws)
		if c1 != 0 || e1 != "" {
			t.Fatalf("d1: code=%d stderr=%q", c1, e1)
		}
		c2, _, e2 := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "dispatch", "writer", "do y", "--run", slug2, "--name", "a", "--cwd", ws)
		if c2 != 0 || e2 != "" {
			t.Fatalf("d2: code=%d stderr=%q", c2, e2)
		}

		cBoard, outBoard, errBoard := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "board", "--run", slug, "--json")
		if cBoard != 0 || errBoard != "" {
			t.Fatalf("board: code=%d stderr=%q", cBoard, errBoard)
		}
		var rows []looppkg.Terminal
		if err := json.Unmarshal([]byte(outBoard), &rows); err != nil {
			t.Fatalf("json unmarshal: %v (%q)", err, outBoard)
		}
		if len(rows) != 1 || rows[0].Name == nil || *rows[0].Name != slug+"-w-1" {
			t.Fatalf("rows = %+v, want [%s-w-1]", rows, slug)
		}

		cText, outText, errText := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "board", "--run", slug)
		if cText != 0 || errText != "" || !strings.Contains(outText, "NAME") || !strings.Contains(outText, slug+"-w-1") {
			t.Fatalf("board text: code=%d stdout=%q stderr=%q", cText, outText, errText)
		}

		cMiss, _, errMiss := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "board", "--run", slug2+"-missing", "--json")
		if cMiss != 0 || !strings.Contains(errMiss, "board:no-run-record") {
			t.Fatalf("fallback: code=%d stderr=%q", cMiss, errMiss)
		}
	})

	t.Run("dispatch prints started line and appends block record", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		writeRoleFixture(t, ws, "writer", "agy --mode auto --model gemini-4-hydrogen-medium", "Work in <workstation>.")
		var runArgs []string
		fake := &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if cmd.Name == "rex" && len(cmd.Args) > 0 {
				switch cmd.Args[0] {
				case "run":
					runArgs = slices.Clone(cmd.Args)
					return sys.Result{Stdout: `{"block_ids":["block:1"]}`}, nil
				case "block":
					return sys.Result{Stdout: `{"blocks":[]}`}, nil
				case "window":
					return sys.Result{Stdout: `{"windows":[]}`}, nil
				}
			}
			return sys.Result{}, nil
		}}

		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) },
		}, "dispatch", "writer", "implement slice", "--run", "r-disp", "--name", "w1", "--cwd", ws)
		if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "block:1 started as r-disp-w1 (rex, writer.md)" {
			t.Fatalf("dispatch: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		blocks, ok := looppkg.ReadBlocks(ws, "r-disp")
		if !ok || len(blocks) != 1 || blocks[0].ID != "block:1" || blocks[0].Label != "r-disp-w1" || blocks[0].Role != "writer" || blocks[0].Model != "gemini-4-hydrogen-medium" {
			t.Fatalf("blocks = %+v, ok=%v", blocks, ok)
		}

		// The launched command carries the expanded body, not the template's
		// placeholders: without this, dropping ExpandRole would go unnoticed.
		joined := strings.Join(runArgs, " ")
		for _, want := range []string{"Work in " + ws + ".", "implement slice", "-i"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("rex run argv = %q, want %q", joined, want)
			}
		}
		if strings.Contains(joined, "<workstation>") {
			t.Fatalf("rex run argv = %q, want the placeholder expanded", joined)
		}
	})
}

func TestBgAndTabNamingCLI(t *testing.T) {
	// TS: autoloop-cli.test.ts :: "I9: bg on rex inserts -- before the child command"
	t.Run("I9: bg on rex inserts -- before the child command", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		var runArgs []string
		fake := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "rex" && len(cmd.Args) > 0 && cmd.Args[0] == "run" {
					runArgs = slices.Clone(cmd.Args)
					return sys.Result{Stdout: `{"block_ids":["block:99"]}`}, nil
				}
				return sys.Result{}, nil
			},
		}

		code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "bg", "--name", "check", "--run", "r1", "--", "bun", "test", "--bail")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		idx := slices.Index(runArgs, "--")
		if idx < 0 || !slices.Equal(runArgs[idx+1:], []string{"bun", "test", "--bail"}) {
			t.Fatalf("runArgs = %v", runArgs)
		}
	})

	// TS: autoloop-cli.test.ts :: "bg names its tab and the lead's default-labelled tab, never a tab it shares"
	t.Run("bg names its tab and the lead's default-labelled tab, never a tab it shares", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  func(c sys.Cmd) bool { return c.Name == "rex" && len(c.Args) > 0 && c.Args[0] == "run" },
			Result: sys.Result{Stdout: `{"block_ids":["block:99"]}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "ls", "--json"),
			Result: sys.Result{Stdout: `{"blocks":[{"block_id":"lead","window_id":"w-lead"},{"block_id":"block:99","window_id":"w-new"},{"block_id":"mine","window_id":"w-owner"},{"block_id":"mine2","window_id":"w-owner"}]}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "window", "ls", "--json"),
			Result: sys.Result{Stdout: `{"windows":[{"window_id":"w-lead","label":"Window 0123abcd"},{"window_id":"w-new","label":"Window 89abcdef"},{"window_id":"w-owner","label":"notes"}]}`},
		})
		fake.Add(sys.Stub{
			Match: func(c sys.Cmd) bool {
				return c.Name == "rex" && len(c.Args) >= 2 && c.Args[0] == "window" && c.Args[1] == "rename"
			},
			Result: sys.Result{},
		})

		code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "bg", "--name", "check", "--run", "r1", "--", "make", "check")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		var renames []string
		for _, c := range fake.Calls() {
			if len(c.Args) >= 2 && c.Args[0] == "window" && c.Args[1] == "rename" {
				renames = append(renames, strings.Join(c.Args, " "))
			}
		}
		want := []string{"window rename w-new r1 check: bg make", "window rename w-lead lead: r1"}
		if !slices.Equal(renames, want) {
			t.Fatalf("renames = %v, want %v", renames, want)
		}
	})

	// bg --wait (azusachino/uta#12): the exit code is the command's own, and no window is left
	// behind on any exit. A passing block closes; a failing one keeps its full screen in
	// .tmp/loop/gates/, closes too, and names the file on stderr.
	for _, tc := range []struct {
		name    string
		exit    int
		waitErr error
	}{
		{name: "bg --wait closes a block whose command exits 0", exit: 0},
		{name: "bg --wait saves a failing block's screen, closes it, and exits with its code", exit: 5, waitErr: &sys.ExitError{Name: "rex", ExitCode: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REX_BLOCK", "lead")
			ws := makeFakeWorkstation(t)
			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  func(c sys.Cmd) bool { return c.Name == "rex" && len(c.Args) > 0 && c.Args[0] == "run" },
				Result: sys.Result{Stdout: `{"block_ids":["block:42"]}`},
			})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "wait", "block:42"), Err: tc.waitErr})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "block", "call", "-b", "block:42", "process"),
				Result: sys.Result{Stdout: fmt.Sprintf(`{"last_exit":{"exit_code":%d}}`, tc.exit)},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "block:42", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: "kb: 433 document(s) conform\n"},
			})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "close", "block:42")})

			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "bg", "--wait", "--name", "check", "--", "make", "check")
			if code != tc.exit {
				t.Fatalf("code = %d, want %d", code, tc.exit)
			}
			if !strings.Contains(stdout, "kb: 433 document(s) conform") {
				t.Fatalf("stdout lacks the screen tail: %q", stdout)
			}
			closed := false
			for _, c := range fake.Calls() {
				if slices.Equal(c.Args, []string{"block", "close", "block:42"}) {
					closed = true
				}
			}
			if !closed {
				t.Fatal("the block stayed open on exit", tc.exit)
			}
			logPath := filepath.Join(ws, ".tmp", "loop", "gates", "block:42.log")
			if tc.exit == 0 {
				if _, err := os.Stat(logPath); !os.IsNotExist(err) {
					t.Fatalf("a passing block saved a gate log: %v", err)
				}
				if !strings.Contains(stdout, "block:42 exited 0; block closed") {
					t.Fatalf("stdout = %q, want the close line", stdout)
				}
				return
			}
			want := "block:42 exited 5; block closed; screen saved to " + logPath
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr = %q, want %q", stderr, want)
			}
			saved, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatalf("read saved screen: %v", err)
			}
			if string(saved) != "kb: 433 document(s) conform\n" {
				t.Fatalf("saved screen = %q, want the block's full screen", saved)
			}
		})
	}

	// A capture that fails leaves nothing on disk, so the block must stay open: closing it would
	// destroy the only copy of the failing screen.
	t.Run("bg --wait keeps a block open when its screen cannot be captured", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  func(c sys.Cmd) bool { return c.Name == "rex" && len(c.Args) > 0 && c.Args[0] == "run" },
			Result: sys.Result{Stdout: `{"block_ids":["block:42"]}`},
		})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "wait", "block:42"), Err: &sys.ExitError{Name: "rex", ExitCode: 5}})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "call", "-b", "block:42", "process"),
			Result: sys.Result{Stdout: `{"last_exit":{"exit_code":5}}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "capture", "-b", "block:42", "--trim", "--unwrap"),
			Err:    &sys.ExitError{Name: "rex", ExitCode: 1},
			Result: sys.Result{ExitCode: 1},
		})

		code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "bg", "--wait", "--name", "check", "--", "make", "check")
		if code != 5 {
			t.Fatalf("code = %d, want the command's own 5", code)
		}
		for _, c := range fake.Calls() {
			if len(c.Args) >= 3 && slices.Equal(c.Args[:2], []string{"block", "close"}) {
				t.Fatalf("the block was closed with no saved screen: %v", c.Args)
			}
		}
		if !strings.Contains(stderr, "block:42 exited 5; block kept open: screen capture failed") {
			t.Fatalf("stderr = %q, want the capture failure and the open block", stderr)
		}
	})

	t.Run("bg --wait outside rex runs the command directly and returns its exit code", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "")
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("make", "check"),
			Result: sys.Result{Stdout: "all green\n"},
		})
		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake}, "bg", "--wait", "--name", "check", "--", "make", "check")
		if code != 0 || stdout != "all green\n" || stderr != "" {
			t.Fatalf("ok fallback: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		fakeFail := &sys.FakeRunner{}
		fakeFail.Add(sys.Stub{
			Match:  sys.OnCommand("make", "check"),
			Result: sys.Result{Stderr: "boom\n", ExitCode: 7},
			Err:    &sys.ExitError{Name: "make", ExitCode: 7},
		})
		code, _, stderr = runLoopCmd(&cli.Env{Runner: fakeFail}, "bg", "--wait", "--name", "check", "--", "make", "check")
		if code != 7 || stderr != "boom\n" {
			t.Fatalf("fail fallback: code=%d stderr=%q, want code=7", code, stderr)
		}

		// Detached bg without --wait still requires REX_BLOCK.
		code, _, _ = runLoopCmd(&cli.Env{Runner: fake}, "bg", "--name", "check", "--", "make", "check")
		if code != cli.ExitUsage {
			t.Fatalf("detached bg without REX_BLOCK: code=%d, want %d", code, cli.ExitUsage)
		}
	})

	t.Run("bg without --wait neither waits nor closes", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  func(c sys.Cmd) bool { return c.Name == "rex" && len(c.Args) > 0 && c.Args[0] == "run" },
			Result: sys.Result{Stdout: `{"block_ids":["block:42"]}`},
		})
		code, _, _ := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "bg", "--name", "check", "--", "make", "check")
		if code != 0 {
			t.Fatalf("code = %d", code)
		}
		for _, c := range fake.Calls() {
			if len(c.Args) > 0 && (c.Args[0] == "wait" || (len(c.Args) > 1 && c.Args[1] == "close")) {
				t.Fatalf("unexpected call %v", c.Args)
			}
		}
	})

	// Tab naming for dispatch with a shared window (never renames a shared window)
	t.Run("dispatch names its solo tab and lead's default tab, never a shared window", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		writeRoleFixture(t, ws, "writer", "agy --mode auto --model gemini-4-hydrogen-medium", "Write.")

		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  func(c sys.Cmd) bool { return c.Name == "rex" && len(c.Args) > 0 && c.Args[0] == "run" },
			Result: sys.Result{Stdout: `{"block_ids":["block:55"]}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "ls", "--json"),
			Result: sys.Result{Stdout: `{"blocks":[{"block_id":"lead","window_id":"w-lead"},{"block_id":"block:55","window_id":"w-shared"},{"block_id":"other","window_id":"w-shared"}]}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "window", "ls", "--json"),
			Result: sys.Result{Stdout: `{"windows":[{"window_id":"w-lead","label":"Window 0123abcd"},{"window_id":"w-shared","label":"Window 9999aaaa"}]}`},
		})
		fake.Add(sys.Stub{
			Match: func(c sys.Cmd) bool {
				return c.Name == "rex" && len(c.Args) >= 2 && c.Args[0] == "window" && c.Args[1] == "rename"
			},
			Result: sys.Result{},
		})

		code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "dispatch", "writer", "do x", "--run", "uta-go", "--name", "s3a", "--cwd", ws)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		var renames []string
		for _, c := range fake.Calls() {
			if len(c.Args) >= 2 && c.Args[0] == "window" && c.Args[1] == "rename" {
				renames = append(renames, strings.Join(c.Args, " "))
			}
		}
		// w-shared has two blocks, so only w-lead is renamed
		want := []string{"window rename w-lead lead: uta-go"}
		if !slices.Equal(renames, want) {
			t.Fatalf("renames = %v, want %v", renames, want)
		}
	})
}

func TestDispatchAutoTrust(t *testing.T) {
	restore := loop.SetTimingForTest(50*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond)
	defer restore()

	for _, tc := range []struct {
		name     string
		command  string
		screen   string
		wantKeys []string
	}{
		{
			name:     "agy accepts with enter once and logs auto-trust",
			command:  "agy --mode auto --model gemini-4-hydrogen-medium",
			screen:   "Do you trust the files in this folder?\nYes  No\n",
			wantKeys: []string{"send-key", "-b", "block:77", "enter"},
		},
		{
			name:     "claude accepts with down enter once and logs auto-trust",
			command:  "claude --permission-mode auto --model opus",
			screen:   "Quick safety check: Is this a project you created or one you trust?\n1. Yes, I trust this folder\n2. No, exit\n",
			wantKeys: []string{"send-key", "-b", "block:77", "down", "enter"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REX_BLOCK", "lead")
			ws := makeFakeWorkstation(t)
			laneDir := filepath.Join(ws, ".worktrees", "uta-go-s3a")
			if err := os.MkdirAll(laneDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := looppkg.RecordLanePath(ws, "uta-go", laneDir); err != nil {
				t.Fatal(err)
			}
			writeRoleFixture(t, ws, "writer", tc.command, "Write.")

			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  func(c sys.Cmd) bool { return c.Name == "rex" && len(c.Args) > 0 && c.Args[0] == "run" },
				Result: sys.Result{Stdout: `{"block_ids":["block:77"]}`},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "block", "ls", "--json"),
				Result: sys.Result{Stdout: `{"blocks":[]}`},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "window", "ls", "--json"),
				Result: sys.Result{Stdout: `{"windows":[]}`},
			})
			// First capture shows boot, second shows trust dialog.
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "block:77", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: "booting...\n"},
				Once:   true,
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "block:77", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: tc.screen},
			})
			fake.Add(sys.Stub{
				Match:  func(c sys.Cmd) bool { return c.Name == "rex" && len(c.Args) > 0 && c.Args[0] == "send-key" },
				Result: sys.Result{},
			})

			code, _, stderr := runLoopCmd(&cli.Env{
				Runner:  fake,
				RootDir: ws,
				Now:     func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) },
			}, "dispatch", "writer", "do x", "--run", "uta-go", "--name", "s3a", "--cwd", laneDir)
			if code != 0 || stderr != "" {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}

			var keyCalls [][]string
			for _, c := range fake.Calls() {
				if len(c.Args) > 0 && c.Args[0] == "send-key" {
					keyCalls = append(keyCalls, c.Args)
				}
			}
			if len(keyCalls) != 1 || !slices.Equal(keyCalls[0], tc.wantKeys) {
				t.Fatalf("keyCalls = %v, want [%v]", keyCalls, tc.wantKeys)
			}

			// Verify auto-trust event is logged and NOT counted as an intervention.
			evBytes, err := os.ReadFile(filepath.Join(ws, ".tmp", "uta-go", "events"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(evBytes), "auto-trust block:77") {
				t.Fatalf("expected auto-trust event in %q", string(evBytes))
			}
			if got := looppkg.Interventions(ws, "uta-go", "block:77"); got != 0 {
				t.Fatalf("Interventions = %d, want 0 (auto-trust is not an intervention)", got)
			}
		})
	}

	t.Run("dispatch refuses stale workstation root with loop:stale-checkout exit 3 unless --allow-stale is passed", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws, headSHA := makeRootWithOrigin(t, 2)
		writeRoleFixture(t, ws, "writer", "agy --mode auto --model gemini-4-hydrogen-medium", "Write.")

		fake := &sys.FakeRunner{
			Handler: func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "git" {
					return sys.ExecRunner{}.Run(ctx, cmd)
				}
				if cmd.Name == "rex" && len(cmd.Args) > 0 {
					switch cmd.Args[0] {
					case "run":
						return sys.Result{Stdout: `{"block_ids":["block:88"]}`}, nil
					case "block", "window":
						return sys.Result{Stdout: `{"blocks":[],"windows":[]}`}, nil
					}
				}
				return sys.Result{}, nil
			},
		}

		code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "dispatch", "writer", "do x", "--run", "r-stale", "--name", "s1", "--cwd", ws)
		if code != cli.ExitStop || !strings.Contains(stderr, "loop:stale-checkout") || !strings.Contains(stderr, "git merge --ff-only origin/main") {
			t.Fatalf("stale dispatch: code=%d stderr=%q", code, stderr)
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) },
		}, "dispatch", "writer", "do x", "--run", "r-stale", "--name", "s1", "--cwd", ws, "--allow-stale")
		if code != 0 || stderr != "" || !strings.Contains(stdout, "block:88 started") {
			t.Fatalf("allow-stale dispatch: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		evData, err := os.ReadFile(filepath.Join(ws, ".tmp", "r-stale", "events"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(evData), "allow-stale block:88 --allow-stale "+headSHA) {
			t.Fatalf("events = %q, want allow-stale event with %s", string(evData), headSHA)
		}
		if got := looppkg.Interventions(ws, "r-stale", "block:88"); got != 0 {
			t.Fatalf("Interventions = %d, want 0", got)
		}
	})
}

func TestDispatchTrustDialogNotAccepted(t *testing.T) {
	restore := loop.SetTimingForTest(50*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond)
	defer restore()

	claudeDialog := "Quick safety check: Is this a project you created or one you trust?\n1. Yes, I trust this folder\n2. No, exit\n"
	agyDialog := "Do you trust the files in this folder?\nYes  No\n"

	// dispatchWith runs dispatch of a role whose command is command, against a block whose
	// capture screens are screen, and returns the exit code, stderr and the send-key calls made.
	dispatchWith := func(t *testing.T, command, screen string, laneRecorded bool, statusReported bool) (int, string, string, int, [][]string) {
		t.Helper()
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		laneDir := filepath.Join(ws, ".worktrees", "uta-go-s3a")
		if err := os.MkdirAll(laneDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if laneRecorded {
			if err := looppkg.RecordLanePath(ws, "uta-go", laneDir); err != nil {
				t.Fatal(err)
			}
		}
		writeRoleFixture(t, ws, "writer", command, "Write.")

		status := `{"records":[]}`
		if statusReported {
			status = `{"records":[{"state":"working"}]}`
		}
		captures := 0
		fake := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name != "rex" || len(cmd.Args) == 0 {
					return sys.Result{}, nil
				}
				switch cmd.Args[0] {
				case "run":
					return sys.Result{Stdout: `{"block_ids":["block:77"]}`}, nil
				case "block":
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "program_status" {
						return sys.Result{Stdout: status}, nil
					}
					return sys.Result{Stdout: `{"blocks":[]}`}, nil
				case "window":
					return sys.Result{Stdout: `{"windows":[]}`}, nil
				case "capture":
					captures++
					return sys.Result{Stdout: screen}, nil
				case "send-key":
					return sys.Result{}, nil
				}
				return sys.Result{}, nil
			},
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC) },
		}, "dispatch", "writer", "do x", "--run", "uta-go", "--name", "s3a", "--cwd", laneDir)

		var keyCalls [][]string
		for _, c := range fake.Calls() {
			if len(c.Args) > 0 && c.Args[0] == "send-key" {
				keyCalls = append(keyCalls, c.Args)
			}
		}
		return code, stdout, stderr, captures, keyCalls
	}

	t.Run("a dialog nobody answered exits 3 with loop:trust-dialog and keeps the dispatch recorded", func(t *testing.T) {
		code, stdout, stderr, _, keyCalls := dispatchWith(t, "claude --permission-mode auto --model opus", claudeDialog, false, false)
		if code != cli.ExitStop {
			t.Fatalf("code=%d, want %d; stderr=%q", code, cli.ExitStop, stderr)
		}
		if want := "loop:trust-dialog block:77: claude asks to trust "; !strings.Contains(stderr, want) {
			t.Fatalf("stderr=%q, want %q", stderr, want)
		}
		if !strings.Contains(stderr, "uta loop read block:77") || !strings.Contains(stderr, "uta loop keys block:77 down enter (claude) or enter (agy)") {
			t.Fatalf("stderr=%q, want the read and keys hints", stderr)
		}
		if !strings.Contains(stdout, "block:77 started as") {
			t.Fatalf("stdout=%q, want the started line: the agent did start", stdout)
		}
		if len(keyCalls) != 0 {
			t.Fatalf("keyCalls=%v, want none: an unrecorded lane's dialog is not auto-accepted", keyCalls)
		}
	})

	t.Run("an agy dialog outside a recorded lane names the enter answer", func(t *testing.T) {
		code, _, stderr, _, _ := dispatchWith(t, "agy --mode auto --model gemini-4-hydrogen-medium", agyDialog, false, false)
		if code != cli.ExitStop || !strings.Contains(stderr, "loop:trust-dialog block:77: agy asks to trust") || !strings.Contains(stderr, "or enter (agy)") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("no dialog leaves dispatch unchanged", func(t *testing.T) {
		code, stdout, stderr, _, keyCalls := dispatchWith(t, "claude --permission-mode auto --model opus", "booting...\n", false, false)
		if code != 0 || stderr != "" || len(keyCalls) != 0 || !strings.Contains(stdout, "block:77 started as") {
			t.Fatalf("code=%d stdout=%q stderr=%q keyCalls=%v", code, stdout, stderr, keyCalls)
		}
	})

	t.Run("a block that reports a status stops the trust window at once", func(t *testing.T) {
		code, _, stderr, captures, _ := dispatchWith(t, "claude --permission-mode auto --model opus", "booting...\n", false, true)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if captures != 1 {
			t.Fatalf("captures=%d, want 1: a reported status ends the window", captures)
		}
	})
}

func TestWaitCommandGrace(t *testing.T) {
	// TS: autoloop-cli.test.ts :: "I7: wait --timeout rejects non-positive-integers with exit 2 and wait:bad-timeout"
	t.Run("I7: wait --timeout rejects non-positive-integers with exit 2 and wait:bad-timeout", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "b")
		ws := makeFakeWorkstation(t)
		for _, bad := range []string{"3m", "abc", "0", "-5", "1.5"} {
			code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "wait", "--timeout="+bad)
			if code != cli.ExitUsage || !strings.Contains(stderr, "wait:bad-timeout") {
				t.Fatalf("bad=%q: code=%d stderr=%q", bad, code, stderr)
			}
		}
	})

	statusLine := func(blockID, state, kind string) string {
		kindJSON := ""
		if kind != "" {
			kindJSON = fmt.Sprintf(`,"kind":%q`, kind)
		}
		return fmt.Sprintf(`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":%q,"name":"program_status_changed","payload":{"id":"","record":{"state":%q%s}}}}}}`+"\n", blockID, state, kindJSON)
	}
	closedLine := func(blockID string) string {
		return fmt.Sprintf(`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_closed","payload":{"block_id":%q}}}}`+"\n", blockID)
	}
	exitLine := func(blockID string, code int) string {
		return fmt.Sprintf(`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":%q,"name":"child_exited","payload":{"exit_code":%d}}}}}`, blockID, code) + "\n"
	}
	pipeStream := func(fake *sys.FakeRunner, emit func(ctx context.Context, pw *io.PipeWriter)) *scriptedStreamRunner {
		return &scriptedStreamRunner{
			FakeRunner: fake,
			stream: func(ctx context.Context, _ sys.Cmd) (io.ReadCloser, func() error, error) {
				pr, pw := io.Pipe()
				go func() {
					defer pw.Close()
					_, _ = io.WriteString(pw, "{\"type\":\"client_connected\"}\n")
					if emit != nil {
						emit(ctx, pw)
					}
					<-ctx.Done()
				}()
				return pr, func() error { return nil }, nil
			},
		}
	}

	t.Run("STALL fires only after the grace", func(t *testing.T) {
		grace := 60 * time.Millisecond
		restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, grace)
		defer restore()

		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "events", "-s", "lead", "--json"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "ls", "--json"), Result: sys.Result{Stdout: `{"blocks":[]}`}})
		sr := pipeStream(fake, nil)

		start := time.Now()
		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "5")
		elapsed := time.Since(start)
		if code != cli.ExitStop || stderr != "" || !strings.Contains(stdout, "STALL:") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if elapsed < grace*3/4 {
			t.Fatalf("STALL returned too early: elapsed=%v, grace=%v", elapsed, grace)
		}
		lsCalls := 0
		for _, c := range fake.Calls() {
			if c.Name == "rex" && slices.Equal(c.Args, []string{"block", "ls", "--json"}) {
				lsCalls++
			}
		}
		if lsCalls != 2 {
			t.Fatalf("block ls calls = %d, want 2 (initial + post-grace snapshot)", lsCalls)
		}
	})

	t.Run("STALL does not fire when a terminal resumes inside the grace", func(t *testing.T) {
		restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, 60*time.Millisecond)
		defer restore()

		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		var mu sync.Mutex
		state := "done"
		fake := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name != "rex" || len(cmd.Args) == 0 {
					return sys.Result{}, nil
				}
				switch cmd.Args[0] {
				case "block":
					if len(cmd.Args) >= 2 && cmd.Args[1] == "ls" {
						return sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-v1"}]}`}, nil
					}
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "process" {
						return sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/node","cwd":"/ws"}}`}, nil
					}
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "program_status" {
						mu.Lock()
						cur := state
						mu.Unlock()
						return sys.Result{Stdout: fmt.Sprintf(`{"records":[{"state":%q,"app":"pi"}]}`, cur)}, nil
					}
				}
				return sys.Result{}, nil
			},
		}

		sr := pipeStream(fake, func(_ context.Context, pw *io.PipeWriter) {
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			state = "working"
			mu.Unlock()
			_, _ = io.WriteString(pw, statusLine("b1", "working", ""))
			time.Sleep(80 * time.Millisecond)
			mu.Lock()
			state = "done"
			mu.Unlock()
			_, _ = io.WriteString(pw, statusLine("b1", "done", ""))
		})

		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "5")
		if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "r-v1: done" {
			t.Fatalf("code=%d stdout=%q stderr=%q, want 'r-v1: done'", code, stdout, stderr)
		}
	})

	// working -> idle/done -> working inside the grace returns nothing; sustained status ends wait
	for _, flapState := range []string{"idle", "done"} {
		t.Run("working -> "+flapState+" -> working inside grace returns nothing", func(t *testing.T) {
			restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, 80*time.Millisecond)
			defer restore()

			t.Setenv("REX_BLOCK", "lead")
			ws := makeFakeWorkstation(t)
			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "events", "-s", "lead", "--json"), Result: sys.Result{}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "ls", "--json"), Result: sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-v1"}]}`}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "process"), Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/node","cwd":"/ws"}}`}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "program_status"), Result: sys.Result{Stdout: `{"records":[{"state":"working","app":"pi"}]}`}})

			sr := pipeStream(fake, func(_ context.Context, pw *io.PipeWriter) {
				time.Sleep(15 * time.Millisecond)
				_, _ = io.WriteString(pw, statusLine("b1", flapState, ""))
				time.Sleep(20 * time.Millisecond)
				_, _ = io.WriteString(pw, statusLine("b1", "working", ""))
				// Wait longer than the 80ms grace to prove the flap did not end the wait.
				time.Sleep(110 * time.Millisecond)
				_, _ = io.WriteString(pw, statusLine("b1", "done", ""))
			})

			start := time.Now()
			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "5")
			elapsed := time.Since(start)
			if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "r-v1: done" {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 'r-v1: done'", code, stdout, stderr)
			}
			// Must have survived past the flap + sustained done grace (> 15+20+110+80 ms).
			if elapsed < 180*time.Millisecond {
				t.Fatalf("wait returned too early (%v), flap %q may have ended wait prematurely", elapsed, flapState)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		state  string
		kind   string
		reason string
	}{
		{name: "idle", state: "idle", reason: "idle"},
		{name: "done", state: "done", reason: "done"},
		{name: "blocked/permission", state: "blocked", kind: "permission", reason: "blocked/permission"},
	} {
		t.Run("sustained "+tc.name+" returns once with terminal reason after grace", func(t *testing.T) {
			grace := 60 * time.Millisecond
			restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, grace)
			defer restore()

			t.Setenv("REX_BLOCK", "lead")
			ws := makeFakeWorkstation(t)
			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "events", "-s", "lead", "--json"), Result: sys.Result{}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "ls", "--json"), Result: sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-v1"}]}`}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "process"), Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/node","cwd":"/ws"}}`}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "program_status"), Result: sys.Result{Stdout: `{"records":[{"state":"working","app":"pi"}]}`}})

			sr := pipeStream(fake, func(_ context.Context, pw *io.PipeWriter) {
				time.Sleep(15 * time.Millisecond)
				_, _ = io.WriteString(pw, statusLine("b1", tc.state, tc.kind))
			})

			start := time.Now()
			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "5")
			elapsed := time.Since(start)
			want := "r-v1: " + tc.reason
			if code != 0 || stderr != "" || strings.TrimSpace(stdout) != want || strings.Count(stdout, "\n") != 1 {
				t.Fatalf("code=%d stdout=%q stderr=%q, want single line %q", code, stdout, stderr, want)
			}
			if elapsed < grace*3/4 {
				t.Fatalf("returned before grace: elapsed=%v grace=%v", elapsed, grace)
			}
		})
	}

	t.Run("two watched terminals where one flaps and the other ends returns ending one", func(t *testing.T) {
		restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, 60*time.Millisecond)
		defer restore()

		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "events", "-s", "lead", "--json"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "ls", "--json"), Result: sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-w1"},{"block_id":"b2","label":"r-v1"}]}`}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "process"), Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/node","cwd":"/ws"}}`}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "program_status"), Result: sys.Result{Stdout: `{"records":[{"state":"working","app":"pi"}]}`}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b2", "process"), Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/node","cwd":"/ws"}}`}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b2", "program_status"), Result: sys.Result{Stdout: `{"records":[{"state":"working","app":"pi"}]}`}})

		sr := pipeStream(fake, func(_ context.Context, pw *io.PipeWriter) {
			time.Sleep(10 * time.Millisecond)
			_, _ = io.WriteString(pw, statusLine("b1", "done", ""))
			time.Sleep(10 * time.Millisecond)
			_, _ = io.WriteString(pw, statusLine("b2", "done", ""))
			time.Sleep(15 * time.Millisecond)
			_, _ = io.WriteString(pw, statusLine("b1", "working", ""))
		})

		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "5")
		if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "r-v1: done" {
			t.Fatalf("code=%d stdout=%q stderr=%q, want 'r-v1: done'", code, stdout, stderr)
		}
	})

	for _, tc := range []struct {
		name string
		line string
		want string
	}{
		{name: "closed", line: closedLine("b1"), want: "r-v1: closed"},
		{name: "exit", line: exitLine("b1", 3), want: "r-v1: exit 3"},
	} {
		t.Run(""+tc.name+" event still returns immediately", func(t *testing.T) {
			// Grace exceeds --timeout (1s): if closed/exit waited for grace, timeout would win.
			restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, 5*time.Second)
			defer restore()

			t.Setenv("REX_BLOCK", "lead")
			ws := makeFakeWorkstation(t)
			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "events", "-s", "lead", "--json"), Result: sys.Result{}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "ls", "--json"), Result: sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-v1"}]}`}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "process"), Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/node","cwd":"/ws"}}`}})
			fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "program_status"), Result: sys.Result{Stdout: `{"records":[{"state":"working","app":"pi"}]}`}})

			sr := pipeStream(fake, func(_ context.Context, pw *io.PipeWriter) {
				time.Sleep(15 * time.Millisecond)
				_, _ = io.WriteString(pw, tc.line)
			})

			start := time.Now()
			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "1")
			elapsed := time.Since(start)
			if code != 0 || stderr != "" || strings.TrimSpace(stdout) != tc.want {
				t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, stdout, stderr, tc.want)
			}
			if elapsed >= 500*time.Millisecond {
				t.Fatalf("%s took %v, expected immediate return", tc.name, elapsed)
			}
		})
	}

	t.Run("timeout check-in during STALL grace exits 0 with timeout message", func(t *testing.T) {
		restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, 5*time.Second)
		defer restore()

		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "events", "-s", "lead", "--json"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "ls", "--json"), Result: sys.Result{Stdout: `{"blocks":[]}`}})
		sr := pipeStream(fake, nil)

		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "1")
		if code != 0 || stderr != "" || !strings.HasPrefix(strings.TrimSpace(stdout), "timeout:") {
			t.Fatalf("code=%d stdout=%q stderr=%q, want timeout check-in", code, stdout, stderr)
		}
	})

	// a pi worker ends its turn while its own background task keeps
	// running, so wait must not read the finished status as STALL or as the end.
	t.Run("a silent block that shows a folder-trust dialog returns at once with exit 3", func(t *testing.T) {
		restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, 10*time.Second)
		defer restore()

		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		fake := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name != "rex" || len(cmd.Args) == 0 {
					return sys.Result{}, nil
				}
				switch cmd.Args[0] {
				case "block":
					if len(cmd.Args) >= 2 && cmd.Args[1] == "ls" {
						return sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-v1"}]}`}, nil
					}
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "process" {
						return sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/claude","cwd":"/ws"}}`}, nil
					}
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "program_status" {
						return sys.Result{Stdout: `{"records":[]}`}, nil
					}
				case "capture":
					return sys.Result{Stdout: "Quick safety check: Is this a project you created or one you trust?\n1. Yes, I trust this folder\n2. No, exit\n"}, nil
				}
				return sys.Result{}, nil
			},
		}
		sr := pipeStream(fake, nil)

		start := time.Now()
		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "30")
		elapsed := time.Since(start)
		if code != cli.ExitStop || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if want := "loop:trust-dialog b1: claude asks to trust /ws;"; !strings.Contains(stdout, want) {
			t.Fatalf("stdout=%q, want %q", stdout, want)
		}
		if elapsed > 5*time.Second {
			t.Fatalf("wait waited on a blocked block: elapsed=%v", elapsed)
		}
	})

	t.Run("a block paused on its own background task keeps wait waiting", func(t *testing.T) {
		grace := 60 * time.Millisecond
		restore := loop.SetTimingForTest(10*time.Second, 5*time.Millisecond, grace)
		defer restore()

		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		var mu sync.Mutex
		bgRunning := true
		fake := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name != "rex" || len(cmd.Args) == 0 {
					return sys.Result{}, nil
				}
				switch cmd.Args[0] {
				case "block":
					if len(cmd.Args) >= 2 && cmd.Args[1] == "ls" {
						return sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-v1"}]}`}, nil
					}
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "process" {
						return sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/node","cwd":"/ws"}}`}, nil
					}
					if len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "program_status" {
						return sys.Result{Stdout: `{"records":[{"state":"done","app":"pi"}]}`}, nil
					}
				case "capture":
					mu.Lock()
					running := bgRunning
					mu.Unlock()
					screen := "the gate is running\n~/repo (main)\nopencode-go/deepseek-v4.1-flash • medium\n"
					if running {
						screen += "  bg 1 running · Shift↓\n"
					}
					return sys.Result{Stdout: screen}, nil
				}
				return sys.Result{}, nil
			},
		}

		sr := pipeStream(fake, func(_ context.Context, pw *io.PipeWriter) {
			time.Sleep(15 * time.Millisecond)
			_, _ = io.WriteString(pw, statusLine("b1", "done", ""))
			// Well past the grace: the footer still shows the task, so wait holds.
			time.Sleep(4 * grace)
			mu.Lock()
			bgRunning = false
			mu.Unlock()
			_, _ = io.WriteString(pw, statusLine("b1", "done", ""))
		})

		start := time.Now()
		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: sr, RootDir: ws}, "wait", "--timeout", "5")
		elapsed := time.Since(start)
		if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "r-v1: done" {
			t.Fatalf("code=%d stdout=%q stderr=%q, want 'r-v1: done'", code, stdout, stderr)
		}
		if elapsed < 4*grace {
			t.Fatalf("wait returned in %v, before the background task cleared", elapsed)
		}
	})

	t.Run("board marks the paused block instead of reporting a stall", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "ls", "--json"), Result: sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-v1"}]}`}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "process"), Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/node","cwd":"/ws"}}`}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "call", "-b", "b1", "program_status"), Result: sys.Result{Stdout: `{"records":[{"state":"done","app":"pi"}]}`}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "capture", "-b", "b1", "--trim", "--unwrap"), Result: sys.Result{Stdout: "✓ gate passed\n  bg 1 running · Shift↓\n"}})

		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "board")
		if code != 0 || stderr != "" {
			t.Fatalf("board: code=%d stderr=%q", code, stderr)
		}
		if strings.Contains(stdout, "STALL:") {
			t.Fatalf("a paused block must not read as a stall:\n%s", stdout)
		}
		if !strings.Contains(stdout, "bg task running") {
			t.Fatalf("expected the board to name the pause:\n%s", stdout)
		}
	})
}

func TestDispatchRecordsRunJSONL(t *testing.T) {
	newFakeRex := func(blockIDs ...string) *sys.FakeRunner {
		var mu sync.Mutex
		idx := 0
		return &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name != "rex" || len(cmd.Args) == 0 {
					return sys.Result{}, nil
				}
				switch cmd.Args[0] {
				case "run":
					mu.Lock()
					id := blockIDs[idx]
					if idx+1 < len(blockIDs) {
						idx++
					}
					mu.Unlock()
					return sys.Result{Stdout: fmt.Sprintf(`{"block_ids":[%q]}`, id)}, nil
				case "block", "window":
					return sys.Result{Stdout: `{"blocks":[],"windows":[]}`}, nil
				}
				return sys.Result{}, nil
			},
		}
	}

	t.Run("dispatch --run appends dispatch event to existing run.jsonl and tick renders it", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		writeRoleFixture(t, ws, "writer", "agy --mode auto --model gemini-4-hydrogen-medium", "Write.")
		runSlug := "uta-39-init"

		initCode, _, initErr := runLoopCmd(&cli.Env{
			Runner:  &sys.FakeRunner{},
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC) },
		}, "record", "init", "--run", runSlug, "--goal", "test dispatch")
		if initCode != 0 || initErr != "" {
			t.Fatalf("init: code=%d stderr=%q", initCode, initErr)
		}

		fake := newFakeRex("block:10", "block:11")
		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 2, 10, 1, 0, 0, time.UTC) },
		}, "dispatch", "writer", "implement slice", "--run", runSlug, "--name", "w1", "--cwd", ws)
		if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "block:10 started as "+runSlug+"-w1 (rex, writer.md)" {
			t.Fatalf("dispatch: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		jsonlPath, _ := looppkg.RecordPaths(ws, runSlug)
		events, err := looppkg.ReadRecordLog(jsonlPath)
		if err != nil {
			t.Fatalf("ReadRecordLog: %v", err)
		}
		var dispatches []looppkg.RecordEvent
		for _, ev := range events {
			if ev.Kind == looppkg.KindDispatch {
				dispatches = append(dispatches, ev)
			}
		}
		if len(dispatches) != 1 {
			t.Fatalf("dispatch events = %d, want 1 (%+v)", len(dispatches), dispatches)
		}
		got := dispatches[0]
		if got.Block != "block:10" || got.Lane != "w1" || got.Role != "writer" || got.Model != "gemini-4-hydrogen-medium" || got.Cwd != ws || got.At != "2026-12-02T10:01:00.000Z" {
			t.Fatalf("dispatch event = %+v", got)
		}

		tickCode, tickOut, tickErr := runLoopCmd(&cli.Env{
			Runner:  &sys.FakeRunner{},
			RootDir: ws,
		}, "tick", "--run", runSlug)
		if tickCode != 0 || tickErr != "" {
			t.Fatalf("tick: code=%d stderr=%q", tickCode, tickErr)
		}
		wantWorking := "working blocks: block:10 (w1, role=writer, model=gemini-4-hydrogen-medium)"
		if !strings.Contains(tickOut, wantWorking) {
			t.Fatalf("tick output missing %q:\n%s", wantWorking, tickOut)
		}

		// bg --run must not append a dispatch event to run.jsonl.
		bgCode, _, bgErr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 2, 10, 2, 0, 0, time.UTC) },
		}, "bg", "--name", "check", "--run", runSlug, "--", "make", "check")
		if bgCode != 0 || bgErr != "" {
			t.Fatalf("bg: code=%d stderr=%q", bgCode, bgErr)
		}
		eventsAfterBg, err := looppkg.ReadRecordLog(jsonlPath)
		if err != nil {
			t.Fatalf("ReadRecordLog after bg: %v", err)
		}
		if len(eventsAfterBg) != len(events) {
			t.Fatalf("bg modified run.jsonl: got %d events, want %d", len(eventsAfterBg), len(events))
		}
	})

	t.Run("dispatch --run without run.jsonl writes only blocks and creates no store", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		writeRoleFixture(t, ws, "writer", "agy --mode auto --model gemini-4-hydrogen-medium", "Write.")
		runSlug := "uta-39-nostore"
		fake := newFakeRex("block:20")

		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC) },
		}, "dispatch", "writer", "implement slice", "--run", runSlug, "--name", "w1", "--cwd", ws)
		if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "block:20 started as "+runSlug+"-w1 (rex, writer.md)" {
			t.Fatalf("dispatch: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		blocks, ok := looppkg.ReadBlocks(ws, runSlug)
		if !ok || len(blocks) != 1 || blocks[0].ID != "block:20" {
			t.Fatalf("blocks = %+v, ok=%v", blocks, ok)
		}
		jsonlPath, mdPath := looppkg.RecordPaths(ws, runSlug)
		if _, err := os.Stat(jsonlPath); !os.IsNotExist(err) {
			t.Fatalf("expected no run.jsonl created, stat err=%v", err)
		}
		if _, err := os.Stat(mdPath); !os.IsNotExist(err) {
			t.Fatalf("expected no run.md created, stat err=%v", err)
		}
	})

	t.Run("dispatch --run exits 0 with loop: warning on stderr when run.jsonl append fails", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		writeRoleFixture(t, ws, "writer", "agy --mode auto --model gemini-4-hydrogen-medium", "Write.")
		runSlug := "uta-39-corrupt"

		jsonlPath, _ := looppkg.RecordPaths(ws, runSlug)
		if err := os.MkdirAll(filepath.Dir(jsonlPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(jsonlPath, []byte("{corrupt json\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		fake := newFakeRex("block:30")
		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC) },
		}, "dispatch", "writer", "implement slice", "--run", runSlug, "--name", "w1", "--cwd", ws)
		if code != 0 {
			t.Fatalf("expected exit 0 when append fails, got %d (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if strings.TrimSpace(stdout) != "block:30 started as "+runSlug+"-w1 (rex, writer.md)" {
			t.Fatalf("stdout = %q, want started line", stdout)
		}
		if !strings.Contains(stderr, "loop:dispatch-record-failed:") {
			t.Fatalf("stderr = %q, want loop:dispatch-record-failed:", stderr)
		}
		blocks, ok := looppkg.ReadBlocks(ws, runSlug)
		if !ok || len(blocks) != 1 || blocks[0].ID != "block:30" {
			t.Fatalf("blocks = %+v, ok=%v", blocks, ok)
		}
	})

	t.Run("dispatch selects runner with --cli and overrides --model and --effort", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		roleBody := `---
name: writer
default: agy
runners:
  agy:
    model: gemini-4-hydrogen-medium
    mode: auto
  pi:
    model: magpie/opencode-go/deepseek-v4.1-flash
---
Write cleanly.`
		if err := os.MkdirAll(filepath.Join(ws, ".agents", "agents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, ".agents", "agents", "writer.md"), []byte(roleBody), 0o644); err != nil {
			t.Fatal(err)
		}

		var runArgs []string
		fake := newFakeRex("block:40")
		baseHandler := fake.Handler
		fake.Handler = func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
			if cmd.Name == "rex" && len(cmd.Args) > 0 && cmd.Args[0] == "run" {
				runArgs = slices.Clone(cmd.Args)
			}
			if baseHandler != nil {
				return baseHandler(ctx, cmd)
			}
			return sys.Result{}, nil
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner:  fake,
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) },
		}, "dispatch", "writer", "implement slice", "--run", "r-map", "--name", "w1", "--cwd", ws, "--cli", "pi", "--model", "magpie/opencode-go/glm-5.3-flash", "--effort", "high")
		if code != 0 {
			t.Fatalf("dispatch: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "cli pi, model magpie/opencode-go/glm-5.3-flash, effort high") {
			t.Fatalf("stdout = %q, want cli/model/effort note", stdout)
		}
		joined := strings.Join(runArgs, " ")
		for _, want := range []string{"pi --model magpie/opencode-go/glm-5.3-flash --thinking high", "implement slice"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("rex run argv = %q, want %q", joined, want)
			}
		}

		// Unknown --cli exits with usage code 2.
		code, _, stderr = runLoopCmd(&cli.Env{Runner: fake, RootDir: ws},
			"dispatch", "writer", "implement slice", "--run", "r-map", "--name", "w2", "--cwd", ws, "--cli", "bogus")
		if code != cli.ExitUsage || !strings.Contains(stderr, "available: agy, pi") {
			t.Fatalf("unknown --cli: code=%d stderr=%q", code, stderr)
		}
	})
}
