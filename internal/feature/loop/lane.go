package loop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

func laneCommand(env *cli.Env) *cobra.Command {
	var (
		from       string
		repo       string
		remove     bool
		force      bool
		allowStale bool
	)
	cmd := &cobra.Command{
		Use:   "lane <task> <lane>",
		Short: "Create or remove a lane worktree from workstation root or a vendor repo",
		Long: `Create a lane worktree and branch, or remove one this run recorded.

--remove reads .tmp/<task>/lanes for the worktree path, so no absolute path is typed by
hand, and refuses when the path is not the recorded one or the lane's branch is not
merged into main. --force overrides the merge check, and lets git discard uncommitted
changes in that worktree.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if remove {
				if from != "" || repo != "" || allowStale {
					fmt.Fprintln(env.Stderr, "lane --remove takes only --force: uta loop lane --remove <task> <lane> [--force]")
					return &cli.ExitError{Code: cli.ExitUsage}
				}
				if len(args) != 2 {
					fmt.Fprintln(env.Stderr, "lane --remove needs a task and a lane: uta loop lane --remove <task> <lane> [--force]")
					return &cli.ExitError{Code: cli.ExitUsage}
				}
				runner := env.Runner
				if runner == nil {
					runner = sys.ExecRunner{}
				}
				return runLaneRemove(c.Context(), env, runner, args[0], args[1], force)
			}
			if len(args) > 2 {
				fmt.Fprintln(env.Stderr, "lane takes <task> <lane> [--from <ref>] [--repo <vendor-repo>] [--allow-stale]")
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			var task, laneName string
			if len(args) > 0 {
				task = args[0]
			}
			if len(args) > 1 {
				laneName = args[1]
			}
			runner := env.Runner
			if runner == nil {
				runner = sys.ExecRunner{}
			}
			if repo != "" {
				return runRepoLane(c.Context(), env, runner, task, laneName, from, repo, allowStale)
			}
			return runRootLane(c.Context(), env, runner, task, laneName, from, allowStale)
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "base git ref (defaults to main, or origin/main with --repo)")
	cmd.Flags().StringVar(&repo, "repo", "", "vendor repo path or name (creates worktree at <workstation>/.worktrees/<task>-<lane>)")
	cmd.Flags().BoolVar(&remove, "remove", false, "remove the lane worktree recorded in .tmp/<task>/lanes")
	cmd.Flags().BoolVar(&force, "force", false, "with --remove: remove even when the branch is not merged into main")
	cmd.Flags().BoolVar(&allowStale, "allow-stale", false, "allow creating a lane when the checkout is behind origin/main")
	return cmd
}

func runGitSimple(ctx context.Context, runner sys.Runner, dir string, args ...string) (string, bool) {
	res, err := runner.Run(ctx, sys.Cmd{
		Name: "git",
		Args: args,
		Dir:  dir,
	})
	if err != nil {
		return strings.TrimSpace(res.Stderr + "\n" + res.Stdout), false
	}
	return strings.TrimSpace(res.Stdout), true
}

func runRootLane(ctx context.Context, env *cli.Env, runner sys.Runner, task, laneName, from string, allowStale bool) error {
	cwd, err := os.Getwd()
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	rev := func(flag string) string {
		out, ok := runGitSimple(ctx, runner, cwd, "rev-parse", flag)
		if !ok {
			return ""
		}
		return out
	}
	toplevel := rev("--show-toplevel")
	hasMarker := false
	if toplevel != "" {
		_, err := os.Stat(filepath.Join(toplevel, "platform.toml"))
		hasMarker = err == nil
	}
	isRoot := looppkg.IsRootGitCheckout(cwd, toplevel, rev("--git-dir"), rev("--git-common-dir"), hasMarker)

	plan, code, msg := looppkg.PlanLane(looppkg.PlanLaneOptions{
		Task:   task,
		Lane:   laneName,
		From:   from,
		Cwd:    cwd,
		IsRoot: isRoot,
	})
	if code != "" {
		fmt.Fprintln(env.Stderr, msg)
		if code == "lane:usage" {
			return &cli.ExitError{Code: cli.ExitUsage}
		}
		return &cli.ExitError{Code: cli.ExitFail}
	}

	staleStatus, staleErr := checkStaleCheckout(ctx, env, runner, cwd, "workstation root ("+cwd+")", "git merge --ff-only origin/main", allowStale)
	if staleErr != nil {
		return staleErr
	}

	if _, err := os.Stat(plan.WorktreePath); err == nil {
		fmt.Fprintf(env.Stderr, "lane:exists: worktree already exists at %s\n", plan.WorktreePath)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	if _, ok := runGitSimple(ctx, runner, cwd, "show-ref", "--verify", "--quiet", "refs/heads/"+plan.Branch); ok {
		fmt.Fprintf(env.Stderr, "lane:exists: branch already exists: %s\n", plan.Branch)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	for _, l := range plan.Links {
		resolvedTarget := filepath.Clean(filepath.Join(filepath.Dir(l.Link), l.Target))
		if _, err := os.Stat(resolvedTarget); err != nil {
			fmt.Fprintf(env.Stderr, "lane:no-target: missing symlink target %s\n", resolvedTarget)
			return &cli.ExitError{Code: cli.ExitFail}
		}
	}
	baseSha, ok := runGitSimple(ctx, runner, cwd, "rev-parse", "--verify", plan.BaseRef+"^{commit}")
	if !ok {
		fmt.Fprintf(env.Stderr, "lane:bad-ref: cannot resolve %s\n", plan.BaseRef)
		return &cli.ExitError{Code: cli.ExitFail}
	}

	if out, ok := runGitSimple(ctx, runner, cwd, "worktree", "add", plan.WorktreePath, "-b", plan.Branch, baseSha); !ok {
		if out == "" {
			out = "git worktree failed"
		}
		fmt.Fprintln(env.Stderr, out)
		return &cli.ExitError{Code: cli.ExitUsage}
	}
	for _, l := range plan.Links {
		if err := os.Symlink(l.Target, l.Link); err != nil {
			fmt.Fprintf(env.Stderr, "lane:link-failed: %v\n", err)
			fmt.Fprintf(env.Stderr, "cleanup: git worktree remove --force %s && git branch -D %s\n", plan.WorktreePath, plan.Branch)
			return &cli.ExitError{Code: cli.ExitFail}
		}
	}
	if err := os.MkdirAll(plan.TmpDir, 0o755); err != nil {
		fmt.Fprintf(env.Stderr, "lane:link-failed: %v\n", err)
		fmt.Fprintf(env.Stderr, "cleanup: git worktree remove --force %s && git branch -D %s\n", plan.WorktreePath, plan.Branch)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	if err := looppkg.RecordLane(cwd, task, plan.WorktreePath, "."); err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	if allowStale && staleStatus.Known && staleStatus.Behind > 0 {
		at := env.Clock().UTC().Format("2006-01-02T15:04:05.000Z")
		_ = looppkg.LogAllowStaleAt(cwd, task, "lane:"+laneName, staleStatus.Head, at)
	}

	if _, err := fmt.Fprintf(env.Stdout, "path: %s\nbase: %s\n", plan.WorktreePath, baseSha); err != nil {
		return err
	}
	return nil
}

// runLaneRemove removes one lane worktree that .tmp/<task>/lanes records, after checking
// that the lane's branch reached main.
func runLaneRemove(ctx context.Context, env *cli.Env, runner sys.Runner, task, laneName string, force bool) error {
	if code, msg := looppkg.ValidateLaneSlugs(task, laneName); code != "" {
		fmt.Fprintln(env.Stderr, msg)
		return &cli.ExitError{Code: cli.ExitUsage}
	}
	wsRoot, err := env.Root()
	if err != nil {
		return err
	}
	slug := task + "-" + laneName
	worktreePath := filepath.Join(wsRoot, ".worktrees", slug)
	cleanWT := filepath.Clean(worktreePath)
	var matched *looppkg.LaneRecord
	records := looppkg.ReadLaneRecords(wsRoot, task)
	for i := range records {
		if records[i].Path == cleanWT {
			matched = &records[i]
			break
		}
	}
	if matched == nil {
		fmt.Fprintf(env.Stderr, "lane:not-recorded: %s is not in .tmp/%s/lanes; keeping a worktree this run did not record\n", worktreePath, task)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	if info, statErr := os.Stat(worktreePath); statErr != nil || !info.IsDir() {
		fmt.Fprintf(env.Stderr, "lane:missing: no worktree at %s\n", worktreePath)
		return &cli.ExitError{Code: cli.ExitFail}
	}

	common, ok := runGitSimple(ctx, runner, worktreePath, "rev-parse", "--git-common-dir")
	if !ok {
		fmt.Fprintf(env.Stderr, "lane:bad-path: %s is not a git worktree\n", worktreePath)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	repoDir := common
	if !filepath.IsAbs(repoDir) {
		repoDir = filepath.Join(worktreePath, repoDir)
	}
	repoDir = filepath.Clean(repoDir)
	if filepath.Base(repoDir) == ".git" {
		repoDir = filepath.Dir(repoDir)
	}
	if matched.Repo != "" && matched.Repo != "." {
		recordedRepo := resolveVendorRepo(wsRoot, matched.Repo)
		if info, statErr := os.Stat(recordedRepo); statErr == nil && info.IsDir() {
			repoDir = recordedRepo
		}
	} else if matched.Repo == "." {
		_, isRepo := runGitSimple(ctx, runner, repoDir, "rev-parse", "--git-dir")
		if common == "" || !isRepo {
			if _, statErr := os.Stat(filepath.Join(wsRoot, ".git")); statErr == nil {
				repoDir = wsRoot
			}
		}
	}

	branch := "task/" + slug
	base, ok := laneMergeBase(ctx, runner, repoDir)
	if !ok {
		fmt.Fprintf(env.Stderr, "lane:bad-ref: cannot resolve main or origin/main in %s\n", repoDir)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	merged := false
	if _, found := runGitSimple(ctx, runner, repoDir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); found {
		_, merged = runGitSimple(ctx, runner, repoDir, "merge-base", "--is-ancestor", "refs/heads/"+branch, base)
	}
	if !merged && !force {
		fmt.Fprintf(env.Stderr, "lane:unmerged: %s is not merged into %s; pass --force to remove it anyway\n", branch, base)
		return &cli.ExitError{Code: cli.ExitFail}
	}

	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, worktreePath)
	if out, removed := runGitSimple(ctx, runner, repoDir, args...); !removed {
		if out == "" {
			out = "git worktree remove failed"
		}
		fmt.Fprintf(env.Stderr, "lane:remove-failed: %s\n", out)
		return &cli.ExitError{Code: cli.ExitFail}
	}

	if _, recErr := looppkg.AppendRecordIfPresent(wsRoot, task, looppkg.RecordEvent{
		V:      looppkg.RecordVersion,
		At:     recordNow(env),
		Kind:   looppkg.KindLane,
		Lane:   laneName,
		Status: "removed",
	}); recErr != nil {
		fmt.Fprintf(env.Stderr, "lane:record-failed: %v\n", recErr)
	}

	state := "merged into " + base
	if force {
		state = "forced"
		if merged {
			state += ", merged into " + base
		} else {
			state += ", not merged into " + base
		}
	}
	_, err = fmt.Fprintf(env.Stdout, "removed: %s (%s, branch %s kept)\n", worktreePath, state, branch)
	return err
}

func laneMergeBase(ctx context.Context, runner sys.Runner, repoDir string) (string, bool) {
	for _, ref := range []string{"main", "origin/main"} {
		if _, ok := runGitSimple(ctx, runner, repoDir, "rev-parse", "--verify", ref+"^{commit}"); ok {
			return ref, true
		}
	}
	return "", false
}

func resolveVendorRepo(wsRoot, repo string) string {
	if filepath.IsAbs(repo) {
		return repo
	}
	cand := filepath.Join(wsRoot, repo)
	if info, err := os.Stat(cand); err == nil && info.IsDir() {
		return cand
	}
	if !strings.Contains(repo, string(filepath.Separator)) {
		vendorCand := filepath.Join(wsRoot, "vendor", repo)
		if info, err := os.Stat(vendorCand); err == nil && info.IsDir() {
			return vendorCand
		}
	}
	return cand
}

func runRepoLane(ctx context.Context, env *cli.Env, runner sys.Runner, task, laneName, from, repo string, allowStale bool) error {
	if code, msg := looppkg.ValidateLaneSlugs(task, laneName); code != "" {
		fmt.Fprintln(env.Stderr, msg)
		return &cli.ExitError{Code: cli.ExitUsage}
	}
	wsRoot, err := env.Root()
	if err != nil {
		return err
	}
	repoDir := resolveVendorRepo(wsRoot, repo)
	if _, ok := runGitSimple(ctx, runner, repoDir, "rev-parse", "--git-dir"); !ok {
		fmt.Fprintf(env.Stderr, "lane:bad-repo: %s is not a git repository\n", repoDir)
		return &cli.ExitError{Code: cli.ExitFail}
	}

	wsStale, err := checkStaleCheckout(ctx, env, runner, wsRoot, "workstation root ("+wsRoot+")", "git merge --ff-only origin/main", allowStale)
	if err != nil {
		return err
	}
	repoStale, err := checkStaleCheckout(ctx, env, runner, repoDir, repoDir, fmt.Sprintf("git -C %s merge --ff-only origin/main", repoDir), allowStale)
	if err != nil {
		return err
	}

	slug := task + "-" + laneName
	worktreePath := filepath.Join(wsRoot, ".worktrees", slug)
	branch := "task/" + slug
	baseRef := from
	if baseRef == "" {
		baseRef = "origin/main"
	}

	if _, err := os.Stat(worktreePath); err == nil {
		fmt.Fprintf(env.Stderr, "lane:exists: worktree already exists at %s\n", worktreePath)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	if _, ok := runGitSimple(ctx, runner, repoDir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); ok {
		fmt.Fprintf(env.Stderr, "lane:exists: branch already exists: %s\n", branch)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	baseSha, ok := runGitSimple(ctx, runner, repoDir, "rev-parse", "--verify", baseRef+"^{commit}")
	if !ok {
		fmt.Fprintf(env.Stderr, "lane:bad-ref: cannot resolve %s\n", baseRef)
		return &cli.ExitError{Code: cli.ExitFail}
	}

	if out, ok := runGitSimple(ctx, runner, repoDir, "worktree", "add", worktreePath, "-b", branch, baseSha); !ok {
		if out == "" {
			out = "git worktree failed"
		}
		fmt.Fprintln(env.Stderr, out)
		return &cli.ExitError{Code: cli.ExitUsage}
	}
	repoRecord := repo
	if rel, relErr := filepath.Rel(wsRoot, repoDir); relErr == nil && !strings.HasPrefix(rel, "..") && rel != "" {
		repoRecord = filepath.ToSlash(rel)
	}
	if err := looppkg.RecordLane(wsRoot, task, worktreePath, repoRecord); err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	if allowStale {
		at := env.Clock().UTC().Format("2006-01-02T15:04:05.000Z")
		if wsStale.Known && wsStale.Behind > 0 {
			_ = looppkg.LogAllowStaleAt(wsRoot, task, "lane:"+laneName, wsStale.Head, at)
		} else if repoStale.Known && repoStale.Behind > 0 {
			_ = looppkg.LogAllowStaleAt(wsRoot, task, "lane:"+laneName, repoStale.Head, at)
		}
	}
	if _, err := fmt.Fprintf(env.Stdout, "path: %s\nbase: %s\n", worktreePath, baseSha); err != nil {
		return err
	}
	return nil
}
