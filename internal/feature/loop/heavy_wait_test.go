package loop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
)

// TestTakeLockSignal proves a signal while queued gives up the wait without
// taking the lock, so the holder keeps it and no command runs.
func TestTakeLockSignal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "heavy.lock")
	release, holder, err := looppkg.Acquire(path, looppkg.Held{PID: os.Getpid(), Since: 1700000000000, Command: "make validate"})
	if err != nil || holder != nil {
		t.Fatalf("acquire = (%v, %+v), want the lock taken", err, holder)
	}
	defer release()

	sigCh := make(chan os.Signal, 1)
	sigCh <- syscall.SIGINT
	var stderr strings.Builder

	unlock, err := takeLock(&cli.Env{Stderr: &stderr}, path,
		looppkg.Held{PID: os.Getpid(), Since: 2, Command: "make check"},
		heavyWait{timeout: time.Minute, interval: 20 * time.Millisecond}, sigCh)
	if unlock != nil {
		t.Fatal("an interrupted wait returned a release, want none")
	}
	var ee *cli.ExitError
	if !errors.As(err, &ee) || ee.Code != 130 {
		t.Fatalf("err = %v, want exit 130", err)
	}
	if !strings.Contains(stderr.String(), "interrupted while waiting") {
		t.Fatalf("stderr = %q, want the interrupt named", stderr.String())
	}

	// The lock is still the holder's: the wait took nothing on its way out.
	again, still, err := looppkg.Acquire(path, looppkg.Held{PID: os.Getpid(), Since: 3, Command: "third"})
	if err != nil {
		t.Fatalf("acquire after interrupt: %v", err)
	}
	defer again()
	if still == nil || still.Command != "make validate" {
		t.Fatalf("holder = %+v, want the interrupted wait to have taken nothing", still)
	}
}
