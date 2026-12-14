package loop_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

func intPtr(v int) *int { return &v }

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestTalkCommands(t *testing.T) {
	t.Run("missing terminal returns exit 2 and missing REX_BLOCK returns exit 2", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "")
		for _, verb := range []string{"read", "send", "keys", "stop", "kill"} {
			code, _, stderr := runLoopCmd(&cli.Env{}, verb)
			if code != cli.ExitUsage || !strings.Contains(stderr, verb+" needs a terminal") {
				t.Fatalf("%s missing target: code=%d stderr=%q", verb, code, stderr)
			}
			code2, _, stderr2 := runLoopCmd(&cli.Env{}, verb, "b1")
			if code2 != cli.ExitUsage || !strings.Contains(stderr2, "not in a rex block") {
				t.Fatalf("%s no REX_BLOCK: code=%d stderr=%q", verb, code2, stderr2)
			}
		}
	})

	t.Run("read, send, keys, stop, and kill invoke rex and log events except kill", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		runDir := filepath.Join(ws, ".tmp", "r1")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:1 r1-w1 writer m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "capture", "-b", "r1-w1", "--trim", "--unwrap"), Result: sys.Result{Stdout: "screen text\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "send", "-b", "r1-w1", "hello world"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "send-key", "-b", "r1-w1", "enter"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "send-key", "-b", "r1-w1", "down", "enter"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "send-key", "-b", "r1-w1", "escape"), Result: sys.Result{Stdout: "stopped\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "close", "r1-w1"), Result: sys.Result{}})

		env := func() *cli.Env { return &cli.Env{Runner: fake, RootDir: ws} }

		if code, out, _ := runLoopCmd(env(), "read", "r1-w1"); code != 0 || out != "screen text\n" {
			t.Fatalf("read: code=%d out=%q", code, out)
		}
		if code, _, errOut := runLoopCmd(env(), "send", "r1-w1", "hello", "world"); code != 0 {
			t.Fatalf("send: code=%d err=%q", code, errOut)
		}
		if code, _, errOut := runLoopCmd(env(), "keys", "r1-w1", "down", "enter"); code != 0 {
			t.Fatalf("keys: code=%d err=%q", code, errOut)
		}
		if code, out, _ := runLoopCmd(env(), "stop", "r1-w1"); code != 0 || out != "stopped\n" {
			t.Fatalf("stop: code=%d out=%q", code, out)
		}
		if code, _, errOut := runLoopCmd(env(), "kill", "r1-w1"); code != 0 {
			t.Fatalf("kill: code=%d err=%q", code, errOut)
		}
		if _, statErr := os.Stat(filepath.Join(runDir, "run.jsonl")); !os.IsNotExist(statErr) {
			t.Fatalf("kill without --run must not create run.jsonl: stat err=%v", statErr)
		}

		calls := fake.Calls()
		if len(calls) != 6 {
			t.Fatalf("expected 6 rex calls, got %d: %+v", len(calls), calls)
		}
		evData, err := os.ReadFile(filepath.Join(runDir, "events"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(evData)), "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 3 logged events (send, keys, stop), got %v", lines)
		}
		for i, wantVerb := range []string{"send", "keys", "stop"} {
			fields := strings.Fields(lines[i])
			if len(fields) != 3 || fields[1] != wantVerb || fields[2] != "block:1" {
				t.Fatalf("event[%d] = %q, want verb %s block:1", i, lines[i], wantVerb)
			}
		}
	})
}

