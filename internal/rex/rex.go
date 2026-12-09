// Package rex provides a thin client over `rex` CLI commands via sys.Runner.
package rex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/azusachino/uta/internal/sys"
)

// Streamer starts a long-running command whose stdout is read incrementally.
type Streamer interface {
	Stream(ctx context.Context, cmd sys.Cmd) (stdout io.ReadCloser, wait func() error, err error)
}

// Client executes rex commands via Runner and streams events via Streamer.
type Client struct {
	Runner   sys.Runner
	Streamer Streamer
}

// New constructs a rex Client using runner (and adopting Streamer if runner implements it).
func New(runner sys.Runner) *Client {
	c := &Client{Runner: runner}
	if s, ok := runner.(Streamer); ok {
		c.Streamer = s
	}
	return c
}

// CommandError reports a non-zero exit or execution failure from rex.
type CommandError struct {
	Subcommand string
	ExitCode   int
	Output     string
	Err        error
}

func (e *CommandError) Error() string {
	if e.Output != "" {
		return e.Output
	}
	return fmt.Sprintf("rex %s failed", e.Subcommand)
}

func (e *CommandError) Unwrap() error {
	return e.Err
}

// Block represents one entry in `rex block ls --json`.
type Block struct {
	BlockID     string  `json:"block_id"`
	Label       *string `json:"label"`
	CreatorName string  `json:"creator_name"`
	WindowID    string  `json:"window_id"`
}

// Window represents one entry in `rex window ls --json`.
type Window struct {
	WindowID string  `json:"window_id"`
	Label    *string `json:"label"`
}

// Program describes a foreground or child process inside a rex block.
type Program struct {
	InvokedPath string `json:"invoked_path,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
}

// ExitStatus holds a finished block's exit code.
type ExitStatus struct {
	ExitCode int `json:"exit_code"`
}

// Process represents `rex block call -b <id> process` output.
type Process struct {
	LastExit   *ExitStatus `json:"last_exit,omitempty"`
	Foreground *Program    `json:"foreground,omitempty"`
	Child      *Program    `json:"child,omitempty"`
}

// ProgramStatus represents one OSC 7501 status record from `rex block call -b <id> program_status`.
type ProgramStatus struct {
	ID    string `json:"id,omitempty"`
	State string `json:"state,omitempty"`
	App   string `json:"app,omitempty"`
	Kind  string `json:"kind,omitempty"`
}

// RunBlockOptions configures `rex run`.
type RunBlockOptions struct {
	Label    string
	Cwd      string
	KeepOpen bool
	Args     []string
}

func (c *Client) run(ctx context.Context, args ...string) (string, error) {
	runner := c.Runner
	if runner == nil {
		runner = sys.ExecRunner{}
	}
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	res, err := runner.Run(ctx, sys.Cmd{
		Name: "rex",
		Args: args,
	})
	if err != nil {
		code := res.ExitCode
		var ee *sys.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode
		}
		out := strings.TrimSpace(res.Stdout)
		if errText := strings.TrimSpace(res.Stderr); errText != "" {
			if out != "" {
				out += "\n" + errText
			} else {
				out = errText
			}
		}
		return "", &CommandError{
			Subcommand: sub,
			ExitCode:   code,
			Output:     out,
			Err:        err,
		}
	}
	return res.Stdout, nil
}

// RunBlock runs a command in a new rex block and returns the created block ID (or opts.Label fallback).
func (c *Client) RunBlock(ctx context.Context, opts RunBlockOptions) (string, error) {
	args := []string{"run", "--focus=false"}
	if opts.KeepOpen {
		args = append(args, "--keep-open")
	}
	args = append(args, "--label", opts.Label, "-c", opts.Cwd, "--json", "--")
	args = append(args, opts.Args...)
	out, err := c.run(ctx, args...)
	if err != nil {
		return "", err
	}
	var resp struct {
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return "", fmt.Errorf("parse rex run output: %w", err)
	}
	if len(resp.BlockIDs) > 0 && resp.BlockIDs[0] != "" {
		return resp.BlockIDs[0], nil
	}
	return opts.Label, nil
}

// ListBlocks returns all blocks reported by `rex block ls --json`.
func (c *Client) ListBlocks(ctx context.Context) ([]Block, error) {
	out, err := c.run(ctx, "block", "ls", "--json")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Blocks []Block `json:"blocks"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil, fmt.Errorf("parse rex block ls output: %w", err)
	}
	return resp.Blocks, nil
}

