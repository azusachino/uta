package kb

import (
	"fmt"

	"github.com/azusachino/uta/internal/cli"
	"github.com/spf13/cobra"
)

// Command builds the `uta kb` command group.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "kb",
		Short: "Check, fix, and index the knowledge base",
	}
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		errOut := c.ErrOrStderr()
		if env != nil && env.Stderr != nil {
			errOut = env.Stderr
		}
		fmt.Fprintf(errOut, "cli:bad-args: %v\n", err)
		return &cli.ExitError{Code: cli.ExitUsage}
	})
	cmd.AddCommand(checkCommand(env))
	cmd.AddCommand(fixCommand(env))
	cmd.AddCommand(syncIndexesCommand(env))
	cmd.AddCommand(indexCommand(env))
	cmd.AddCommand(styleCommand(env))
	return cmd
}

func checkCommand(env *cli.Env) *cobra.Command {
	return &cobra.Command{
		Use:   "check [paths...]",
		Short: "Check docs/ against the KB conventions",
		Args:  cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			return runCheck(env, false, args)
		},
	}
}

func fixCommand(env *cli.Env) *cobra.Command {
	return &cobra.Command{
		Use:   "fix [paths...]",
		Short: "Apply safe KB convention fixes, then report what needs a human",
		Args:  cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			return runCheck(env, true, args)
		},
	}
}
