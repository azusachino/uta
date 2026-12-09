package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
)

// The harnesses a review route may name. A podman review always runs pi; a
// host-readonly review runs claude or agy, both confined to reading.
const (
	harnessClaude = "claude"
	harnessAgy    = "agy"
)

// claudeReviewTools is the whole toolset a host claude reviewer keeps: it may
// read and search the snapshot and nothing else. Listing what stays is stricter
// than listing what goes, because a tool the harness adds later is excluded by
// default; --strict-mcp-config keeps an MCP server out of the review too.
const claudeReviewTools = "Read,Grep,Glob"

// Review verdict words as a reviewer answers them. The journal and verdict.json
// spell them internal/feature/pr's way, APPROVE and REQUEST_CHANGES, so the merge
// guard reads one vocabulary and not two.
const (
	reviewPass = "pass"
	reviewFail = "fail"
)

// reviewNoAnswer is the summary recorded for a reviewer that printed no parseable
// verdict. An unreadable answer is a rejection, never a pass.
const reviewNoAnswer = "the reviewer printed no verdict"

// verdictDoc is `<run_dir>/verdict.json`. Its field names are internal/feature/pr's
// verdictFile: the merge guard refuses unless the reviewer approved exactly the
// head SHA it is about to merge, from a family the run has not used.
type verdictDoc struct {
	Verdict        string   `json:"verdict"`
	HeadSHA        string   `json:"head_sha"`
	ReviewerFamily string   `json:"reviewer_family"`
	FamiliesUsed   []string `json:"families_used"`
}

// reviewerAnswer is the reviewer's own reply.
type reviewerAnswer struct {
	Verdict string `json:"verdict"`
	Summary string `json:"summary"`
}

// reviewerRun is what one reviewer process produced. Err is the process error,
// kept alongside the output so a stream that died mid-write still reports its
// tokens, its rate limit and whatever verdict it managed to print.
type reviewerRun struct {
	Text      string
	Tokens    int64
	RateLimit bool
	TimedOut  bool
	Err       error
}

// review starts the cross-family read-only reviewer for one cross-review run:
// select a route outside the families the run already used, snapshot the change
// into <run_dir>/review, run the reviewer with no write access and no repository,
// then record the verdict, write <run_dir>/verdict.json and let the state machine
// decide between landing and a fix round.
func (d *Daemon) review(ctx context.Context, handle RunHandle, action Action, now time.Time) (RunReport, error) {
	repo, ok := d.Catalog.Repos[handle.State.Repo]
	if !ok {
		return d.stop(ctx, handle, action, fmt.Sprintf("repo %q is not in platform.toml", handle.State.Repo), now)
	}
	role := action.Role
	if role == "" {
		role = RoleReviewer
	}
	route, err := SelectRoute(role, d.Config.Roles[role].Routes, handle.State.Cooldowns, handle.State.FamiliesUsed, now)
	if err != nil {
		if errors.Is(err, ErrAllRoutesCooling) {
			var cooling *CoolingError
			retry := now.Add(time.Duration(d.Config.Cooldown))
			if errors.As(err, &cooling) {
				retry = cooling.RetryAfter
			}
			return d.pause(handle, action, retry, err.Error(), now)
		}
		// ErrNoEligibleRoute: no route is left outside the used families, so no
		// independent review is possible and the run must not merge its own work.
		return d.stop(ctx, handle, action, err.Error(), now)
	}

	paths := d.runPaths(handle)
	head, err := d.gitOutput(ctx, "", "-C", paths.hostRepo, "rev-parse", "HEAD")
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}
	if err := d.writeReviewBundle(ctx, handle, paths, baseBranch(repo)); err != nil {
		return d.stop(ctx, handle, action, "prepare the review bundle: "+err.Error(), now)
	}

	run := d.runReviewer(ctx, handle, paths, route)
	if run.RateLimit {
		return d.cool(handle, action, route, run.Tokens, now)
	}

	answer, parsed := parseReviewVerdict(run.Text)
	if !parsed && run.Err != nil && strings.TrimSpace(run.Text) == "" {
		// The reviewer never answered at all, so there is no verdict to record
		// and nothing a fixer could act on.
		if run.TimedOut {
			return d.stop(ctx, handle, action, fmt.Sprintf("the reviewer timed out after %s", time.Duration(d.Config.LaneTimeout)), now)
		}
		return d.stop(ctx, handle, action, "the reviewer did not run: "+run.Err.Error(), now)
	}
	summary := strings.TrimSpace(answer.Summary)
	switch {
	case !parsed:
		summary = reviewNoAnswer
	case summary == "":
		summary = "the reviewer gave no summary"
	}
	if run.Err != nil {
		summary = fmt.Sprintf("%s (the reviewer exited in error: %v)", summary, run.Err)
	}

	// Only an explicit pass approves. Malformed output, a missing answer and a
	// failed process all fall here, so the run never lands unreviewed.
	approved := parsed && answer.Verdict == reviewPass
	verdict := VerdictRequestChanges
	if approved {
		verdict = VerdictApprove
	}
	doc := verdictDoc{
		Verdict:        verdict,
		HeadSHA:        head,
		ReviewerFamily: route.Family,
		FamiliesUsed:   append([]string{}, handle.State.FamiliesUsed...),
	}
	if err := writeVerdict(paths.verdict, doc); err != nil {
		return d.describe(handle, action, action), err
	}

	event := NewEvent(KindReviewResult, now)
	event.RunID, event.Repo, event.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	event.Route = routePtr(RouteFromPolicy(route))
	event.Verdict = verdict
	event.Tokens = run.Tokens
	event.Reason = summary
	if err := Append(handle.Journal, event); err != nil {
		return d.describe(handle, action, action), err
	}

	state, err := Replay(handle.Journal)
	if err != nil {
		return d.describe(handle, action, action), err
	}
	report := d.describe(handle, action, action)
	report.Step, report.Status = state.Step, state.Status
	if approved {
		report.Reason = fmt.Sprintf("the %s reviewer approved %s at %s", route.Family, handle.State.Repo, shortSHA(head))
	} else {
		report.Reason = fmt.Sprintf("the %s reviewer rejected the change: %s", route.Family, firstLine(summary))
	}
	return report, nil
}

