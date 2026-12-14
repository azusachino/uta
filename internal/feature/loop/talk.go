package loop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/rex"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/tui"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

func needRex(env *cli.Env) (string, error) {
	self := os.Getenv("REX_BLOCK")
	if self == "" {
		fmt.Fprintln(env.Stderr, "not in a rex block: REX_BLOCK is not set; start the lead inside rex")
		return "", &cli.ExitError{Code: cli.ExitUsage}
	}
	return self, nil
}

func newRexClient(env *cli.Env) *rex.Client {
	runner := env.Runner
	if runner == nil {
		runner = sys.ExecRunner{}
	}
	return rex.New(runner)
}

func tryRoot(env *cli.Env) string {
	if env != nil && env.RootDir != "" {
		root, err := workstation.ValidateRoot(env.RootDir)
		if err == nil {
			return root
		}
		return ""
	}
	root, err := workstation.FindRoot()
	if err == nil {
		return root
	}
	return ""
}

func mustRex(env *cli.Env, err error) error {
	if err == nil {
		return nil
	}
	fmt.Fprintln(env.Stderr, err.Error())
	return &cli.ExitError{Code: cli.ExitUsage}
}

func talkCommand(env *cli.Env, verb, short string) *cobra.Command {
	use := verb + " <target>"
	if verb == "send" {
		use = "send <target> [text...]"
	} else if verb == "keys" {
		use = "keys <target> [keys...]"
	}
	var (
		runSlug string
		page    bool
	)
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				fmt.Fprintf(env.Stderr, "%s needs a terminal\n", verb)
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			if _, err := needRex(env); err != nil {
				return err
			}
			if runSlug != "" {
				if err := looppkg.ValidateRunSlug(runSlug); err != nil {
					fmt.Fprintf(env.Stderr, "cli:bad-args: %v\n", err)
					return &cli.ExitError{Code: cli.ExitUsage}
				}
			}
			target := args[0]
			rest := args[1:]
			client := newRexClient(env)
			ctx := c.Context()

			if verb == "read" {
				out, err := client.Capture(ctx, target)
				if err != nil {
					return mustRex(env, err)
				}
				if page && tui.Interactive(env) {
					return tui.RunPager(env, target, out, 0, 0)
				}
				_, err = fmt.Fprint(env.Stdout, out)
				return err
			}

			if verb != "kill" {
				if wsRoot := tryRoot(env); wsRoot != "" {
					at := env.Clock().UTC().Format("2006-01-02T15:04:05.000Z")
					_ = looppkg.LogEventAt(wsRoot, target, verb, at)
				}
			}

			switch verb {
			case "send":
				if err := client.SendText(ctx, target, strings.Join(rest, " ")); err != nil {
					return mustRex(env, err)
				}
				if _, err := client.SendKeys(ctx, target, "enter"); err != nil {
					return mustRex(env, err)
				}
				return nil
			case "keys":
				if _, err := client.SendKeys(ctx, target, rest...); err != nil {
					return mustRex(env, err)
				}
				return nil
			case "stop":
				out, err := client.SendKeys(ctx, target, "escape")
				if err != nil {
					return mustRex(env, err)
				}
				_, err = fmt.Fprint(env.Stdout, out)
				return err
			case "kill":
				if err := client.CloseBlock(ctx, target); err != nil {
					// With --run, a block rex no longer has is already closed: record it so tick
					// stops listing it (azusachino/uta#29). Without --run the error stands.
					var ce *rex.CommandError
					if runSlug == "" || !errors.As(err, &ce) || ce.ExitCode != rexExitNotFound {
						return mustRex(env, err)
					}
					fmt.Fprintf(env.Stderr, "kill: %s is already closed; recording the close\n", target)
				}
				return recordBlockClose(env, runSlug, target)
			default:
				return fmt.Errorf("unknown talk verb: %s", verb)
			}
		},
	}
	if verb == "read" {
		cmd.Flags().BoolVar(&page, "page", false, "scroll the capture with q to quit, / to search (needs UTA_INTERACTIVE=1 and a terminal)")
	}
	if verb == "kill" {
		cmd.Flags().StringVar(&runSlug, "run", "", "autoloop run name: record the closed block in .tmp/<task>/run.jsonl")
	}
	return cmd
}

