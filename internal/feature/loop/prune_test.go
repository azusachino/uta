package loop_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

// pruneFakeRex answers the rex calls `loop prune` makes from one case's fixtures.
func pruneFakeRex(tc pruneCase) *sys.FakeRunner {
	return &sys.FakeRunner{
		Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if cmd.Name != "rex" || len(cmd.Args) == 0 {
				return sys.Result{ExitCode: 1}, nil
			}
			switch cmd.Args[0] {
			case "block":
				switch {
				case len(cmd.Args) >= 2 && cmd.Args[1] == "ls":
					return sys.Result{Stdout: tc.board}, nil
				case len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "process":
					if out, ok := tc.procs[cmd.Args[3]]; ok {
						return sys.Result{Stdout: out}, nil
					}
					return sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/claude","cwd":"/ws"}}`}, nil
				case len(cmd.Args) >= 5 && cmd.Args[1] == "call" && cmd.Args[4] == "program_status":
					if out, ok := tc.statuses[cmd.Args[3]]; ok {
						return sys.Result{Stdout: out}, nil
					}
					return sys.Result{Stdout: `{"records":[]}`}, nil
				case len(cmd.Args) >= 3 && cmd.Args[1] == "close":
					if tc.failCloseAt != "" && cmd.Args[2] == tc.failCloseAt {
						return sys.Result{ExitCode: 1, Stderr: "block not found"}, nil
					}
					return sys.Result{}, nil
				}
			}
			return sys.Result{}, nil
		},
	}
}

func closedIDs(calls []sys.Cmd) []string {
	var ids []string
	for _, c := range calls {
		if c.Name == "rex" && len(c.Args) >= 3 && c.Args[0] == "block" && c.Args[1] == "close" {
			ids = append(ids, c.Args[2])
		}
	}
	return ids
}

func countRexCalls(calls []sys.Cmd) int {
	n := 0
	for _, c := range calls {
		if c.Name == "rex" {
			n++
		}
	}
	return n
}

type pruneCase struct {
	name     string
	rexBlock string
	records  []looppkg.BlockRecord
	noRecord bool
	board    string
	procs    map[string]string
	statuses map[string]string
	args     []string
	wantCode int
	wantOut  []string
	wantGone []string
	closed   []string
	// failCloseAt makes one block's close fail, so the report can be checked
	// against what was actually closed.
	failCloseAt string
	noRex       bool
}

