package policy

import (
	"fmt"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/gate"
	"github.com/azusachino/uta/internal/policy"
	"github.com/spf13/cobra"
)

// Command builds the `uta policy` command group.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "policy",
		Short: "Decide, by rule, whether uta may act on a repo",
	}
	cmd.AddCommand(checkCommand(env))
	return cmd
}

func checkCommand(env *cli.Env) *cobra.Command {
	var (
		repo, pathsCSV, labelsCSV string
		configPath, platformPath  string
		auditPath                 string
		asJSON                    bool
	)
	cmd := &cobra.Command{
		Use:   "check <action> --repo <name>",
		Short: "Print the verdict for one action on one repo",
		Long: `Print the verdict for one action (push, pr-open or merge) on one repo.

Exit 0 means the policy answered; read verdict (allow, ask or deny) from the
output. Exit 2 means bad flags or config, and exit 1 means the audit log could
not be written, so no verdict is printed.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			runner, catalog, err := gate.Inputs(env, configPath, platformPath)
			if err != nil {
				return err
			}

			in := policy.Input{Action: args[0], Repo: repo, Labels: splitCSV(labelsCSV)}
			// Without --paths the changed paths are unknown, and the policy treats that as protected.
			if c.Flags().Changed("paths") {
				in.Paths = splitCSV(pathsCSV)
			}
			decision, err := policy.Evaluate(in, runner, catalog)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}

			if auditPath != "" {
				rec := policy.AuditRecord{
					Timestamp: env.Clock().UTC().Format(time.RFC3339),
					Action:    in.Action,
					Repo:      in.Repo,
					Verdict:   decision.Verdict,
					Rule:      decision.Rule,
					Reason:    decision.Reason,
				}
				if err := policy.AppendAudit(auditPath, rec); err != nil {
					return err
				}
			}

			if asJSON {
				return cli.WriteJSON(env.Stdout, decision)
			}
			_, err = fmt.Fprintf(env.Stdout, "%s rule=%s review=%s: %s\n",
				decision.Verdict, decision.Rule, decision.ReviewTier, decision.Reason)
			return err
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repo name from platform.toml (required)")
	cmd.Flags().StringVar(&pathsCSV, "paths", "", "changed paths, comma-separated, relative to the repo root")
	cmd.Flags().StringVar(&labelsCSV, "labels", "", "issue run labels, comma-separated (run, run:review, run:pr-only)")
	cmd.Flags().StringVar(&configPath, "config", "", "runner.toml path (default: $XDG_CONFIG_HOME/uta/runner.toml, then <root>/.config/uta/runner.toml)")
	cmd.Flags().StringVar(&platformPath, "platform", "", "platform.toml path (default: workstation root)")
	cmd.Flags().StringVar(&auditPath, "audit", "", "append the decision to this JSONL audit log")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output the decision as JSON")
	_ = cmd.MarkFlagRequired("repo")
	return cmd
}

// splitCSV splits a comma-separated flag value, dropping blank items. It never
// returns nil, so an explicit empty --paths still means "no paths changed".
func splitCSV(s string) []string {
	out := []string{}
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