func TestKillRunRecordsClose(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	runDir := filepath.Join(ws, ".tmp", "r2")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:1 r2-w1 writer m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	jsonlPath, _ := looppkg.RecordPaths(ws, "r2")
	var lines []string
	for _, ev := range []looppkg.RecordEvent{
		{V: 1, At: "2026-12-01T09:00:00Z", Kind: looppkg.KindRun, Run: "r2"},
		{V: 1, At: "2026-12-01T09:00:01Z", Kind: looppkg.KindLane, Lane: "w1", Worktree: ".worktrees/r2-w1", Base: shaA, Status: "working"},
		{V: 1, At: "2026-12-01T09:00:02Z", Kind: looppkg.KindDispatch, Lane: "w1", Role: "writer", Model: "m", Block: "block:1"},
	} {
		line, err := looppkg.MarshalRecordEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := os.WriteFile(jsonlPath, []byte(strings.Join(lines, "")), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "close", "r2-w1"), Result: sys.Result{}})
	env := func() *cli.Env { return &cli.Env{Runner: fake, RootDir: ws} }

	code, before, _ := runLoopCmd(env(), "tick", "--run", "r2")
	if code != 0 || !strings.Contains(before, "working blocks: block:1") {
		t.Fatalf("tick before kill: code=%d out=%q", code, before)
	}

	if code, _, errOut := runLoopCmd(env(), "kill", "r2-w1", "--run", "r2"); code != 0 {
		t.Fatalf("kill --run: code=%d err=%q", code, errOut)
	}

	events, err := looppkg.ReadRecordLog(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.Kind != looppkg.KindClose || last.Block != "block:1" {
		t.Fatalf("last event = %+v, want close for the resolved block id block:1", last)
	}

	code, after, _ := runLoopCmd(env(), "tick", "--run", "r2")
	if code != 0 || !strings.Contains(after, "working blocks: none") {
		t.Fatalf("tick after kill --run: code=%d out=%q", code, after)
	}
}

