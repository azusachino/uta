package loop

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const testSHA = "68501532c4476bd32123fd9a8a2bcba2e9af37d9"

func intPtr(v int) *int { return &v }

func TestValidateRecordEvent(t *testing.T) {
	t.Run("rejects unknown version and unknown kind", func(t *testing.T) {
		evBadV := RecordEvent{V: 2, At: "2026-12-01T10:00:00Z", Kind: KindRun, Run: "demo"}
		if err := ValidateRecordEvent(evBadV); !errors.Is(err, ErrInvalidRecord) {
			t.Fatalf("expected ErrInvalidRecord for v=2, got %v", err)
		}
		evBadKind := RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: "bogus"}
		if err := ValidateRecordEvent(evBadKind); !errors.Is(err, ErrInvalidRecord) {
			t.Fatalf("expected ErrInvalidRecord for unknown kind, got %v", err)
		}
	})

	t.Run("rejects missing required fields across kinds", func(t *testing.T) {
		cases := []struct {
			name string
			ev   RecordEvent
		}{
			{"missing at", RecordEvent{V: 1, Kind: KindRun, Run: "demo"}},
			{"run missing slug", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindRun}},
			{"slice non-positive", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindSlice, Slice: 0}},
			{"lane missing name", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindLane}},
			{"lane bad base", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindLane, Lane: "w", Base: "short"}},
			{"dispatch missing block", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindDispatch, Lane: "w", Role: "writer", Model: "m"}},
			{"round missing verdict", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindRound, Slice: 1, Round: 1, Role: "writer", Model: "m"}},
			{"round negative cost", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindRound, Slice: 1, Round: 1, Role: "writer", Model: "m", Verdict: "done", Cost: intPtr(-1)}},
			{"note missing text", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindNote}},
			{"bound missing fail", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindBound, Slice: 1, Gate: "make check", Max: intPtr(3)}},
			{"stop missing proved", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindStop, Bound: "3/3"}},
			{"close missing block", RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindClose}},
		}
		for _, tc := range cases {
			if err := ValidateRecordEvent(tc.ev); !errors.Is(err, ErrInvalidRecord) {
				t.Errorf("%s: got %v, want ErrInvalidRecord", tc.name, err)
			}
		}
	})
}

