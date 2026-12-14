package loop_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

func TestHostCommand(t *testing.T) {
	t.Run("exits 0 with REX_BLOCK set and 2 when unset", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "")
		code, stdout, stderr := runLoopCmd(&cli.Env{}, "host")
		if code != cli.ExitUsage || stderr != "" || !strings.Contains(stdout, "none (no REX_BLOCK)") {
			t.Fatalf("unset: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		t.Setenv("REX_BLOCK", "block:123")
		code, stdout, stderr = runLoopCmd(&cli.Env{}, "host")
		if code != cli.ExitOK || stderr != "" || !strings.Contains(stdout, "rex (REX_BLOCK=block:123)") {
			t.Fatalf("set: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("reports branch, behind count, and verdict for current, stale, and unknown checkouts", func(t *testing.T) {
		t.Setenv("REX_BLOCK", "block:123")

		wsCurrent, _ := makeRootWithOrigin(t, 0)
		code, stdout, stderr := runLoopCmd(&cli.Env{RootDir: wsCurrent}, "host")
		if code != cli.ExitOK || stderr != "" ||
			!strings.Contains(stdout, "checkout: current (branch main, 0 behind origin/main)") ||
			!strings.Contains(stdout, "verdict: ok") {
			t.Fatalf("current: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		wsStale, _ := makeRootWithOrigin(t, 2)
		code, stdout, stderr = runLoopCmd(&cli.Env{RootDir: wsStale}, "host")
		if code != cli.ExitOK || stderr != "" ||
			!strings.Contains(stdout, "checkout: behind origin/main by 2 (branch main)") ||
			!strings.Contains(stdout, "git merge --ff-only origin/main") ||
			!strings.Contains(stdout, "verdict: stale") {
			t.Fatalf("stale: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		wsOffline := makeFakeWorkstation(t)
		runGit(t, wsOffline, "init", "-q", "-b", "main")
		runGit(t, wsOffline, "config", "user.email", "test@example.com")
		runGit(t, wsOffline, "config", "user.name", "Test")
		runGit(t, wsOffline, "add", "platform.toml")
		runGit(t, wsOffline, "commit", "-q", "-m", "chore: init")
		code, stdout, stderr = runLoopCmd(&cli.Env{RootDir: wsOffline}, "host")
		if code != cli.ExitOK || stderr != "" ||
			!strings.Contains(stdout, "checkout: unknown (branch main)") ||
			!strings.Contains(stdout, "verdict: ok (checkout unknown)") {
			t.Fatalf("unknown: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

func makeRootWithOrigin(t *testing.T, behind int) (ws, headSHA string) {
	t.Helper()
	origin := t.TempDir()
	runGit(t, origin, "init", "--bare", "-q", "-b", "main")

	seed := t.TempDir()
	runGit(t, seed, "init", "-q", "-b", "main")
	runGit(t, seed, "config", "user.email", "test@example.com")
	runGit(t, seed, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(seed, "platform.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, ".gitignore"), []byte("node_modules\n/vendor\n.tmp/\n.worktrees/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, seed, "add", "platform.toml", ".gitignore")
	runGit(t, seed, "commit", "-q", "-m", "chore: init")
	runGit(t, seed, "remote", "add", "origin", origin)
	runGit(t, seed, "push", "-q", "origin", "main")

	ws = t.TempDir()
	runGit(t, ws, "clone", "-q", origin, ws)
	runGit(t, ws, "config", "user.email", "test@example.com")
	runGit(t, ws, "config", "user.name", "Test")
	if err := os.MkdirAll(filepath.Join(ws, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	headSHA = runGit(t, ws, "rev-parse", "HEAD")

	for i := 0; i < behind; i++ {
		if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte(strings.Repeat("x", i+1)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, seed, "add", "README.md")
		runGit(t, seed, "commit", "-q", "-m", "chore: advance")
	}
	if behind > 0 {
		runGit(t, seed, "push", "-q", "origin", "main")
		runGit(t, ws, "fetch", "-q", "origin")
	}
	return ws, headSHA
}

func TestHeavyCommand(t *testing.T) {
	t.Run("missing command returns exit 2", func(t *testing.T) {
		code, _, stderr := runLoopCmd(&cli.Env{}, "heavy")
		if code != cli.ExitUsage || !strings.Contains(stderr, "heavy needs a command") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("returns exit 3 with --no-wait when the lock is held by a live pid", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		lockPath := loop.LockPath(home)
		if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
			t.Fatal(err)
		}
		// The lock is a kernel lock, so the test holds it the same way a running
		// holder does: a payload on disk alone proves nothing.
		release, holder, err := loop.Acquire(lockPath, loop.Held{PID: os.Getpid(), Since: 1700000000000, Command: "make check"})
		if err != nil || holder != nil {
			t.Fatalf("acquire = (%v, %+v), want the lock taken", err, holder)
		}
		defer release()

		code, _, stderr := runLoopCmd(&cli.Env{}, "heavy", "--no-wait", "--", "echo", "hi")
		if code != cli.ExitStop || !strings.Contains(stderr, "heavy is held by pid") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("acquires lock, runs command via Runner, and releases lock", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("make", "check"),
			Result: sys.Result{Stdout: "ok\n", ExitCode: 0},
		})
		code, stdout, stderr := runLoopCmd(&cli.Env{
			Runner: fake,
			Now:    func() time.Time { return time.UnixMilli(1700000000000) },
		}, "heavy", "--", "make", "check")
		if code != 0 || stdout != "ok\n" || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		// Released means the next caller gets in, not that the file is gone: the
		// file stays, and its lock does not.
		again, holder, err := loop.Acquire(loop.LockPath(home), loop.Held{PID: os.Getpid()})
		if err != nil || holder != nil {
			t.Fatalf("second acquire = (%v, %+v), want the released lock taken", err, holder)
		}
		again()
	})
}

func TestLaneCommand(t *testing.T) {
	t.Run("lane without --repo creates workstation worktree, symlinks, and .tmp", func(t *testing.T) {
		ws := t.TempDir()
		runGit(t, ws, "init", "-q", "-b", "main")
		runGit(t, ws, "config", "user.email", "test@example.com")
		runGit(t, ws, "config", "user.name", "Test")
		if err := os.WriteFile(filepath.Join(ws, "platform.toml"), []byte("version = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(ws, "vendor"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(ws, "node_modules"), 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(t, ws, "add", "platform.toml")
		runGit(t, ws, "commit", "-q", "-m", "chore: init")
		base := runGit(t, ws, "rev-parse", "HEAD")

		t.Chdir(ws)
		code, stdout, stderr := runLoopCmd(&cli.Env{}, "lane", "t1", "s1")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		wtPath := filepath.Join(ws, ".worktrees", "t1-s1")
		if !strings.Contains(stdout, "path: "+wtPath) || !strings.Contains(stdout, "base: "+base) {
			t.Fatalf("unexpected stdout: %q", stdout)
		}
		if _, err := os.Stat(filepath.Join(wtPath, ".tmp")); err != nil {
			t.Fatalf("expected .tmp in worktree: %v", err)
		}
		if target, err := os.Readlink(filepath.Join(wtPath, "vendor")); err != nil || target != "../../vendor" {
			t.Fatalf("vendor symlink = %q, err=%v", target, err)
		}
		recs := loop.ReadLaneRecords(ws, "t1")
		if !slices.Equal(recs, []loop.LaneRecord{{Path: wtPath, Repo: "."}}) {
			t.Fatalf("ReadLaneRecords = %+v, want [{Path:%s Repo:.}]", recs, wtPath)
		}
	})

	t.Run("refuses stale checkout with loop:stale-checkout exit 3 unless --allow-stale is passed", func(t *testing.T) {
		ws, headSHA := makeRootWithOrigin(t, 2)
		t.Chdir(ws)

		code, _, stderr := runLoopCmd(&cli.Env{}, "lane", "t-stale", "s1")
		if code != cli.ExitStop || !strings.Contains(stderr, "loop:stale-checkout") || !strings.Contains(stderr, "git merge --ff-only origin/main") {
			t.Fatalf("stale root lane: code=%d stderr=%q", code, stderr)
		}

		code, stdout, stderr := runLoopCmd(&cli.Env{
			Now: func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) },
		}, "lane", "t-stale", "s1", "--allow-stale")
		if code != 0 || stderr != "" || !strings.Contains(stdout, "path: ") {
			t.Fatalf("allow-stale root lane: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		evData, err := os.ReadFile(filepath.Join(ws, ".tmp", "t-stale", "events"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(evData), "allow-stale") || !strings.Contains(string(evData), "--allow-stale") || !strings.Contains(string(evData), headSHA) {
			t.Fatalf("events = %q, want allow-stale + --allow-stale + %s", string(evData), headSHA)
		}
	})

	t.Run("lane --repo creates vendor worktree from origin/main and records path in .tmp/<task>/lanes", func(t *testing.T) {
		ws := t.TempDir()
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
		originSHA := runGit(t, seed, "rev-parse", "HEAD")

		vendorUta := filepath.Join(ws, "vendor", "uta")
		runGit(t, ws, "clone", "-q", origin, vendorUta)

		code, stdout, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "uta-go", "s3a", "--repo", "vendor/uta")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		wtPath := filepath.Join(ws, ".worktrees", "uta-go-s3a")
		if !strings.Contains(stdout, "path: "+wtPath) || !strings.Contains(stdout, "base: "+originSHA) {
			t.Fatalf("unexpected stdout: %q", stdout)
		}
		lanes := loop.ReadLanes(ws, "uta-go")
		if !slices.Equal(lanes, []string{wtPath}) {
			t.Fatalf("lanes = %v, want [%s]", lanes, wtPath)
		}
		recs := loop.ReadLaneRecords(ws, "uta-go")
		if !slices.Equal(recs, []loop.LaneRecord{{Path: wtPath, Repo: "vendor/uta"}}) {
			t.Fatalf("ReadLaneRecords = %+v, want [{Path:%s Repo:vendor/uta}]", recs, wtPath)
		}
		branch := runGit(t, wtPath, "rev-parse", "--abbrev-ref", "HEAD")
		if branch != "task/uta-go-s3a" {
			t.Fatalf("branch = %q, want task/uta-go-s3a", branch)
		}
	})

	t.Run("lane --repo refuses stale vendor checkout unless --allow-stale is passed", func(t *testing.T) {
		ws := makeFakeWorkstation(t)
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

		vendorUta := filepath.Join(ws, "vendor", "uta")
		runGit(t, ws, "clone", "-q", origin, vendorUta)
		vendorHead := runGit(t, vendorUta, "rev-parse", "HEAD")

		if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("ahead\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, seed, "add", "README.md")
		runGit(t, seed, "commit", "-q", "-m", "feat: ahead")
		runGit(t, seed, "push", "-q", "origin", "main")
		runGit(t, vendorUta, "fetch", "-q", "origin")

		code, _, stderr := runLoopCmd(&cli.Env{RootDir: ws}, "lane", "uta-go", "v-stale", "--repo", "vendor/uta")
		if code != cli.ExitStop || !strings.Contains(stderr, "loop:stale-checkout") {
			t.Fatalf("stale vendor lane: code=%d stderr=%q", code, stderr)
		}

		code, _, stderr = runLoopCmd(&cli.Env{
			RootDir: ws,
			Now:     func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) },
		}, "lane", "uta-go", "v-stale", "--repo", "vendor/uta", "--allow-stale")
		if code != 0 || stderr != "" {
			t.Fatalf("allow-stale vendor lane: code=%d stderr=%q", code, stderr)
		}
		evData, err := os.ReadFile(filepath.Join(ws, ".tmp", "uta-go", "events"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(evData), "allow-stale") || !strings.Contains(string(evData), vendorHead) {
			t.Fatalf("events = %q, want allow-stale + %s", string(evData), vendorHead)
		}
	})
}
