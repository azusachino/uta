package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
)

// GitHub label vocabulary of the issue queue. A `run*` label asks for a run; the
// claim labels keep a run from starting twice.
const (
	LabelRun     = "run"
	LabelReview  = "run:review"
	LabelPROnly  = "run:pr-only"
	LabelDraft   = "draft"
	LabelRunning = "running"
	LabelDone    = "done"
	LabelBlocked = "blocked"
)

// StartActorType is the GitHub actor type whose run label may start a run: a user
// account, never a bot. Which login that is comes from runner.toml's start_actor;
// UTA_RUNNER_AUTHORS can widen who may *author* an issue that asks for a run, but
// it never widens who may add the label that starts one.
const StartActorType = "User"

// PRStateMerged is the pull request state that ends a run: `gh pr view` reports
// OPEN, CLOSED or MERGED.
const PRStateMerged = "MERGED"

// RunLabels are the labels that ask for a run, least strict first.
var RunLabels = []string{LabelRun, LabelReview, LabelPROnly}

// claimLabels mark an issue a run must not start: already running, or finished.
var claimLabels = []string{LabelRunning, LabelDone, LabelBlocked}

// ghBinary is the only GitHub client the runner uses, so every request is one
// argv a test can script through sys.FakeRunner.
const ghBinary = "gh"

var (
	// ErrGitHub marks a gh request the runner refuses to build or cannot parse.
	ErrGitHub = errors.New("github request failed")

	// ErrNotClaimable means the issue no longer carries the claim a landing step
	// requires: it is closed, or its running label is gone.
	ErrNotClaimable = errors.New("issue is not claimable")
)

// GitHub reads and writes the issue queue through `gh`. Every method is one gh
// invocation, so unit tests are hermetic and a live call is easy to audit.
type GitHub struct {
	Runner sys.Runner
	// Dir is the working directory gh runs in; empty uses the daemon's.
	Dir string
	// StartActor is the GitHub login whose run label starts a run, from
	// runner.toml's start_actor. Empty starts nothing: no label then names the
	// one actor allowed to ask for a run.
	StartActor string
}

// EligibleIssue is one issue that may start a run, with the issue body
// snapshotted at claim time so a later edit cannot inject instructions.
type EligibleIssue struct {
	Number        int      `json:"number"`
	Title         string   `json:"title"`
	Body          string   `json:"body"`
	Author        string   `json:"author"`
	Labels        []string `json:"labels"`
	EventID       string   `json:"event_id"`
	EffectiveTier string   `json:"effective_tier"`
}

// ghActor is the timeline actor of an event.
type ghActor struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// ghLabel is a label as issue and timeline JSON report it.
type ghLabel struct {
	Name string `json:"name"`
}

// ghIssue is the part of an issue the poller reads.
type ghIssue struct {
	Number int       `json:"number"`
	State  string    `json:"state"`
	Title  string    `json:"title"`
	Body   string    `json:"body"`
	Author ghActor   `json:"author"`
	Labels []ghLabel `json:"labels"`
}

// timelineEvent is one issue timeline entry. Only `labeled`, `unlabeled` and the
// actor matter; the rest is carried for debugging a claim.
type timelineEvent struct {
	ID        int64    `json:"id"`
	Event     string   `json:"event"`
	Label     *ghLabel `json:"label"`
	Actor     *ghActor `json:"actor"`
	CreatedAt string   `json:"created_at"`
}

// labelName is the event's label name, or "" for an event without one.
func (e timelineEvent) labelName() string {
	if e.Label == nil {
		return ""
	}
	return e.Label.Name
}

// output runs one gh command and returns its stdout. Every request is bounded: a
// gh call waiting on auth or a dropped connection would otherwise hold the daemon
// for as long as the socket lives.
func (g *GitHub) output(ctx context.Context, args ...string) (string, error) {
	if g.Runner == nil {
		return "", fmt.Errorf("%w: no command runner", ErrGitHub)
	}
	ceiling, err := sys.NetworkCeiling(os.Getenv, sys.NetworkRequest)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrGitHub, err)
	}
	res, err := g.Runner.Run(ctx, sys.Cmd{Name: ghBinary, Args: args, Dir: g.Dir, Timeout: ceiling})
	if res.TimedOut {
		return "", fmt.Errorf("%w: gh %s: timed out after %s", ErrGitHub, strings.Join(args, " "), ceiling)
	}
	if err != nil {
		return "", fmt.Errorf("%w: gh %s: %v", ErrGitHub, strings.Join(args, " "), err)
	}
	return res.Stdout, nil
}

// issueLabels reads the label names of one issue.
func (g *GitHub) issueLabels(ctx context.Context, repoSlug string, number int) ([]string, error) {
	out, err := g.output(ctx, "issue", "view", strconv.Itoa(number), "--repo", repoSlug, "--json", "state,labels")
	if err != nil {
		return nil, err
	}
	var iss ghIssue
	if err := json.Unmarshal([]byte(out), &iss); err != nil {
		return nil, fmt.Errorf("%w: gh issue view: %v", ErrGitHub, err)
	}
	names := make([]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		names = append(names, l.Name)
	}
	sort.Strings(names)
	return names, nil
}