// ListWindows returns all windows reported by `rex window ls --json`.
func (c *Client) ListWindows(ctx context.Context) ([]Window, error) {
	out, err := c.run(ctx, "window", "ls", "--json")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Windows []Window `json:"windows"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil, fmt.Errorf("parse rex window ls output: %w", err)
	}
	return resp.Windows, nil
}

// RenameWindow renames a rex window.
func (c *Client) RenameWindow(ctx context.Context, windowID, label string) error {
	_, err := c.run(ctx, "window", "rename", windowID, label)
	return err
}

// BlockProcess queries `rex block call -b <target> process`.
func (c *Client) BlockProcess(ctx context.Context, target string) (Process, error) {
	out, err := c.run(ctx, "block", "call", "-b", target, "process")
	if err != nil {
		return Process{}, err
	}
	var proc Process
	if err := json.Unmarshal([]byte(out), &proc); err != nil {
		return Process{}, fmt.Errorf("parse rex process output: %w", err)
	}
	return proc, nil
}

// BlockProgramStatus queries `rex block call -b <target> program_status`.
func (c *Client) BlockProgramStatus(ctx context.Context, target string) ([]ProgramStatus, error) {
	out, err := c.run(ctx, "block", "call", "-b", target, "program_status")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Records []ProgramStatus `json:"records"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil, fmt.Errorf("parse rex program_status output: %w", err)
	}
	return resp.Records, nil
}

// Capture returns the trimmed, unwrapped screen text of target.
func (c *Client) Capture(ctx context.Context, target string) (string, error) {
	return c.run(ctx, "capture", "-b", target, "--trim", "--unwrap")
}

// SendText sends text to target without pressing enter.
func (c *Client) SendText(ctx context.Context, target, text string) error {
	_, err := c.run(ctx, "send", "-b", target, text)
	return err
}

// SendKeys sends one or more key names to target and returns stdout.
func (c *Client) SendKeys(ctx context.Context, target string, keys ...string) (string, error) {
	args := append([]string{"send-key", "-b", target}, keys...)
	return c.run(ctx, args...)
}

// WaitBlock blocks until target's program exits (`rex wait`) and returns that program's exit
// code. rex 1.0.1's `rex wait` returns the child's status too, but its 1 (block closed before
// reporting) and 3 (target not found) collide with real exit codes, so the code is read from
// the block's process record instead, and a rex failure is an error rather than a code.
func (c *Client) WaitBlock(ctx context.Context, target string) (int, error) {
	if _, err := c.run(ctx, "wait", target); err != nil {
		var ce *CommandError
		if !errors.As(err, &ce) {
			return 0, err
		}
	}
	proc, err := c.BlockProcess(ctx, target)
	if err != nil {
		return 0, err
	}
	if proc.LastExit == nil {
		return 0, fmt.Errorf("rex wait %s: block reports no exit code", target)
	}
	return proc.LastExit.ExitCode, nil
}

// CloseBlock closes target via `rex block close`.
func (c *Client) CloseBlock(ctx context.Context, target string) error {
	_, err := c.run(ctx, "block", "close", target)
	return err
}

// Events opens a streaming `rex events -s <selfBlock> --json` reader.
// Callers must cancel ctx or close the returned ReadCloser and invoke wait to reap the process.
func (c *Client) Events(ctx context.Context, selfBlock string) (io.ReadCloser, func() error, error) {
	cmd := sys.Cmd{
		Name: "rex",
		Args: []string{"events", "-s", selfBlock, "--json"},
	}
	if c.Streamer != nil {
		return c.Streamer.Stream(ctx, cmd)
	}
	ec := exec.CommandContext(ctx, cmd.Name, cmd.Args...)
	ec.Stderr = io.Discard
	stdout, err := ec.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := ec.Start(); err != nil {
		return nil, nil, err
	}
	return stdout, ec.Wait, nil
}