// azusachino/uta#29: with --run, a block rex already closed is recorded as closed, so tick
// stops listing it; without --run the not-found error still fails the call.
func TestKillRunRecordsAnAlreadyClosedBlock(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	jsonlPath, _ := looppkg.RecordPaths(ws, "r3")
	if err := os.MkdirAll(filepath.Dir(jsonlPath), 0o755); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, ev := range []looppkg.RecordEvent{
		{V: 1, At: "2026-12-01T09:00:00Z", Kind: looppkg.KindRun, Run: "r3"},
		{V: 1, At: "2026-12-01T09:00:02Z", Kind: looppkg.KindDispatch, Lane: "v1", Role: "verifier", Model: "m", Block: "block:gone"},
	} {
		line, err := looppkg.MarshalRecordEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := os.WriteFile(jsonlPath, []byte(strings.Join(lines, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("rex", "block", "close", "block:gone"),
		Result: sys.Result{ExitCode: 3, Stderr: `Error: block target "block:gone" not found`},
	})
	env := func() *cli.Env { return &cli.Env{Runner: fake, RootDir: ws} }

	if code, _, _ := runLoopCmd(env(), "kill", "block:gone"); code == 0 {
		t.Fatal("kill without --run on a missing block must still fail")
	}
	if code, _, errOut := runLoopCmd(env(), "kill", "block:gone", "--run", "r3"); code != 0 {
		t.Fatalf("kill --run on a closed block: code=%d err=%q", code, errOut)
	}
	code, out, _ := runLoopCmd(env(), "tick", "--run", "r3")
	if code != 0 || !strings.Contains(out, "working blocks: none") {
		t.Fatalf("tick after kill --run: code=%d out=%q", code, out)
	}
}

// writeRunEvents marshals events into the initial contents of a run.jsonl.
func writeRunEvents(t *testing.T, jsonlPath string, events []looppkg.RecordEvent) {
	t.Helper()
	var lines []string
	for _, ev := range events {
		line, err := looppkg.MarshalRecordEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := os.MkdirAll(filepath.Dir(jsonlPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonlPath, []byte(strings.Join(lines, "")), 0o644); err != nil {
		t.Fatal(err)
	}
}

// appendRunEvent marshals one event and appends it to an existing run.jsonl.
func appendRunEvent(t *testing.T, jsonlPath string, ev looppkg.RecordEvent) {
	t.Helper()
	line, err := looppkg.MarshalRecordEvent(ev)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(jsonlPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		t.Fatal(err)
	}
}

// recordedCloses returns the block IDs of the close events in the run log.
func recordedCloses(t *testing.T, jsonlPath string) []string {
	t.Helper()
	events, err := looppkg.ReadRecordLog(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	var closes []string
	for _, ev := range events {
		if ev.Kind == looppkg.KindClose {
			closes = append(closes, ev.Block)
		}
	}
	return closes
}

// azusachino/uta#34: two dispatches under one lane name in a run must produce two close
// events keyed by the two block IDs, not by the reused name.
func TestKillReusedLaneRecordsEachDispatchedBlock(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	runDir := filepath.Join(ws, ".tmp", "r4")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:1 r4-w1 writer m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	jsonlPath, _ := looppkg.RecordPaths(ws, "r4")
	writeRunEvents(t, jsonlPath, []looppkg.RecordEvent{
		{V: 1, At: "2026-12-01T09:00:00Z", Kind: looppkg.KindRun, Run: "r4"},
		{V: 1, At: "2026-12-01T09:00:02Z", Kind: looppkg.KindDispatch, Lane: "w1", Role: "writer", Model: "m", Block: "block:1"},
	})

	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "close", "r4-w1"), Result: sys.Result{}})
	env := func() *cli.Env { return &cli.Env{Runner: fake, RootDir: ws} }

	if code, _, errOut := runLoopCmd(env(), "kill", "r4-w1", "--run", "r4"); code != 0 {
		t.Fatalf("first kill: code=%d err=%q", code, errOut)
	}

	// The lane is dispatched again under the same name: a second ledger row and dispatch event.
	f, err := os.OpenFile(filepath.Join(runDir, "blocks"), os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("block:2 r4-w1 writer m 2026-12-01T09:05:00.000Z\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	appendRunEvent(t, jsonlPath, looppkg.RecordEvent{V: 1, At: "2026-12-01T09:05:02Z", Kind: looppkg.KindDispatch, Lane: "w1", Role: "writer", Model: "m", Block: "block:2"})

	if code, _, errOut := runLoopCmd(env(), "kill", "r4-w1", "--run", "r4"); code != 0 {
		t.Fatalf("second kill: code=%d err=%q", code, errOut)
	}

	closes := recordedCloses(t, jsonlPath)
	if len(closes) != 2 || closes[0] != "block:1" || closes[1] != "block:2" {
		t.Fatalf("close events keyed %v, want one per dispatched block id [block:1 block:2]", closes)
	}
	code, out, _ := runLoopCmd(env(), "tick", "--run", "r4")
	if code != 0 || !strings.Contains(out, "working blocks: none") {
		t.Fatalf("tick after both kills: code=%d out=%q", code, out)
	}
}

// azusachino/uta#34: a kill by name whose block rex no longer lists records the block ID from
// the run log's latest dispatch with that name, so tick stops listing the block.
func TestKillByNameRecordsLatestDispatchedBlock(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	runDir := filepath.Join(ws, ".tmp", "r5")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The name was reused, so the ledger carries two rows under one label and resolves to none.
	if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:1 r5-w1 writer m 2026-12-01T09:00:00.000Z\nblock:2 r5-w1 writer m 2026-12-01T09:05:00.000Z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	jsonlPath, _ := looppkg.RecordPaths(ws, "r5")
	writeRunEvents(t, jsonlPath, []looppkg.RecordEvent{
		{V: 1, At: "2026-12-01T09:00:00Z", Kind: looppkg.KindRun, Run: "r5"},
		{V: 1, At: "2026-12-01T09:00:02Z", Kind: looppkg.KindDispatch, Lane: "w1", Role: "writer", Model: "m", Block: "block:1"},
		{V: 1, At: "2026-12-01T09:05:02Z", Kind: looppkg.KindDispatch, Lane: "w1", Role: "writer", Model: "m", Block: "block:2"},
		{V: 1, At: "2026-12-01T09:06:00Z", Kind: looppkg.KindClose, Block: "block:1"},
	})

	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("rex", "block", "close", "r5-w1"),
		Result: sys.Result{ExitCode: 3, Stderr: `Error: block target "r5-w1" not found`},
	})
	env := func() *cli.Env { return &cli.Env{Runner: fake, RootDir: ws} }

	code, before, _ := runLoopCmd(env(), "tick", "--run", "r5")
	if code != 0 || !strings.Contains(before, "working blocks: block:2") {
		t.Fatalf("tick before kill: code=%d out=%q", code, before)
	}
	if code, _, errOut := runLoopCmd(env(), "kill", "r5-w1", "--run", "r5"); code != 0 {
		t.Fatalf("kill --run: code=%d err=%q", code, errOut)
	}

	closes := recordedCloses(t, jsonlPath)
	if len(closes) != 2 || closes[1] != "block:2" {
		t.Fatalf("close events keyed %v, want the second keyed by the latest dispatched block id block:2", closes)
	}
	code, after, _ := runLoopCmd(env(), "tick", "--run", "r5")
	if code != 0 || !strings.Contains(after, "working blocks: none") {
		t.Fatalf("tick after kill --run: code=%d out=%q", code, after)
	}
}

// azusachino/uta#34: closing an already-closed block is a no-op: no second event, no error.
func TestKillRepeatedCloseIsANoOp(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	jsonlPath, _ := looppkg.RecordPaths(ws, "r6")
	writeRunEvents(t, jsonlPath, []looppkg.RecordEvent{
		{V: 1, At: "2026-12-01T09:00:00Z", Kind: looppkg.KindRun, Run: "r6"},
		{V: 1, At: "2026-12-01T09:00:02Z", Kind: looppkg.KindDispatch, Lane: "v1", Role: "verifier", Model: "m", Block: "block:9"},
	})

	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("rex", "block", "close", "r6-v1"),
		Result: sys.Result{ExitCode: 3, Stderr: `Error: block target "r6-v1" not found`},
	})
	env := func() *cli.Env { return &cli.Env{Runner: fake, RootDir: ws} }

	if code, _, errOut := runLoopCmd(env(), "kill", "r6-v1", "--run", "r6"); code != 0 {
		t.Fatalf("first kill: code=%d err=%q", code, errOut)
	}
	code, _, errOut := runLoopCmd(env(), "kill", "r6-v1", "--run", "r6")
	if code != 0 {
		t.Fatalf("repeated kill: code=%d err=%q", code, errOut)
	}
	if strings.Contains(errOut, "kill-record-failed") {
		t.Fatalf("repeated kill must not report a record failure: err=%q", errOut)
	}

	closes := recordedCloses(t, jsonlPath)
	if len(closes) != 1 || closes[0] != "block:9" {
		t.Fatalf("close events keyed %v, want exactly one keyed block:9", closes)
	}
	code, out, _ := runLoopCmd(env(), "tick", "--run", "r6")
	if code != 0 || !strings.Contains(out, "working blocks: none") {
		t.Fatalf("tick after repeated kill: code=%d out=%q", code, out)
	}
}

