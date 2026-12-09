package repo

import (
	"errors"
	"fmt"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

func forallCommand(env *cli.Env) *cobra.Command {
	var (
		group string
		pick  bool
	)
	cmd := &cobra.Command{
		Use:   "forall [names ...] -- <command>",
		Short: "Run one command inside each selected entry",
		Long: `Run one command inside each selected entry.

This is how the workstation drives a project without knowing anything about it:
  uta repo forall -g delta -- make check
The command is whatever that repo already defines. Never reimplement it here.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			names, command := splitDash(args, c.ArgsLenAtDash())

			// The reference implementation refuses an empty command before it
			// reads the catalog, so a bad selection cannot mask it.
			if len(command) == 0 {
				return &cli.ExitError{
					Code: cli.ExitFail,
					Err:  errors.New("nothing to run: pass a command after --"),
				}
			}

			cat, root, err := catalog(env)
			if err != nil {
				return err
			}
			if pick {
				names, group, err = pickSelection(env, cat, names, group, "run in which entries?")
				if err != nil {
					return err
				}
			}
			entries, err := selectEntries(cat, workstation.Selection{Names: names, Group: group})
			if err != nil {
				return err
			}

			failed := make([]string, 0)
			for _, entry := range entries {
				if !entry.Vendored(root) {
					fmt.Fprintf(env.Stdout, "failed: %s (not vendored)\n", entry.Name)
					failed = append(failed, entry.Name)
					continue
				}
				fmt.Fprintf(env.Stdout, "==> %s: %s\n", entry.Name, strings.Join(command, " "))
				// Streaming, not buffered: the child's output is the point, and a
				// `make check` that fails halfway should be readable as it happens.
				if _, err := env.Runner.Run(c.Context(), sys.Cmd{
					Name:   command[0],
					Args:   command[1:],
					Dir:    entry.Path(root),
					Stdin:  env.Stdin,
					Stdout: env.Stdout,
					Stderr: env.Stderr,
				}); err != nil {
					var exitErr *sys.ExitError
					if !errors.As(err, &exitErr) {
						// The command could not be started at all: report it and stop
						// rather than marching on to the next entry.
						return &cli.ExitError{Code: cli.ExitFail, Err: err}
					}
					failed = append(failed, entry.Name)
				}
			}

			if len(failed) > 0 {
				fmt.Fprintf(env.Stderr, "failed in: %s\n", strings.Join(failed, ", "))
				return &cli.ExitError{Code: cli.ExitFail}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&group, "group", "g", "", "a group from platform.toml")
	cmd.Flags().BoolVar(&pick, "pick", false, "choose the entry or group from a picker (needs UTA_INTERACTIVE=1 and a terminal)")
	return cmd
}

// splitDash separates the selection before `--` from the command after it.
// Without a separator the whole argument list is a selection and nothing runs.
func splitDash(args []string, dash int) (names, command []string) {
	if dash < 0 {
		return args, nil
	}
	return args[:dash], args[dash:]
}
