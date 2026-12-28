package loop_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/feature/loop"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

// sessionFakeRex answers rex for one finished bg block, block:42, whose command exited exit.
func sessionFakeRex(exit string) *sys.FakeRunner {
	return &sys.FakeRunner{
		Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if cmd.Name != "rex" || len(cmd.Args) == 0 {
				return sys.Result{}, nil
			}
			switch {
			case cmd.Args[0] == "run":
				return sys.Result{Stdout: `{"block_ids":["block:42"]}`}, nil
			case cmd.Args[0] == "capture":
				return sys.Result{Stdout: "ok\n"}, nil
			case len(cmd.Args) >= 2 && cmd.Args[0] == "block" && cmd.Args[1] == "ls":
				return sys.Result{Stdout: `{"blocks":[{"block_id":"block:42","label":"check"}]}`}, nil
			case len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "process":
				return sys.Result{Stdout: `{"last_exit":{"exit_code":` + exit + `}}`}, nil
			case len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "program_status":
				return sys.Result{Stdout: `{"records":[]}`}, nil
			}
			return sys.Result{}, nil
		},
	}
}

func closedBlocks(calls []sys.Cmd) []string {
	var ids []string
	for _, c := range calls {
		if len(c.Args) >= 3 && c.Args[0] == "block" && c.Args[1] == "close" {
			ids = append(ids, c.Args[2])
		}
	}
	return ids
}

// azusachino/uta#12: a bg block started without --run is recorded under the session, and
// prune --session closes it once its command has exited.
func TestBgSessionRecordAndPrune(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:lead")
	ws := makeFakeWorkstation(t)
	fake := sessionFakeRex("0")

	if code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "bg", "--name", "check", "--", "make", "check"); code != 0 {
		t.Fatalf("bg code=%d stderr=%q", code, stderr)
	}
	recs, ok := looppkg.ReadBlocks(ws, "session-block-lead")
	if !ok || len(recs) != 1 || recs[0].ID != "block:42" {
		t.Fatalf("session ledger = %v, %v", recs, ok)
	}

	code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "prune", "--session", "--apply")
	if code != 0 {
		t.Fatalf("prune code=%d stderr=%q", code, stderr)
	}
	if got := closedBlocks(fake.Calls()); !slices.Equal(got, []string{"block:42"}) {
		t.Fatalf("closed = %v; stdout=%q", got, stdout)
	}
}

// azusachino/uta#29: a worker's bg without --run joins the run that dispatched the worker, so
// prune --run closes it; a bg from a block no run dispatched stays under its session.
func TestBgInheritsTheDispatchingRun(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:worker")
	ws := makeFakeWorkstation(t)
	if err := looppkg.RecordBlock(ws, "r5", looppkg.BlockRecord{ID: "block:worker", Label: "r5-w1", Role: "writer-pi", Model: "m", At: "2026-12-01T09:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	fake := sessionFakeRex("2")

	if code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "bg", "--name", "gate", "--", "make", "check"); code != 0 {
		t.Fatalf("bg code=%d stderr=%q", code, stderr)
	}
	recs, _ := looppkg.ReadBlocks(ws, "r5")
	if len(recs) != 2 || recs[1].ID != "block:42" || recs[1].Label != "r5-gate" || recs[1].Role != "bg" {
		t.Fatalf("run ledger = %+v, want the worker plus bg block:42 labelled r5-gate", recs)
	}
	if _, ok := looppkg.ReadBlocks(ws, "session-block-worker"); ok {
		t.Fatal("an inherited bg must not also go to the session ledger")
	}

	t.Setenv("REX_BLOCK", "block:stranger")
	if code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "bg", "--name", "gate", "--", "make", "check"); code != 0 {
		t.Fatalf("bg code=%d stderr=%q", code, stderr)
	}
	if recs, ok := looppkg.ReadBlocks(ws, "session-block-stranger"); !ok || len(recs) != 1 {
		t.Fatalf("session ledger = %v, %v; a block no run dispatched keeps its session", recs, ok)
	}
}

