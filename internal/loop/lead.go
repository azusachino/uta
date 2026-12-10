package loop

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// Acquire takes the heavy lock at path for held, or reports the live holder that
// already owns it. The create is exclusive, so two callers racing for a free lock
// cannot both win: the check and the write are the same system call. A stale file
// from a dead process is cleared and the create retried once.
func Acquire(path string, held Held) (holder *Held, err error) {
	payload, err := json.Marshal(held)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			_, writeErr := file.Write(payload)
			closeErr := file.Close()
			if writeErr != nil || closeErr != nil {
				_ = os.Remove(path)
				return nil, errors.Join(writeErr, closeErr)
			}
			return nil, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if current := Holder(path); current != nil {
			return current, nil
		}
		// Holder removed a stale file; one more attempt.
	}
	return nil, fmt.Errorf("heavy lock %s is taken but no holder reports", path)
}

// DetectHost returns "rex" when REX_BLOCK is set in env, or "" otherwise.
func DetectHost(env map[string]string) string {
	if env["REX_BLOCK"] != "" {
		return "rex"
	}
	return ""
}
