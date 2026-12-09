package loop

import (
	"encoding/json"
	"errors"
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

// DetectHost returns "rex" when REX_BLOCK is set in env, or "" otherwise.
func DetectHost(env map[string]string) string {
	if env["REX_BLOCK"] != "" {
		return "rex"
	}
	return ""
}
