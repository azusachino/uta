package loop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/agent"
	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/rex"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/tui"
	"github.com/spf13/cobra"
)

var (
	trustTimeout  = 10 * time.Second
	trustInterval = 200 * time.Millisecond
	idleGrace     = 5 * time.Second
	nonAlnumRe    = regexp.MustCompile(`[^a-zA-Z0-9]+`)
)

func toLoopProcess(p rex.Process) looppkg.RexProcess {
	var out looppkg.RexProcess
	if p.LastExit != nil {
		out.LastExit = &looppkg.RexExit{ExitCode: p.LastExit.ExitCode}
	}
	if p.Foreground != nil {
		out.Foreground = &looppkg.RexProgram{InvokedPath: p.Foreground.InvokedPath, Cwd: p.Foreground.Cwd}
	}
	if p.Child != nil {
		out.Child = &looppkg.RexProgram{InvokedPath: p.Child.InvokedPath, Cwd: p.Child.Cwd}
	}
	return out
}

func toLoopStatuses(recs []rex.ProgramStatus) []looppkg.RexStatus {
	out := make([]looppkg.RexStatus, len(recs))
	for i, r := range recs {
		out[i] = looppkg.RexStatus{ID: r.ID, State: r.State, App: r.App, Kind: r.Kind}
	}
	return out
}

func rexTerminals(ctx context.Context, env *cli.Env, client *rex.Client, runSlug string) ([]looppkg.Terminal, error) {
	list, _, err := rexTerminalsCount(ctx, env, client, runSlug)
	return list, err
}

// rexTerminalsCount also reports how many blocks it could not read, so a caller
// that draws the list can say so instead of quietly showing fewer rows.
func rexTerminalsCount(ctx context.Context, env *cli.Env, client *rex.Client, runSlug string) (list []looppkg.Terminal, skipped int, err error) {
	self := env.Getenv("REX_BLOCK")
	var recorded map[string]bool
	if runSlug != "" {
		wsRoot, rootErr := env.Root()
		if rootErr != nil {
			return nil, 0, rootErr
		}
		if blocks, ok := looppkg.ReadBlocks(wsRoot, runSlug); ok {
			recorded = make(map[string]bool, len(blocks))
			for _, b := range blocks {
				recorded[b.ID] = true
			}
		} else {
			fmt.Fprintf(env.Stderr, "board:no-run-record: no .tmp/%s/blocks; falling back to %s- prefix\n", runSlug, runSlug)
		}
	}

	blocks, err := client.ListBlocks(ctx)
	if err != nil {
		return nil, 0, mustRex(env, err)
	}

	list = make([]looppkg.Terminal, 0, len(blocks))
	for _, b := range blocks {
		if b.BlockID == self {
			continue
		}
		if b.CreatorName != "" && b.CreatorName != "com.superlogical.terminal" {
			continue
		}
		if runSlug != "" {
			if recorded != nil {
				if !recorded[b.BlockID] {
					continue
				}
			} else {
				if b.Label == nil || !strings.HasPrefix(*b.Label, runSlug+"-") {
					continue
				}
			}
		}
		proc, err := client.BlockProcess(ctx, b.BlockID)
		if err != nil {
			// One failed call must not make a working lane vanish: retry once, and
			// keep the block with an unknown state if it fails again, so a wait
			// treats it as still running rather than as gone.
			if proc, err = client.BlockProcess(ctx, b.BlockID); err != nil {
				skipped++
				list = append(list, looppkg.UnknownTerminal(b.BlockID, b.Label))
				continue
			}
		}
		recs, err := client.BlockProgramStatus(ctx, b.BlockID)
		if err != nil {
			if recs, err = client.BlockProgramStatus(ctx, b.BlockID); err != nil {
				skipped++
				list = append(list, looppkg.UnknownTerminal(b.BlockID, b.Label))
				continue
			}
		}
		list = append(list, looppkg.RexTerminal(b.BlockID, b.Label, toLoopProcess(proc), toLoopStatuses(recs)))
	}
	// A live block whose status already claims the turn is over may still be
	// working on its own background task, and only its screen says so.
	for i := range list {
		if !looppkg.NeedsScreenToDecideLiveness(list[i]) {
			continue
		}
		screen, err := client.Capture(ctx, list[i].Address)
		if err != nil {
			// The row is on screen; only its liveness hint is missing, so it is
			// not counted as an unreadable block.
			continue
		}
		list[i].PausedOnBg = looppkg.PausedOnBackgroundTask(screen)
	}
	return list, skipped, nil
}

