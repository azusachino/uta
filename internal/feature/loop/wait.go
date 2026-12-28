package loop

import (
	"bufio"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/azusachino/uta/internal/agent"
	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/rex"
	"github.com/spf13/cobra"
)

var positiveIntRe = regexp.MustCompile(`^[1-9][0-9]*$`)

// pausedOnBackgroundTask answers whether a block's own background task still runs.
// A pi worker ends its turn while that task keeps going, so its status says done
// (or idle) while the work continues, and the footer is the only evidence left.
// without this, wait reports STALL and the lead nudges a working lane.
func pausedOnBackgroundTask(ctx context.Context, client *rex.Client, block string) bool {
	if block == "" {
		return false
	}
	screen, err := client.Capture(ctx, block)
	if err != nil {
		return false
	}
	return looppkg.PausedOnBackgroundTask(screen)
}

// trustBlocked finds a watched block that has no program status yet but shows an agent's
// folder-trust dialog. Such a block sits on the dialog and reports nothing, so wait returns
// its message instead of waiting on it.
func trustBlocked(ctx context.Context, client *rex.Client, terminals []looppkg.Terminal, watched map[string]bool) (string, bool) {
	for _, t := range terminals {
		if !watched[t.Address] || (t.Status != nil && t.Status.State != "") {
			continue
		}
		screen, err := client.Capture(ctx, t.Address)
		if err != nil {
			continue
		}
		for _, cliBin := range []string{"claude", "agy"} {
			if looppkg.IsFolderTrustDialog(cliBin, screen) {
				return trustDialogLine(t.Address, cliBin, t.Cwd), true
			}
		}
	}
	return "", false
}

// agentTurnPoll is how often a block wait reads the block's program status.
var agentTurnPoll = 5 * time.Second

// waitOnBlock waits for a block's command to exit or, when the block runs an interactive agent,
// for the agent's turn to end. An agent never exits by itself, so waiting only for the exit
// outlives the work forever. The agent's block stays open: its session is still usable.
func waitOnBlock(ctx context.Context, env *cli.Env, client *rex.Client, id string) error {
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	type exit struct {
		code int
		err  error
	}
	exited := make(chan exit, 1)
	go func() {
		code, err := client.WaitBlock(watchCtx, id)
		exited <- exit{code, err}
	}()

	turnOver := make(chan struct{})
	go func() {
		// A rex error here only ends this watch: the exit wait reports it.
		for agent.WaitSettled(watchCtx, client, id, agentTurnPoll) == nil {
			if !pausedOnBackgroundTask(watchCtx, client, id) {
				close(turnOver)
				return
			}
		}
	}()

	select {
	case e := <-exited:
		if e.err != nil {
			return mustRex(env, e.err)
		}
		return settleBlock(ctx, env, client, id, e.code)
	case <-turnOver:
		_, err := fmt.Fprintf(env.Stdout, "%s: %s; the agent's turn is over and its block stays open: uta loop read %s, then uta loop kill %s\n", id, agentState(ctx, client, id), id, id)
		return err
	}
}

// agentState is the block's program status as the board writes it, such as pi:done.
func agentState(ctx context.Context, client *rex.Client, id string) string {
	recs, err := client.BlockProgramStatus(ctx, id)
	if err != nil {
		return "unknown"
	}
	for _, r := range recs {
		if r.State != "" {
			return r.App + ":" + r.State
		}
	}
	return "unknown"
}

type idleExpiry struct {
	block  string
	seq    int
	reason string
}

