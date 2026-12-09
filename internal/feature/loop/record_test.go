package loop_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

func runRecordEnv(root string) func() *cli.Env {
	t := time.Date(2026, 12, 1, 22, 41, 3, 0, time.UTC)
	return func() *cli.Env {
		return &cli.Env{
			RootDir: root,
			Runner:  &sys.FakeRunner{},
			Now: func() time.Time {
				cur := t
				t = t.Add(time.Second)
				return cur
			},
			EnvVar: func(key string) string {
				if key == "REX_BLOCK" {
					return "lead-block"
				}
				return ""
			},
		}
	}
}

func assertValidJSONL(t *testing.T, jsonlPath string, wantLines int) {
	t.Helper()
	raw, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatalf("read %s: %v", jsonlPath, err)
	}
	trimmed := strings.TrimSuffix(string(raw), "\n")
	if trimmed == "" {
		t.Fatalf("%s is empty", jsonlPath)
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) != wantLines {
		t.Fatalf("%s has %d lines, want %d:\n%s", jsonlPath, len(lines), wantLines, string(raw))
	}
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("%s line %d invalid json: %v (%q)", jsonlPath, i+1, err, line)
		}
	}
	if _, err := exec.LookPath("jq"); err == nil {
		cmd := exec.Command("jq", "-c", ".", jsonlPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("jq -c . %s failed: %v\n%s", jsonlPath, err, string(out))
		}
	}
}

func TestRecordInitInTempDirWithoutPlatformToml(t *testing.T) {
	tmpDir := t.TempDir()
	// Verify init works from cwd in an empty temp dir (no platform.toml, no RootDir).
	origWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	newEnv := func() *cli.Env {
		return &cli.Env{
			Runner: &sys.FakeRunner{},
			Now:    func() time.Time { return time.Date(2026, 12, 1, 22, 41, 3, 0, time.UTC) },
			EnvVar: func(string) string { return "" },
		}
	}

	code, stdout, stderr := runLoopCmd(newEnv(), "record", "init", "--run", "demo")
	if code != cli.ExitOK || stderr != "" || !strings.Contains(stdout, "initialized") {
		t.Fatalf("first init: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	jsonlPath := filepath.Join(tmpDir, ".tmp", "demo", "run.jsonl")
	mdPath := filepath.Join(tmpDir, ".tmp", "demo", "run.md")
	assertValidJSONL(t, jsonlPath, 1)

	jsonlBefore, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(jsonlBefore), `"kind":"run"`) {
		t.Fatalf("first line missing kind:run: %s", string(jsonlBefore))
	}
	mdBefore, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mdBefore), "# Run record: demo") {
		t.Fatalf("rendered run.md missing title:\n%s", string(mdBefore))
	}

	// Second init must exit non-zero and leave both files untouched.
	code2, _, stderr2 := runLoopCmd(newEnv(), "record", "init", "--run", "demo")
	if code2 == 0 || !strings.Contains(stderr2, "record:exists") {
		t.Fatalf("second init: code=%d stderr=%q", code2, stderr2)
	}
	jsonlAfter, _ := os.ReadFile(jsonlPath)
	mdAfter, _ := os.ReadFile(mdPath)
	if string(jsonlAfter) != string(jsonlBefore) || string(mdAfter) != string(mdBefore) {
		t.Fatal("second init modified existing files")
	}
}

