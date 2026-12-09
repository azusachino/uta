package repo

import (
	"context"
	"fmt"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/gitx"
	"github.com/azusachino/uta/internal/table"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

// statusHeaders are the columns of `uta repo status`.
var statusHeaders = []string{"entry", "branch", "worktree", "vs upstream"}

func statusCommand(env *cli.Env) *cobra.Command {
	var group string
	cmd := &cobra.Command{
		Use:   "status [names ...]",
		Short: "One table: every entry's branch, worktree state and drift against its upstream",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			cat, root, err := catalog(env)
			if err != nil {
				return err
			}
			entries, err := selectEntries(cat, workstation.Selection{Names: args, Group: group})
			if err != nil {
				return err
			}
			rows := make([][]string, 0, len(entries)+1)
			for _, entry := range entries {
				if !entry.Vendored(root) {
					rows = append(rows, []string{entry.Name, "-", "not vendored", ""})
					continue
				}
				row, err := statusRow(c.Context(), env, entry, root)
				if err != nil {
					return err
				}
				rows = append(rows, row)
			}
			fmt.Fprintln(env.Stdout, table.Format(statusHeaders, withSeparator(statusHeaders, rows)))
			return nil
		},
	}
	cmd.Flags().StringVarP(&group, "group", "g", "", "a group from platform.toml")
	return cmd
}

// withSeparator prepends the dashes line that underlines the header, one span
// per column as wide as the widest cell in it.
func withSeparator(head []string, rows [][]string) [][]string {
	widths := make([]int, len(head))
	for i, name := range head {
		widths[i] = len(name)
	}
	for _, row := range rows {
		for i, cell := range row {
			if len(cell) > widths[i] {
				widths[i] = len(cell)
			}
		}
	}
	line := make([]string, len(widths))
	for i, width := range widths {
		line[i] = strings.Repeat("-", width)
	}
	return append([][]string{line}, rows...)
}

// statusRow reads one checkout's branch, worktree state and drift.
func statusRow(ctx context.Context, env *cli.Env, entry workstation.Repo, root string) ([]string, error) {
	client := gitx.New(env.Runner, entry.Path(root))

	branch, err := client.HeadBranch(ctx)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	changed, untracked, err := client.WorktreeCounts(ctx)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	behind, ahead, tracked, err := client.UpstreamCounts(ctx)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
	}

	drift := "no upstream"
	if tracked {
		if ahead != 0 || behind != 0 {
			drift = fmt.Sprintf("+%d/-%d", ahead, behind)
		} else {
			drift = "in sync"
		}
	}

	// Split rather than one "dirty" count: only the tracked changes stop a sync
	// from touching a repo, so the two are worth telling apart.
	parts := make([]string, 0, 2)
	if changed > 0 {
		parts = append(parts, fmt.Sprintf("%d changed", changed))
	}
	if untracked > 0 {
		parts = append(parts, fmt.Sprintf("%d untracked", untracked))
	}
	worktree := "clean"
	if len(parts) > 0 {
		worktree = strings.Join(parts, ", ")
	}

	shown := branch
	if shown == "" {
		shown = "detached"
	}
	return []string{entry.Name, shown, worktree, drift}, nil
}
