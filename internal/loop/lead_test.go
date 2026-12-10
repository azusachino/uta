package loop_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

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
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected stale lock file to be removed, stat err=%v", err)
		}
	})

	// Two callers racing for a free lock must not both get it: the create is the
	// check, so exactly one Acquire reports a free lock.
	t.Run("a racing acquire has exactly one winner", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "heavy.lock")
		const callers = 8
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			winners int
		)
		for i := 0; i < callers; i++ {
			wg.Add(1)
			go func(pid int) {
				defer wg.Done()
				holder, err := loop.Acquire(path, loop.Held{PID: os.Getpid(), Since: int64(pid), Command: "make check"})
				if err != nil {
					t.Errorf("acquire: %v", err)
					return
				}
				if holder == nil {
					mu.Lock()
					winners++
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		if winners != 1 {
			t.Fatalf("winners = %d, want exactly one", winners)
		}
	})

	// A stale file from a dead process is cleared and the lock taken, not refused.
	t.Run("a stale lock is cleared and taken", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "heavy.lock")
		dead, _ := json.Marshal(loop.Held{PID: 999999, Since: 1, Command: "gone"})
		if err := os.WriteFile(path, dead, 0o644); err != nil {
			t.Fatal(err)
		}
		holder, err := loop.Acquire(path, loop.Held{PID: os.Getpid(), Since: 2, Command: "make check"})
		if err != nil || holder != nil {
			t.Fatalf("acquire = (%+v, %v), want the cleared lock taken", holder, err)
		}
		got := loop.Holder(path)
		if got == nil || got.PID != os.Getpid() {
			t.Fatalf("holder = %+v, want this process", got)
		}
	})

	// TS: autoloop-lead.test.ts :: "lives under the machine state dir, not the repository"
	t.Run("lives under the machine state dir, not the repository", func(t *testing.T) {
		if got := loop.LockPath("/home/x"); got != "/home/x/.local/state/uta/heavy.lock" {
			t.Fatalf("got %q", got)
		}
	})
}
