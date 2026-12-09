// Package gitx provides a thin Git client over sys.Runner.
package gitx

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/azusachino/uta/internal/sys"
)

// Client executes git commands in Dir via Runner.
type Client struct {
	Runner sys.Runner
	Dir    string
}

// New constructs a Client targeting dir using runner.
func New(runner sys.Runner, dir string) *Client {
	return &Client{Runner: runner, Dir: dir}
}

func (c *Client) run(ctx context.Context, args ...string) (sys.Result, error) {
	return c.Runner.Run(ctx, sys.Cmd{
		Name: "git",
		Args: args,
		Dir:  c.Dir,
	})
}

// CommitType returns the Git object type for ref/sha (e.g. "commit", "tag"), or an error.
func (c *Client) CommitType(ctx context.Context, sha string) (string, error) {
	res, err := c.run(ctx, "cat-file", "-t", sha)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

// RevParse resolves ref to its object ID via `git rev-parse --verify`.
func (c *Client) RevParse(ctx context.Context, ref string) (string, error) {
	res, err := c.run(ctx, "rev-parse", "--verify", ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

// IsAncestor reports whether base is an ancestor of sha.
func (c *Client) IsAncestor(ctx context.Context, base, sha string) (bool, error) {
	_, err := c.run(ctx, "merge-base", "--is-ancestor", base, sha)
	if err == nil {
		return true, nil
	}
	var ee *sys.ExitError
	if errors.As(err, &ee) && ee.ExitCode == 1 {
		return false, nil
	}
	return false, err
}

// DiffNames lists changed paths between base and sha without rename detection.
func (c *Client) DiffNames(ctx context.Context, base, sha string) ([]string, error) {
	res, err := c.run(ctx, "diff", "--no-renames", "--name-only", "-z", base+".."+sha)
	if err != nil {
		return nil, err
	}
	return splitNullLines(res.Stdout), nil
}

// DiffTreeNames lists changed paths introduced by sha itself without rename detection.
func (c *Client) DiffTreeNames(ctx context.Context, sha string) ([]string, error) {
	res, err := c.run(ctx, "diff-tree", "--no-renames", "--root", "-m", "--first-parent", "--no-commit-id", "--name-only", "-r", "-z", sha)
	if err != nil {
		return nil, err
	}
	return splitNullLines(res.Stdout), nil
}

// HeadBranch returns the checked-out branch, or "" for a detached HEAD.
//
// Shared so that deciding whether to touch a repo and reporting on it cannot
// drift apart on what "on a branch" means.
func (c *Client) HeadBranch(ctx context.Context) (string, error) {
	res, err := c.run(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(res.Stdout)
	if name == "HEAD" {
		return "", nil
	}
	return name, nil
}

// WorktreeCounts returns tracked changes and untracked files in the worktree.
//
// Two counts rather than one, because they carry different weight: a modified
// tracked file means someone is mid-edit, while an untracked file is usually
// scratch. Ignored files appear in neither count.
func (c *Client) WorktreeCounts(ctx context.Context) (changed, untracked int, err error) {
	res, err := c.run(ctx, "status", "--porcelain")
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "??") {
			untracked++
			continue
		}
		changed++
	}
	return changed, untracked, nil
}

// UpstreamCounts reports how many commits HEAD is behind and ahead of its
// upstream, and whether the branch has one at all.
func (c *Client) UpstreamCounts(ctx context.Context) (behind, ahead int, tracked bool, err error) {
	res, err := c.run(ctx, "rev-list", "--left-right", "--count", "@{u}...HEAD")
	if err != nil {
		var ee *sys.ExitError
		if errors.As(err, &ee) {
			return 0, 0, false, nil
		}
		return 0, 0, false, err
	}
	fields := strings.Fields(res.Stdout)
	if len(fields) != 2 {
		return 0, 0, false, nil
	}
	behind, errBehind := strconv.Atoi(fields[0])
	ahead, errAhead := strconv.Atoi(fields[1])
	if errBehind != nil || errAhead != nil {
		return 0, 0, false, nil
	}
	return behind, ahead, true, nil
}

// CheckoutStatus describes a git checkout's current branch, HEAD commit, and lag behind local origin/main.
type CheckoutStatus struct {
	Branch string
	Head   string
	Behind int
	Known  bool
}

// CheckoutFreshness inspects the current branch, HEAD SHA, and commits behind local origin/main without fetching.
// Offline/missing origin/main or shallow clones report Known=false instead of failing.
func (c *Client) CheckoutFreshness(ctx context.Context) CheckoutStatus {
	branch, err := c.HeadBranch(ctx)
	if err != nil {
		return CheckoutStatus{Branch: "unknown"}
	}
	if branch == "" {
		branch = "detached"
	}
	head, _ := c.RevParse(ctx, "HEAD")

	if res, shallowErr := c.run(ctx, "rev-parse", "--is-shallow-repository"); shallowErr == nil && strings.TrimSpace(res.Stdout) == "true" {
		return CheckoutStatus{Branch: branch, Head: head}
	}

	res, err := c.run(ctx, "rev-list", "--count", "HEAD..origin/main")
	if err != nil {
		return CheckoutStatus{Branch: branch, Head: head}
	}
	behind, convErr := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if convErr != nil || behind < 0 {
		return CheckoutStatus{Branch: branch, Head: head}
	}
	return CheckoutStatus{
		Branch: branch,
		Head:   head,
		Behind: behind,
		Known:  true,
	}
}

func splitNullLines(raw string) []string {
	parts := strings.Split(raw, "\x00")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
