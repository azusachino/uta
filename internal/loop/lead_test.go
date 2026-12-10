package loop_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/loop"
)

func TestHeavyLock(t *testing.T) {
	// TS: autoloop-lead.test.ts :: "a live holder is respected, a dead one is cleared"
	t.Run("a live holder is respected, a dead one is cleared", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "heavy.lock")

		livePayload, _ := json.Marshal(loop.Held{PID: os.Getpid(), Since: 1, Command: "make check"})
		if err := os.WriteFile(path, livePayload, 0o644); err != nil {
			t.Fatal(err)
		}
		got := loop.Holder(path)
		if got == nil || got.PID != os.Getpid() {
			t.Fatalf("expected live holder pid %d, got %+v", os.Getpid(), got)
		}

		deadPayload, _ := json.Marshal(loop.Held{PID: 999999, Since: 1, Command: "gone"})
		if err := os.WriteFile(path, deadPayload, 0o644); err != nil {
			t.Fatal(err)
		}
		if got := loop.Holder(path); got != nil {
			t.Fatalf("expected nil for dead pid, got %+v", got)
		}
		// The file stays: the lock is the kernel lock on it, and unlinking it here
		// could remove a lock another caller just took.
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the lock file must stay, stat err=%v", err)
		}
	})

	// Two callers racing for a free lock must not both get it: the kernel lock is
	// Exclusion is proved with a second process, which is how `uta loop heavy`
	// actually runs; a same-process re-lock is refused too, but the payload a real
	// holder leaves is what a refused caller reports, and that needs a process.
	t.Run("another process is refused with its holder", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "heavy.lock")
		cmd := exec.Command(os.Args[0], "-test.run=TestHeavyLockHolderProcess")
		cmd.Env = append(os.Environ(), "HEAVY_LOCK_HOLDER=1", "HEAVY_LOCK_PATH="+path)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}()
		if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "locked" {
			t.Fatalf("helper said %q (%v), want it to hold the lock", line, err)
		}

		release, holder, err := loop.Acquire(path, loop.Held{PID: os.Getpid(), Since: 2, Command: "second"})
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		defer release()
		if holder == nil || holder.Command != "make check" {
			t.Fatalf("holder = %+v, want the other process's payload", holder)
		}
	})

	// A holder that has locked the file but not yet written its payload must still
	// refuse the next caller: an empty payload is not a free lock.
	t.Run("a holder without a payload still excludes", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "heavy.lock")
		cmd := exec.Command(os.Args[0], "-test.run=TestHeavyLockHolderProcess")
		cmd.Env = append(os.Environ(), "HEAVY_LOCK_HOLDER=1", "HEAVY_LOCK_EMPTY=1", "HEAVY_LOCK_PATH="+path)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}()
		if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "locked" {
			t.Fatalf("helper said %q (%v), want it to hold the lock", line, err)
		}

		release, holder, err := loop.Acquire(path, loop.Held{PID: os.Getpid(), Since: 2, Command: "second"})
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		defer release()
		if holder == nil {
			t.Fatal("holder = nil, want the lock reported as taken")
		}
	})

	// A file left behind by a dead process is not a lock: the kernel released it
	// when that process died, so the next caller takes it and the payload is
	// replaced.
	t.Run("a file left by a dead process is taken over", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "heavy.lock")
		dead, _ := json.Marshal(loop.Held{PID: 999999, Since: 1, Command: "gone"})
		if err := os.WriteFile(path, dead, 0o644); err != nil {
			t.Fatal(err)
		}
		release, holder, err := loop.Acquire(path, loop.Held{PID: os.Getpid(), Since: 2, Command: "make check"})
		if err != nil || holder != nil {
			t.Fatalf("acquire = (%+v, %v), want the lock taken", holder, err)
		}
		defer release()
		got := loop.Holder(path)
		if got == nil || got.PID != os.Getpid() {
			t.Fatalf("holder = %+v, want this process", got)
		}
	})

	// A second caller is refused with the payload of the holder, and never lands
	// in a gap between creating the file and writing it.
	t.Run("a second caller is refused with the holder", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "heavy.lock")
		release, _, err := loop.Acquire(path, loop.Held{PID: os.Getpid(), Since: 1700000000000, Command: "make check"})
		if err != nil {
			t.Fatalf("first acquire: %v", err)
		}
		defer release()

		second, holder, err := loop.Acquire(path, loop.Held{PID: os.Getpid(), Since: 2, Command: "other"})
		if err != nil {
			t.Fatalf("second acquire: %v", err)
		}
		if holder == nil || holder.Command != "make check" {
			t.Fatalf("holder = %+v, want the first caller's payload", holder)
		}
		second() // a refused acquire releases nothing but its own handle
	})

	// TS: autoloop-lead.test.ts :: "lives under the machine state dir, not the repository"
	t.Run("lives under the machine state dir, not the repository", func(t *testing.T) {
		if got := loop.LockPath("/home/x"); got != "/home/x/.local/state/uta/heavy.lock" {
			t.Fatalf("got %q", got)
		}
	})
}

// TestHeavyLockHolderProcess holds the lock for another test and says so. It runs
// only as a child process, because what a refused caller reports is the payload a
// live holder wrote, and that takes a second process.
func TestHeavyLockHolderProcess(t *testing.T) {
	if os.Getenv("HEAVY_LOCK_HOLDER") != "1" {
		t.Skip("helper process only")
	}
	path := os.Getenv("HEAVY_LOCK_PATH")
	if os.Getenv("HEAVY_LOCK_EMPTY") == "1" {
		// Lock without writing a payload: the state a caller racing a holder's
		// first write sees.
		file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatalf("helper flock: %v", err)
		}
		fmt.Println("locked")
		time.Sleep(30 * time.Second)
		return
	}
	if _, holder, err := loop.Acquire(path, loop.Held{PID: os.Getpid(), Since: 1700000000000, Command: "make check"}); err != nil || holder != nil {
		t.Fatalf("helper acquire = (%v, %+v), want the lock taken", err, holder)
	}
	fmt.Println("locked")
	time.Sleep(30 * time.Second) // the parent kills this process when it is done
}