func TestKillRunWithoutStoreCreatesNothing(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "close", "b9"), Result: sys.Result{}})

	if code, _, errOut := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "kill", "b9", "--run", "nostore"); code != 0 {
		t.Fatalf("kill --run without a store: code=%d err=%q", code, errOut)
	}
	jsonlPath, mdPath := looppkg.RecordPaths(ws, "nostore")
	if _, statErr := os.Stat(jsonlPath); !os.IsNotExist(statErr) {
		t.Fatalf("kill --run must not create run.jsonl: stat err=%v", statErr)
	}
	if _, statErr := os.Stat(mdPath); !os.IsNotExist(statErr) {
		t.Fatalf("kill --run must not create run.md: stat err=%v", statErr)
	}
}

func TestCaptureAndTokens(t *testing.T) {
	// TS: autoloop-cli.test.ts :: "I5: capture reports capture:pointer-not-file when pointer names a directory"
	t.Run("I5: capture reports capture:pointer-not-file when pointer names a directory", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		lane := t.TempDir()
		if err := os.MkdirAll(filepath.Join(lane, ".tmp", "very-long-task", "loop"), 0o755); err != nil {
			t.Fatal(err)
		}

		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "capture", "-b", "b1", "--trim", "--unwrap"),
			Result: sys.Result{Stdout: "RECEIPT: `.tmp/very-long-task/loop/\n"},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "call", "-b", "b1", "process"),
			Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/agy","cwd":"` + lane + `"}}`},
		})

		code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "capture", "b1")
		if code != 1 || !strings.Contains(stderr, "capture:pointer-not-file") || strings.Contains(stderr, "does not exist") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("capture extracts receipt block from screen and via file-first pointer to stdout", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		receiptBlock := makeReceiptBlock(receiptFields{changed: "a.ts", checks: "make test 0", commit: shaA})

		fakeScreen := &sys.FakeRunner{}
		fakeScreen.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "capture", "-b", "b-screen", "--trim", "--unwrap"),
			Result: sys.Result{Stdout: "Done.\n" + receiptBlock},
		})
		fakeScreen.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "call", "-b", "b-screen", "process"),
			Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/agy","cwd":"` + ws + `"}}`},
		})
		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fakeScreen, RootDir: ws}, "capture", "b-screen")
		if code != 0 || stderr != "" || stdout != receiptBlock {
			t.Fatalf("capture screen: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		lane := t.TempDir()
		recPath := filepath.Join(lane, ".tmp", "round-1.md")
		if err := os.MkdirAll(filepath.Dir(recPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recPath, []byte(receiptBlock), 0o644); err != nil {
			t.Fatal(err)
		}
		fakePtr := &sys.FakeRunner{}
		fakePtr.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "capture", "-b", "b-ptr", "--trim", "--unwrap"),
			Result: sys.Result{Stdout: "RECEIPT: .tmp/round-1.md\n"},
		})
		fakePtr.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "call", "-b", "b-ptr", "process"),
			Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/agy","cwd":"` + lane + `"}}`},
		})
		code, stdout, stderr = runLoopCmd(&cli.Env{Runner: fakePtr, RootDir: ws}, "capture", "b-ptr")
		if code != 0 || stderr != "" || stdout != receiptBlock {
			t.Fatalf("capture pointer: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	// capture logs agy and pi token lines and rate records tokens_in/tokens_out
	t.Run("capture records tokens event for agy and pi screens and rate writes tokens_in/tokens_out", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		for _, tc := range []struct {
			name    string
			screen  string
			wantIn  *int
			wantOut *int
		}{
			{
				name:    "agy",
				screen:  "Done.\n```receipt\nchanged: own/a.ts\nchecks: make test 0\ncommit: " + shaA + "\nverdict: done\nnext: none\nask: none\n```\ngemini-4-hydrogen-medium · 130,660 in · 44,266 out\n",
				wantIn:  intPtr(130660),
				wantOut: intPtr(44266),
			},
			{
				name:    "pi",
				screen:  "Done.\n```receipt\nchanged: own/a.ts\nchecks: make test 0\ncommit: " + shaA + "\nverdict: done\nnext: none\nask: none\n```\n↑32k ↓7.3k R329k CH92.8% 2.4%/1.0M (auto)     opencode-go/glm-5.3-flash • medium\n",
				wantIn:  intPtr(32000),
				wantOut: intPtr(7300),
			},
			{
				name:    "claude",
				screen:  "Done.\n```receipt\nchanged: own/a.ts\nchecks: make test 0\ncommit: " + shaA + "\nverdict: done\nnext: none\nask: none\n```\n28446 tokens\n✻ Crunched for 1s · done 11:08 AM\n",
				wantIn:  intPtr(28446),
				wantOut: nil,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ws := makeFakeWorkstation(t)
				run := "tok-" + tc.name
				runDir := filepath.Join(ws, ".tmp", run)
				if err := os.MkdirAll(runDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:7 "+run+"-w1 writer m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
					t.Fatal(err)
				}

				fake := &sys.FakeRunner{}
				fake.Add(sys.Stub{
					Match:  sys.OnCommand("rex", "capture", "-b", run+"-w1", "--trim", "--unwrap"),
					Result: sys.Result{Stdout: tc.screen},
				})
				fake.Add(sys.Stub{
					Match:  sys.OnCommand("rex", "block", "call", "-b", run+"-w1", "process"),
					Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/` + tc.name + `","cwd":"` + ws + `"}}`},
				})

				outPath := filepath.Join(t.TempDir(), "round-1.md")
				code, stdout, stderr := runLoopCmd(&cli.Env{
					Runner:  fake,
					RootDir: ws,
					Now:     func() time.Time { return time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC) },
				}, "capture", run+"-w1", "--out", outPath)
				if code != 0 || stderr != "" || !strings.Contains(stdout, "saved "+outPath) {
					t.Fatalf("capture code=%d stdout=%q stderr=%q", code, stdout, stderr)
				}

				gotIn, gotOut, ok := looppkg.LatestTokenCounts(ws, run, "block:7")
				if !ok || !sameIntPtr(gotIn, tc.wantIn) || !sameIntPtr(gotOut, tc.wantOut) {
					t.Fatalf("LatestTokenCounts = (%v, %v, %v), want (%v, %v, true)", gotIn, gotOut, ok, tc.wantIn, tc.wantOut)
				}
			})
		}
	})

	t.Run("capture extracts review block from screen and via file-first pointer", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		ws := makeFakeWorkstation(t)
		reviewBlock := "```review\ndecision: APPROVE\nhead: " + shaA + "\ngates: make check => 0\nmerged: yes\ncomment-url: https://github.com/o/r/pull/1\n```\n"

		t.Run("screen fallback", func(t *testing.T) {
			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "rev1", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: "Reviewed.\n" + reviewBlock},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "block", "call", "-b", "rev1", "process"),
				Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/claude","cwd":"` + ws + `"}}`},
			})

			outPath := filepath.Join(t.TempDir(), "review-screen.md")
			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "capture", "rev1", "--out", outPath)
			if code != 0 || stderr != "" || !strings.Contains(stdout, reviewBlock) {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			saved, err := os.ReadFile(outPath)
			if err != nil || string(saved) != reviewBlock {
				t.Fatalf("saved=(%q, %v), want %q", string(saved), err, reviewBlock)
			}
		})

		t.Run("file-first pointer", func(t *testing.T) {
			lane := t.TempDir()
			reviewPath := filepath.Join(lane, ".tmp", "review-1.md")
			if err := os.MkdirAll(filepath.Dir(reviewPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(reviewPath, []byte("Summary.\n\n"+reviewBlock), 0o644); err != nil {
				t.Fatal(err)
			}

			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "rev2", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: "RECEIPT: .tmp/review-1.md\n"},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "block", "call", "-b", "rev2", "process"),
				Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/claude","cwd":"` + lane + `"}}`},
			})

			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "capture", "rev2")
			if code != 0 || stderr != "" || stdout != reviewBlock {
				t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, stdout, stderr, reviewBlock)
			}
		})
	})

	// fallback to newest .tmp/<task>/loop/round-*.md when screen fence scrolled off and no pointer is present
	t.Run("capture falls back to newest round file when fence scrolled off screen", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "lead")
		receipt1 := makeReceiptBlock(receiptFields{changed: "a.go", checks: "make check => 0", commit: shaA, verdict: "progress"})
		receipt2 := makeReceiptBlock(receiptFields{changed: "b.go", checks: "make check => 0", commit: shaA, verdict: "done"})

		t.Run("screen with fence scrolled away and round files on disk reads newest and prints path", func(t *testing.T) {
			ws := makeFakeWorkstation(t)
			runDir := filepath.Join(ws, ".tmp", "k2-run")
			loopDir := filepath.Join(runDir, "loop")
			if err := os.MkdirAll(loopDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:42 k2-run-w1 writer m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			r1 := filepath.Join(loopDir, "round-1.md")
			r2 := filepath.Join(loopDir, "round-2.md")
			if err := os.WriteFile(r1, []byte(receipt1), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r2, []byte("Summary.\n\n"+receipt2), 0o644); err != nil {
				t.Fatal(err)
			}
			older := time.Date(2026, 12, 1, 9, 1, 0, 0, time.UTC)
			newer := time.Date(2026, 12, 1, 9, 2, 0, 0, time.UTC)
			_ = os.Chtimes(r1, older, older)
			_ = os.Chtimes(r2, newer, newer)

			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "k2-run-w1", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: "verdict: done\n```\nAll checks passed.\ngemini-4-hydrogen-high · 10,000 in · 2,000 out\n"},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "block", "call", "-b", "k2-run-w1", "process"),
				Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/agy","cwd":"` + ws + `"}}`},
			})

			outPath := filepath.Join(t.TempDir(), "captured.md")
			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "capture", "k2-run-w1", "--out", outPath)
			if code != 0 || stderr != "" {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			if !strings.Contains(stdout, "read "+r2) || !strings.Contains(stdout, "saved "+outPath) || !strings.Contains(stdout, "changed: b.go") {
				t.Fatalf("unexpected stdout: %q", stdout)
			}
			saved, err := os.ReadFile(outPath)
			if err != nil || string(saved) != receipt2 {
				t.Fatalf("saved=(%q, %v), want %q", string(saved), err, receipt2)
			}
		})

		// the lead's own capture of an earlier round is not this block's output.
		t.Run("a round file older than the block's dispatch is not its fallback", func(t *testing.T) {
			ws := makeFakeWorkstation(t)
			runDir := filepath.Join(ws, ".tmp", "k2-old")
			loopDir := filepath.Join(runDir, "loop")
			if err := os.MkdirAll(loopDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:44 k2-old-v1 verifier m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			r1 := filepath.Join(loopDir, "round-1.md")
			if err := os.WriteFile(r1, []byte(receipt1), 0o644); err != nil {
				t.Fatal(err)
			}
			before := time.Date(2026, 12, 1, 8, 59, 0, 0, time.UTC)
			_ = os.Chtimes(r1, before, before)

			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "k2-old-v1", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: "verdict: PASS\n```\nDone.\n"},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "block", "call", "-b", "k2-old-v1", "process"),
				Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/pi","cwd":"` + ws + `"}}`},
			})

			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "capture", "k2-old-v1")
			if code != 1 || strings.Contains(stdout, "changed: a.go") || !strings.Contains(stderr, "no ```receipt, ```report, or ```review block on k2-old-v1's screen") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})

		t.Run("screen with RECEIPT pointer prefers pointer over loop/round-*.md", func(t *testing.T) {
			ws := makeFakeWorkstation(t)
			runDir := filepath.Join(ws, ".tmp", "k2-ptr")
			loopDir := filepath.Join(runDir, "loop")
			if err := os.MkdirAll(loopDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:43 k2-ptr-w1 writer m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(loopDir, "round-1.md"), []byte(receipt1), 0o644); err != nil {
				t.Fatal(err)
			}
			ptrFile := filepath.Join(ws, ".tmp", "explicit.md")
			if err := os.WriteFile(ptrFile, []byte(receipt2), 0o644); err != nil {
				t.Fatal(err)
			}

			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "k2-ptr-w1", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: "RECEIPT: .tmp/explicit.md\n"},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "block", "call", "-b", "k2-ptr-w1", "process"),
				Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/agy","cwd":"` + ws + `"}}`},
			})

			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "capture", "k2-ptr-w1")
			if code != 0 || stderr != "" || stdout != receipt2 {
				t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, stdout, stderr, receipt2)
			}
		})

		t.Run("neither screen block, pointer, nor round file keeps existing error", func(t *testing.T) {
			ws := makeFakeWorkstation(t)
			runDir := filepath.Join(ws, ".tmp", "k2-empty")
			if err := os.MkdirAll(runDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:44 k2-empty-w1 writer m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "capture", "-b", "k2-empty-w1", "--trim", "--unwrap"),
				Result: sys.Result{Stdout: "just some scrolled prose with no fence\n"},
			})
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("rex", "block", "call", "-b", "k2-empty-w1", "process"),
				Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/agy","cwd":"` + ws + `"}}`},
			})

			code, _, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "capture", "k2-empty-w1")
			if code != 1 || !strings.Contains(stderr, "no ```receipt, ```report, or ```review block on k2-empty-w1's screen") {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
		})
	})
}

func makeFakeWorkstation(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "platform.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return ws
}