func TestPruneCommand(t *testing.T) {
	doneStatus := `{"records":[{"state":"done","app":"pi"}]}`
	idleStatus := `{"records":[{"state":"idle"}]}`
	workingStatus := `{"records":[{"state":"working"}]}`
	exited := `{"last_exit":{"exit_code":0},"foreground":{"invoked_path":"/bin/sh","cwd":"/ws"}}`

	cases := []pruneCase{
		{
			name:     "a dry run lists finished blocks and closes nothing",
			rexBlock: "lead",
			records: []looppkg.BlockRecord{
				{ID: "b1", Label: "uta-go-w1", Role: "writer"},
				{ID: "b2", Label: "uta-go-check", Role: "bg"},
			},
			board:    `{"blocks":[{"block_id":"b1","label":"uta-go-w1"},{"block_id":"b2","label":"uta-go-check"}]}`,
			statuses: map[string]string{"b1": doneStatus},
			procs:    map[string]string{"b2": exited},
			args:     []string{"prune", "--run", "uta-go"},
			wantCode: cli.ExitOK,
			wantOut:  []string{"b1 uta-go-w1 pi:done", "b2 uta-go-check exit 0", "would close 2 (pass --apply to close)"},
			closed:   nil,
		},
		{
			name:     "--apply closes finished and idle blocks and skips the lead, a working block and a foreign run's",
			rexBlock: "lead",
			records: []looppkg.BlockRecord{
				{ID: "lead", Label: "lead", Role: "lead"},
				{ID: "b1", Label: "uta-go-w1", Role: "writer"},
				{ID: "b2", Label: "uta-go-check", Role: "bg"},
				{ID: "b3", Label: "uta-go-v1", Role: "verifier"},
				{ID: "b4", Label: "uta-go-e", Role: "writer"},
			},
			board: `{"blocks":[` +
				`{"block_id":"lead","label":"lead"},` +
				`{"block_id":"b1","label":"uta-go-w1"},` +
				`{"block_id":"b2","label":"uta-go-check"},` +
				`{"block_id":"b3","label":"uta-go-v1"},` +
				`{"block_id":"b4","label":"uta-go-e"},` +
				`{"block_id":"f1","label":"other-run-w1"}]}`,
			statuses: map[string]string{"lead": workingStatus, "b1": doneStatus, "b3": workingStatus, "b4": idleStatus, "f1": doneStatus},
			procs:    map[string]string{"b2": exited},
			args:     []string{"prune", "--run", "uta-go", "--apply"},
			wantCode: cli.ExitOK,
			wantOut:  []string{"b1 uta-go-w1 pi:done", "b2 uta-go-check exit 0", "b4 uta-go-e idle", "closed 3"},
			wantGone: []string{"b3 ", "f1 ", "lead "},
			closed:   []string{"b1", "b2", "b4"},
		},
		{
			name:     "the lead's own block is never listed or closed, even when its role and status would allow it",
			rexBlock: "block:self",
			records: []looppkg.BlockRecord{
				{ID: "block:self", Label: "uta-go-self", Role: "writer"},
				{ID: "b1", Label: "uta-go-w1", Role: "writer"},
			},
			board:    `{"blocks":[{"block_id":"block:self","label":"uta-go-self"},{"block_id":"b1","label":"uta-go-w1"}]}`,
			statuses: map[string]string{"block:self": doneStatus, "b1": doneStatus},
			args:     []string{"prune", "--run", "uta-go", "--apply"},
			wantCode: cli.ExitOK,
			wantOut:  []string{"b1 uta-go-w1 pi:done", "closed 1"},
			wantGone: []string{"block:self"},
			closed:   []string{"b1"},
		},
		{
			name:     "a block recorded with role lead is skipped even when it is not REX_BLOCK and looks settled",
			rexBlock: "block:self",
			records: []looppkg.BlockRecord{
				{ID: "block:lead", Label: "uta-go-lead", Role: "lead"},
				{ID: "b1", Label: "uta-go-w1", Role: "writer"},
			},
			board:    `{"blocks":[{"block_id":"block:lead","label":"uta-go-lead"},{"block_id":"b1","label":"uta-go-w1"}]}`,
			statuses: map[string]string{"block:lead": doneStatus, "b1": doneStatus},
			args:     []string{"prune", "--run", "uta-go", "--apply"},
			wantCode: cli.ExitOK,
			wantOut:  []string{"b1 uta-go-w1 pi:done", "closed 1"},
			wantGone: []string{"block:lead"},
			closed:   []string{"b1"},
		},
		{
			name:     "a recorded block whose creator is not the run's terminal is neither listed nor closed",
			rexBlock: "block:self",
			records: []looppkg.BlockRecord{
				{ID: "b1", Label: "uta-go-w1", Role: "writer"},
				{ID: "b9", Label: "uta-go-x", Role: "writer"},
			},
			board: `{"blocks":[` +
				`{"block_id":"b1","label":"uta-go-w1","creator_name":"com.superlogical.terminal"},` +
				`{"block_id":"b9","label":"uta-go-x","creator_name":"com.example.editor"}]}`,
			statuses: map[string]string{"b1": doneStatus, "b9": doneStatus},
			args:     []string{"prune", "--run", "uta-go", "--apply"},
			wantCode: cli.ExitOK,
			wantOut:  []string{"b1 uta-go-w1 pi:done", "closed 1"},
			wantGone: []string{"b9 "},
			closed:   []string{"b1"},
		},
		{
			name:     "a close that fails stops the run and reports only the blocks it closed",
			rexBlock: "lead",
			records: []looppkg.BlockRecord{
				{ID: "b1", Label: "uta-go-w1", Role: "writer"},
				{ID: "b2", Label: "uta-go-w2", Role: "writer"},
				{ID: "b3", Label: "uta-go-w3", Role: "writer"},
			},
			board: `{"blocks":[` +
				`{"block_id":"b1","label":"uta-go-w1"},` +
				`{"block_id":"b2","label":"uta-go-w2"},` +
				`{"block_id":"b3","label":"uta-go-w3"}]}`,
			statuses:    map[string]string{"b1": doneStatus, "b2": doneStatus, "b3": doneStatus},
			args:        []string{"prune", "--run", "uta-go", "--apply"},
			failCloseAt: "b2",
			wantCode:    cli.ExitUsage,
			wantOut:     []string{"b1 uta-go-w1 pi:done", "closed 1"},
			// b2 and b3 were never closed, so the report must not claim them.
			wantGone: []string{"b2 uta-go-w2", "b3 uta-go-w3", "closed 3"},
			// The failed call is attempted, and counted, but nothing after it is tried.
			closed: []string{"b1", "b2"},
		},
		{
			name:     "a run with no records has nothing to close",
			rexBlock: "lead",
			noRecord: true,
			args:     []string{"prune", "--run", "uta-go", "--apply"},
			wantCode: cli.ExitOK,
			wantOut:  []string{"nothing to close"},
			closed:   nil,
			noRex:    true,
		},
		{
			name:     "a missing --run is a usage error",
			rexBlock: "lead",
			args:     []string{"prune"},
			wantCode: cli.ExitUsage,
			noRex:    true,
		},
		{
			name:     "outside a rex block prune refuses before touching anything",
			rexBlock: "",
			records:  []looppkg.BlockRecord{{ID: "b1", Label: "uta-go-w1", Role: "writer"}},
			board:    `{"blocks":[{"block_id":"b1","label":"uta-go-w1"}]}`,
			statuses: map[string]string{"b1": doneStatus},
			args:     []string{"prune", "--run", "uta-go", "--apply"},
			wantCode: cli.ExitUsage,
			closed:   nil,
			noRex:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REX_BLOCK", tc.rexBlock)
			ws := makeFakeWorkstation(t)
			if !tc.noRecord {
				for _, rec := range tc.records {
					if err := looppkg.RecordBlock(ws, "uta-go", rec); err != nil {
						t.Fatal(err)
					}
				}
			}
			fake := pruneFakeRex(tc)

			code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, tc.args...)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout, stderr)
			}
			for _, want := range tc.wantOut {
				if !strings.Contains(stdout, want) {
					t.Fatalf("stdout missing %q:\n%s", want, stdout)
				}
			}
			for _, gone := range tc.wantGone {
				if strings.Contains(stdout, gone) {
					t.Fatalf("stdout should not contain %q:\n%s", gone, stdout)
				}
			}
			if tc.noRecord && !strings.Contains(stderr, "prune:no-run-record") {
				t.Fatalf("stderr missing prune:no-run-record: %q", stderr)
			}
			if got := closedIDs(fake.Calls()); strings.Join(got, ",") != strings.Join(tc.closed, ",") {
				t.Fatalf("closed = %v, want %v", got, tc.closed)
			}
			if tc.noRex && countRexCalls(fake.Calls()) != 0 {
				t.Fatalf("expected no rex call, got %v", fake.Calls())
			}
		})
	}
}

