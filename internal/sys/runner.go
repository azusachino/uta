package sys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// Cmd describes an external process invocation.
//
// Stdout and Stderr, when set, receive the child's output as it runs instead of
// being captured in Result; Stdout/Stderr in Result are then empty. This is how
// a command streams (such as `uta repo forall`) without buffering.
type Cmd struct {
	Name    string
	Args    []string
	Dir     string
	Env     []string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	Timeout time.Duration
}

// Result holds the captured output and exit status of a process.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
	// TimedOut reports that the command's own Timeout fired and the process was
	// killed, so Stdout and Stderr hold only what it printed before the kill.
	// A killed process exits non-zero with no message of its own, and the exec
	// package discards the context error in favour of "signal: killed", so this
	// is the only way a caller can tell a hang from a failure.
	TimedOut bool
}

// ExitError reports a command that started and exited with a non-zero status.
type ExitError struct {
	Name     string
	Args     []string
	ExitCode int
	Stderr   string
	Err      error
}

func (e *ExitError) Error() string {
	msg := fmt.Sprintf("%s exited with code %d", e.Name, e.ExitCode)
	if trimmed := strings.TrimSpace(e.Stderr); trimmed != "" {
		return msg + ": " + trimmed
	}
	return msg
}

func (e *ExitError) Unwrap() error {
	return e.Err
}

// Runner executes external commands.
type Runner interface {
	Run(ctx context.Context, cmd Cmd) (Result, error)
}

// ExecRunner executes commands via os/exec.
type ExecRunner struct{}

// waitDelay is how long a bounded command's I/O pipes may outlive the kill before
// they are closed anyway. A var so a test can pin it.
var waitDelay = 5 * time.Second

// Run executes cmd with optional timeout, working directory, extra env, and stdin.
func (ExecRunner) Run(ctx context.Context, cmd Cmd) (Result, error) {
	if cmd.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cmd.Timeout)
		defer cancel()
	}

	c := exec.CommandContext(ctx, cmd.Name, cmd.Args...)
	// A killed command's own children can outlive it and hold the pipes it handed
	// them open, which keeps Wait blocked long past the deadline: that is the hang
	// the ceiling exists to end. WaitDelay closes them and returns.
	if cmd.Timeout > 0 {
		c.WaitDelay = waitDelay
	}
	c.Dir = cmd.Dir
	if len(cmd.Env) > 0 {
		c.Env = append(os.Environ(), cmd.Env...)
	}
	c.Stdin = cmd.Stdin

	var stdout, stderr bytes.Buffer
	if cmd.Stdout != nil {
		c.Stdout = cmd.Stdout
	} else {
		c.Stdout = &stdout
	}
	if cmd.Stderr != nil {
		c.Stderr = cmd.Stderr
	} else {
		c.Stderr = &stderr
	}

	err := c.Run()
	res := Result{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if err == nil {
		return res, nil
	}
	res.TimedOut = cmd.Timeout > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded)

	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, &ExitError{
			Name:     cmd.Name,
			Args:     slices.Clone(cmd.Args),
			ExitCode: res.ExitCode,
			Stderr:   res.Stderr,
			Err:      err,
		}
	}

	res.ExitCode = -1
	return res, err
}

// Stub matches a command and returns a scripted Result and error.
type Stub struct {
	Match  func(Cmd) bool
	Result Result
	Err    error
	Once   bool
}

// FakeRunner records calls and returns scripted results for tests.
type FakeRunner struct {
	mu      sync.Mutex
	calls   []Cmd
	stubs   []Stub
	Handler func(context.Context, Cmd) (Result, error)
}

// OnCommand matches a command by name and exact arguments.
func OnCommand(name string, args ...string) func(Cmd) bool {
	return func(c Cmd) bool {
		return c.Name == name && slices.Equal(c.Args, args)
	}
}

// Add appends a stub to the fake runner.
func (f *FakeRunner) Add(stub Stub) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stubs = append(f.stubs, stub)
}

// Calls returns a snapshot of all recorded commands in call order.
func (f *FakeRunner) Calls() []Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Cmd, len(f.calls))
	for i, c := range f.calls {
		c.Args = slices.Clone(c.Args)
		c.Env = slices.Clone(c.Env)
		out[i] = c
	}
	return out
}

// Run records cmd and returns the first matching stub or Handler result.
func (f *FakeRunner) Run(ctx context.Context, cmd Cmd) (Result, error) {
	recorded := cmd
	recorded.Args = slices.Clone(cmd.Args)
	recorded.Env = slices.Clone(cmd.Env)

	f.mu.Lock()
	f.calls = append(f.calls, recorded)
	for i, s := range f.stubs {
		if s.Match == nil || s.Match(recorded) {
			if s.Once {
				f.stubs = append(f.stubs[:i], f.stubs[i+1:]...)
			}
			f.mu.Unlock()
			return normalizeStubResult(recorded, s.Result, s.Err)
		}
	}
	handler := f.Handler
	f.mu.Unlock()

	if handler != nil {
		res, err := handler(ctx, recorded)
		return normalizeStubResult(recorded, res, err)
	}
	return Result{ExitCode: -1}, fmt.Errorf("unexpected command: %s %s", cmd.Name, strings.Join(cmd.Args, " "))
}

func normalizeStubResult(cmd Cmd, res Result, err error) (Result, error) {
	if cmd.Stdout != nil {
		_, _ = io.WriteString(cmd.Stdout, res.Stdout)
		res.Stdout = ""
	}
	if cmd.Stderr != nil {
		_, _ = io.WriteString(cmd.Stderr, res.Stderr)
		res.Stderr = ""
	}
	if err == nil && res.ExitCode != 0 {
		err = &ExitError{
			Name:     cmd.Name,
			Args:     slices.Clone(cmd.Args),
			ExitCode: res.ExitCode,
			Stderr:   res.Stderr,
		}
	}
	return res, err
}