func waitCommand(env *cli.Env) *cobra.Command {
	var (
		timeout string
		runSlug string
	)
	cmd := &cobra.Command{
		Use:   "wait [<block-id>]",
		Short: "Wait for the next watched block to stop working or a check-in timeout",
		Long: `Wait for the next watched block to stop working or a check-in timeout.

With a block ID, wait instead for that block's command to exit, as bg --wait does:
print the last lines of its screen, then close the block. A passing block prints
<id> exited 0; block closed. A failing one keeps its full screen in
<root>/.tmp/loop/gates/<block-id>.log, closes the block and prints
<id> exited <n>; block closed; screen saved to <path> on stderr, so no window
is left behind; when the screen cannot be captured or saved the block stays open
and says why. Either way it exits with the command's own code. A block running an
interactive agent never exits, so the wait ends with the agent's turn instead: it
prints <id>: <app>:<state>, exits 0 and leaves the block open. A block wait takes
neither --run nor --timeout.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 1 {
				if runSlug != "" || c.Flags().Changed("timeout") {
					fmt.Fprintln(env.Stderr, "wait <block-id> takes neither --run nor --timeout: uta loop wait <block-id>")
					return &cli.ExitError{Code: cli.ExitUsage}
				}
				if _, err := needRex(env); err != nil {
					return err
				}
				return waitOnBlock(c.Context(), env, newRexClient(env), args[0])
			}
			if !positiveIntRe.MatchString(timeout) {
				fmt.Fprintf(env.Stderr, "wait:bad-timeout: --timeout must be a positive integer of seconds (got %q)\n", timeout)
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			seconds, err := strconv.Atoi(timeout)
			if err != nil || seconds <= 0 {
				fmt.Fprintf(env.Stderr, "wait:bad-timeout: --timeout must be a positive integer of seconds (got %q)\n", timeout)
				return &cli.ExitError{Code: cli.ExitUsage}
			}

			self, err := needRex(env)
			if err != nil {
				return err
			}
			client := newRexClient(env)
			waitCtx, cancelWait := context.WithCancel(c.Context())
			defer cancelWait()

			rc, waitFn, err := client.Events(waitCtx, self)
			if err != nil {
				return mustRex(env, err)
			}

			linesCh := make(chan string, 16)
			scanDone := make(chan struct{})
			go func() {
				defer close(scanDone)
				defer close(linesCh)
				scanner := bufio.NewScanner(rc)
				scanner.Buffer(make([]byte, 64*1024), 1024*1024)
				for scanner.Scan() {
					select {
					case linesCh <- scanner.Text():
					case <-waitCtx.Done():
						return
					}
				}
			}()

			stopStream := func() {
				cancelWait()
				_ = rc.Close()
				<-scanDone
				if waitFn != nil {
					_ = waitFn()
				}
			}

			finish := func(code int, msg string) error {
				stopStream()
				if _, wErr := fmt.Fprintln(env.Stdout, msg); wErr != nil {
					return wErr
				}
				if code != cli.ExitOK {
					return &cli.ExitError{Code: code}
				}
				return nil
			}

			overall := time.NewTimer(time.Duration(seconds) * time.Second)
			defer overall.Stop()

			// Wait for the subscription's own client_connected line before snapshotting the board.
			select {
			case _, ok := <-linesCh:
				if !ok {
					return finish(cli.ExitUsage, "rex events ended")
				}
			case <-overall.C:
				return finish(cli.ExitOK, "timeout: a check-in — read the board, then wait again")
			case <-c.Context().Done():
				return finish(cli.ExitFail, "rex events ended")
			}

			var listed []looppkg.Terminal
			snapshotWatched := func() (map[string]string, map[string]bool, error) {
				terminals, err := rexTerminals(waitCtx, env, client, runSlug)
				if err != nil {
					return nil, nil, err
				}
				listed = terminals
				names := make(map[string]string)
				watched := make(map[string]bool)
				for _, t := range terminals {
					if !looppkg.IsWorking(t) {
						continue
					}
					label := t.Address
					if t.Name != nil && *t.Name != "" {
						label = *t.Name
					}
					names[t.Address] = label
					watched[t.Address] = true
				}
				return names, watched, nil
			}

			names, watched, err := snapshotWatched()
			if err != nil {
				stopStream()
				return err
			}
			if line, ok := trustBlocked(waitCtx, client, listed, watched); ok {
				return finish(cli.ExitStop, line)
			}
			if len(watched) == 0 {
				stallTimer := time.NewTimer(idleGrace)
			stallWait:
				for {
					select {
					case <-stallTimer.C:
						break stallWait
					case _, ok := <-linesCh:
						if !ok {
							stallTimer.Stop()
							return finish(cli.ExitUsage, "rex events ended")
						}
					case <-overall.C:
						stallTimer.Stop()
						return finish(cli.ExitOK, "timeout: a check-in — read the board, then wait again")
					case <-c.Context().Done():
						stallTimer.Stop()
						return finish(cli.ExitFail, "rex events ended")
					}
				}
				names, watched, err = snapshotWatched()
				if err != nil {
					stopStream()
					return err
				}
				if len(watched) == 0 {
					return finish(cli.ExitStop, "STALL: nothing is working — settle the board instead of waiting")
				}
			}

			doneCh := make(chan struct{})
			defer close(doneCh)
			idleSeq := make(map[string]int)
			idleTimers := make(map[string]*time.Timer)
			defer func() {
				for _, t := range idleTimers {
					t.Stop()
				}
			}()
			idleCh := make(chan idleExpiry, 16)

			for {
				select {
				case line, ok := <-linesCh:
					if !ok {
						return finish(cli.ExitUsage, "rex events ended")
					}
					ev := looppkg.ParseNewsEvent(line, watched)
					if ev == nil {
						continue
					}
					idleSeq[ev.Block]++
					if t, exists := idleTimers[ev.Block]; exists {
						t.Stop()
						delete(idleTimers, ev.Block)
					}

					if ev.Kind == "closed" || ev.Kind == "exit" {
						return finish(cli.ExitOK, fmt.Sprintf("%s: %s", names[ev.Block], ev.Reason))
					}
					if ev.Kind != "status" || ev.State == "working" || ev.State == "running" {
						continue
					}
					seq := idleSeq[ev.Block]
					blockID := ev.Block
					reason := ev.Reason
					idleTimers[blockID] = time.AfterFunc(idleGrace, func() {
						select {
						case idleCh <- idleExpiry{block: blockID, seq: seq, reason: reason}:
						case <-doneCh:
						}
					})

				case expired := <-idleCh:
					if idleSeq[expired.block] != expired.seq {
						continue
					}
					if pausedOnBackgroundTask(waitCtx, client, expired.block) {
						continue
					}
					return finish(cli.ExitOK, fmt.Sprintf("%s: %s", names[expired.block], expired.reason))

				case <-overall.C:
					return finish(cli.ExitOK, "timeout: a check-in — read the board, then wait again")

				case <-c.Context().Done():
					return finish(cli.ExitFail, "rex events ended")
				}
			}
		},
	}
	cmd.Flags().StringVar(&timeout, "timeout", "180", "check-in timeout in seconds")
	cmd.Flags().StringVar(&runSlug, "run", "", "autoloop run name")
	return cmd
}