// FindEligibleIssues lists the open issues in repoSlug that ask for a run and
// carry no claim label, keeping the ones whose most recent unpaired run label was
// added by the start actor. Results are ordered by issue number.
//
// allowedAuthors is the author allowlist: the start actor, plus any login
// UTA_RUNNER_AUTHORS names (comma separated). Public repos need it because
// anyone may open an issue.
func (g *GitHub) FindEligibleIssues(ctx context.Context, repoSlug string, allowedAuthors []string) ([]EligibleIssue, error) {
	if strings.TrimSpace(repoSlug) == "" {
		return nil, fmt.Errorf("%w: a repo slug is required", ErrGitHub)
	}
	out, err := g.output(ctx,
		"issue", "list", "--repo", repoSlug, "--state", "open", "--limit", "200",
		"--json", "number,title,body,author,labels,state")
	if err != nil {
		return nil, err
	}
	var issues []ghIssue
	if err := json.Unmarshal([]byte(out), &issues); err != nil {
		return nil, fmt.Errorf("%w: gh issue list: %v", ErrGitHub, err)
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })

	eligible := []EligibleIssue{}
	for _, iss := range issues {
		labels := labelNames(iss.Labels)
		if !wantsRun(labels) || hasAny(labels, claimLabels) {
			continue
		}
		if !g.authorAllowed(iss.Author.Login, allowedAuthors) {
			continue
		}
		event, err := g.startEvent(ctx, repoSlug, iss.Number, labels)
		if err != nil {
			return nil, err
		}
		if event == nil {
			continue
		}
		eligible = append(eligible, EligibleIssue{
			Number:        iss.Number,
			Title:         iss.Title,
			Body:          iss.Body,
			Author:        iss.Author.Login,
			Labels:        labels,
			EventID:       strconv.FormatInt(event.ID, 10),
			EffectiveTier: TierForLabels(labels),
		})
	}
	return eligible, nil
}

// startEvent returns the most recent unpaired run-label event on the issue, or
// nil when the issue's run label cannot start a run.
//
// The timeline is paginated to its tail because the start label is usually the
// newest event; the owner tap that matters is the last one, and an older
// author-verified label must not stand in for it.
func (g *GitHub) startEvent(ctx context.Context, repoSlug string, number int, labels []string) (*timelineEvent, error) {
	events, err := g.timeline(ctx, repoSlug, number)
	if err != nil {
		return nil, err
	}
	unlabeled := map[string]bool{}
	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		name := event.labelName()
		if name == "" {
			continue
		}
		switch event.Event {
		case "unlabeled":
			unlabeled[name] = true
		case "labeled":
			if !slices.Contains(RunLabels, name) || unlabeled[name] {
				continue
			}
			// An active label is one the issue still carries; a label removed
			// and re-added later is represented by its own newest event.
			if !slices.Contains(labels, name) {
				continue
			}
			if !g.ownsStart(event) {
				return nil, nil
			}
			return &event, nil
		}
	}
	return nil, nil
}

// ownsStart reports whether the event's actor may start a run: the configured
// start_actor's user account, never a bot or another collaborator.
func (g *GitHub) ownsStart(event timelineEvent) bool {
	return g.StartActor != "" && event.Actor != nil &&
		event.Actor.Login == g.StartActor && event.Actor.Type == StartActorType
}

// timeline returns every event of an issue's timeline, following gh's pages.
//
// `gh api --paginate` prints one JSON array per page with nothing between them, so
// a streaming decoder reads all of them without depending on --slurp.
func (g *GitHub) timeline(ctx context.Context, repoSlug string, number int) ([]timelineEvent, error) {
	out, err := g.output(ctx, "api", "--paginate",
		fmt.Sprintf("repos/%s/issues/%d/timeline", repoSlug, number))
	if err != nil {
		return nil, err
	}
	var events []timelineEvent
	dec := json.NewDecoder(strings.NewReader(out))
	for {
		var page []timelineEvent
		if err := dec.Decode(&page); err != nil {
			if errors.Is(err, io.EOF) {
				return events, nil
			}
			return nil, fmt.Errorf("%w: gh api timeline: %v", ErrGitHub, err)
		}
		events = append(events, page...)
	}
}

// ClaimIssue marks the issue as running, and removes draft when bot set it. The
// caller appends the local claim first: the durable intent exists before GitHub
// is written to.
func (g *GitHub) ClaimIssue(ctx context.Context, repoSlug string, number int) error {
	labels, err := g.issueLabels(ctx, repoSlug, number)
	if err != nil {
		return err
	}
	args := []string{"issue", "edit", strconv.Itoa(number), "--repo", repoSlug, "--add-label", LabelRunning}
	if slices.Contains(labels, LabelDraft) {
		args = append(args, "--remove-label", LabelDraft)
	}
	_, err = g.output(ctx, args...)
	return err
}

