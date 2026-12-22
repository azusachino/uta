// Package runner implements `uta runner`: the always-on loop that polls GitHub
// for issues the owner started, claims them, and carries each one through lane,
// gate and landing by the recorded state machine.
package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/gate"
	runnercore "github.com/azusachino/uta/internal/runner"
	"github.com/azusachino/uta/internal/table"
	"github.com/spf13/cobra"
)

// defaults for the one required flag-valued knob.
const (
	defaultInterval = 60 * time.Second
	stateDirName    = "uta"
)

// Command builds the `uta runner` command group.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "runner",
		Short: "Poll GitHub for run labels and work them by rule",
		Long: `Poll the repos runner.toml enables, claim the issues the start_actor started, and
carry each run through one pi lane, one independent gate and the landing verbs.

start_actor names the one GitHub login whose run label starts a run; UTA_RUNNER_AUTHORS
adds logins whose issues may also ask for one. Everything the runner decides is a
rule over runner.jsonl, and the landing verbs are uta's own, so the policy is
read in one place.`,
	}
	cmd.AddCommand(onceCommand(env))
	cmd.AddCommand(startCommand(env))
	cmd.AddCommand(statusCommand(env))
	return cmd
}

// options are the inputs every runner verb shares.
type options struct {
	configPath   string
	platformPath string
	stateDir     string
}

// bind adds the shared flags.
func (o *options) bind(cmd *cobra.Command) {
	cmd.Flags().StringVar(&o.configPath, "config", "", "runner.toml path (default: $XDG_CONFIG_HOME/uta/runner.toml, then <root>/.config/uta/runner.toml)")
	cmd.Flags().StringVar(&o.platformPath, "platform", "", "platform.toml path (default: workstation root)")
	cmd.Flags().StringVar(&o.stateDir, "state-dir", "", "runner state directory (default: ~/.local/state/uta)")
}

// dir resolves the state directory, which holds runs/<run_id>/runner.jsonl.
func (o *options) dir(env *cli.Env) (string, error) {
	if o.stateDir != "" {
		return o.stateDir, nil
	}
	home := env.Getenv("HOME")
	if home == "" {
		detected, err := os.UserHomeDir()
		if err != nil {
			return "", &cli.ExitError{Code: cli.ExitUsage, Err: errors.New("cannot find the state directory; pass --state-dir")}
		}
		home = detected
	}
	return filepath.Join(home, ".local", "state", stateDirName), nil
}

// daemon builds the runner from the shared flags, wired to env's side effects.
func (o *options) daemon(env *cli.Env) (*runnercore.Daemon, error) {
	config, catalog, err := gate.Inputs(env, o.configPath, o.platformPath)
	if err != nil {
		return nil, err
	}
	stateDir, err := o.dir(env)
	if err != nil {
		return nil, err
	}
	d := runnercore.NewDaemon(config, catalog, env.Runner, stateDir)
	d.ConfigPath, d.PlatformPath = o.configPath, o.platformPath
	d.ModelsJSON = env.Getenv("UTA_RUNNER_MODELS")
	d.Authors = env.Getenv("UTA_RUNNER_AUTHORS")
	d.Now = env.Clock
	d.Logf = func(format string, args ...any) {
		_, _ = fmt.Fprintf(env.Stderr, "runner: "+format+"\n", args...)
	}
	if binary, err := os.Executable(); err == nil {
		d.UtaBinary = binary
	}
	// The landing verbs resolve their checkout from the workstation root, which is
	// not necessarily this process's working directory.
	if root, err := env.Root(); err == nil {
		d.Root = root
		d.UtaEnv = []string{"UTA_ROOT=" + root}
	}
	return d, nil
}

// requireStartActor refuses to start work when runner.toml names no start_actor.
// Without one, no run label names the actor allowed to ask for a run, so a tick
// could only poll and claim nothing; saying so is a usage error, not a silence.
func requireStartActor(d *runnercore.Daemon) error {
	if d.Config != nil && strings.TrimSpace(d.Config.StartActor) != "" {
		return nil
	}
	return &cli.ExitError{Code: cli.ExitUsage, Err: errors.New(
		"runner.toml must set start_actor: the GitHub login whose run label starts a run")}
}

func onceCommand(env *cli.Env) *cobra.Command {
	var o options
	var dryRun, asJSON bool
	cmd := &cobra.Command{
		Use:   "once",
		Short: "Reconcile, claim and advance one run, then exit",
		Long: `Run one step of the loop: reconcile the in-flight runs, claim what the bounds
allow, and advance one active run by exactly one action.

--dry-run reports what the step would do and writes nothing: no journal line, no
GitHub label, no container and no landing verb.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			d, err := o.daemon(env)
			if err != nil {
				return err
			}
			if err := requireStartActor(d); err != nil {
				return err
			}
			report, err := d.StepOnce(c.Context(), runnercore.StepOptions{Now: env.Clock(), DryRun: dryRun})
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if asJSON {
				return cli.WriteJSON(env.Stdout, report)
			}
			return printStep(env, report)
		},
	}
	o.bind(cmd)
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report the plan without writing or running anything")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output the step as JSON")
	return cmd
}

func startCommand(env *cli.Env) *cobra.Command {
	var o options
	var interval time.Duration
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Step once, then on every interval, until interrupted",
		Long: `Step once, then on every interval, until SIGINT or SIGTERM.

A tick that fails is logged and the loop continues: the journal is the record, so
the next tick reconciles from it rather than from memory.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			d, err := o.daemon(env)
			if err != nil {
				return err
			}
			if err := requireStartActor(d); err != nil {
				return err
			}
			ctx := c.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			return loopSteps(ctx, interval, func(ctx context.Context) bool {
				report, err := d.StepOnce(ctx, runnercore.StepOptions{Now: env.Clock()})
				if err != nil {
					fmt.Fprintf(env.Stderr, "uta runner: %v\n", err)
					return false
				}
				fmt.Fprintln(env.Stdout, stepLine(report))
				return hasReadyWork(report)
			})
		},
	}
	o.bind(cmd)
	cmd.Flags().DurationVar(&interval, "interval", defaultInterval, "time between steps")
	return cmd
}

