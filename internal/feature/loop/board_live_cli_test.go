package loop_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
)

// A --live board must never take over a stream that is not a terminal. Tests write
// to buffers, which is the same position an agent-driven block is in when the
// owner has exported UTA_INTERACTIVE: the flag must fall back to one plain print
// instead of waiting for a key nobody can press.
func TestBoardLiveFallsBackWithoutTerminals(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  string
	}{
		{"not opted in", ""},
		{"opted in but not a terminal", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := makeFakeWorkstation(t)
			var out bytes.Buffer
			env := &cli.Env{
				Stdout:  &out,
				Stderr:  &bytes.Buffer{},
				RootDir: ws,
				EnvVar: func(key string) string {
					if key == "UTA_INTERACTIVE" {
						return tc.opt
					}
					return ""
				},
				Runner: &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
					if cmd.Name == "rex" && len(cmd.Args) > 1 && cmd.Args[0] == "block" && cmd.Args[1] == "ls" {
						return sys.Result{Stdout: `{"blocks":[]}`}, nil
					}
					return sys.Result{}, fmt.Errorf("unexpected command: %s %v", cmd.Name, cmd.Args)
				}},
			}

			code, _, stderr := runLoopCmd(env, "board", "--live")
			if code != cli.ExitOK {
				t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
			}
			if !strings.Contains(out.String(), "no child terminals") {
				t.Fatalf("stdout = %q, want the one-shot board", out.String())
			}
		})
	}
}

// --page must fall back to the plain capture whenever nobody is attached, so a
// script keeps reading exactly what it read before.
func TestReadPageFallsBackWithoutTerminals(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	var out bytes.Buffer
	env := &cli.Env{
		Stdout:  &out,
		Stderr:  &bytes.Buffer{},
		RootDir: ws,
		EnvVar: func(key string) string {
			if key == "UTA_INTERACTIVE" {
				return "1"
			}
			return ""
		},
		Runner: &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if cmd.Name == "rex" && len(cmd.Args) > 0 && cmd.Args[0] == "capture" {
				return sys.Result{Stdout: "captured screen\n"}, nil
			}
			return sys.Result{}, fmt.Errorf("unexpected command: %s %v", cmd.Name, cmd.Args)
		}},
	}

	code, stdout, stderr := runLoopCmd(env, "read", "block:w1", "--page")
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if out.String() != "captured screen\n" {
		t.Fatalf("stdout = %q, want the plain capture", out.String())
	}
}

// A block whose calls fail twice is still on the board, not dropped: a lane that
// disappears from a board reads as gone.
func TestRexTerminalsKeepsABlockItCannotRead(t *testing.T) {
	ws := makeFakeWorkstation(t)
	calls := 0
	env := &cli.Env{
		RootDir: ws,
		Stderr:  &bytes.Buffer{},
		EnvVar:  func(string) string { return "" },
		Runner: &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if cmd.Name == "rex" && len(cmd.Args) > 1 && cmd.Args[0] == "block" && cmd.Args[1] == "ls" {
				return sys.Result{Stdout: `{"blocks":[{"block_id":"block:w1","label":"run-w1"}]}`}, nil
			}
			if cmd.Name == "rex" && len(cmd.Args) > 1 && cmd.Args[0] == "block" && cmd.Args[1] == "call" {
				calls++
				return sys.Result{ExitCode: 1, Stderr: "connection reset"}, nil
			}
			return sys.Result{}, nil
		}},
	}

	code, stdout, stderr := runLoopCmd(env, "board")
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, "run-w1") || !strings.Contains(stdout, "unknown") {
		t.Fatalf("stdout = %q, want the unreadable block kept as unknown", stdout)
	}
	if calls < 2 {
		t.Fatalf("process calls = %d, want a retry before giving up", calls)
	}
}