// FinishIssue closes the claim: running comes off and done or blocked goes on.
// The summary comment is the record the owner reads from GitHub.
func (g *GitHub) FinishIssue(ctx context.Context, repoSlug string, number int, status Status, summary string) error {
	label := LabelBlocked
	if status == StatusMerged {
		label = LabelDone
	}
	if _, err := g.output(ctx, "issue", "edit", strconv.Itoa(number), "--repo", repoSlug,
		"--remove-label", LabelRunning, "--add-label", label); err != nil {
		return err
	}
	if strings.TrimSpace(summary) == "" {
		return nil
	}
	_, err := g.output(ctx, "issue", "comment", strconv.Itoa(number), "--repo", repoSlug, "--body", summary)
	return err
}

// VerifyClaim re-reads the issue right before a boundary write: it must still be
// open and still carry the running label, or the run must not push or merge.
func (g *GitHub) VerifyClaim(ctx context.Context, repoSlug string, number int) error {
	out, err := g.output(ctx, "issue", "view", strconv.Itoa(number), "--repo", repoSlug, "--json", "state,labels")
	if err != nil {
		return err
	}
	var iss ghIssue
	if err := json.Unmarshal([]byte(out), &iss); err != nil {
		return fmt.Errorf("%w: gh issue view: %v", ErrGitHub, err)
	}
	if iss.State != "OPEN" {
		return fmt.Errorf("%w: issue #%d is %s, not OPEN", ErrNotClaimable, number, iss.State)
	}
	if !hasAny(labelNames(iss.Labels), []string{LabelRunning}) {
		return fmt.Errorf("%w: issue #%d no longer carries the %s label", ErrNotClaimable, number, LabelRunning)
	}
	return nil
}

// ghPullRequest is the part of a pull request a resumed landing re-reads.
type ghPullRequest struct {
	State string `json:"state"`
	URL   string `json:"url"`
}

// PRState is the pull request state and URL of one landing. A resumed landing
// re-reads it before the claim, because a crash after the merge left a run whose
// pull request is already merged and whose issue is already closed.
func (g *GitHub) PRState(ctx context.Context, repoSlug string, number int) (state, url string, err error) {
	if strings.TrimSpace(repoSlug) == "" {
		return "", "", fmt.Errorf("%w: a repo slug is required", ErrGitHub)
	}
	if number <= 0 {
		return "", "", fmt.Errorf("%w: pull request %d is not a positive number", ErrGitHub, number)
	}
	out, err := g.output(ctx, "pr", "view", strconv.Itoa(number), "--repo", repoSlug, "--json", "state,url")
	if err != nil {
		return "", "", err
	}
	var pr ghPullRequest
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return "", "", fmt.Errorf("%w: gh pr view: %v", ErrGitHub, err)
	}
	return pr.State, pr.URL, nil
}

// TierForLabels resolves the run labels on an issue to one tier by strictness, so
// run:pr-only beats run:review beats run whatever order they appear in.
func TierForLabels(labels []string) string {
	tier := policy.TierGateOnly
	for _, label := range labels {
		switch label {
		case LabelReview:
			tier = policy.StrictestTier(tier, policy.TierCrossReview)
		case LabelPROnly:
			tier = policy.StrictestTier(tier, policy.TierOwnerReview)
		}
	}
	return tier
}

// labelNames flattens gh labels to their names.
func labelNames(labels []ghLabel) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		out = append(out, l.Name)
	}
	return out
}

// wantsRun reports whether any label asks for a run.
func wantsRun(labels []string) bool { return hasAny(labels, RunLabels) }

// hasAny reports whether labels holds one of want.
func hasAny(labels, want []string) bool {
	for _, l := range labels {
		if slices.Contains(want, l) {
			return true
		}
	}
	return false
}

// authorAllowed reports whether login may author an issue that starts a run. With
// no allowlist the start actor is the only author allowed.
func (g *GitHub) authorAllowed(login string, allowed []string) bool {
	if login == "" {
		return false
	}
	if len(allowed) == 0 {
		return g.StartActor != "" && login == g.StartActor
	}
	return slices.Contains(allowed, login)
}

var (
	githubSSHRe   = regexp.MustCompile(`^(?:ssh://)?git@github\.com[:/]([\w.-]+)/([\w.-]+?)(?:\.git)?/?$`)
	githubHTTPSRe = regexp.MustCompile(`^https?://github\.com/([\w.-]+)/([\w.-]+?)(?:\.git)?/?$`)
	bareSlugRe    = regexp.MustCompile(`^([\w.-]+)/([\w.-]+)$`)
)

// RepoSlug turns a catalog URL, or a bare owner/repo, into the GitHub slug the
// timeline API takes. An SSH address is the expected form; a web URL is accepted
// because platform.toml may record one.
func RepoSlug(url string) (string, error) {
	raw := strings.TrimSpace(url)
	for _, re := range []*regexp.Regexp{githubSSHRe, githubHTTPSRe} {
		if match := re.FindStringSubmatch(raw); match != nil {
			return match[1] + "/" + match[2], nil
		}
	}
	if match := bareSlugRe.FindStringSubmatch(raw); match != nil {
		return match[1] + "/" + match[2], nil
	}
	return "", fmt.Errorf("%w: %q is not a GitHub repo URL or owner/repo slug", ErrGitHub, url)
}
