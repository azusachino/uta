package policy

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/azusachino/uta/internal/workstation"
	"github.com/bmatcuk/doublestar/v4"
)

// Verdicts.
const (
	VerdictAllow = "allow"
	VerdictAsk   = "ask"
	VerdictDeny  = "deny"
)

// Actions uta can be asked to take on a repo.
const (
	ActionPush   = "push"
	ActionPROpen = "pr-open"
	ActionMerge  = "merge"
)

var actions = []string{ActionPush, ActionPROpen, ActionMerge}

// Run labels on an issue. They only add strictness; no label lowers a tier.
const (
	LabelRun      = "run"
	LabelReview   = "run:review"
	LabelPROnly   = "run:pr-only"
	classExternal = "external"
	classLive     = "live"
)

// workflowPaths are the protected paths a push itself must never carry. A
// workflow file defines the checks the whole repo runs, so a lane's edit to one
// needs the owner's review before it reaches a remote under the owner's key.
var workflowPaths = []string{".github/**"}

// Input is one question: may uta take Action on Repo? Paths are the changed
// paths relative to the repo root; nil means they are unknown. Labels are the
// issue's run labels.
type Input struct {
	Action string
	Repo   string
	Paths  []string
	Labels []string
}

// Decision is the policy's answer, printed as JSON by `uta policy check`.
type Decision struct {
	Verdict    string `json:"verdict"`
	Rule       string `json:"rule"`
	ReviewTier string `json:"review_tier"`
	Reason     string `json:"reason"`
}

// finding is one reason to hold a repo at a review tier.
type finding struct {
	tier   string
	rule   string
	reason string
}

// Evaluate applies the rules to in. An error means the input cannot be
// evaluated (unknown repo, unusable path, bad glob); it is not a verdict.
func Evaluate(in Input, runner *Runner, catalog *workstation.Catalog) (Decision, error) {
	repo, ok := catalog.Repos[in.Repo]
	if !ok {
		return Decision{}, fmt.Errorf("repo %q is not in platform.toml", in.Repo)
	}
	paths, err := cleanPaths(in.Paths)
	if err != nil {
		return Decision{}, err
	}
	if repo.Class == classExternal {
		return deny("external-deny", "external repos take no uta action"), nil
	}
	if !slices.Contains(actions, in.Action) {
		return deny("default-deny", fmt.Sprintf("no rule allows action %q", in.Action)), nil
	}
	rp, ok := runner.Repos[in.Repo]
	if !ok || !rp.Enabled {
		return deny("repo-disabled", fmt.Sprintf("%s is not enabled in runner.toml", in.Repo)), nil
	}

	patterns := slices.Concat(defaultProtectedPaths, runner.ProtectedPaths, rp.ExtraProtectedPaths)
	glob, err := matchProtected(paths, patterns)
	if err != nil {
		return Decision{}, err
	}

	// Findings are listed most specific first; on equal strictness the earliest wins.
	var found []finding
	if rp.Guard != "" {
		found = append(found, finding{TierOwnerReview, "repo-guard-" + in.Repo, rp.Guard})
	}
	if glob != "" {
		found = append(found, finding{TierOwnerReview, "protected-path",
			fmt.Sprintf("a changed path matches the protected pattern %s", glob)})
	}
	if paths == nil {
		found = append(found, finding{TierOwnerReview, "paths-unknown",
			"changed paths were not given, so the change is treated as protected"})
	}
	if repo.Class == classLive {
		found = append(found, finding{TierOwnerReview, "live-owner-review", "live repos always go to owner review"})
	}
	for _, label := range in.Labels {
		switch label {
		case LabelReview:
			found = append(found, finding{TierCrossReview, "label-run-review", "the run:review label asks for one cross-family review"})
		case LabelPROnly:
			found = append(found, finding{TierOwnerReview, "label-run-pr-only", "the run:pr-only label sends the PR to owner review"})
		}
	}
	tier := rp.Tier()
	found = append(found, finding{tier, "runner-review-tier", fmt.Sprintf("runner.toml review_tier is %s", tier)})

	best := found[0]
	for _, f := range found[1:] {
		if tierStrictness[f.tier] > tierStrictness[best.tier] {
			best = f
		}
	}

	verdict := VerdictAllow
	if in.Action == ActionPush {
		workflow, err := matchProtected(paths, workflowPaths)
		if err != nil {
			return Decision{}, err
		}
		if workflow != "" {
			return Decision{
				Verdict:    VerdictAsk,
				Rule:       "protected-workflow-push",
				ReviewTier: best.tier,
				Reason: fmt.Sprintf("a changed path matches %s, and a workflow file needs owner review before it is pushed",
					workflow),
			}, nil
		}
	}
	if in.Action == ActionMerge && best.tier == TierOwnerReview {
		verdict = VerdictAsk
	}
	return Decision{Verdict: verdict, Rule: best.rule, ReviewTier: best.tier, Reason: best.reason}, nil
}

func deny(rule, reason string) Decision {
	return Decision{Verdict: VerdictDeny, Rule: rule, Reason: reason}
}

// cleanPaths normalises changed paths and rejects any that leave the repo.
// A nil slice stays nil: the caller did not know the changed paths.
func cleanPaths(paths []string) ([]string, error) {
	if paths == nil {
		return nil, nil
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		clean := path.Clean(p)
		if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return nil, fmt.Errorf("path %q must be relative to the repo root", p)
		}
		out = append(out, clean)
	}
	return out, nil
}

// matchProtected returns the first pattern that matches a changed path, or "".
func matchProtected(paths, patterns []string) (string, error) {
	for _, p := range paths {
		for _, pattern := range patterns {
			ok, err := doublestar.Match(pattern, p)
			if err != nil {
				return "", fmt.Errorf("protected pattern %q: %w", pattern, err)
			}
			if ok {
				return pattern, nil
			}
		}
	}
	return "", nil
}
