// Package repo implements the `uta repo` command group: reading the
// workstation catalog (platform.toml) and acting across the clones it lists.
package repo

import (
	"fmt"
	"path/filepath"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

// Command builds the `uta repo` command group.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "repo",
		Short: "Read the catalog and act across the vendored repos",
	}
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		errOut := c.ErrOrStderr()
		if env != nil && env.Stderr != nil {
			errOut = env.Stderr
		}
		fmt.Fprintf(errOut, "cli:bad-args: %v\n", err)
		return &cli.ExitError{Code: cli.ExitUsage}
	})
	cmd.AddCommand(lsCommand(env))
	cmd.AddCommand(statusCommand(env))
	cmd.AddCommand(forallCommand(env))
	cmd.AddCommand(syncCommand(env))
	cmd.AddCommand(refsCommand(env))
	cmd.AddCommand(contextCommand(env))
	cmd.AddCommand(worktreesCommand(env))
	return cmd
}

// catalog resolves the workstation root and loads its catalog.
//
// A missing or malformed platform.toml is an environment error: exit 2, the same
// class as a usage error, because every repo verb needs it before doing anything.
func catalog(env *cli.Env) (*workstation.Catalog, string, error) {
	root, err := env.Root()
	if err != nil {
		return nil, "", err
	}
	cat, err := workstation.LoadCatalog(filepath.Join(root, workstation.CatalogFile))
	if err != nil {
		return nil, "", &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	return cat, root, nil
}

// selectEntries resolves a names/group selection, keeping the reference
// implementation's exit code (1) for a name or group that the catalog does not know.
func selectEntries(cat *workstation.Catalog, sel workstation.Selection) ([]workstation.Repo, error) {
	entries, err := cat.Select(sel)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	return entries, nil
}