func boardCommand(env *cli.Env) *cobra.Command {
	var (
		asJSON   bool
		runSlug  string
		live     bool
		interval time.Duration
	)
	cmd := &cobra.Command{
		Use:   "board",
		Short: "List blocks, dialogs, and stalls for a run",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if runSlug == "" {
				if _, err := needRex(env); err != nil {
					return err
				}
			}
			client := newRexClient(env)
			list, skipped, err := rexTerminalsCount(c.Context(), env, client, runSlug)
			if err != nil {
				return err
			}
			if asJSON {
				return cli.WriteJSON(env.Stdout, list)
			}
			if live && tui.Interactive(env) {
				// The view owns the screen, so diagnostics are collected rather than
				// printed through a redraw, and a failure keeps its text. Each read
				// gets its own copy of the environment, so two reads cannot share a
				// buffer.
				fetch := func(ctx context.Context) ([]looppkg.Terminal, int, error) {
					var notes bytes.Buffer
					quiet := *env
					quiet.Stderr = &notes
					rows, unread, err := rexTerminalsCount(ctx, &quiet, client, runSlug)
					if err != nil {
						return nil, 0, errText(err, &notes)
					}
					return rows, unread, nil
				}
				return tui.Run(env, newBoardModel(fetch, interval, list, skipped, tui.NewChrome(env), runSlug))
			}
			if skipped > 0 {
				fmt.Fprintf(env.Stderr, "board: %d block(s) unreadable this pass\n", skipped)
			}
			_, err = fmt.Fprintln(env.Stdout, looppkg.RenderBoard(list))
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output board rows as JSON")
	cmd.Flags().StringVar(&runSlug, "run", "", "autoloop run name")
	cmd.Flags().BoolVar(&live, "live", false, "refresh until q, when UTA_INTERACTIVE is set and both streams are terminals; otherwise print once")
	cmd.Flags().DurationVar(&interval, "interval", defaultBoardInterval, "refresh interval for --live")
	return cmd
}

func nameTabs(ctx context.Context, client *rex.Client, selfBlock, runSlug, blockID, label string) {
	blocks, err := client.ListBlocks(ctx)
	if err != nil {
		return
	}
	windows, err := client.ListWindows(ctx)
	if err != nil {
		return
	}
	windowOf := make(map[string]string, len(blocks))
	windowCount := make(map[string]int, len(blocks))
	for _, b := range blocks {
		if b.WindowID != "" {
			windowOf[b.BlockID] = b.WindowID
			windowCount[b.WindowID]++
		}
	}
	windowLabel := make(map[string]string, len(windows))
	for _, w := range windows {
		if w.Label != nil {
			windowLabel[w.WindowID] = *w.Label
		}
	}

	own := windowOf[blockID]
	if own != "" && windowCount[own] == 1 {
		_ = client.RenameWindow(ctx, own, label)
	}
	lead := windowOf[selfBlock]
	if lead != "" && lead != own && looppkg.IsDefaultWindowLabel(windowLabel[lead]) {
		_ = client.RenameWindow(ctx, lead, "lead: "+runSlug)
	}
}

func dispatchCommand(env *cli.Env) *cobra.Command {
	var (
		runSlug    string
		name       string
		cwd        string
		cliName    string
		model      string
		effort     string
		allowStale bool
	)
	cmd := &cobra.Command{
		Use:   "dispatch <role> <task...>",
		Short: "Start an agent role from .agents/agents/ in a rex block",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			var role, task string
			if len(args) > 0 {
				role = args[0]
			}
			if len(args) > 1 {
				task = strings.Join(args[1:], " ")
			}
			if role == "" || task == "" || name == "" || runSlug == "" {
				fmt.Fprintln(env.Stderr, `dispatch needs a role, a task, --name and --run: uta loop dispatch writer "<task>" --run beta-15 --name w1 --cwd vendor/beta`)
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			self, err := needRex(env)
			if err != nil {
				return err
			}
			wsRoot, err := env.Root()
			if err != nil {
				return err
			}
			full := looppkg.RunName(runSlug, name)
			roleFile := filepath.Join(wsRoot, ".agents", "agents", role+".md")
			roleBytes, err := os.ReadFile(roleFile)
			if err != nil {
				fmt.Fprintf(env.Stderr, "no role template %s\n", roleFile)
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			tpl, err := looppkg.ParseTemplate(string(roleBytes))
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
			command, err := tpl.Resolve(looppkg.ResolveOptions{
				Runner: cliName,
				Model:  model,
				Effort: effort,
			})
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
			if blocks, _ := looppkg.ReadBlocks(wsRoot, runSlug); blocks != nil {
				if err := looppkg.CheckReviewsFamily(wsRoot, blocks, role, command, tpl.Reviews); err != nil {
					return &cli.ExitError{Code: cli.ExitUsage, Err: err}
				}
			}
			argv, err := looppkg.LaunchArgvWithShell(command, looppkg.ExpandRole(tpl.Body, wsRoot)+"\n\n"+task, looppkg.DefaultShell(nil))
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}

			launchCwd := cwd
			if launchCwd == "" {
				launchCwd, err = os.Getwd()
				if err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
			}

			runner := env.Runner
			if runner == nil {
				runner = sys.ExecRunner{}
			}
			ctx := c.Context()
			if err := checkSignedIn(ctx, env, runner, command); err != nil {
				return err
			}
			staleStatus, staleErr := checkStaleCheckout(ctx, env, runner, wsRoot, "workstation root ("+wsRoot+")", "git merge --ff-only origin/main", allowStale)
			if staleErr != nil {
				return staleErr
			}

			client := newRexClient(env)
			id, err := agent.Start(ctx, client, full, launchCwd, argv)
			if err != nil {
				return mustRex(env, err)
			}

			at := env.Clock().UTC().Format("2006-01-02T15:04:05.000Z")
			if err := looppkg.RecordBlock(wsRoot, runSlug, looppkg.BlockRecord{
				ID:    id,
				Label: full,
				Role:  role,
				Model: looppkg.ModelOf(command),
				At:    at,
			}); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if _, recErr := looppkg.AppendRecordIfPresent(wsRoot, runSlug, looppkg.RecordEvent{
				V:     looppkg.RecordVersion,
				At:    at,
				Kind:  looppkg.KindDispatch,
				Lane:  name,
				Role:  role,
				Model: looppkg.ModelOf(command),
				Block: id,
				Cwd:   launchCwd,
			}); recErr != nil {
				fmt.Fprintf(env.Stderr, "loop:dispatch-record-failed: %v\n", recErr)
			}
			if allowStale && staleStatus.Known && staleStatus.Behind > 0 {
				_ = looppkg.LogAllowStaleAt(wsRoot, runSlug, id, staleStatus.Head, at)
			}
			nameTabs(ctx, client, self, runSlug, id, looppkg.TabLabel(runSlug, full, role, command))

			blocked := autoTrustFirstScreen(ctx, env, client, wsRoot, runSlug, id, looppkg.CliOf(command), launchCwd)

			var notes []string
			if cliName != "" {
				notes = append(notes, "cli "+cliName)
			}
			if model != "" {
				notes = append(notes, "model "+model)
			}
			if effort != "" {
				notes = append(notes, "effort "+effort)
			}
			overrideNote := ""
			if len(notes) > 0 {
				overrideNote = ", " + strings.Join(notes, ", ")
			}
			if _, err := fmt.Fprintf(env.Stdout, "%s started as %s (rex, %s.md%s)\n", id, full, role, overrideNote); err != nil {
				return err
			}
			if blocked {
				fmt.Fprintln(env.Stderr, trustDialogLine(id, looppkg.CliOf(command), launchCwd))
				return &cli.ExitError{Code: cli.ExitStop}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&runSlug, "run", "", "autoloop run name")
	cmd.Flags().StringVar(&name, "name", "", "lane name (prefixed with <run>-)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory for the block")
	cmd.Flags().StringVar(&cliName, "cli", "", "select a runner from the role template's runners map")
	cmd.Flags().StringVar(&model, "model", "", "override the runner's --model")
	cmd.Flags().StringVar(&effort, "effort", "", "override the runner's effort/thinking level")
	cmd.Flags().BoolVar(&allowStale, "allow-stale", false, "allow dispatching when the workstation root is behind origin/main")
	return cmd
}

// autoTrustFirstScreen accepts a folder-trust dialog on a recorded lane's first screen. It
// reports true when the window ends with a dialog still on screen that was not accepted, so
// dispatch can hand it to the owner. The watching itself is agent.TrustFirstScreen.
func autoTrustFirstScreen(ctx context.Context, env *cli.Env, client *rex.Client, wsRoot, runSlug, blockID, cliBin, cwd string) bool {
	return agent.TrustFirstScreen(ctx, client, blockID, cliBin, cwd, agent.TrustOptions{
		Trusted:  looppkg.ReadLanes(wsRoot, runSlug),
		Window:   trustTimeout,
		Interval: trustInterval,
		OnAccept: func() {
			at := env.Clock().UTC().Format("2006-01-02T15:04:05.000Z")
			_ = looppkg.LogEventAt(wsRoot, blockID, "auto-trust", at)
		},
	})
}

// trustDialogLine is the message for a folder-trust dialog nobody answered. dispatch prints
// it to stderr and wait prints it as its result.
func trustDialogLine(blockID, cliBin, cwd string) string {
	return agent.TrustDialogLine(blockID, cliBin, cwd)
}

func bgCommand(env *cli.Env) *cobra.Command {
	var (
		name    string
		runSlug string
		wait    bool
	)
	cmd := &cobra.Command{
		Use:   "bg [--name <n>] [--run <r>] [--wait] -- <cmd...>",
		Short: "Start a long command in a background --keep-open rex block",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				fmt.Fprintln(env.Stderr, "bg needs a command: uta loop bg --name check -- make check")
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			// Outside rex, `bg --wait` runs the command directly and returns its exit code
			// so callers never need `if [ -n "$REX_BLOCK" ]` wrappers around gates.
			if wait && os.Getenv("REX_BLOCK") == "" {
				runner := env.Runner
				if runner == nil {
					runner = sys.ExecRunner{}
				}
				res, err := runner.Run(c.Context(), sys.Cmd{
					Name:   args[0],
					Args:   args[1:],
					Stdout: env.Stdout,
					Stderr: env.Stderr,
				})
				if res.Stdout != "" {
					_, _ = fmt.Fprint(env.Stdout, res.Stdout)
				}
				if res.Stderr != "" {
					_, _ = fmt.Fprint(env.Stderr, res.Stderr)
				}
				if err != nil {
					var exitErr *sys.ExitError
					if errors.As(err, &exitErr) {
						return &cli.ExitError{Code: exitErr.ExitCode}
					}
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				return nil
			}
			self, err := needRex(env)
			if err != nil {
				return err
			}
			wsRoot, err := env.Root()
			if err != nil {
				return err
			}
			// A worker's gate without --run joins the run that dispatched the worker, so the
			// lead's board and prune --run see it (azusachino/uta#29).
			if runSlug == "" {
				runSlug = looppkg.DispatchedRun(wsRoot, self)
			}
			base := name
			if base == "" {
				slug := nonAlnumRe.ReplaceAllString(args[0], "-")
				if len(slug) > 24 {
					slug = slug[:24]
				}
				base = slug
			}
			terminal := base
			if runSlug != "" {
				terminal = looppkg.RunName(runSlug, base)
			}
			cwd, err := os.Getwd()
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}

			client := newRexClient(env)
			ctx := c.Context()
			id, err := client.RunBlock(ctx, rex.RunBlockOptions{
				Label:    terminal,
				Cwd:      cwd,
				KeepOpen: true,
				Args:     args,
			})
			if err != nil {
				return mustRex(env, err)
			}
			// A block without --run is recorded under its session, so prune --session can close
			// what one session left open.
			recordRun := runSlug
			if recordRun == "" {
				recordRun = sessionRun(self)
			}
			at := env.Clock().UTC().Format("2006-01-02T15:04:05.000Z")
			if err := looppkg.RecordBlock(wsRoot, recordRun, looppkg.BlockRecord{
				ID:    id,
				Label: terminal,
				Role:  "bg",
				Model: "-",
				At:    at,
			}); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if runSlug != "" {
				nameTabs(ctx, client, self, runSlug, id, looppkg.TabLabel(runSlug, terminal, "bg", args[0]))
			}
			if _, err := fmt.Fprintf(env.Stdout, "%s started as %s: %s\n", id, terminal, strings.Join(args, " ")); err != nil {
				return err
			}
			if !wait {
				return nil
			}
			return waitAndSettle(ctx, env, client, id)
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "terminal name")
	cmd.Flags().StringVar(&runSlug, "run", "", "autoloop run name")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the command, print its last lines, save a failing screen to .tmp/loop/gates/, close the block, and exit with its code")
	return cmd
}

// sessionRun names the ledger that records a session's bg blocks started without --run: the
// lead's own block ID, made safe for a directory name.
func sessionRun(self string) string {
	return "session-" + strings.Trim(nonAlnumRe.ReplaceAllString(self, "-"), "-")
}

// bgTailLines is how much of a finished block's screen bg --wait prints.
const bgTailLines = 20

// gateScreenDir is where a failing gate's full screen is kept, under the workstation root. A
// worker runs every gate as `uta loop bg --wait`, so a failing one must leave no window behind:
// the caller already has the exit code and the tail, and the file holds the rest.
const gateScreenDir = ".tmp/loop/gates"

// waitAndSettle waits for a bg block's command, prints the tail of its screen, and closes the
// block. A passing block closes with `<id> exited 0; block closed`; a failing one has its full
// screen saved to a file, then closes with `<id> exited <n>; block closed; screen saved to
// <path>`. The returned exit code is the command's own, as heavy's is. When the screen cannot be
// captured or saved the block stays open, because the file is the only copy left.
func waitAndSettle(ctx context.Context, env *cli.Env, client *rex.Client, id string) error {
	code, err := client.WaitBlock(ctx, id)
	if err != nil {
		return mustRex(env, err)
	}
	return settleBlock(ctx, env, client, id, code)
}

// settleBlock prints, saves and closes a block whose command has exited with code.
func settleBlock(ctx context.Context, env *cli.Env, client *rex.Client, id string, code int) error {
	screen, screenErr := client.Capture(ctx, id)
	if screenErr == nil {
		lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
		if len(lines) > bgTailLines {
			lines = lines[len(lines)-bgTailLines:]
		}
		fmt.Fprintln(env.Stdout, strings.Join(lines, "\n"))
	}
	if code == 0 {
		if err := client.CloseBlock(ctx, id); err != nil {
			return mustRex(env, err)
		}
		_, err := fmt.Fprintf(env.Stdout, "%s exited 0; block closed\n", id)
		return err
	}
	path, saveErr := saveGateScreen(env, id, screen, screenErr)
	if saveErr != nil {
		fmt.Fprintf(env.Stderr, "%s exited %d; block kept open: %v; read it with uta loop read %s, then uta loop kill %s\n", id, code, saveErr, id, id)
		return &cli.ExitError{Code: code}
	}
	if err := client.CloseBlock(ctx, id); err != nil {
		// The screen is already on disk, so the caller's code is still the answer, and the
		// block left open is not lost evidence.
		fmt.Fprintf(env.Stderr, "%s exited %d; screen saved to %s; closing the block failed: %v\n", id, code, path, err)
		return &cli.ExitError{Code: code}
	}
	fmt.Fprintf(env.Stderr, "%s exited %d; block closed; screen saved to %s\n", id, code, path)
	return &cli.ExitError{Code: code}
}

// saveGateScreen writes a failing block's full screen under the workstation root and returns the
// path. A capture that failed is an error rather than an empty file: an empty log would say the
// screen was blank.
func saveGateScreen(env *cli.Env, id, screen string, screenErr error) (string, error) {
	if screenErr != nil {
		return "", fmt.Errorf("screen capture failed: %w", screenErr)
	}
	root, err := env.Root()
	if err != nil {
		return "", fmt.Errorf("no workstation root to save it to: %w", err)
	}
	dir := filepath.Join(root, gateScreenDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating %s failed: %w", dir, err)
	}
	path := filepath.Join(dir, gateScreenName(id))
	if !strings.HasSuffix(screen, "\n") {
		screen += "\n"
	}
	if err := os.WriteFile(path, []byte(screen), 0o644); err != nil {
		return "", fmt.Errorf("writing %s failed: %w", path, err)
	}
	return path, nil
}

// gateScreenName turns a block id into a file name. A block id is `block:<hex>`, and the only
// characters that must not reach a path are the separators.
func gateScreenName(id string) string {
	safe := strings.ReplaceAll(id, "/", "-")
	safe = strings.ReplaceAll(safe, "\\", "-")
	return safe + ".log"
}
