// Package loop implements the `uta loop` command group.
package loop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/gitx"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

// Command builds the `uta loop` command group.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "loop",
		Short: "Autoloop receipt checks and owner packet",
	}
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		errOut := c.ErrOrStderr()
		if env != nil && env.Stderr != nil {
			errOut = env.Stderr
		}
		fmt.Fprintf(errOut, "cli:bad-args: %v\n", err)
		return &cli.ExitError{Code: cli.ExitUsage}
	})
	cmd.AddCommand(hostCommand(env))
	cmd.AddCommand(openCommand(env))
	cmd.AddCommand(laneCommand(env))
	cmd.AddCommand(dispatchCommand(env))
	cmd.AddCommand(boardCommand(env))
	cmd.AddCommand(waitCommand(env))
	cmd.AddCommand(talkCommand(env, "read", "Capture a block's visible screen"))
	cmd.AddCommand(talkCommand(env, "send", "Send text and enter to a block"))
	cmd.AddCommand(talkCommand(env, "keys", "Send key sequence to a block"))
	cmd.AddCommand(talkCommand(env, "stop", "Interrupt a block with escape"))
	cmd.AddCommand(talkCommand(env, "kill", "Close a block"))
	cmd.AddCommand(pruneCommand(env))
	cmd.AddCommand(captureCommand(env))
	cmd.AddCommand(bgCommand(env))
	cmd.AddCommand(heavyCommand(env))
	cmd.AddCommand(checkCommand(env))
	cmd.AddCommand(packetCommand(env))
	cmd.AddCommand(recordCommand(env))
	cmd.AddCommand(tickCommand(env))
	return cmd
}

func checkCommand(env *cli.Env) *cobra.Command {
	var (
		repo   string
		brief  string
		report bool
		review bool
		expect string
	)
	cmd := &cobra.Command{
		Use:   "check <file>",
		Short: "Validate a writer receipt, verifier report, or reviewer review against Git and brief scope",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				fmt.Fprintln(env.Stderr, "check needs a path: uta loop check <receipt> [--repo <dir>] --brief <file> | check <report> --report [--repo <dir>] --expect <sha> | check <review> --review [--repo <dir>] --expect <sha>")
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			if report && review {
				fmt.Fprintln(env.Stderr, "cli:bad-args: --report and --review are mutually exclusive")
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			file := args[0]

			textBytes, err := os.ReadFile(file)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("receipt not found: %s", file)}
				}
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}

			var briefText string
			hasBrief := brief != ""
			if hasBrief {
				briefBytes, err := os.ReadFile(brief)
				if err != nil {
					if errors.Is(err, os.ErrNotExist) {
						return &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("brief not found: %s", brief)}
					}
					return &cli.ExitError{Code: cli.ExitUsage, Err: err}
				}
				briefText = string(briefBytes)
			}

			runner := env.Runner
			if runner == nil {
				runner = sys.ExecRunner{}
			}
			gitRepo := &gitAdapter{
				ctx:    c.Context(),
				client: gitx.New(runner, repo),
			}

			res := looppkg.Evaluate(file, string(textBytes), hasBrief, briefText, gitRepo, looppkg.EvaluateOptions{
				Report: report,
				Review: review,
				Expect: expect,
			})
			for _, problem := range res.Problems {
				fmt.Fprintln(env.Stderr, problem)
			}
			if !res.Ok {
				return &cli.ExitError{Code: cli.ExitFail}
			}
			if res.Kind == "report" {
				headNote := ""
				if res.Head != "" && strings.EqualFold(res.Head, res.Commit) {
					headNote = ", the lane head"
				}
				_, err = fmt.Fprintf(env.Stdout, "OK: %s (verifier %s at %s%s)\n", file, res.Verdict, res.Commit, headNote)
				return err
			}
			if res.Kind == "review" {
				_, err = fmt.Fprintf(env.Stdout, "OK: %s (reviewer %s at %s)\n", file, res.Verdict, res.Commit)
				return err
			}
			commit := res.Commit
			if commit == "" {
				commit = "none"
			}
			_, err = fmt.Fprintf(env.Stdout, "OK: %s (verdict=%s, commit=%s)\n", file, res.Verdict, commit)
			return err
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "git repository directory (defaults to current directory)")
	cmd.Flags().StringVar(&brief, "brief", "", "lane brief file containing a ```scope block")
	cmd.Flags().BoolVar(&report, "report", false, "validate a verifier report instead of a writer receipt")
	cmd.Flags().BoolVar(&review, "review", false, "validate a reviewer review block instead of a writer receipt")
	cmd.Flags().StringVar(&expect, "expect", "", "expected commit SHA for --report or --review")
	return cmd
}

func packetCommand(env *cli.Env) *cobra.Command {
	var (
		task   string
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "packet",
		Short: "List what waits on the owner from round receipts",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			root, err := env.Root()
			if err != nil {
				return err
			}
			list := looppkg.Waiting(looppkg.Receipts(os.DirFS(root), root, task))
			if asJSON {
				return cli.WriteJSON(env.Stdout, list)
			}
			_, err = fmt.Fprintln(env.Stdout, looppkg.RenderPacket(list, root))
			return err
		},
	}
	cmd.Flags().StringVar(&task, "task", "", "filter receipts to one task")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output waiting receipts as JSON")
	return cmd
}

type gitAdapter struct {
	ctx    context.Context
	client *gitx.Client
}

func (g *gitAdapter) CommitType(sha string) string {
	t, err := g.client.CommitType(g.ctx, sha)
	if err != nil {
		return ""
	}
	return t
}

func (g *gitAdapter) RevParse(ref string) string {
	sha, err := g.client.RevParse(g.ctx, ref)
	if err != nil {
		return ""
	}
	return sha
}

func (g *gitAdapter) IsAncestor(base, sha string) bool {
	ok, err := g.client.IsAncestor(g.ctx, base, sha)
	return err == nil && ok
}

func (g *gitAdapter) CommitFiles(sha, baseCommit string) ([]string, bool) {
	if baseCommit != "" && g.CommitType(baseCommit) == "commit" {
		files, err := g.client.DiffNames(g.ctx, baseCommit, sha)
		if err != nil {
			return nil, false
		}
		return files, true
	}
	files, err := g.client.DiffTreeNames(g.ctx, sha)
	if err != nil {
		return nil, false
	}
	return files, true
}