func TestPruneNeedsExactlyOneOfRunOrSession(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:lead")
	ws := makeFakeWorkstation(t)
	for _, args := range [][]string{{"prune"}, {"prune", "--run", "r1", "--session"}} {
		if code, _, _ := runLoopCmd(&cli.Env{Runner: sessionFakeRex("0"), RootDir: ws}, args...); code != cli.ExitUsage {
			t.Fatalf("%v: code = %d, want %d", args, code, cli.ExitUsage)
		}
	}
}

// wait <block-id> settles one block the way bg --wait does: a failing block keeps its screen in
// a file and closes too, so no window is left behind.
func TestWaitBlockID(t *testing.T) {
	for _, tc := range []struct {
		exit     string
		wantCode int
	}{
		{exit: "0", wantCode: 0},
		{exit: "4", wantCode: 4},
	} {
		t.Run("exit "+tc.exit, func(t *testing.T) {
			t.Setenv("REX_BLOCK", "block:lead")
			ws := makeFakeWorkstation(t)
			fake := sessionFakeRex(tc.exit)
			code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "wait", "block:42")
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d; stderr=%q", code, tc.wantCode, stderr)
			}
			if got := closedBlocks(fake.Calls()); !slices.Equal(got, []string{"block:42"}) {
				t.Fatalf("closed = %v, want block:42 closed on exit %s", got, tc.exit)
			}
			logPath := filepath.Join(ws, ".tmp", "loop", "gates", "block:42.log")
			if tc.exit == "0" {
				if _, err := os.Stat(logPath); !os.IsNotExist(err) {
					t.Fatalf("a passing block saved a gate log: %v", err)
				}
				return
			}
			if !strings.Contains(stderr, "exited 4; block closed; screen saved to "+logPath) {
				t.Fatalf("stderr = %q, want the exit, the close and %s", stderr, logPath)
			}
			saved, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatalf("read saved screen: %v", err)
			}
			if string(saved) != "ok\n" {
				t.Fatalf("saved screen = %q, want the block's full screen", saved)
			}
		})
	}

	// 2026-12-28: a lead waited on a pi block by ID and never returned, because pi had
	// finished its turn but an interactive agent does not exit.
	t.Run("an agent's block ends the wait with its turn and stays open", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "block:lead")
		t.Cleanup(loop.SetAgentTurnPollForTest(time.Millisecond))
		ws := makeFakeWorkstation(t)
		base := sessionFakeRex("0")
		var polls, captures atomic.Int32
		fake := &sys.FakeRunner{Handler: func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
			switch {
			case cmd.Args[0] == "wait":
				select {
				case <-ctx.Done():
					return sys.Result{}, ctx.Err()
				case <-time.After(5 * time.Second):
					return sys.Result{}, nil // the regression: only the exit ends the wait
				}
			case cmd.Args[0] == "capture" && captures.Add(1) == 1:
				return sys.Result{Stdout: "bg 1 running · Shift↓\n"}, nil // its own task still runs
			case len(cmd.Args) >= 5 && cmd.Args[4] == "program_status":
				state := "done"
				if polls.Add(1) == 1 {
					state = "working"
				}
				return sys.Result{Stdout: `{"records":[{"app":"pi","state":"` + state + `"}]}`}, nil
			}
			return base.Handler(ctx, cmd)
		}}
		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "wait", "block:42")
		if code != 0 || !strings.Contains(stdout, "block:42: pi:done; the agent's turn is over") {
			t.Fatalf("code = %d stdout = %q stderr = %q", code, stdout, stderr)
		}
		if captures.Load() < 2 {
			t.Fatalf("captures = %d, want the paused turn checked again", captures.Load())
		}
		if got := closedBlocks(fake.Calls()); len(got) != 0 {
			t.Fatalf("closed = %v, want the agent's block left open", got)
		}
	})

	t.Run("a block wait refuses --timeout", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "block:lead")
		ws := makeFakeWorkstation(t)
		if code, _, _ := runLoopCmd(&cli.Env{Runner: sessionFakeRex("0"), RootDir: ws}, "wait", "block:42", "--timeout", "5"); code != cli.ExitUsage {
			t.Fatalf("code = %d, want %d", code, cli.ExitUsage)
		}
	})
}
