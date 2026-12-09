// Package pr implements the `uta pr` command group. It opens a pull request, and
// merges one only when policy allows it and the live pull request still matches
// what the run reviewed.
package pr

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/gate"
	"github.com/azusachino/uta/internal/policy"
	"github.com/spf13/cobra"
)

// labelRunning is the label a run holds on an issue while it works it.
const labelRunning = "running"

// Command builds the `uta pr` command group.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pr",
		Short: "Open or merge a pull request, gated by policy",
	}
	cmd.AddCommand(openCommand(env))
	cmd.AddCommand(mergeCommand(env))
	return cmd
}

// prInfo is the part of a pull request that gh reports. HeadRefOid is set by
// `gh pr view` only, and Files are the paths the pull request changes.
type prInfo struct {
	Number     int      `json:"number"`
	URL        string   `json:"url"`
	State      string   `json:"state"`
	HeadRefOid string   `json:"headRefOid"`
	Files      []prFile `json:"files"`
}

// prFile is one changed path in a pull request, as gh reports it.
type prFile struct {
	Path string `json:"path"`
}

// filePaths lists the paths the pull request changes.
func (p prInfo) filePaths() []string {
	out := make([]string, 0, len(p.Files))
	for _, f := range p.Files {
		out = append(out, f.Path)
	}
	return out
}

// openReport is the result of `uta pr open`.
type openReport struct {
	Created bool   `json:"created"`
	Number  int    `json:"number"`
	URL     string `json:"url"`
	State   string `json:"state"`
}

// mergeReport is the result of `uta pr merge`. A refusal fills the verdict, rule
// and reason with what stopped it.
type mergeReport struct {
	Repo       string `json:"repo"`
	PR         int    `json:"pr"`
	HeadSHA    string `json:"head_sha"`
	Verdict    string `json:"verdict"`
	Rule       string `json:"rule"`
	ReviewTier string `json:"review_tier"`
	Reason     string `json:"reason"`
	Merged     bool   `json:"merged"`
}

// verdictFile is the cross-review verdict the runner hands to `uta pr merge`.
// FamiliesUsed lists the model families the run already used, so the reviewer
// must come from a family outside them.
type verdictFile struct {
	Verdict        string   `json:"verdict"`
	HeadSHA        string   `json:"head_sha"`
	ReviewerFamily string   `json:"reviewer_family"`
	FamiliesUsed   []string `json:"families_used"`
}

// label is one issue label as gh reports it.
type label struct {
	Name string `json:"name"`
}

// issueView is the part of an issue that the merge check reads.
type issueView struct {
	State  string  `json:"state"`
	Labels []label `json:"labels"`
}

// labelNames lists the issue's label names.
func (v issueView) labelNames() []string {
	out := make([]string, 0, len(v.Labels))
	for _, l := range v.Labels {
		out = append(out, l.Name)
	}
	return out
}

