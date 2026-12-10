package loop

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Held represents the JSON payload recorded in heavy.lock.
type Held struct {
	PID     int    `json:"pid"`
	Since   int64  `json:"since"`
	Command string `json:"command"`
}

// LockPath returns the machine-state path for heavy.lock under home: uta's own
// state directory, outside every checkout, so the lock follows the machine and
// not the repository it guards.
func LockPath(home string) string {
	return filepath.Join(home, ".local", "state", "uta", "heavy.lock")
}

// Holder returns the live heavy lock holder, or nil if free or stale (removing stale lock files).
func Holder(path string) *Held {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var held Held
	if err := json.Unmarshal(data, &held); err != nil || held.PID <= 0 {
		_ = os.Remove(path)
		return nil
	}
	err = syscall.Kill(held.PID, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return &held
	}
	_ = os.Remove(path)
	return nil
}

// Acquire takes the heavy lock at path for held and returns the call that
// releases it. The lock is a kernel write lock on the file, so a second caller
// cannot win the same gap and a process that dies releases it: no empty-file
// window, and no stale lock to parse or clear. When another live process holds
// it, holder reports what it recorded and release is a no-op.
func Acquire(path string, held Held) (release func(), holder *Held, err error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, nil, err
	}
	noop := func() { _ = file.Close() }
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = file.Close()
			return nil, nil, err
		}
		// The lock is held: say so even when the holder has not written its
		// payload yet, because "no payload" must never read as "free".
		current := readHeld(file)
		if current == nil {
			current = &Held{Command: "unknown holder (its payload is not written yet)"}
		}
		return noop, current, nil
	}

	// The lock is ours: the file may still carry a previous holder's payload.
	if err := writeHeld(file, held); err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	release = func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}
	return release, nil, nil
}

// readHeld decodes the payload of an already-open lock file, or nil when it holds
// nothing this process can report.
func readHeld(file *os.File) *Held {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	var held Held
	if err := json.NewDecoder(file).Decode(&held); err != nil || held.PID <= 0 {
		return nil
	}
	return &held
}

// writeHeld replaces the file's contents with held, so a lock file always says
// who holds it.
func writeHeld(file *os.File, held Held) error {
	payload, err := json.Marshal(held)
	if err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err = file.Write(payload)
	return err
}

// DetectHost returns "rex" when REX_BLOCK is set in env, or "" otherwise.
func DetectHost(env map[string]string) string {
	if env["REX_BLOCK"] != "" {
		return "rex"
	}
	return ""
}