// makeVendorLaneWorkstation builds a workstation with a vendor/uta clone whose main has one commit.
func makeVendorLaneWorkstation(t *testing.T) (ws, vendorUta string) {
	t.Helper()
	ws = t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "platform.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	origin := t.TempDir()
	runGit(t, origin, "init", "--bare", "-q", "-b", "main")
	seed := t.TempDir()
	runGit(t, seed, "init", "-q", "-b", "main")
	runGit(t, seed, "config", "user.email", "test@example.com")
	runGit(t, seed, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, seed, "add", "README.md")
	runGit(t, seed, "commit", "-q", "-m", "chore: seed")
	runGit(t, seed, "remote", "add", "origin", origin)
	runGit(t, seed, "push", "-q", "origin", "main")

	vendorUta = filepath.Join(ws, "vendor", "uta")
	runGit(t, ws, "clone", "-q", origin, vendorUta)
	runGit(t, vendorUta, "config", "user.email", "test@example.com")
	runGit(t, vendorUta, "config", "user.name", "Test")
	return ws, vendorUta
}

func TestLaneRemoveCommand(t *testing.T) {
	t.Run("removes a merged lane worktree by its recorded path", func(t *testing.T) {
		ws, vendorUta := makeVendorLaneWorkstation(t)
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "t9", "s1", "--repo", "vendor/uta"); code != 0 || stderr != "" {
			t.Fatalf("lane create: code=%d stderr=%q", code, stderr)
		}
		wt := filepath.Join(ws, ".worktrees", "t9-s1")

		code, stdout, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "t9", "s1")
		if code != cli.ExitOK || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if !strings.Contains(stdout, "removed: "+wt) || !strings.Contains(stdout, "merged into main") || !strings.Contains(stdout, "task/t9-s1 kept") {
			t.Fatalf("unexpected stdout: %q", stdout)
		}
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still present: %v", err)
		}
		if kept := runGit(t, vendorUta, "branch", "--list", "task/t9-s1"); !strings.Contains(kept, "task/t9-s1") {
			t.Fatalf("branch should be kept, got %q", kept)
		}
	})

	t.Run("refuses an unmerged lane and --force removes it", func(t *testing.T) {
		ws, _ := makeVendorLaneWorkstation(t)
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "t9", "s2", "--repo", "vendor/uta"); code != 0 || stderr != "" {
			t.Fatalf("lane create: code=%d stderr=%q", code, stderr)
		}
		wt := filepath.Join(ws, ".worktrees", "t9-s2")
		if err := os.WriteFile(filepath.Join(wt, "lane.txt"), []byte("lane\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", "lane.txt")
		runGit(t, wt, "commit", "-q", "-m", "feat: lane work")

		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "t9", "s2")
		if code != cli.ExitFail || !strings.Contains(stderr, "lane:unmerged") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Fatalf("a refusal must leave the worktree in place: %v", err)
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "t9", "s2", "--force")
		if code != cli.ExitOK || stderr != "" {
			t.Fatalf("force: code=%d stderr=%q", code, stderr)
		}
		if !strings.Contains(stdout, "forced") || !strings.Contains(stdout, "not merged into main") {
			t.Fatalf("force must say what it did: %q", stdout)
		}
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still present after --force: %v", err)
		}
	})

	t.Run("refuses a path the run did not record", func(t *testing.T) {
		ws, _ := makeVendorLaneWorkstation(t)
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "t9", "s1", "--repo", "vendor/uta"); code != 0 || stderr != "" {
			t.Fatalf("lane create: code=%d stderr=%q", code, stderr)
		}
		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "t9", "s3")
		if code != cli.ExitFail || !strings.Contains(stderr, "lane:not-recorded") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("a missing lane argument is a usage error", func(t *testing.T) {
		ws, _ := makeVendorLaneWorkstation(t)
		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "t9")
		if code != cli.ExitUsage || !strings.Contains(stderr, "lane --remove needs a task and a lane") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("root lane is recorded then removed, and refuses unmerged branch without --force", func(t *testing.T) {
		ws, _ := makeRootWithOrigin(t, 0)
		t.Chdir(ws)

		if code, _, stderr := runLoopCmd(&cli.Env{}, "lane", "r1", "root1"); code != 0 || stderr != "" {
			t.Fatalf("root lane create: code=%d stderr=%q", code, stderr)
		}
		wt := filepath.Join(ws, ".worktrees", "r1-root1")
		if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("work\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", "work.txt")
		runGit(t, wt, "commit", "-q", "-m", "feat: root work")

		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "r1", "root1")
		if code != cli.ExitFail || !strings.Contains(stderr, "lane:unmerged") {
			t.Fatalf("unmerged root lane: code=%d stderr=%q", code, stderr)
		}

		// Merge into main, then remove without --force.
		runGit(t, ws, "merge", "--ff-only", "task/r1-root1")
		code, stdout, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "r1", "root1")
		if code != cli.ExitOK || stderr != "" || !strings.Contains(stdout, "removed: "+wt) || !strings.Contains(stdout, "merged into main") {
			t.Fatalf("merged root lane remove: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still present: %v", err)
		}
	})

	t.Run("legacy single-path lane record is still removable", func(t *testing.T) {
		ws, _ := makeRootWithOrigin(t, 0)
		wt := filepath.Join(ws, ".worktrees", "leg-s1")
		runGit(t, ws, "worktree", "add", wt, "-b", "task/leg-s1", "main")
		lanesFile := filepath.Join(ws, ".tmp", "leg", "lanes")
		if err := os.MkdirAll(filepath.Dir(lanesFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lanesFile, []byte(wt+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "leg", "s1")
		if code != cli.ExitOK || stderr != "" || !strings.Contains(stdout, "removed: "+wt) {
			t.Fatalf("legacy remove: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still present: %v", err)
		}
	})

	t.Run("legacy bare-path record for a vendor lane still removes when merged into vendor main", func(t *testing.T) {
		ws, vendorUta := makeVendorLaneWorkstation(t)
		// Give the workstation root its own .git + main so a broken Repo=="."
		// override to wsRoot would check wsRoot's main instead of vendorUta's.
		runGit(t, ws, "init", "-q", "-b", "main")
		runGit(t, ws, "config", "user.email", "test@example.com")
		runGit(t, ws, "config", "user.name", "Test")
		runGit(t, ws, "add", "platform.toml")
		runGit(t, ws, "commit", "-q", "-m", "chore: ws init")

		wt := filepath.Join(ws, ".worktrees", "leg-v1")
		runGit(t, vendorUta, "worktree", "add", wt, "-b", "task/leg-v1", "main")
		if err := os.WriteFile(filepath.Join(wt, "v.txt"), []byte("vendor\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", "v.txt")
		runGit(t, wt, "commit", "-q", "-m", "feat: vendor work")
		runGit(t, vendorUta, "merge", "--ff-only", "task/leg-v1")

		lanesFile := filepath.Join(ws, ".tmp", "leg", "lanes")
		if err := os.MkdirAll(filepath.Dir(lanesFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lanesFile, []byte(wt+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "leg", "v1")
		if code != cli.ExitOK || stderr != "" || !strings.Contains(stdout, "removed: "+wt) || !strings.Contains(stdout, "merged into main") {
			t.Fatalf("legacy vendor remove: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still present: %v", err)
		}
	})

	t.Run("removal with run.jsonl appends removed lane event and tick shows it", func(t *testing.T) {
		ws, _ := makeVendorLaneWorkstation(t)
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "record", "init", "--run", "t9", "--goal", "test lane remove"); code != 0 || stderr != "" {
			t.Fatalf("record init: code=%d stderr=%q", code, stderr)
		}
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "record", "lane", "--run", "t9", "--name", "s1", "--worktree", ".worktrees/t9-s1", "--base", "0123456789abcdef0123456789abcdef01234567", "--status", "working"); code != 0 || stderr != "" {
			t.Fatalf("record lane: code=%d stderr=%q", code, stderr)
		}
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "t9", "s1", "--repo", "vendor/uta"); code != 0 || stderr != "" {
			t.Fatalf("lane create: code=%d stderr=%q", code, stderr)
		}

		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "t9", "s1")
		if code != cli.ExitOK || stderr != "" {
			t.Fatalf("lane remove: code=%d stderr=%q", code, stderr)
		}

		jsonlPath, mdPath := looppkg.RecordPaths(ws, "t9")
		events, err := looppkg.ReadRecordLog(jsonlPath)
		if err != nil {
			t.Fatalf("read record log: %v", err)
		}
		last := events[len(events)-1]
		if last.Kind != looppkg.KindLane || last.Lane != "s1" || last.Status != "removed" {
			t.Fatalf("last event = %+v, want kind=lane lane=s1 status=removed", last)
		}
		mdBytes, err := os.ReadFile(mdPath)
		if err != nil {
			t.Fatalf("read run.md: %v", err)
		}
		if !strings.Contains(string(mdBytes), "removed") {
			t.Fatalf("run.md should be re-rendered with removed status:\n%s", string(mdBytes))
		}

		code, tickOut, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "tick", "--run", "t9")
		if code != cli.ExitOK || stderr != "" {
			t.Fatalf("tick: code=%d stderr=%q", code, stderr)
		}
		if !strings.Contains(tickOut, "s1 (removed)") {
			t.Fatalf("tick output missing %q:\n%s", "s1 (removed)", tickOut)
		}
	})

	t.Run("removal without run.jsonl creates no run.jsonl", func(t *testing.T) {
		ws, _ := makeVendorLaneWorkstation(t)
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "t9", "s1", "--repo", "vendor/uta"); code != 0 || stderr != "" {
			t.Fatalf("lane create: code=%d stderr=%q", code, stderr)
		}

		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "t9", "s1")
		if code != cli.ExitOK || stderr != "" {
			t.Fatalf("lane remove: code=%d stderr=%q", code, stderr)
		}

		jsonlPath, _ := looppkg.RecordPaths(ws, "t9")
		if _, err := os.Stat(jsonlPath); !os.IsNotExist(err) {
			t.Fatalf("run.jsonl should not be created when absent, stat err=%v", err)
		}
	})

	t.Run("refused removal appends nothing to run.jsonl", func(t *testing.T) {
		ws, _ := makeVendorLaneWorkstation(t)
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "record", "init", "--run", "t9", "--goal", "test refused remove"); code != 0 || stderr != "" {
			t.Fatalf("record init: code=%d stderr=%q", code, stderr)
		}
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "record", "lane", "--run", "t9", "--name", "s2", "--worktree", ".worktrees/t9-s2", "--base", "0123456789abcdef0123456789abcdef01234567", "--status", "working"); code != 0 || stderr != "" {
			t.Fatalf("record lane: code=%d stderr=%q", code, stderr)
		}
		if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "t9", "s2", "--repo", "vendor/uta"); code != 0 || stderr != "" {
			t.Fatalf("lane create: code=%d stderr=%q", code, stderr)
		}
		wt := filepath.Join(ws, ".worktrees", "t9-s2")
		if err := os.WriteFile(filepath.Join(wt, "lane.txt"), []byte("lane\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", "lane.txt")
		runGit(t, wt, "commit", "-q", "-m", "feat: lane work")

		jsonlPath, _ := looppkg.RecordPaths(ws, "t9")
		before, err := looppkg.ReadRecordLog(jsonlPath)
		if err != nil {
			t.Fatalf("read record log before: %v", err)
		}

		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "--remove", "t9", "s2")
		if code != cli.ExitFail || !strings.Contains(stderr, "lane:unmerged") {
			t.Fatalf("expected unmerged refusal, got code=%d stderr=%q", code, stderr)
		}

		after, err := looppkg.ReadRecordLog(jsonlPath)
		if err != nil {
			t.Fatalf("read record log after: %v", err)
		}
		if len(after) != len(before) {
			t.Fatalf("refused removal appended %d event(s), want 0", len(after)-len(before))
		}
	})
}