// writeReviewBundle snapshots exactly what the reviewer may read: the diff against
// the trusted base ref, the issue as it was claimed, and the gate log when there is
// one. The diff is read from the runner's own copy, never from the lane checkout,
// so a lane cannot move the ref the diff is measured against. The reviewer gets
// this directory and never the repository, so no repo code can run during review.
func (d *Daemon) writeReviewBundle(ctx context.Context, handle RunHandle, paths runPaths, base string) error {
	if err := os.RemoveAll(paths.review); err != nil {
		return err
	}
	if err := os.MkdirAll(paths.review, dirPerm); err != nil {
		return err
	}
	diff, err := d.gitOutput(ctx, "", "-C", paths.hostRepo, "diff", "origin/"+base+"..HEAD")
	if err != nil {
		return err
	}
	if diff != "" {
		diff += "\n"
	}
	if err := os.WriteFile(filepath.Join(paths.review, diffFile), []byte(diff), filePerm); err != nil {
		return err
	}
	issue := fmt.Sprintf("# %s\n\n%s\n\nRun `%s`, issue #%d of %s.\n",
		handle.State.IssueTitle, strings.TrimSpace(handle.State.IssueBody),
		handle.RunID, handle.State.Issue, handle.State.Repo)
	if err := os.WriteFile(filepath.Join(paths.review, issueFile), []byte(issue), filePerm); err != nil {
		return err
	}
	data, err := os.ReadFile(paths.gateLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(paths.review, gateLogFile), data, filePerm)
}

// runReviewer starts the selected route's reviewer and returns what it printed.
// A podman route reads pi's JSON event stream for tokens and rate limits; a host
// route runs on the reviewer's own credentials with no write access at all.
func (d *Daemon) runReviewer(ctx context.Context, handle RunHandle, paths runPaths, route policy.Route) reviewerRun {
	timeout := time.Duration(d.Config.LaneTimeout)
	prompt := reviewPrompt(handle.State)
	if route.Execution == policy.ExecPodman {
		result, err := d.Podman.RunReview(ctx, ReviewSpec{
			RunID:      handle.RunID,
			Route:      route,
			Bundle:     paths.review,
			Cidfile:    paths.reviewCid,
			ModelsJSON: d.ModelsJSON,
			Prompt:     prompt,
			Timeout:    timeout,
		})
		parsed := ParsePiEvents([]byte(result.Stdout))
		return reviewerRun{
			Text:      parsed.FinalText,
			Tokens:    parsed.TotalTokens,
			RateLimit: parsed.IsRateLimited,
			TimedOut:  result.TimedOut,
			Err:       err,
		}
	}
	if route.Execution != policy.ExecHostReadonly {
		return reviewerRun{Err: fmt.Errorf("reviewer route %s has execution %q, which no reviewer supports", route.Model, route.Execution)}
	}
	binary, args, err := hostReviewArgv(route, prompt)
	if err != nil {
		return reviewerRun{Err: err}
	}
	// Dir is the snapshot, never the checkout: the reviewer's working directory
	// holds the diff, the issue and the gate log and nothing else.
	result, runErr := d.Runner.Run(ctx, sys.Cmd{Name: binary, Args: args, Dir: paths.review, Timeout: timeout})
	text := result.Stdout
	if strings.TrimSpace(text) == "" {
		text = result.Stderr
	}
	return reviewerRun{
		Text:      text,
		RateLimit: IsRateLimitError(result.Stdout + result.Stderr),
		TimedOut:  result.TimedOut,
		Err:       runErr,
	}
}