// unionStrings returns every string in either list, first occurrence first.
func unionStrings(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	seen := make(map[string]struct{}, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if s == "" {
				continue
			}
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// unionPaths folds the pull request's own file list into the caller's --paths, so
// the caller can only add strictness. Neither side naming a path stays unknown,
// which policy treats as protected.
func unionPaths(caller, live []string) []string {
	if caller == nil && len(live) == 0 {
		return nil
	}
	return unionStrings(caller, live)
}

// mergeNeedsVerdict reports whether a tier at or above cross-review must hand
// over a reviewer's verdict file before the merge.
func mergeNeedsVerdict(tier string) bool {
	return tier == policy.TierCrossReview || tier == policy.TierOwnerReview
}

func openCommand(env *cli.Env) *cobra.Command {
	var repo, dir, head, base, title, body, configPath, platformPath string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "open --repo <name> --dir <path> --head <branch> --base <branch> --title <t>",
		Short: "Open a pull request, or return the one already open for the head",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			runner, catalog, err := gate.Inputs(env, configPath, platformPath)
			if err != nil {
				return err
			}
			decision, err := policy.Evaluate(policy.Input{Action: policy.ActionPROpen, Repo: repo}, runner, catalog)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
			if decision.Verdict != policy.VerdictAllow {
				return gate.Refuse(env, asJSON, decision, decision.Reason)
			}

			// Look first, so a second run for the same head returns the PR it opened.
			prs, err := listPRs(env, dir, head)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			created := len(prs) == 0
			if created {
				if _, err := gate.Request(env, dir, "gh", "pr", "create", "--head", head, "--base", base, "--title", title, "--body", body); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				if prs, err = listPRs(env, dir, head); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				if len(prs) == 0 {
					return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("gh pr create: no pull request found for %s", head)}
				}
			}
			pr := prs[0]
			rep := openReport{Created: created, Number: pr.Number, URL: pr.URL, State: pr.State}
			return gate.Report(env, asJSON, rep, pr.URL)
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repo name from platform.toml (required)")
	cmd.Flags().StringVar(&dir, "dir", "", "checkout directory the gh commands run in (required)")
	cmd.Flags().StringVar(&head, "head", "", "head branch (required)")
	cmd.Flags().StringVar(&base, "base", "", "base branch (required)")
	cmd.Flags().StringVar(&title, "title", "", "pull request title (required)")
	cmd.Flags().StringVar(&body, "body", "", "pull request body")
	cmd.Flags().StringVar(&configPath, "config", "", "runner.toml path (default: $XDG_CONFIG_HOME/uta/runner.toml, then <root>/.config/uta/runner.toml)")
	cmd.Flags().StringVar(&platformPath, "platform", "", "platform.toml path (default: workstation root)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	for _, name := range []string{"repo", "dir", "head", "base", "title"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func mergeCommand(env *cli.Env) *cobra.Command {
	var repo, pathsCSV, labelsCSV, verdictPath, expectSHA, configPath, platformPath string
	var number, issue int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "merge --repo <name> --pr <number> --expect-sha <sha>",
		Short: "Squash-merge a pull request that policy and the live checks allow",
		Long: `Squash-merge one pull request when policy allows the merge and the live pull
request still has the head SHA the run reviewed. A cross-review repo also needs
a verdict file, and --issue checks that the issue is still open and running.

The pull request's own changed paths and the issue's own labels are read from
GitHub and unioned with --paths and --labels, so a caller can add strictness but
never remove it.

Exit 0 means merged. Exit 3 means refused, and the report names the rule.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if number <= 0 {
				return &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("--pr must be a positive number, got %d", number)}
			}
			root, err := env.Root()
			if err != nil {
				return err
			}
			runner, catalog, err := gate.Inputs(env, configPath, platformPath)
			if err != nil {
				return err
			}
			entry, ok := catalog.Repos[repo]
			if !ok {
				return &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("repo %q is not in platform.toml", repo)}
			}
			dir := entry.Path(root)

			in := policy.Input{Action: policy.ActionMerge, Repo: repo, Labels: gate.SplitCSV(labelsCSV)}
			// Without --paths the changed paths are unknown, and the policy treats that as protected.
			if c.Flags().Changed("paths") {
				in.Paths = gate.SplitCSV(pathsCSV)
			}
			rep := mergeReport{Repo: repo, PR: number, HeadSHA: expectSHA}
			refuse := func(rule, reason string) error {
				rep.Verdict, rep.Rule, rep.Reason = policy.VerdictDeny, rule, reason
				return gate.Refuse(env, asJSON, rep, reason)
			}
			// A deny comes from the repo's class and runner.toml, so it stops the merge
			// before any gh read. An ask is not final here: GitHub may hold paths or
			// labels this caller did not name, and the live read below settles them.
			if pre, err := policy.Evaluate(in, runner, catalog); err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			} else if pre.Verdict == policy.VerdictDeny {
				rep.Verdict, rep.Rule, rep.ReviewTier, rep.Reason = pre.Verdict, pre.Rule, pre.ReviewTier, pre.Reason
				return gate.Refuse(env, asJSON, rep, pre.Reason)
			}

			// GitHub is the second witness: the pull request's own file list and the
			// issue's own labels are unioned in, so a caller that omits --paths or
			// --labels can only be more strict than it claimed, never weaker.
			live, err := viewPR(env, dir, number)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			in.Paths = unionPaths(in.Paths, live.filePaths())
			var iss issueView
			if issue > 0 {
				if iss, err = viewIssue(env, dir, issue); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				in.Labels = unionStrings(in.Labels, iss.labelNames())
			}
			decision, err := policy.Evaluate(in, runner, catalog)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
			rep.Verdict, rep.Rule, rep.ReviewTier, rep.Reason = decision.Verdict, decision.Rule, decision.ReviewTier, decision.Reason
			if decision.Verdict != policy.VerdictAllow {
				return gate.Refuse(env, asJSON, rep, decision.Reason)
			}

			switch {
			case live.State != "OPEN":
				return refuse("pr-not-open", fmt.Sprintf("PR #%d is %s, not OPEN", number, live.State))
			case live.HeadRefOid != expectSHA:
				return refuse("head-sha-mismatch", fmt.Sprintf("PR #%d head is %s, not the expected %s", number, live.HeadRefOid, expectSHA))
			}

			if mergeNeedsVerdict(decision.ReviewTier) {
				if reason := reviewBlock(verdictPath, expectSHA); reason != "" {
					return refuse("review-verdict", reason)
				}
			}
			if issue > 0 {
				if reason := issueRunning(iss); reason != "" {
					return refuse("issue-not-running", reason)
				}
			}

			if _, err := gate.Request(env, dir, "gh", "pr", "merge", strconv.Itoa(number), "--squash", "--delete-branch", "--match-head-commit", expectSHA); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			rep.Merged = true
			return gate.Report(env, asJSON, rep, fmt.Sprintf("merged %s #%d", repo, number))
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repo name from platform.toml (required)")
	cmd.Flags().IntVar(&number, "pr", 0, "pull request number (required)")
	cmd.Flags().StringVar(&expectSHA, "expect-sha", "", "head commit the pull request must still have (required)")
	cmd.Flags().StringVar(&pathsCSV, "paths", "", "changed paths, comma-separated, relative to the repo root")
	cmd.Flags().StringVar(&labelsCSV, "labels", "", "issue run labels, comma-separated (run, run:review, run:pr-only)")
	cmd.Flags().StringVar(&verdictPath, "verdict-file", "", "cross-review verdict JSON (required when the tier is cross-review)")
	cmd.Flags().IntVar(&issue, "issue", 0, "issue that must still be OPEN and carry the running label")
	cmd.Flags().StringVar(&configPath, "config", "", "runner.toml path (default: $XDG_CONFIG_HOME/uta/runner.toml, then <root>/.config/uta/runner.toml)")
	cmd.Flags().StringVar(&platformPath, "platform", "", "platform.toml path (default: workstation root)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	for _, name := range []string{"repo", "pr", "expect-sha"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

// listPRs returns the pull requests for head, open or closed, newest first.
func listPRs(env *cli.Env, dir, head string) ([]prInfo, error) {
	out, err := gate.Request(env, dir, "gh", "pr", "list", "--head", head, "--state", "all", "--json", "number,url,state")
	if err != nil {
		return nil, err
	}
	var prs []prInfo
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return nil, fmt.Errorf("gh pr list: %w", err)
	}
	return prs, nil
}

// viewPR reads one pull request as it is now, including its head SHA.
func viewPR(env *cli.Env, dir string, number int) (prInfo, error) {
	out, err := gate.Request(env, dir, "gh", "pr", "view", strconv.Itoa(number), "--json", "headRefOid,state,url,files")
	if err != nil {
		return prInfo{}, err
	}
	var pr prInfo
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return prInfo{}, fmt.Errorf("gh pr view: %w", err)
	}
	return pr, nil
}

// reviewBlock names why the verdict file does not allow the merge, or returns ""
// when it does.
func reviewBlock(path, sha string) string {
	if path == "" {
		return "cross-review needs --verdict-file"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("read verdict file: %v", err)
	}
	var v verdictFile
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Sprintf("verdict file is not JSON: %v", err)
	}
	switch {
	case v.Verdict != "APPROVE":
		return fmt.Sprintf("reviewer verdict is %q, not APPROVE", v.Verdict)
	case v.HeadSHA != sha:
		return fmt.Sprintf("verdict is for %s, not %s", v.HeadSHA, sha)
	case v.ReviewerFamily == "":
		return "verdict file names no reviewer_family"
	case slices.Contains(v.FamiliesUsed, v.ReviewerFamily):
		return fmt.Sprintf("reviewer family %s already worked this run", v.ReviewerFamily)
	}
	return ""
}

// issueRunning names why the issue does not allow the merge, or returns "" when
// it does. The issue is read once, and that same read supplies the labels the
// policy evaluation unions in.
func issueRunning(iss issueView) string {
	if iss.State != "OPEN" {
		return fmt.Sprintf("issue is %s, not OPEN", iss.State)
	}
	for _, name := range iss.labelNames() {
		if name == labelRunning {
			return ""
		}
	}
	return fmt.Sprintf("issue does not carry the %s label", labelRunning)
}

// viewIssue reads one issue's state and labels as they are now. An error means
// gh could not read the issue.
func viewIssue(env *cli.Env, dir string, number int) (issueView, error) {
	out, err := gate.Request(env, dir, "gh", "issue", "view", strconv.Itoa(number), "--json", "state,labels")
	if err != nil {
		return issueView{}, err
	}
	var iss issueView
	if err := json.Unmarshal([]byte(out), &iss); err != nil {
		return issueView{}, fmt.Errorf("gh issue view: %w", err)
	}
	return iss, nil
}
