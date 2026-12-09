// Package agent starts an agent CLI in a rex block and watches it: the one launcher
// behind `uta loop dispatch` and the runner's host reviewers. The argv comes from
// loop.LaunchArgv, the block from `rex run` with a label and a cwd, the first screen is
// watched for a folder-trust dialog, the turn ends when the block's program status
// leaves working, and the answer is read with `rex capture`.
package agent

import (
	"context"
	"fmt"
	"time"

	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/rex"
)

// Start runs argv in a new rex block with label and cwd, and returns the block ID.
func Start(ctx context.Context, c *rex.Client, label, cwd string, argv []string) (string, error) {
	return c.RunBlock(ctx, rex.RunBlockOptions{Label: label, Cwd: cwd, Args: argv})
}

// TrustOptions configures the first-screen trust window.
type TrustOptions struct {
	// Trusted lists the directories whose trust dialog may be accepted.
	Trusted []string
	// Window is how long the first screen is watched; Interval is the poll period.
	Window, Interval time.Duration
	// OnAccept runs after the dialog was answered.
	OnAccept func()
}

// TrustFirstScreen accepts a folder-trust dialog when cwd is one of o.Trusted. It reports
// true when the window ends with a dialog on screen that was not accepted, so the caller
// can hand it to the owner. The window ends early once the block reports a status,
// because an agent reports one only after it is past the dialog.
func TrustFirstScreen(ctx context.Context, c *rex.Client, blockID, cliBin, cwd string, o TrustOptions) bool {
	if cliBin != "agy" && cliBin != "claude" {
		return false
	}
	deadline := time.NewTimer(o.Window)
	defer deadline.Stop()
	ticker := time.NewTicker(o.Interval)
	defer ticker.Stop()

	var last string
	for {
		screen, err := c.Capture(ctx, blockID)
		if err == nil {
			last = screen
			if looppkg.IsTrustDialog(cliBin, screen, cwd, o.Trusted) {
				if cliBin == "agy" {
					_, _ = c.SendKeys(ctx, blockID, "enter")
				} else {
					_, _ = c.SendKeys(ctx, blockID, "down", "enter")
				}
				if o.OnAccept != nil {
					o.OnAccept()
				}
				return false
			}
		}
		if ReportsStatus(ctx, c, blockID) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return looppkg.IsFolderTrustDialog(cliBin, last)
		case <-ticker.C:
		}
	}
}

// ReportsStatus reports whether a block has published a program status yet.
func ReportsStatus(ctx context.Context, c *rex.Client, blockID string) bool {
	recs, err := c.BlockProgramStatus(ctx, blockID)
	if err != nil {
		return false
	}
	for _, r := range recs {
		if r.State != "" {
			return true
		}
	}
	return false
}

// TrustDialogLine is the message for a folder-trust dialog nobody answered.
func TrustDialogLine(blockID, cliBin, cwd string) string {
	return fmt.Sprintf("loop:trust-dialog %s: %s asks to trust %s; read it (uta loop read %s), then answer with uta loop keys %s down enter (claude) or enter (agy)", blockID, cliBin, cwd, blockID, blockID)
}

// settledPolls is how many consecutive settled polls end a turn whose working state was
// never seen, which a turn shorter than the poll interval produces.
const settledPolls = 3

// WaitSettled polls the block's program status until its turn is over: a status that is
// not working or running, after working was seen (or settled for settledPolls polls in a
// row). It returns ctx's error when the context ends first, and a rex error as is.
func WaitSettled(ctx context.Context, c *rex.Client, blockID string, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	seenWorking, settled := false, 0
	for {
		recs, err := c.BlockProgramStatus(ctx, blockID)
		if err != nil {
			return err
		}
		working, any := false, false
		for _, r := range recs {
			if r.State == "" {
				continue
			}
			any = true
			if r.State == "working" || r.State == "running" {
				working = true
			}
		}
		switch {
		case working:
			seenWorking, settled = true, 0
		case any:
			settled++
			if seenWorking || settled >= settledPolls {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
