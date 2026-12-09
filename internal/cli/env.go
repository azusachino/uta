package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/workstation"
)

// Exit codes shared across uta commands.
const (
	ExitOK    = 0
	ExitFail  = 1
	ExitUsage = 2
	ExitStop  = 3
)

// ExitError attaches an explicit process exit code to a command error.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error {
	return e.Err
}

// Env carries all runtime side-effect dependencies injected into commands.
type Env struct {
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Runner   sys.Runner
	RootDir  string
	HomeDir  string
	Now      func() time.Time
	EnvVar   func(string) string
	Hostname func() (string, error)
	// TerminalFn reports whether a stream is an interactive terminal. A surface that
	// would prompt asks here, so a test can answer without borrowing a pty. Nil
	// means the real probe, tui.IsTerminal.
	TerminalFn func(stream any) bool
}

// Getenv reads one environment variable from EnvVar, falling back to the
// process environment. Commands route environment reads through it so a test
// can pin EXAMPLE_REMOTE or EXAMPLE_GRAPH without touching the real environment.
func (e *Env) Getenv(key string) string {
	if e != nil && e.EnvVar != nil {
		return e.EnvVar(key)
	}
	return os.Getenv(key)
}

// Clock returns the current time from Now, falling back to time.Now.

// Clock returns the current time from Now, falling back to time.Now.
func (e *Env) Clock() time.Time {
	if e != nil && e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Machine returns this machine's name from Hostname, falling back to
// os.Hostname. The checkout exists on every machine, so a command that names a
// machine has to be able to ask which one it is already on.
func (e *Env) Machine() (string, error) {
	if e != nil && e.Hostname != nil {
		return e.Hostname()
	}
	return os.Hostname()
}

// Home returns the user's home directory from HomeDir, falling back to
// os.UserHomeDir. A command that reads a per-user config file asks here, so a
// test can point it at a temp directory.
func (e *Env) Home() (string, error) {
	if e != nil && e.HomeDir != "" {
		return e.HomeDir, nil
	}
	return os.UserHomeDir()
}

// Missing or invalid workstation roots return ExitUsage (2).
func (e *Env) Root() (string, error) {
	if e != nil && e.RootDir != "" {
		root, err := workstation.ValidateRoot(e.RootDir)
		if err != nil {
			return "", &ExitError{Code: ExitUsage, Err: err}
		}
		return root, nil
	}
	root, err := workstation.FindRoot()
	if err != nil {
		return "", &ExitError{Code: ExitUsage, Err: err}
	}
	return root, nil
}

// WriteJSON encodes v as 2-space indented JSON followed by a newline.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode json: %w", err)
	}
	return nil
}