func TestRecordIdempotencyAndRendering(t *testing.T) {
	dir := t.TempDir()
	jsonlPath, _ := RecordPaths(dir, "demo")
	if err := os.MkdirAll(filepath.Dir(jsonlPath), 0o755); err != nil {
		t.Fatal(err)
	}

	initEv, err := PrepareRecordEvent(nil, RecordEvent{
		V:            1,
		At:           "2026-12-01T10:00:00Z",
		Kind:         KindRun,
		Run:          "demo",
		Goal:         "Ship structured log",
		GoalDoneWhen: "make check",
		OwningRecord: "https://github.com/azusachino/uta/issues/28",
		Host:         "rex",
		Clock:        "uta loop wait",
	})
	if err != nil {
		t.Fatal(err)
	}
	line, err := MarshalRecordEvent(initEv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonlPath, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	events, _, err := AppendRecordEvent(jsonlPath, RecordEvent{
		V: 1, At: "2026-12-01T10:01:00Z", Kind: KindSlice,
		Slice: 1, Title: "First slice", DoneWhen: "make test", Lane: "writer",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Duplicate slice creation fails.
	if _, _, err := AppendRecordEvent(jsonlPath, RecordEvent{
		V: 1, At: "2026-12-01T10:01:05Z", Kind: KindSlice,
		Slice: 1, Title: "First slice", DoneWhen: "make test", Lane: "writer",
	}); !errors.Is(err, ErrDuplicateRecord) {
		t.Fatalf("expected ErrDuplicateRecord for duplicate slice, got %v", err)
	}

	// Slice status transition succeeds, and repeating it fails.
	events, _, err = AppendRecordEvent(jsonlPath, RecordEvent{
		V: 1, At: "2026-12-01T10:02:00Z", Kind: KindSlice,
		Slice: 1, Status: "done", Commit: testSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := AppendRecordEvent(jsonlPath, RecordEvent{
		V: 1, At: "2026-12-01T10:02:05Z", Kind: KindSlice,
		Slice: 1, Status: "done", Commit: testSHA,
	}); !errors.Is(err, ErrDuplicateRecord) {
		t.Fatalf("expected ErrDuplicateRecord for repeated status update, got %v", err)
	}

	// Notes get monotonic note-1, note-2.
	_, n1, err := AppendRecordEvent(jsonlPath, RecordEvent{V: 1, At: "2026-12-01T10:03:00Z", Kind: KindNote, Text: "first"})
	if err != nil || n1.ID != "note-1" {
		t.Fatalf("note-1: ev=%+v err=%v", n1, err)
	}
	events, n2, err := AppendRecordEvent(jsonlPath, RecordEvent{V: 1, At: "2026-12-01T10:03:10Z", Kind: KindNote, Text: "second"})
	if err != nil || n2.ID != "note-2" {
		t.Fatalf("note-2: ev=%+v err=%v", n2, err)
	}

	// Round with pipe in check cmd renders escaped pipe.
	events, _, err = AppendRecordEvent(jsonlPath, RecordEvent{
		V: 1, At: "2026-12-01T10:04:00Z", Kind: KindRound,
		Slice: 1, Round: 1, Role: "writer", Model: "m", Verdict: "done", Commit: testSHA,
		Checks: []RecordCheck{{Cmd: "echo a | wc -l", Exit: 0}},
		Cost:   intPtr(42),
	})
	if err != nil {
		t.Fatal(err)
	}

	md1 := RenderRecordMarkdown(events)
	md2 := RenderRecordMarkdown(events)
	if md1 != md2 {
		t.Fatalf("render is not deterministic")
	}
	for _, heading := range []string{
		"## Slice queue",
		"## Lanes and ownership",
		"## Rounds",
		"## Decisions and handoffs",
		"## Bounds",
		"## Stops",
	} {
		if !strings.Contains(md1, heading) {
			t.Errorf("rendered markdown missing %q", heading)
		}
	}
	if !strings.Contains(md1, `echo a \| wc -l => 0`) {
		t.Errorf("expected pipe to be escaped in markdown table:\n%s", md1)
	}
}

func TestAggregateTickAndSchemaFile(t *testing.T) {
	events := []RecordEvent{
		{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindRun, Run: "demo", Goal: "Test tick"},
		{V: 1, At: "2026-12-01T10:01:00Z", Kind: KindSlice, Slice: 1, Title: "s1", DoneWhen: "ok", Lane: "w1", Status: "done", Commit: testSHA},
		{V: 1, At: "2026-12-01T10:01:05Z", Kind: KindSlice, Slice: 2, Title: "s2", DoneWhen: "ok", Lane: "w2", Status: "working"},
		{V: 1, At: "2026-12-01T10:02:00Z", Kind: KindLane, Lane: "w2", Worktree: ".worktrees/demo-w2", Base: testSHA, Status: "working"},
		{V: 1, At: "2026-12-01T10:02:10Z", Kind: KindDispatch, Lane: "w2", Role: "writer", Model: "m", Block: "b1"},
		{V: 1, At: "2026-12-01T10:02:20Z", Kind: KindDispatch, Lane: "w2", Role: "verifier", Model: "m2", Block: "b2"},
		{V: 1, At: "2026-12-01T10:03:00Z", Kind: KindRound, Slice: 2, Round: 1, Role: "writer", Model: "m", Verdict: "done", Commit: testSHA},
		{V: 1, At: "2026-12-01T10:03:30Z", Kind: KindBound, Slice: 2, Gate: "make check", Fail: intPtr(1), Max: intPtr(3)},
	}

	st := AggregateTick(events)
	if st.SliceCounts["done"] != 1 || st.SliceCounts["working"] != 1 {
		t.Fatalf("unexpected slice counts: %+v", st.SliceCounts)
	}
	if len(st.WorkingBlocks) != 1 || st.WorkingBlocks[0].Block != "b2" {
		t.Fatalf("expected only verifier b2 still working, got %+v", st.WorkingBlocks)
	}
	if len(st.Bounds) != 1 {
		t.Fatalf("expected 1 bound (make check; writer rounds spend none), got %+v", st.Bounds)
	}

	schemaPath := filepath.Join("..", "..", "docs", "run-record.events.schema.json")
	data, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("schema is invalid json: %v", err)
	}
	defs, _ := parsed["$defs"].(map[string]any)
	for _, k := range []string{"runEvent", "sliceEvent", "laneEvent", "dispatchEvent", "roundEvent", "noteEvent", "boundEvent", "stopEvent", "closeEvent"} {
		if _, ok := defs[k]; !ok {
			t.Errorf("schema missing $defs.%s", k)
		}
	}
}

func TestAggregateTickNoProgressBound(t *testing.T) {
	round := func(n int, role, verdict string, findings *int) RecordEvent {
		return RecordEvent{V: 1, At: "2026-12-01T10:0" + strconv.Itoa(n) + ":00Z", Kind: KindRound, Slice: 1, Round: n, Role: role, Model: "m", Verdict: verdict, Findings: findings}
	}
	noProgress := func(events []RecordEvent) *BoundState {
		st := AggregateTick(events)
		for i := range st.Bounds {
			if st.Bounds[i].Slice == 1 && st.Bounds[i].Gate == NoProgressGate {
				return &st.Bounds[i]
			}
		}
		return nil
	}
	base := []RecordEvent{
		{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindRun, Run: "demo"},
		{V: 1, At: "2026-12-01T10:00:30Z", Kind: KindSlice, Slice: 1, Title: "s1", DoneWhen: "ok", Lane: "w1", Status: "working"},
	}

	// Writer rounds alone spend no bound: there is no fixed round cap any more.
	writersOnly := append(slices.Clone(base),
		round(1, "writer-pi", "progress", nil), round(2, "writer-pi", "progress", nil),
		round(3, "writer-pi", "progress", nil), round(4, "writer-pi", "progress", nil),
		round(5, "writer-pi", "progress", nil), round(6, "writer-pi", "progress", nil),
		round(7, "writer-pi", "done", nil))
	if got := noProgress(writersOnly); got != nil {
		t.Fatalf("writer rounds without findings must not spend a bound, got %+v", got)
	}

	// 5 -> 3 improves; 3 does not beat 3; 4 does not beat 3: two rounds without progress.
	stalled := append(slices.Clone(base),
		round(1, "verifier", "FAIL", intPtr(5)), round(2, "verifier", "FAIL", intPtr(3)),
		round(3, "verifier", "FAIL", intPtr(3)), round(4, "verifier", "FAIL", intPtr(4)))
	got := noProgress(stalled)
	if got == nil || got.Fail != 2 || got.Max != NoProgressMax || got.Left != 0 {
		t.Fatalf("no-progress bound = %+v, want 2/%d (0 left)", got, NoProgressMax)
	}

	// A new best resets the streak, even after a stall.
	recovered := append(slices.Clone(stalled), round(5, "verifier", "PASS", intPtr(0)))
	got = noProgress(recovered)
	if got == nil || got.Fail != 0 || got.Left != NoProgressMax {
		t.Fatalf("after a new best, bound = %+v, want 0/%d", got, NoProgressMax)
	}
}

func TestRoundFindingsValidation(t *testing.T) {
	ev := RecordEvent{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindRound, Slice: 1, Round: 1, Role: "verifier", Model: "m", Verdict: "FAIL", Findings: intPtr(-1)}
	if err := ValidateRecordEvent(ev); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("negative findings: err = %v, want ErrInvalidRecord", err)
	}
}

func TestDecisionAndDistillEvents(t *testing.T) {
	// Validation errors.
	if err := ValidateRecordEvent(RecordEvent{V: 1, At: "2026-12-16T10:00:00Z", Kind: KindDecision}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("decision missing text: err = %v", err)
	}
	if err := ValidateRecordEvent(RecordEvent{V: 1, At: "2026-12-16T10:00:00Z", Kind: KindDistill, Target: "bogus", Text: "x"}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("distill invalid target: err = %v", err)
	}
	if err := ValidateRecordEvent(RecordEvent{V: 1, At: "2026-12-16T10:00:00Z", Kind: KindDistill, Target: "check"}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("distill missing text: err = %v", err)
	}

	dir := t.TempDir()
	jsonlPath, _ := RecordPaths(dir, "demo")
	if err := os.MkdirAll(filepath.Dir(jsonlPath), 0o755); err != nil {
		t.Fatal(err)
	}
	initLine, err := MarshalRecordEvent(RecordEvent{V: 1, At: "2026-12-16T10:00:00Z", Kind: KindRun, Run: "demo", Goal: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonlPath, []byte(initLine), 0o644); err != nil {
		t.Fatal(err)
	}
	_, dec, err := AppendRecordEvent(jsonlPath, RecordEvent{
		V: 1, At: "2026-12-16T10:01:00Z", Kind: KindDecision, Topic: "interface", By: "lead", Text: "runners map replaces command",
	})
	if err != nil || dec.ID != "decision-1" {
		t.Fatalf("decision append: ev=%+v err=%v", dec, err)
	}
	events, dis, err := AppendRecordEvent(jsonlPath, RecordEvent{
		V: 1, At: "2026-12-16T10:02:00Z", Kind: KindDistill, Target: "pitfall", Text: "fish -c avoids missing node", Evidence: "round 2",
	})
	if err != nil || dis.ID != "distill-1" {
		t.Fatalf("distill append: ev=%+v err=%v", dis, err)
	}

	st := AggregateTick(events)
	if len(st.Decisions) != 1 || st.Decisions[0].Topic != "interface" {
		t.Fatalf("Decisions = %+v", st.Decisions)
	}
	if len(st.Distill) != 1 || st.Distill[0].Target != "pitfall" {
		t.Fatalf("Distill = %+v", st.Distill)
	}

	tickOut := RenderTick(st)
	if !strings.Contains(tickOut, "decisions: [interface] runners map replaces command") {
		t.Fatalf("RenderTick missing decision:\n%s", tickOut)
	}
	if !strings.Contains(tickOut, "distill: [pitfall] fish -c avoids missing node") {
		t.Fatalf("RenderTick missing distill:\n%s", tickOut)
	}

	md := RenderRecordMarkdown(events)
	if !strings.Contains(md, "[interface] lead: runners map replaces command") {
		t.Fatalf("RenderRecordMarkdown missing decision:\n%s", md)
	}
	if !strings.Contains(md, "## Distillation candidates") || !strings.Contains(md, "[pitfall]: fish -c avoids missing node (evidence: round 2)") {
		t.Fatalf("RenderRecordMarkdown missing distill:\n%s", md)
	}
}

func TestAggregateTickCloseSettlesBlock(t *testing.T) {
	events := []RecordEvent{
		{V: 1, At: "2026-12-01T10:00:00Z", Kind: KindRun, Run: "demo"},
		{V: 1, At: "2026-12-01T10:01:00Z", Kind: KindSlice, Slice: 1, Title: "s1", DoneWhen: "ok", Lane: "w1", Status: "working"},
		{V: 1, At: "2026-12-01T10:02:00Z", Kind: KindDispatch, Lane: "w1", Role: "writer", Model: "m", Block: "block:1"},
		{V: 1, At: "2026-12-01T10:02:10Z", Kind: KindDispatch, Lane: "w2", Role: "verifier", Model: "m", Block: "block:2"},
		{V: 1, At: "2026-12-01T10:03:00Z", Kind: KindClose, Block: "block:1"},
	}

	blocks := AggregateTick(events).WorkingBlocks
	if len(blocks) != 1 || blocks[0].Block != "block:2" {
		t.Fatalf("working blocks after close = %+v, want only block:2", blocks)
	}

	prepared, err := PrepareRecordEvent(events, RecordEvent{V: 1, At: "2026-12-01T10:04:00Z", Kind: KindClose, Block: "block:2"})
	if err != nil {
		t.Fatalf("prepare close: %v", err)
	}
	if prepared.ID != "close-block:2" {
		t.Fatalf("derived close id = %q, want close-block:2", prepared.ID)
	}
}

func TestAppendRecordIfPresent(t *testing.T) {
	base := t.TempDir()
	ev := RecordEvent{
		V:     RecordVersion,
		At:    "2026-12-01T10:02:10.000Z",
		Kind:  KindDispatch,
		Lane:  "w1",
		Role:  "writer",
		Model: "gemini-4-hydrogen-medium",
		Block: "block:1",
		Cwd:   "/ws",
	}

	// Missing run.jsonl must not create a store or return an error.
	recorded, err := AppendRecordIfPresent(base, "no-store", ev)
	if err != nil || recorded {
		t.Fatalf("missing store: recorded=%v err=%v, want (false, nil)", recorded, err)
	}
	jsonlMissing, mdMissing := RecordPaths(base, "no-store")
	if _, statErr := os.Stat(jsonlMissing); !os.IsNotExist(statErr) {
		t.Fatalf("expected no run.jsonl created, stat err=%v", statErr)
	}
	if _, statErr := os.Stat(mdMissing); !os.IsNotExist(statErr) {
		t.Fatalf("expected no run.md created, stat err=%v", statErr)
	}

	// Existing run.jsonl appends dispatch event and updates run.md.
	jsonlPath, mdPath := RecordPaths(base, "with-store")
	if err := os.MkdirAll(filepath.Dir(jsonlPath), 0o755); err != nil {
		t.Fatal(err)
	}
	runLine, err := MarshalRecordEvent(RecordEvent{
		V:    RecordVersion,
		At:   "2026-12-01T10:00:00Z",
		Kind: KindRun,
		Run:  "with-store",
		ID:   "run-with-store",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonlPath, []byte(runLine), 0o644); err != nil {
		t.Fatal(err)
	}
	recorded, err = AppendRecordIfPresent(base, "with-store", ev)
	if err != nil || !recorded {
		t.Fatalf("existing store: recorded=%v err=%v, want (true, nil)", recorded, err)
	}
	events, err := ReadRecordLog(jsonlPath)
	if err != nil || len(events) != 2 || events[1].Kind != KindDispatch || events[1].Block != "block:1" {
		t.Fatalf("events = %+v, err=%v", events, err)
	}
	if _, statErr := os.Stat(mdPath); statErr != nil {
		t.Fatalf("expected run.md to be rendered: %v", statErr)
	}

	// Duplicate block id fails the append.
	if _, err := AppendRecordIfPresent(base, "with-store", ev); err == nil {
		t.Fatal("expected duplicate dispatch id to fail")
	}
}
