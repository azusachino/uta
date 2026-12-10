package loop_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

func strPtr(s string) *string { return &s }

func TestRenderBoard(t *testing.T) {
	// TS: autoloop-board.test.ts :: "shows agent status, kind and directory"
	t.Run("shows agent status, kind and directory", func(t *testing.T) {
		board := loop.RenderBoard([]loop.Terminal{
			{Address: "t20", Name: strPtr("verify"), Agent: strPtr("sh"), State: "live", Status: &loop.TerminalStatus{App: "pi", State: "done"}, Cwd: "/repo/beta"},
			{Address: "t21", Name: strPtr("write"), Agent: strPtr("agy"), State: "live", Status: &loop.TerminalStatus{State: "blocked", Kind: "permission"}, Cwd: "/repo/beta"},
		})
		for _, want := range []string{"pi", "blocked/permission", "done"} {
			if !strings.Contains(board, want) {
				t.Fatalf("expected board to contain %q:\n%s", want, board)
			}
		}
		firstLine := strings.Split(board, "\n")[0]
		if !strings.Contains(firstLine, "DIR") {
			t.Fatalf("expected header to contain DIR, got %q", firstLine)
		}
	})

	// TS: autoloop-board.test.ts :: "says so when nothing is running"
	t.Run("says so when nothing is running", func(t *testing.T) {
		if got := loop.RenderBoard(nil); got != "no child terminals" {
			t.Fatalf("got %q, want %q", got, "no child terminals")
		}
	})

	// TS: autoloop-board.test.ts :: "flags blocked dialogs and whole-run stalls"
	t.Run("flags blocked dialogs and whole-run stalls", func(t *testing.T) {
		stalled := loop.DiagnoseBoard([]loop.Terminal{
			{Address: "t20", Name: strPtr("verify"), Agent: strPtr("sh"), State: "live", Status: &loop.TerminalStatus{App: "pi", State: "done"}},
			{Address: "t21", Name: strPtr("write"), Agent: strPtr("agy"), State: "live", Status: &loop.TerminalStatus{State: "blocked", Kind: "permission"}},
		})
		hasBlocked := false
		hasStall := false
		for _, a := range stalled {
			if strings.HasPrefix(a, "BLOCKED: write (t21)") {
				hasBlocked = true
			}
			if strings.HasPrefix(a, "STALL:") {
				hasStall = true
			}
		}
		if !hasBlocked || !hasStall {
			t.Fatalf("expected BLOCKED and STALL alerts, got %v", stalled)
		}

		active := loop.DiagnoseBoard([]loop.Terminal{
			{Address: "t20", Name: strPtr("write"), Agent: strPtr("agy"), State: "live", Status: &loop.TerminalStatus{State: "working"}},
			{Address: "t21", Name: strPtr("verify"), Agent: strPtr("pi"), State: "live", Status: &loop.TerminalStatus{State: "done"}},
		})
		if len(active) != 0 {
			t.Fatalf("expected no alerts for active board, got %v", active)
		}

		bgGate := loop.DiagnoseBoard([]loop.Terminal{
			{Address: "t50", Name: strPtr("check"), Agent: nil, State: "live", Status: nil},
		})
		if len(bgGate) != 0 {
			t.Fatalf("expected no alerts for silent bg gate, got %v", bgGate)
		}
	})
}

