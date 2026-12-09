package loop_test

import (
	"encoding/json"
	"os"
	"path/filepath"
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

	// TS: autoloop-lead.test.ts :: "lives under the machine state dir, not the repository"
	t.Run("lives under the machine state dir, not the repository", func(t *testing.T) {
		if got := loop.LockPath("/home/x"); got != "/home/x/.local/state/uta/heavy.lock" {
			t.Fatalf("got %q", got)
		}
	})
}
