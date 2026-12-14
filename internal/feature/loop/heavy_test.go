package loop_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

// holdLock takes the machine's heavy lock for a test, with HOME pointed into a
// temp dir so the real machine lock is never touched. It returns the release
// call: a kernel lock, which is how a running holder really holds it.
func holdLock(t *testing.T, command string) (lockPath string, release func()) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	lockPath = loop.LockPath(home)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	rel, holder, err := loop.Acquire(lockPath, loop.Held{PID: os.Getpid(), Since: 1700000000000, Command: command})
	if err != nil || holder != nil {
		t.Fatalf("acquire = (%v, %+v), want the lock taken", err, holder)
	}
	return lockPath, rel
}

// heavyRunner stubs the gate `uta loop heavy` runs.
func heavyRunner() *sys.FakeRunner {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("make", "check"),
		Result: sys.Result{Stdout: "ok\n", ExitCode: 0},
	})
	return fake
}

func TestHeavyWait(t *testing.T) {
	// A second caller queues behind the holder and runs once it is released,
	// instead of failing the gate with exit 3.
	t.Run("waits for a held lock and then runs", func(t *testing.T) {
		_, release := holdLock(t, "make validate")
		go func() {
			time.Sleep(150 * time.Millisecond)
			release()
		}()
		fake := heavyRunner()

		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake}, "heavy", "--wait-timeout", "10s", "--", "make", "check")
		if code != cli.ExitOK || stdout != "ok\n" {
			t.Fatalf("code=%d stdout=%q stderr=%q, want the command run", code, stdout, stderr)
		}
		want := "heavy: waiting for pid " + strconv.Itoa(os.Getpid()) + " (make validate, held since 2023-11-14T22:13:20.000Z)"
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr = %q, want %q", stderr, want)
		}
		if calls := fake.Calls(); len(calls) != 1 {
			t.Fatalf("calls = %+v, want exactly one command run", calls)
		}
	})

	// The wait is bounded: a holder that never releases is reported, not waited
	// on forever, and the command does not run.
	t.Run("exits 3 naming the holder when --wait-timeout passes", func(t *testing.T) {
		_, release := holdLock(t, "make validate")
		defer release()
		fake := heavyRunner()

		start := time.Now()
		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake}, "heavy", "--wait-timeout", "20ms", "--", "make", "check")
		if code != cli.ExitStop {
			t.Fatalf("code=%d, want exit 3 (stderr=%q)", code, stderr)
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want nothing run", stdout)
		}
		if !strings.Contains(stderr, "heavy: waiting for pid") {
			t.Fatalf("stderr = %q, want the waiting line first", stderr)
		}
		if !strings.Contains(stderr, "heavy is held by pid "+strconv.Itoa(os.Getpid())) || !strings.Contains(stderr, "make validate") {
			t.Fatalf("stderr = %q, want the holder named at the timeout", stderr)
		}
		if calls := fake.Calls(); len(calls) != 0 {
			t.Fatalf("calls = %+v, want the command not run", calls)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("waited %s for a 20ms bound", elapsed)
		}
	})

	// A caller that wants today's refusal still gets it, without waiting.
	t.Run("--no-wait exits 3 at once", func(t *testing.T) {
		_, release := holdLock(t, "make validate")
		defer release()
		fake := heavyRunner()

		start := time.Now()
		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake}, "heavy", "--no-wait", "--", "make", "check")
		if code != cli.ExitStop || stdout != "" {
			t.Fatalf("code=%d stdout=%q, want exit 3 and nothing run", code, stdout)
		}
		if !strings.Contains(stderr, "heavy is held by pid") || !strings.Contains(stderr, "make validate") {
			t.Fatalf("stderr = %q, want the holder named", stderr)
		}
		if strings.Contains(stderr, "heavy: waiting for") {
			t.Fatalf("stderr = %q, want no wait with --no-wait", stderr)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("--no-wait took %s", elapsed)
		}
		if calls := fake.Calls(); len(calls) != 0 {
			t.Fatalf("calls = %+v, want the command not run", calls)
		}
	})

	// A payload left by a dead process is not a lock: the kernel released it when
	// the holder died, so the next caller runs instead of queueing behind a pid
	// that cannot release anything.
	t.Run("a lock file left by a dead process does not block", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		lockPath := loop.LockPath(home)
		if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
			t.Fatal(err)
		}
		dead, _ := json.Marshal(loop.Held{PID: 999999, Since: 1700000000000, Command: "make validate"})
		if err := os.WriteFile(lockPath, dead, 0o644); err != nil {
			t.Fatal(err)
		}
		fake := heavyRunner()

		code, stdout, stderr := runLoopCmd(&cli.Env{Runner: fake}, "heavy", "--wait-timeout", "10s", "--", "make", "check")
		if code != cli.ExitOK || stdout != "ok\n" || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q, want the command run without a wait", code, stdout, stderr)
		}
	})
}