func statusCommand(env *cli.Env) *cobra.Command {
	var o options
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "List the runs recorded under the state directory",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			stateDir, err := o.dir(env)
			if err != nil {
				return err
			}
			runs, err := runnercore.ListRuns(stateDir)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if asJSON {
				return cli.WriteJSON(env.Stdout, runs)
			}
			return printRuns(env, runs)
		},
	}
	o.bind(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "output the runs as JSON")
	return cmd
}

const maxBurstSteps = 12

// hasReadyWork reports whether a step advanced an active run that already has
// another non-waiting action ready (for example lane -> gate -> land).
func hasReadyWork(report runnercore.StepReport) bool {
	for _, run := range report.Runs {
		if run.Acted == "" {
			continue
		}
		switch run.Next {
		case runnercore.ActionRunLane, runnercore.ActionFixLane, runnercore.ActionRunGate, runnercore.ActionRunReview, runnercore.ActionLand:
			return true
		}
	}
	return false
}

// loopSteps runs step now and then on every tick until ctx is done. While step
// returns true (an active run advanced and has more work ready), it drains up
// to maxBurstSteps immediately instead of sleeping a full poll interval between
// lane, gate and landing. Returns nil on cancellation.
func loopSteps(ctx context.Context, interval time.Duration, step func(context.Context) bool) error {
	if interval <= 0 {
		return &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("--interval must be positive, got %s", interval)}
	}
	drain := func() {
		for i := 0; i < maxBurstSteps && ctx.Err() == nil; i++ {
			if !step(ctx) {
				return
			}
		}
	}
	drain()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if ctx.Err() != nil {
				return nil
			}
			drain()
		}
	}
}

// stepLine is the one-line summary `uta runner start` prints per tick.
func stepLine(report runnercore.StepReport) string {
	claimed := 0
	for _, claim := range report.Claims {
		if claim.Claimed {
			claimed++
		}
	}
	acted := "none"
	for _, run := range report.Runs {
		if run.Acted != "" {
			acted = string(run.Acted)
			break
		}
	}
	return fmt.Sprintf("%s claimed=%d daily=%d/%d acted=%s",
		report.At, claimed, report.Daily.Runs, report.Daily.Tokens, acted)
}

// printStep renders one StepOnce for a person: the day's spend, the claims, then
// the runs and their next action.
func printStep(env *cli.Env, report runnercore.StepReport) error {
	if report.DryRun {
		fmt.Fprintln(env.Stdout, "dry run: nothing claimed, nothing written")
	}
	fmt.Fprintf(env.Stdout, "today: %d run(s), %d token(s)\n", report.Daily.Runs, report.Daily.Tokens)
	if len(report.Claims) > 0 {
		rows := make([][]string, 0, len(report.Claims))
		for _, claim := range report.Claims {
			status := claim.Reason
			if claim.Claimed {
				status = "claimed"
			}
			rows = append(rows, []string{claim.Repo, fmt.Sprintf("#%d", claim.Issue), claim.Tier, status})
		}
		fmt.Fprintln(env.Stdout, table.Format([]string{"REPO", "ISSUE", "TIER", "CLAIM"}, rows))
	}
	if len(report.Runs) > 0 {
		rows := make([][]string, 0, len(report.Runs))
		for _, run := range report.Runs {
			rows = append(rows, []string{
				run.RunID,
				string(run.Status),
				string(run.Step),
				string(run.Next),
				string(run.Acted),
				run.Reason,
			})
		}
		fmt.Fprintln(env.Stdout, table.Format([]string{"RUN", "STATUS", "STEP", "NEXT", "ACTED", "NOTE"}, rows))
	}
	for _, note := range report.Notes {
		fmt.Fprintf(env.Stdout, "note: %s\n", note)
	}
	return nil
}

// printRuns renders every recorded run, oldest first.
func printRuns(env *cli.Env, runs []runnercore.RunHandle) error {
	if len(runs) == 0 {
		_, err := fmt.Fprintln(env.Stdout, "no runs recorded")
		return err
	}
	rows := make([][]string, 0, len(runs))
	for _, run := range runs {
		if run.Broken != "" {
			rows = append(rows, []string{run.RunID, "broken", "", "", "", run.Broken})
			continue
		}
		updated := ""
		if !run.State.UpdatedAt.IsZero() {
			updated = run.State.UpdatedAt.UTC().Format(time.RFC3339)
		}
		rows = append(rows, []string{
			run.RunID,
			string(run.State.Status),
			string(run.State.Step),
			run.State.Tier,
			fmt.Sprintf("%d", run.State.TokensUsed),
			updated,
		})
	}
	fmt.Fprintln(env.Stdout, table.Format([]string{"RUN", "STATUS", "STEP", "TIER", "TOKENS", "UPDATED"}, rows))
	return nil
}