// rexExitNotFound is rex's exit code for a target it does not have (`rex block close`, 1.0.1).
const rexExitNotFound = 3

// recordBlockClose appends a `close` event so `uta loop tick` stops listing a block the lead killed.
// It is a no-op without --run, without a working run store, and for a block whose close the
// run log already records (azusachino/uta#34).
func recordBlockClose(env *cli.Env, runSlug, target string) error {
	if runSlug == "" {
		return nil
	}
	root := tryRoot(env)
	if root == "" {
		return nil
	}
	block := resolveCloseBlock(root, runSlug, target)
	jsonlPath, _ := looppkg.RecordPaths(root, runSlug)
	if events, err := looppkg.ReadRecordLog(jsonlPath); err == nil {
		for _, ev := range events {
			if ev.Kind == looppkg.KindClose && ev.Block == block {
				return nil
			}
		}
	}
	at := env.Clock().UTC().Format("2006-01-02T15:04:05.000Z")
	if _, err := looppkg.AppendRecordIfPresent(root, runSlug, looppkg.RecordEvent{
		V:     looppkg.RecordVersion,
		At:    at,
		Kind:  looppkg.KindClose,
		Block: block,
	}); err != nil {
		fmt.Fprintf(env.Stderr, "loop:kill-record-failed: %v\n", err)
	}
	return nil
}

// resolveCloseBlock resolves a kill target to the block ID the run log should record: the
// ledger's match first, then the run log's latest dispatch with that name, then the target
// itself. A reused lane name leaves several ledger rows under one label, so the dispatch
// events are what still knows which block the run dispatched last (azusachino/uta#34).
func resolveCloseBlock(root, runSlug, target string) string {
	if blocks, ok := looppkg.ReadBlocks(root, runSlug); ok {
		if rec, _, found := looppkg.ResolveBlock(blocks, target); found {
			return rec.ID
		}
	}
	jsonlPath, _ := looppkg.RecordPaths(root, runSlug)
	if events, err := looppkg.ReadRecordLog(jsonlPath); err == nil {
		for i := len(events) - 1; i >= 0; i-- {
			ev := events[i]
			if ev.Kind != looppkg.KindDispatch || ev.Block == "" {
				continue
			}
			if ev.Block == target || ev.Lane == target || runSlug+"-"+ev.Lane == target {
				return ev.Block
			}
		}
	}
	return target
}

func knownAgentName(invokedPath string) string {
	if invokedPath == "" {
		return ""
	}
	switch strings.ToLower(filepath.Base(invokedPath)) {
	case "agy", "claude", "pi":
		return strings.ToLower(filepath.Base(invokedPath))
	default:
		return ""
	}
}

func agentFromProcess(proc rex.Process) string {
	if proc.Child != nil {
		if a := knownAgentName(proc.Child.InvokedPath); a != "" {
			return a
		}
	}
	if proc.Foreground != nil {
		if a := knownAgentName(proc.Foreground.InvokedPath); a != "" {
			return a
		}
	}
	return ""
}

// terminalInfo reports the pane's directory and agent. known is false when the
// pane's directory could not be read: a caller must not substitute its own.
func terminalInfo(ctx context.Context, client *rex.Client, target string) (cwd, agent string, known bool) {
	proc, err := client.BlockProcess(ctx, target)
	if err == nil {
		if proc.Foreground != nil && proc.Foreground.Cwd != "" {
			cwd = proc.Foreground.Cwd
		} else if proc.Child != nil && proc.Child.Cwd != "" {
			cwd = proc.Child.Cwd
		}
		agent = agentFromProcess(proc)
	}
	return cwd, agent, cwd != ""
}

func terminalCwd(ctx context.Context, client *rex.Client, target string) string {
	cwd, _, _ := terminalInfo(ctx, client, target)
	return cwd
}