func TestRecordAllVerbsRenderAndTick(t *testing.T) {
	ws := makeFakeWorkstation(t)
	newEnv := runRecordEnv(ws)
	jsonlPath, mdPath := looppkg.RecordPaths(ws, "demo")

	// 1. init
	code, _, stderr := runLoopCmd(newEnv(), "record", "init", "--run", "demo",
		"--goal", "Ship run record", "--done-when", "make check", "--record", "https://github.com/azusachino/uta/issues/28")
	if code != 0 || stderr != "" {
		t.Fatalf("init: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 1)

	// 2. slice (create)
	code, _, stderr = runLoopCmd(newEnv(), "record", "slice", "--run", "demo",
		"--set", "1", "--title", "Implement log", "--done-when", "go test ./internal/loop/...", "--lane", "writer")
	if code != 0 || stderr != "" {
		t.Fatalf("slice create: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 2)

	// 3. lane (create)
	code, _, stderr = runLoopCmd(newEnv(), "record", "lane", "--run", "demo",
		"--name", "writer", "--worktree", ".worktrees/demo-writer", "--base", shaA,
		"--owns", "internal/loop/**,internal/feature/loop/**", "--deny", "Makefile")
	if code != 0 || stderr != "" {
		t.Fatalf("lane create: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 3)

	// 4. dispatch
	code, _, stderr = runLoopCmd(newEnv(), "record", "dispatch", "--run", "demo",
		"--lane", "writer", "--role", "writer", "--model", "agy/gemini-4-hydrogen-high", "--block", "block-1", "--cwd", ws)
	if code != 0 || stderr != "" {
		t.Fatalf("dispatch: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 4)

	// tick while block-1 is working
	code, tickOut, stderr := runLoopCmd(newEnv(), "tick", "--run", "demo", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("tick mid-run: code=%d stderr=%q", code, stderr)
	}
	var stMid looppkg.TickState
	if err := json.Unmarshal([]byte(tickOut), &stMid); err != nil {
		t.Fatalf("tick json invalid: %v (%q)", err, tickOut)
	}
	if len(stMid.WorkingBlocks) != 1 || stMid.WorkingBlocks[0].Block != "block-1" {
		t.Fatalf("expected block-1 working, got %+v", stMid.WorkingBlocks)
	}

	// 5. round (and duplicate round check)
	code, _, stderr = runLoopCmd(newEnv(), "record", "round", "--run", "demo",
		"--slice", "1", "--round", "1", "--role", "writer", "--model", "agy/gemini-4-hydrogen-high",
		"--verdict", "done", "--commit", shaA, "--check", "make check => 0; go test ./... => 0", "--cost", "1337")
	if code != 0 || stderr != "" {
		t.Fatalf("round 1: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 5)

	beforeDup, _ := os.ReadFile(jsonlPath)
	codeDup, _, stderrDup := runLoopCmd(newEnv(), "record", "round", "--run", "demo",
		"--slice", "1", "--round", "1", "--role", "writer", "--model", "agy/gemini-4-hydrogen-high",
		"--verdict", "done", "--commit", shaA, "--check", "make check => 0", "--cost", "1337")
	if codeDup == 0 || !strings.Contains(stderrDup, "record:duplicate") {
		t.Fatalf("duplicate round: code=%d stderr=%q", codeDup, stderrDup)
	}
	afterDup, _ := os.ReadFile(jsonlPath)
	if string(afterDup) != string(beforeDup) {
		t.Fatal("duplicate round modified run.jsonl")
	}

	// slice status update
	code, _, stderr = runLoopCmd(newEnv(), "record", "slice", "--run", "demo",
		"--set", "1", "--status", "done", "--commit", shaA)
	if code != 0 || stderr != "" {
		t.Fatalf("slice done: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 6)

	// 6. note
	code, _, stderr = runLoopCmd(newEnv(), "record", "note", "--run", "demo",
		"--by", "lead", "--text", "slice 1 landed")
	if code != 0 || stderr != "" {
		t.Fatalf("note: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 7)

	// 7. bound
	code, _, stderr = runLoopCmd(newEnv(), "record", "bound", "--run", "demo",
		"--slice", "1", "--gate", "make check", "--fail", "1", "--max", "3")
	if code != 0 || stderr != "" {
		t.Fatalf("bound: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 8)

	// 8. stop
	code, _, stderr = runLoopCmd(newEnv(), "record", "stop", "--run", "demo",
		"--bound", "slice 1 gate failures 3/3", "--proved", "same assumption failed")
	if code != 0 || stderr != "" {
		t.Fatalf("stop: code=%d stderr=%q", code, stderr)
	}
	assertValidJSONL(t, jsonlPath, 9)

	// 9. render twice is byte-identical, and deleting run.md reproduces identical bytes
	code, _, stderr = runLoopCmd(newEnv(), "record", "render", "--run", "demo")
	if code != 0 || stderr != "" {
		t.Fatalf("render 1: code=%d stderr=%q", code, stderr)
	}
	rendered1, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runLoopCmd(newEnv(), "record", "render", "--run", "demo")
	if code != 0 || stderr != "" {
		t.Fatalf("render 2: code=%d stderr=%q", code, stderr)
	}
	rendered2, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(rendered1) != string(rendered2) {
		t.Fatal("render twice produced different bytes")
	}

	if err := os.Remove(mdPath); err != nil {
		t.Fatal(err)
	}

	// 10. tick and tick --json work from run.jsonl alone (with run.md deleted!)
	code, tickHuman, stderr := runLoopCmd(newEnv(), "tick", "--run", "demo")
	if code != 0 || stderr != "" {
		t.Fatalf("tick human: code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(tickHuman, "slices: 1 done") || !strings.Contains(tickHuman, "slice 1 make check 1/3 (2 left)") {
		t.Fatalf("unexpected tick human output:\n%s", tickHuman)
	}

	code, tickJSON, stderr := runLoopCmd(newEnv(), "tick", "--run", "demo", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("tick json: code=%d stderr=%q", code, stderr)
	}
	var stEnd looppkg.TickState
	if err := json.Unmarshal([]byte(tickJSON), &stEnd); err != nil {
		t.Fatalf("tick json unmarshal: %v", err)
	}
	if stEnd.SliceCounts["done"] != 1 || len(stEnd.WorkingBlocks) != 0 || len(stEnd.Stops) != 1 || stEnd.Rounds != 1 {
		t.Fatalf("unexpected tick state: %+v", stEnd)
	}

	// Deleting run.md and re-rendering reproduces identical bytes.
	code, _, stderr = runLoopCmd(newEnv(), "record", "render", "--run", "demo")
	if code != 0 || stderr != "" {
		t.Fatalf("render after delete: code=%d stderr=%q", code, stderr)
	}
	rendered3, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(rendered3) != string(rendered1) {
		t.Fatal("render after delete differed from original")
	}
}

func TestRecordValidationAndHandwrittenRefusal(t *testing.T) {
	ws := makeFakeWorkstation(t)
	newEnv := runRecordEnv(ws)

	if code, _, stderr := runLoopCmd(newEnv(), "record", "init", "--run", "demo"); code != 0 {
		t.Fatalf("init failed: %d %q", code, stderr)
	}
	jsonlPath, _ := looppkg.RecordPaths(ws, "demo")
	before, _ := os.ReadFile(jsonlPath)

	// Missing required fields must exit 2 and append nothing.
	badInvocations := [][]string{
		{"record", "round", "--run", "demo", "--slice", "1", "--round", "1"},
		{"record", "slice", "--run", "demo", "--set", "1"},
		{"record", "lane", "--run", "demo", "--name", "w"},
		{"record", "dispatch", "--run", "demo", "--lane", "w"},
		{"record", "note", "--run", "demo"},
		{"record", "bound", "--run", "demo", "--slice", "1", "--gate", "make check"},
		{"record", "stop", "--run", "demo", "--bound", "3/3"},
		{"record", "round", "--run", "demo", "--slice", "1", "--round", "1", "--role", "writer", "--model", "m", "--verdict", "done", "--check", "badcheck"},
	}
	for _, args := range badInvocations {
		code, _, _ := runLoopCmd(newEnv(), args...)
		if code != cli.ExitUsage {
			t.Errorf("%v: got exit %d, want %d", args, code, cli.ExitUsage)
		}
		after, _ := os.ReadFile(jsonlPath)
		if string(after) != string(before) {
			t.Fatalf("%v appended to run.jsonl on failure", args)
		}
	}

	// Unknown kind in run.jsonl exits 2 and appends nothing.
	badLog := filepath.Join(ws, ".tmp", "badkind", "run.jsonl")
	if err := os.MkdirAll(filepath.Dir(badLog), 0o755); err != nil {
		t.Fatal(err)
	}
	badContent := `{"v":1,"at":"2026-12-01T10:00:00Z","kind":"run","run":"badkind"}` + "\n" +
		`{"v":1,"at":"2026-12-01T10:01:00Z","kind":"unknown_kind"}` + "\n"
	if err := os.WriteFile(badLog, []byte(badContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runLoopCmd(newEnv(), "record", "note", "--run", "badkind", "--text", "hi"); code != cli.ExitUsage {
		t.Fatalf("unknown kind: code=%d stderr=%q, want 2", code, stderr)
	}
	afterBad, _ := os.ReadFile(badLog)
	if string(afterBad) != badContent {
		t.Fatal("unknown kind log was modified")
	}
	if code, _, _ := runLoopCmd(newEnv(), "tick", "--run", "badkind"); code != cli.ExitUsage {
		t.Fatalf("tick on unknown kind: code=%d, want 2", code)
	}

	// Hand-written run.md with no run.jsonl exits non-zero naming that file.
	legacyMD := filepath.Join(ws, ".tmp", "legacy", "run.md")
	if err := os.MkdirAll(filepath.Dir(legacyMD), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyMD, []byte("# Run record: legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runLoopCmd(newEnv(), "tick", "--run", "legacy")
	if code == 0 || !strings.Contains(stderr, legacyMD) {
		t.Fatalf("hand-written run.md: code=%d stderr=%q, want non-zero naming %s", code, stderr, legacyMD)
	}
	codeR, _, stderrR := runLoopCmd(newEnv(), "record", "render", "--run", "legacy")
	if codeR == 0 || !strings.Contains(stderrR, legacyMD) {
		t.Fatalf("render on hand-written run.md: code=%d stderr=%q", codeR, stderrR)
	}
}