// recordDispatch appends a run-log dispatch event, which is what dates a block for prune.
func recordDispatch(t *testing.T, ws, run, block, lane, role string, at time.Time) {
	t.Helper()
	if _, err := looppkg.AppendRecordIfPresent(ws, run, looppkg.RecordEvent{
		V:     looppkg.RecordVersion,
		At:    at.UTC().Format("2006-01-02T15:04:05.000Z"),
		Kind:  looppkg.KindDispatch,
		Lane:  lane,
		Role:  role,
		Model: "-",
		Block: block,
		Cwd:   ws,
	}); err != nil {
		t.Fatal(err)
	}
}

// pruneOneFakeRex answers rex for one recorded block b1 with the given program status.
func pruneOneFakeRex(status string) *sys.FakeRunner {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("rex", "block", "ls", "--json"),
		Result: sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"uta-go-w1"}]}`},
	})
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("rex", "block", "call", "-b", "b1", "process"),
		Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/pi","cwd":"/ws"}}`},
	})
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("rex", "block", "call", "-b", "b1", "program_status"),
		Result: sys.Result{Stdout: status},
	})
	fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "close", "b1")})
	return fake
}

// dispatchFreshnessCase builds a run that dispatched b1 at dispatchedAt, and asks prune to apply
// at now.
type dispatchFreshnessCase struct {
	name         string
	dispatchedAt time.Time
	status       string
	wantSkipped  bool
}