func TestHostsAndTerminals(t *testing.T) {
	// TS: autoloop-board.test.ts :: "a lead is in rex only when REX_BLOCK is set"
	t.Run("a lead is in rex only when REX_BLOCK is set", func(t *testing.T) {
		if got := loop.DetectHost(map[string]string{"REX_BLOCK": "block:x"}); got != "rex" {
			t.Fatalf("got %q, want rex", got)
		}
		if got := loop.DetectHost(map[string]string{"HC_TERMINAL_ID": "t1"}); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
		if got := loop.DetectHost(map[string]string{}); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	// TS: autoloop-board.test.ts :: "run terminals carry the run prefix once"
	t.Run("run terminals carry the run prefix once", func(t *testing.T) {
		if got := loop.RunName("beta-15", "w1"); got != "beta-15-w1" {
			t.Fatalf("got %q", got)
		}
		if got := loop.RunName("beta-15", "beta-15-w1"); got != "beta-15-w1" {
			t.Fatalf("got %q", got)
		}
	})

	// TS: autoloop-board.test.ts :: "maps a rex block, its process and its OSC 7501 record onto a board row"
	t.Run("maps a rex block, its process and its OSC 7501 record onto a board row", func(t *testing.T) {
		row := loop.RexTerminal(
			"block:01",
			strPtr("beta-15-w1"),
			loop.RexProcess{
				LastExit:   nil,
				Foreground: &loop.RexProgram{InvokedPath: "/home/x/.local/bin/claude", Cwd: "/repo/beta"},
			},
			[]loop.RexStatus{
				{ID: "sub/1", State: "done"},
				{State: "blocked", Kind: "permission", App: "claude-code"},
			},
		)
		if row.Address != "block:01" || row.Name == nil || *row.Name != "beta-15-w1" || row.Agent == nil || *row.Agent != "claude" || row.State != "live" || row.ExitCode != nil || row.Cwd != "/repo/beta" {
			t.Fatalf("unexpected row: %+v", row)
		}
		if row.Status == nil || row.Status.State != "blocked" || row.Status.App != "claude-code" || row.Status.Kind != "permission" {
			t.Fatalf("unexpected status: %+v", row.Status)
		}

		gate := loop.RexTerminal("block:02", strPtr("beta-15-check"), loop.RexProcess{LastExit: &loop.RexExit{ExitCode: 2}}, nil)
		if gate.State != "finished" || gate.ExitCode == nil || *gate.ExitCode != 2 {
			t.Fatalf("unexpected gate: %+v", gate)
		}
	})

	// TS: autoloop-board.test.ts :: "a silent block counts as working, so it raises no alert"
	t.Run("a silent block counts as working, so it raises no alert", func(t *testing.T) {
		silent := loop.Terminal{Address: "b1", Name: strPtr("w1"), Agent: strPtr("claude"), State: "live", Status: nil}
		if !loop.IsWorking(silent) {
			t.Fatal("expected silent block to count as working")
		}
		if alerts := loop.DiagnoseBoard([]loop.Terminal{silent}); len(alerts) != 0 {
			t.Fatalf("expected no alerts, got %v", alerts)
		}
	})

	// TS: autoloop-board.test.ts :: "a wait ends on a watched block's root status leaving working, an exit, or a close"
	t.Run("a wait ends on a watched block's root status leaving working, an exit, or a close", func(t *testing.T) {
		watched := map[string]bool{"block:01": true}
		status := func(state, kind string) string {
			kindJSON := ""
			if kind != "" {
				kindJSON = `,"kind":"` + kind + `"`
			}
			return `{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"block:01","name":"program_status_changed","payload":{"id":"","record":{"state":"` + state + `"` + kindJSON + `}}}}}}`
		}
		if news := loop.RexNews(status("working", ""), watched); news != nil {
			t.Fatalf("expected nil for working, got %+v", news)
		}
		if news := loop.RexNews(status("done", ""), watched); news == nil || news.Block != "block:01" || news.Reason != "done" {
			t.Fatalf("expected done, got %+v", news)
		}
		if news := loop.RexNews(status("blocked", "permission"), watched); news == nil || news.Reason != "blocked/permission" {
			t.Fatalf("expected blocked/permission, got %+v", news)
		}
		subStatus := `{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"block:01","name":"program_status_changed","payload":{"id":"sub","record":{"state":"done"}}}}}}`
		if news := loop.RexNews(subStatus, watched); news != nil {
			t.Fatalf("expected nil for sub status, got %+v", news)
		}
		exited := `{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"block:01","name":"child_exited","payload":{"exit_code":3}}}}}`
		if news := loop.RexNews(exited, watched); news == nil || news.Reason != "exit 3" {
			t.Fatalf("expected exit 3, got %+v", news)
		}
		closed := `{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_closed","payload":{"block_id":"block:01"}}}}`
		if news := loop.RexNews(closed, watched); news == nil || news.Reason != "closed" {
			t.Fatalf("expected closed, got %+v", news)
		}
		other := strings.ReplaceAll(status("done", ""), "block:01", "block:99")
		if news := loop.RexNews(other, watched); news != nil {
			t.Fatalf("expected nil for unwatched block, got %+v", news)
		}
		if news := loop.RexNews("not json", watched); news != nil {
			t.Fatalf("expected nil for invalid json, got %+v", news)
		}
	})
}

func TestBgFinishedStateOnBoardD15(t *testing.T) {
	// TS: autoloop-board.test.ts :: "rexTerminal + renderBoard keeps finished bg blocks with exit 1 and exit 0"
	t.Run("rexTerminal + renderBoard keeps finished bg blocks with exit 1 and exit 0", func(t *testing.T) {
		failRow := loop.RexTerminal("block:1", strPtr("d15-probe"), loop.RexProcess{LastExit: &loop.RexExit{ExitCode: 1}}, nil)
		okRow := loop.RexTerminal("block:2", strPtr("d15-ok"), loop.RexProcess{LastExit: &loop.RexExit{ExitCode: 0}}, nil)
		if failRow.State != "finished" || failRow.ExitCode == nil || *failRow.ExitCode != 1 {
			t.Fatalf("unexpected failRow: %+v", failRow)
		}
		if okRow.State != "finished" || okRow.ExitCode == nil || *okRow.ExitCode != 0 {
			t.Fatalf("unexpected okRow: %+v", okRow)
		}
		out := loop.RenderBoard([]loop.Terminal{failRow, okRow})
		for _, want := range []string{"d15-probe", "exit 1", "d15-ok", "exit 0"} {
			if !strings.Contains(out, want) {
				t.Fatalf("expected board to contain %q:\n%s", want, out)
			}
		}
	})
}

// a pi worker that ends its turn while its own background task runs
// reports a finished status, and only its footer shows the task.
func TestPausedOnBackgroundTask(t *testing.T) {
	t.Run("reads the measured pi footer", func(t *testing.T) {
		screen := strings.Join([]string{
			"working through the gate",
			"~/repo (main)",
			"opencode-go/deepseek-v4.1-flash • medium",
			"  bg 1 running · Shift↓",
			"",
		}, "\n")
		if !loop.PausedOnBackgroundTask(screen) {
			t.Fatalf("expected the footer to read as paused on a background task:\n%s", screen)
		}
	})

	t.Run("counts any number of tasks", func(t *testing.T) {
		if !loop.PausedOnBackgroundTask("bg 12 running · Shift↓") {
			t.Fatal("expected bg 12 running to match")
		}
		for _, screen := range []string{"bg 0 running", "bg running", "no background task"} {
			if loop.PausedOnBackgroundTask(screen) {
				t.Fatalf("expected %q not to match", screen)
			}
		}
	})

	t.Run("ignores the same words higher up the transcript", func(t *testing.T) {
		screen := strings.Join([]string{
			"the footer showed bg 1 running · Shift↓, so I kept waiting",
			"then the gate passed",
			"~/repo (main)",
			"opencode-go/deepseek-v4.1-flash • medium",
		}, "\n")
		if loop.PausedOnBackgroundTask(screen) {
			t.Fatalf("a quoted footer must not count as the footer:\n%s", screen)
		}
	})

	t.Run("keeps a paused block working on the board", func(t *testing.T) {
		paused := loop.RexTerminal("b1", strPtr("r-w-1"), loop.RexProcess{
			Foreground: &loop.RexProgram{InvokedPath: "/bin/node", Cwd: "/ws"},
		}, []loop.RexStatus{{State: "done", App: "pi"}})
		if !loop.NeedsScreenToDecideLiveness(paused) {
			t.Fatalf("expected a live block reporting done to want its screen: %+v", paused)
		}
		if loop.IsWorking(paused) {
			t.Fatalf("a done block with no footer evidence must not count as working: %+v", paused)
		}
		paused.PausedOnBg = true
		if !loop.IsWorking(paused) {
			t.Fatal("expected the paused block to count as working")
		}
		for _, alert := range loop.DiagnoseBoard([]loop.Terminal{paused}) {
			if strings.HasPrefix(alert, "STALL:") {
				t.Fatalf("a paused block must not read as a stall: %v", alert)
			}
		}
		if board := loop.RenderBoard([]loop.Terminal{paused}); !strings.Contains(board, "bg task running") {
			t.Fatalf("expected the board to say why it is still working:\n%s", board)
		}
	})
}

// Keep unused imports out if needed by checking temp file helpers.
var _ = os.ReadFile
var _ = filepath.Join

// A block whose process could not be read is unknown, and unknown counts as
// working: one failed rex call must not end a wait or wish a lane away.
func TestUnknownTerminalCountsAsWorking(t *testing.T) {
	label := "run-w1"
	unknown := loop.UnknownTerminal("block:w1", &label)
	if unknown.State != "unknown" || unknown.Name == nil || *unknown.Name != label {
		t.Fatalf("terminal = %+v, want an unknown row that keeps its name", unknown)
	}
	if !loop.IsWorking(unknown) {
		t.Fatal("an unreadable block must count as working")
	}
	if loop.IsWorking(loop.Terminal{State: "finished"}) {
		t.Fatal("a finished block must not count as working")
	}
}
