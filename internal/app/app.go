package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

// Run executes the uta CLI with production dependencies and returns an exit code.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	env := &cli.Env{
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
		Runner: sys.ExecRunner{},
		Now:    time.Now,
	}
	return RunWithEnv(ctx, args, env)
}

// RunWithEnv executes the uta CLI using env and maps errors to exit codes 0/1/2/3.
func RunWithEnv(ctx context.Context, args []string, env *cli.Env) int {
	return runWithFeatures(ctx, args, env, features)
}

func runWithFeatures(ctx context.Context, args []string, env *cli.Env, reg []Feature) int {
	if env == nil {
		env = &cli.Env{}
	}
	if env.Stdin == nil {
		env.Stdin = strings.NewReader("")
	}
	if env.Stdout == nil {
		env.Stdout = io.Discard
	}
	if env.Stderr == nil {
		env.Stderr = io.Discard
	}
	if env.Runner == nil {
		env.Runner = sys.ExecRunner{}
	}
	if env.Now == nil {
		env.Now = time.Now
	}

	var ranCommand bool
	root := newRootCommand(env, reg, func() {
		ranCommand = true
	})
	if args == nil {
		args = []string{}
	}
	root.SetArgs(args)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return cli.ExitOK
	}

	if err.Error() != "" {
		fmt.Fprintf(env.Stderr, "uta: %v\n", err)
	}

	var exitErr *cli.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}
	if !ranCommand {
		return cli.ExitUsage
	}
	return cli.ExitFail
}

func newRootCommand(env *cli.Env, reg []Feature, onRun func()) *cobra.Command {
	root := &cobra.Command{
		Use:           "uta",
		Short:         "Personal workstation CLI toolset",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetIn(env.Stdin)
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	root.PersistentFlags().StringVar(&env.RootDir, "root", env.RootDir, "workstation root directory (overrides UTA_ROOT)")

	for _, build := range reg {
		cmd := build(env)
		wrapRunE(cmd, onRun)
		root.AddCommand(cmd)
	}
	return root
}

func wrapRunE(cmd *cobra.Command, onRun func()) {
	if cmd.RunE != nil {
		orig := cmd.RunE
		cmd.RunE = func(c *cobra.Command, args []string) error {
			onRun()
			return orig(c, args)
		}
	}
	for _, sub := range cmd.Commands() {
		wrapRunE(sub, onRun)
	}
}
