package loop

import (
	"fmt"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/rex"
	"github.com/azusachino/uta/internal/tui"
	"github.com/spf13/cobra"
)

// rexTerminalCreator is the only block creator prune may close: a rex terminal block.
const rexTerminalCreator = "com.superlogical.terminal"

func pruneCommand(env *cli.Env) *cobra.Command {
	var (
		runSlug string
		session bool
		apply   bool
	)
	cmd := &cobra.Command{
		Use:   "prune --run <task> | --session [--apply]",
		Short: "Close this run's or this session's finished blocks; a dry run unless --apply",
		Long: `Close the blocks this run started that are no longer working.

prune reads .tmp/<task>/blocks and the rex board, and closes only blocks recorded
for this run whose program exited or whose status is done, idle or finished.

--session does the same for the bg blocks this session started without --run,
which bg records under the session of the lead's block (REX_BLOCK).

It never closes the lead's own block (REX_BLOCK), a block recorded with role lead,
a block in a working state, or a window this run did not open.

With --run, a live block the run dispatched less than 2 minutes ago is listed as
skipped (dispatched <n>s ago) instead of closed: a fresh block reports no status
until its agent's first one, so it looks settled while it is only starting. Every
block prune closes is also appended to run.jsonl as a close event, as kill --run
does, so tick and the log agree.

Without --apply it prints what it would close and closes nothing.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if (runSlug == "") == !session {
				fmt.Fprintln(env.Stderr, "prune needs a run or the session: uta loop prune --run <task> | --session [--apply]")
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			self, err := needRex(env)
			if err != nil {
				return err
			}
			if session {
				runSlug = sessionRun(self)
			}
			wsRoot, err := env.Root()
			if err != nil {
				return err
			}
			blocks, ok := looppkg.ReadBlocks(wsRoot, runSlug)
			if !ok {
				fmt.Fprintf(env.Stderr, "prune:no-run-record: no .tmp/%s/blocks; nothing to close\n", runSlug)
				return printPrune(env, nil, apply)
			}

			ctx := c.Context()
			client := newRexClient(env)
			listed, err := client.ListBlocks(ctx)
			if err != nil {
				return mustRex(env, err)
			}
			board := make(map[string]rex.Block, len(listed))
			for _, b := range listed {
				board[b.BlockID] = b
			}

			rows := make([]looppkg.PruneRow, 0, len(blocks))
			// With --run, a block's dispatch event dates it; --session has no run log, so
			// nothing is held back there.
			var dispatched map[string]time.Time
			if !session {
				dispatched, _ = looppkg.LatestDispatchTimes(wsRoot, runSlug)
			}
			now := env.Clock().UTC()
			for _, rec := range blocks {
				if rec.ID == self || rec.Role == "lead" {
					continue
				}
				b, found := board[rec.ID]
				if !found {
					continue
				}
				if b.CreatorName != "" && b.CreatorName != rexTerminalCreator {
					continue
				}
				proc, err := client.BlockProcess(ctx, rec.ID)
				if err != nil {
					continue
				}
				records, err := client.BlockProgramStatus(ctx, rec.ID)
				if err != nil {
					records = nil
				}
				terminal := looppkg.RexTerminal(rec.ID, b.Label, toLoopProcess(proc), toLoopStatuses(records))
				state, settled := looppkg.PruneState(terminal)
				if !settled {
					continue
				}
				label := rec.Label
				if b.Label != nil && *b.Label != "" {
					label = *b.Label
				}
				if age, fresh := looppkg.DispatchAge(terminal, dispatched[rec.ID], now, looppkg.PruneDispatchGrace); fresh {
					rows = append(rows, looppkg.PruneRow{
						ID:      rec.ID,
						Label:   label,
						State:   fmt.Sprintf("skipped (dispatched %ds ago)", int(age.Seconds())),
						Skipped: true,
					})
					continue
				}
				rows = append(rows, looppkg.PruneRow{ID: rec.ID, Label: label, State: state})
			}

			// List first, then ask, then close: a confirmation can only be
			// answered by someone who has seen what would go.
			if apply && looppkg.PruneCount(rows) > 0 && tui.Interactive(env) {
				if err := printPrune(env, rows, false); err != nil {
					return err
				}
				if err := tui.RunConfirm(env, fmt.Sprintf("close these %d block(s)?", looppkg.PruneCount(rows)), nil); err != nil {
					return err
				}
			}
			if apply {
				// The close event goes with the close, not after the whole pass, so a
				// failure part-way leaves the run log naming exactly what was closed.
				recordRun := ""
				if !session {
					recordRun = runSlug
				}
				var done []looppkg.PruneRow
				for _, row := range rows {
					if row.Skipped {
						continue
					}
					if err := client.CloseBlock(ctx, row.ID); err != nil {
						// Report only the blocks before the failure: the rest were
						// never tried, and saying otherwise is a false record.
						if printErr := printPrune(env, done, true); printErr != nil {
							return printErr
						}
						fmt.Fprintf(env.Stderr, "prune:close-failed: %s %s\n", row.ID, row.Label)
						return mustRex(env, err)
					}
					if err := recordBlockClose(env, recordRun, row.ID); err != nil {
						return err
					}
					done = append(done, row)
				}
			}
			return printPrune(env, rows, apply)
		},
	}
	cmd.Flags().StringVar(&runSlug, "run", "", "autoloop run name")
	cmd.Flags().BoolVar(&session, "session", false, "the bg blocks this session started without --run")
	cmd.Flags().BoolVar(&apply, "apply", false, "close the blocks instead of only listing them")
	return cmd
}

func printPrune(env *cli.Env, rows []looppkg.PruneRow, applied bool) error {
	_, err := fmt.Fprint(env.Stdout, looppkg.RenderPrune(rows, applied))
	return err
}