// hostReviewArgv is the exact argv of one host-confined read-only reviewer. Both
// harnesses are asked for plain text, so one parser reads either answer.
func hostReviewArgv(route policy.Route, prompt string) (string, []string, error) {
	switch route.Harness {
	case harnessClaude:
		return harnessClaude, []string{
			"-p", "--model", route.Model,
			"--tools", claudeReviewTools, "--strict-mcp-config",
			"--output-format", "text", prompt,
		}, nil
	case harnessAgy:
		return harnessAgy, []string{"-p", "--model", route.Model, prompt}, nil
	default:
		return "", nil, fmt.Errorf("host-readonly reviewer harness %q is not supported (want %q or %q)",
			route.Harness, harnessClaude, harnessAgy)
	}
}

// reviewPrompt is the whole instruction a reviewer receives. It names the three
// files it may read and the one JSON object it must answer with, and it shows a
// deliberately failing example: a model that echoes the prompt fails the change
// instead of approving it.
func reviewPrompt(state RunState) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the uta runner's cross-family reviewer for %s issue #%d.\n\n", state.Repo, state.Issue)
	b.WriteString("You are read-only. You cannot run a command, edit a file, or reach GitHub.\n\n")
	b.WriteString("## What you are given\n\n")
	b.WriteString("- `issue.md`: the issue exactly as the run snapshotted it when it claimed the work.\n")
	b.WriteString("- `diff.patch`: the complete change under review, against the base branch.\n")
	b.WriteString("- `gate.log`: the independent gate's output, when the runner captured one.\n\n")
	b.WriteString("## What to judge\n\n")
	b.WriteString("1. Does the change do what the issue asked, with no unrelated edit?\n")
	b.WriteString("2. Does it follow the conventions the diff itself shows?\n")
	b.WriteString("3. Is there a defect the gate cannot catch: a bug, a leaked secret, a destructive default?\n\n")
	b.WriteString("## How to answer\n\n")
	b.WriteString("Reply with exactly one JSON object and nothing else, of the shape\n\n")
	b.WriteString("```json\n{\"verdict\":\"fail\",\"summary\":\"the one thing that must change before this merges\"}\n```\n\n")
	b.WriteString("Answer `pass` only when you would merge this diff yourself. ")
	b.WriteString("A fail sends the work back to the writer, so say what must change in the summary.\n")
	return b.String()
}

// parseReviewVerdict reads the reviewer's answer. It accepts a bare JSON object,
// one inside a fence or a paragraph, and a decodable object at any position, so
// prose around the answer is harmless. Anything without a pass or fail verdict is
// not a verdict at all.
//
// The LAST verdict object is the answer, not the first: a diff or a prompt quote
// under review can hold `{"verdict":"pass"}`, and taking the first object would
// let that quotation approve the change. A reviewer that prints pass and then
// fail is read as fail.
func parseReviewVerdict(text string) (reviewerAnswer, bool) {
	var (
		last  reviewerAnswer
		found bool
	)
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		var answer reviewerAnswer
		if err := json.NewDecoder(strings.NewReader(text[i:])).Decode(&answer); err != nil {
			continue
		}
		switch verdict := strings.ToLower(strings.TrimSpace(answer.Verdict)); verdict {
		case reviewPass, reviewFail:
			answer.Verdict = verdict
			last, found = answer, true
		}
	}
	return last, found
}

// writeVerdict writes <run_dir>/verdict.json, which `uta pr merge --verdict-file`
// reads at merge time.
func writeVerdict(path string, doc verdictDoc) error {
	if doc.FamiliesUsed == nil {
		doc.FamiliesUsed = []string{}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode verdict: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), filePerm); err != nil {
		return fmt.Errorf("write verdict %s: %w", path, err)
	}
	return nil
}

// fileExists reports whether path is a readable file.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