// A run that dispatches a block and prunes seconds later must not close it: a fresh block reports
// nothing until its agent's first status, so it looks settled while it is only starting (measured
// 2026-12-14: the lead pruned seconds after a dispatch and the idle pi block was closed).
func TestPruneHoldsAFreshDispatch(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	idleStatus := `{"records":[{"state":"idle"}]}`
	finishedStatus := `{"records":[{"state":"finished"}]}`

	cases := []dispatchFreshnessCase{
		{
			name:         "a block dispatched 30s ago is listed as skipped and left open",
			dispatchedAt: now.Add(-30 * time.Second),
			status:       idleStatus,
			wantSkipped:  true,
		},
		{
			name:         "a block dispatched an hour ago is closed as usual",
			dispatchedAt: now.Add(-time.Hour),
			status:       idleStatus,
		},
		{
			name:         "a fresh block whose program finished is closed, because it is not starting",
			dispatchedAt: now.Add(-30 * time.Second),
			status:       finishedStatus,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REX_BLOCK", "lead")
			ws := makeFakeWorkstation(t)
			if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "record", "init", "--run", "uta-go", "--goal", "prune a fresh dispatch"); code != 0 || stderr != "" {
				t.Fatalf("record init: code=%d stderr=%q", code, stderr)
			}
			recordDispatch(t, ws, "uta-go", "b1", "w1", "writer-pi", tc.dispatchedAt)
			if err := looppkg.RecordBlock(ws, "uta-go", looppkg.BlockRecord{
				ID: "b1", Label: "uta-go-w1", Role: "writer-pi", Model: "-",
				At: tc.dispatchedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
			}); err != nil {
				t.Fatal(err)
			}
			fake := pruneOneFakeRex(tc.status)

			code, stdout, stderr := runLoopCmd(&cli.Env{
				Runner:  fake,
				RootDir: ws,
				Now:     func() time.Time { return now },
			}, "prune", "--run", "uta-go", "--apply")
			if code != cli.ExitOK || stderr != "" {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}

			closed := slices.Contains(closedIDs(fake.Calls()), "b1")
			if tc.wantSkipped {
				if closed {
					t.Fatal("a block dispatched 30s ago was closed")
				}
				if !strings.Contains(stdout, "b1 uta-go-w1 skipped (dispatched 30s ago)") {
					t.Fatalf("stdout lacks the skip line:\n%s", stdout)
				}
				if !strings.Contains(stdout, "nothing to close") {
					t.Fatalf("a skipped row must not be counted as closed:\n%s", stdout)
				}
				return
			}
			if !closed {
				t.Fatalf("the block should have been closed; stdout=%q", stdout)
			}
		})
	}
}

