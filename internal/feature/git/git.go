// Package git implements the `uta git` command group: the git verbs uta runs
// for the workstation. Only non-destructive verbs exist. There is no force-push,
// reset --hard, clean or branch -D.
package git

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/gate"
	"github.com/azusachino/uta/internal/gitx"
	"github.com/azusachino/uta/internal/policy"
	"github.com/spf13/cobra"
)

// secretEnv names the variable whose value the push scan looks for, in literal,
// hex and base64 form, when runner.toml's [gateway] table names no key_env.
const secretEnv = policy.DefaultGatewayKeyEnv

// Command builds the `uta git` command group.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "git",
		Short: "Run the non-destructive git verbs, gated by policy",
	}
	cmd.AddCommand(statusCommand(env))
	cmd.AddCommand(pushCommand(env))
	return cmd
}

// statusReport is the branch and the worktree state of one checkout. Tracked
// changes and untracked files are counted apart, as gitx.WorktreeCounts does.
type statusReport struct {
	Dir       string `json:"dir"`
	Branch    string `json:"branch"`
	Clean     bool   `json:"clean"`
	Changed   int    `json:"changed"`
	Untracked int    `json:"untracked"`
}

func statusCommand(env *cli.Env) *cobra.Command {
	var dir string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status --repo <dir>",
		Short: "Print the branch and uncommitted changes of one checkout",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			ctx := context.Background()
			g := gitx.New(env.Runner, dir)
			branch, err := g.HeadBranch(ctx)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			changed, untracked, err := g.WorktreeCounts(ctx)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			rep := statusReport{
				Dir:       dir,
				Branch:    branch,
				Clean:     changed == 0 && untracked == 0,
				Changed:   changed,
				Untracked: untracked,
			}
			return gate.Report(env, asJSON, rep, fmt.Sprintf("%s changed=%d untracked=%d", branch, changed, untracked))
		},
	}
	cmd.Flags().StringVar(&dir, "repo", "", "checkout directory (required)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	_ = cmd.MarkFlagRequired("repo")
	return cmd
}

// pushReport is the outcome of `uta git push`. Findings name only the rule,
// file and line of a secret hit, never the value.
type pushReport struct {
	Repo     string           `json:"repo"`
	Branch   string           `json:"branch"`
	Base     string           `json:"base"`
	Verdict  string           `json:"verdict"`
	Rule     string           `json:"rule"`
	Reason   string           `json:"reason"`
	Findings []policy.Finding `json:"findings"`
	Pushed   bool             `json:"pushed"`
}

func pushCommand(env *cli.Env) *cobra.Command {
	var dir, branch, base, configPath, platformPath string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "push --repo <dir> --branch <name>",
		Short: "Push a branch after policy and the secret scan allow it",
		Long: `Push one branch to origin when policy allows a push of the repo and the
commits origin/<base>..<branch> contain no secret. The push is never forced.

Exit 0 means pushed. Exit 3 means refused: the report names the rule, and a
secret finding names only its rule, file and line. The base defaults to the
repo's branch in platform.toml.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			runner, catalog, err := gate.Inputs(env, configPath, platformPath)
			if err != nil {
				return err
			}
			abs, err := filepath.Abs(dir)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
			// The repo is named by its checkout directory, as vendor/<name> is.
			name := filepath.Base(abs)
			if base == "" {
				base = catalog.Repos[name].Branch
			}
			if base == "" {
				base = "main"
			}
			ctx := context.Background()
			rng := "origin/" + base + ".." + branch

			changed, err := gitx.New(env.Runner, abs).DiffNames(ctx, "origin/"+base, branch)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			decision, err := policy.Evaluate(policy.Input{
				Action: policy.ActionPush,
				Repo:   name,
				Paths:  changed,
			}, runner, catalog)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
			rep := pushReport{
				Repo:     name,
				Branch:   branch,
				Base:     base,
				Verdict:  decision.Verdict,
				Rule:     decision.Rule,
				Reason:   decision.Reason,
				Findings: []policy.Finding{},
			}
			if decision.Verdict != policy.VerdictAllow {
				return gate.Refuse(env, asJSON, rep, decision.Reason)
			}

			log, err := gate.Output(env, abs, "git", "log", "-p", "--no-color", "--no-ext-diff", rng)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if findings := policy.ScanDiff(log, []string{env.Getenv(runner.Gateway.KeyEnvName())}); len(findings) > 0 {
				rep.Verdict, rep.Rule = policy.VerdictDeny, "secret-scan"
				rep.Reason = fmt.Sprintf("%d secret finding(s) in %s", len(findings), rng)
				rep.Findings = findings
				return gate.Refuse(env, asJSON, rep, rep.Reason)
			}

			if _, err := gate.Transfer(env, abs, "git", "push", "origin", branch); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			rep.Pushed = true
			return gate.Report(env, asJSON, rep, fmt.Sprintf("pushed %s to origin", branch))
		},
	}
	cmd.Flags().StringVar(&dir, "repo", "", "checkout directory; its name is the repo name in platform.toml (required)")
	cmd.Flags().StringVar(&branch, "branch", "", "local branch to push (required)")
	cmd.Flags().StringVar(&base, "base", "", "base branch for the commit range (default: the repo's branch)")
	cmd.Flags().StringVar(&configPath, "config", "", "runner.toml path (default: $XDG_CONFIG_HOME/uta/runner.toml, then <root>/.config/uta/runner.toml)")
	cmd.Flags().StringVar(&platformPath, "platform", "", "platform.toml path (default: workstation root)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	_ = cmd.MarkFlagRequired("repo")
	_ = cmd.MarkFlagRequired("branch")
	return cmd
}