// A block prune closes must be in the run log, as kill --run records it, so tick and the log
// agree instead of tick still listing a block the lead's prune emptied from the board.
func TestPruneRecordsClosesInTheRunLog(t *testing.T) {
	t.Setenv("REX_BLOCK", "lead")
	ws := makeFakeWorkstation(t)
	if code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "record", "init", "--run", "uta-go", "--goal", "prune records its closes"); code != 0 || stderr != "" {
		t.Fatalf("record init: code=%d stderr=%q", code, stderr)
	}
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	recordDispatch(t, ws, "uta-go", "b1", "w1", "writer-pi", at)
	recordDispatch(t, ws, "uta-go", "b2", "w2", "writer-pi", at)
	for _, rec := range []looppkg.BlockRecord{
		{ID: "b1", Label: "uta-go-w1", Role: "writer-pi", Model: "-", At: "2026-12-14T09:00:00.000Z"},
		{ID: "b2", Label: "uta-go-w2", Role: "writer-pi", Model: "-", At: "2026-12-14T09:00:00.000Z"},
	} {
		if err := looppkg.RecordBlock(ws, "uta-go", rec); err != nil {
			t.Fatal(err)
		}
	}

	doneStatus := `{"records":[{"state":"done","app":"pi"}]}`
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("rex", "block", "ls", "--json"),
		Result: sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"uta-go-w1"},{"block_id":"b2","label":"uta-go-w2"}]}`},
	})
	for _, id := range []string{"b1", "b2"} {
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "call", "-b", id, "process"),
			Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/pi","cwd":"/ws"}}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "call", "-b", id, "program_status"),
			Result: sys.Result{Stdout: doneStatus},
		})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "close", id)})
	}

	code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake, RootDir: ws}, "prune", "--run", "uta-go", "--apply")
	if code != cli.ExitOK || stderr != "" {
		t.Fatalf("prune: code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "closed 2") {
		t.Fatalf("stdout = %q, want closed 2", stdout)
	}

	jsonlPath, _ := looppkg.RecordPaths(ws, "uta-go")
	events, err := looppkg.ReadRecordLog(jsonlPath)
	if err != nil {
		t.Fatalf("read run log: %v", err)
	}
	var closedBlocksInLog []string
	for _, ev := range events {
		if ev.Kind == looppkg.KindClose {
			closedBlocksInLog = append(closedBlocksInLog, ev.Block)
		}
	}
	if !slices.Equal(closedBlocksInLog, []string{"b1", "b2"}) {
		t.Fatalf("close events = %v, want b1 and b2", closedBlocksInLog)
	}

	tickCode, tickOut, tickErr := runLoopCmd(&cli.Env{RootDir: ws}, "tick", "--run", "uta-go")
	if tickCode != cli.ExitOK || tickErr != "" {
		t.Fatalf("tick: code=%d stderr=%q", tickCode, tickErr)
	}
	for _, gone := range []string{"b1", "b2"} {
		if strings.Contains(tickOut, gone) {
			t.Fatalf("tick still lists %s after prune closed it:\n%s", gone, tickOut)
		}
	}
}
