package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/agent"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/rex"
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

// reviewExampleSummary is the summary in the prompt's example answer. A host
// reviewer's screen echoes the prompt, so an object with it is not an answer.
const reviewExampleSummary = "the one thing that must change before this merges"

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
	Nonce   string `json:"nonce"`
}

// reviewerRun is what one reviewer process produced. Err is the process error,
// kept alongside the output so a stream that died mid-write still reports its
// tokens, its rate limit and whatever verdict it managed to print.
type reviewerRun struct {
	Nonce     string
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

	answer, parsed := parseReviewVerdict(run.Text, run.Nonce)
	if !parsed && run.Err != nil && (run.TimedOut || strings.TrimSpace(run.Text) == "") {
		// The reviewer never answered, so there is no verdict to record and
		// nothing a fixer could act on. A timed-out rex reviewer still leaves its
		// interface on screen, so a timeout stops whatever text was captured.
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
	// A reviewer that ended in error never approves: a timed-out or failed
	// screen can still hold a verdict object that is not the reviewer's answer.
	approved := reviewApproves(parsed, answer, run.Err)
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
// route runs interactively in a rex block on the reviewer's own credentials with no write access at all.
func (d *Daemon) runReviewer(ctx context.Context, handle RunHandle, paths runPaths, route policy.Route) reviewerRun {
	timeout := time.Duration(d.Config.LaneTimeout)
	nonce := d.reviewNonce()
	prompt := reviewPrompt(handle.State, nonce)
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
			Nonce:     nonce,
		}
	}
	if route.Execution != policy.ExecHostReadonly {
		return reviewerRun{Err: fmt.Errorf("reviewer route %s has execution %q, which no reviewer supports", route.Model, route.Execution)}
	}
	run := d.runHostReviewer(ctx, d.rexClient(), paths, route, prompt, timeout)
	run.Nonce = nonce
	// The screen holds the reviewer's own words, and a review may say "quota" or
	// "429". A real answer from a turn that ended cleanly is not a rate limit.
	if answer, ok := parseReviewVerdict(run.Text, nonce); ok && run.Err == nil &&
		strings.TrimSpace(answer.Summary) != reviewExampleSummary {
		run.RateLimit = false
	}
	return run
}

// Timing of a host reviewer block: how long the first screen is watched for a
// folder-trust dialog, how often the status is polled, and the longest a single
// rex call may take while the block is being closed. Variables so tests can shorten them.
var (
	reviewTrustWindow   = 10 * time.Second
	reviewTrustInterval = 200 * time.Millisecond
	reviewPollInterval  = 2 * time.Second
	reviewCloseTimeout  = 10 * time.Second
)

// rexClient is the rex on the runner's own host: rex runs per host.
func (d *Daemon) rexClient() *rex.Client { return rex.New(d.Runner) }

// runHostReviewer runs one host-readonly reviewer as an interactive rex block in the
// review snapshot and reads its last message off the screen. The turn is over when the
// block's program status leaves working; at the timeout the runner sends Escape and
// closes the block. The block is always closed before this returns, after the answer
// was captured. A host reviewer runs on a subscription, so it records no tokens.
func (d *Daemon) runHostReviewer(ctx context.Context, client *rex.Client, paths runPaths, route policy.Route, prompt string, timeout time.Duration) reviewerRun {
	command, err := hostReviewCommand(route)
	if err != nil {
		return reviewerRun{Err: err}
	}
	argv, err := looppkg.LaunchArgvWithShell(command, prompt, looppkg.DefaultShell(nil))
	if err != nil {
		return reviewerRun{Err: err}
	}
	// The cwd is the snapshot, never the checkout: it holds the diff, the issue and
	// the gate log and nothing else.
	id, err := agent.Start(ctx, client, filepath.Base(filepath.Dir(paths.review))+"-review", paths.review, argv)
	if err != nil {
		return reviewerRun{Err: fmt.Errorf("start the reviewer block: %w", err)}
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reviewCloseTimeout)
		defer cancel()
		_ = client.CloseBlock(closeCtx, id)
	}()

	// Only a directory the runner created under its own state dir may be trusted
	// without the owner; any other dialog stops the step.
	var trusted []string
	if d.ownsDir(paths.review) {
		trusted = []string{paths.review}
	}
	if agent.TrustFirstScreen(ctx, client, id, route.Harness, paths.review, agent.TrustOptions{
		Trusted:  trusted,
		Window:   reviewTrustWindow,
		Interval: reviewTrustInterval,
	}) {
		return reviewerRun{Err: errors.New(agent.TrustDialogLine(id, route.Harness, paths.review))}
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	waitErr := agent.WaitSettled(waitCtx, client, id, reviewPollInterval)
	var runErr error
	timedOut := false
	if waitErr != nil {
		if ctx.Err() == nil && errors.Is(waitErr, context.DeadlineExceeded) {
			keyCtx := context.WithoutCancel(ctx)
			_, _ = client.SendKeys(keyCtx, id, "escape")
			timedOut = true
			runErr = fmt.Errorf("the %s reviewer timed out after %s", route.Harness, timeout)
		} else {
			runErr = waitErr
		}
	}
	text, capErr := client.Capture(context.WithoutCancel(ctx), id)
	if capErr != nil && runErr == nil {
		runErr = fmt.Errorf("read the reviewer's screen: %w", capErr)
	}
	return reviewerRun{Text: text, RateLimit: IsRateLimitError(text), TimedOut: timedOut, Err: runErr}
}

// ownsDir reports whether dir is inside the runner's own state directory, which the
// runner creates and fills itself.
func (d *Daemon) ownsDir(dir string) bool {
	if d.StateDir == "" {
		return false
	}
	rel, err := filepath.Rel(d.StateDir, dir)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// hostReviewCommand is the launch command of one host-confined read-only reviewer. The
// harness runs interactively, with no -p or --print: loop.LaunchArgv adds the prompt.
func hostReviewCommand(route policy.Route) (string, error) {
	switch route.Harness {
	case harnessClaude:
		return strings.Join([]string{
			harnessClaude, "--model", route.Model,
			"--tools", claudeReviewTools, "--strict-mcp-config",
			"--permission-mode", "auto",
		}, " "), nil
	case harnessAgy:
		return strings.Join([]string{harnessAgy, "--model", route.Model, "--mode", "plan"}, " "), nil
	default:
		return "", fmt.Errorf("host-readonly reviewer harness %q is not supported (want %q or %q)",
			route.Harness, harnessClaude, harnessAgy)
	}
}

// reviewPrompt is the whole instruction a reviewer receives. It names the three
// files it may read and the one JSON object it must answer with, and it shows a
// deliberately failing example: a model that echoes the prompt fails the change
// instead of approving it.
func reviewPrompt(state RunState, nonce string) string {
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
	if nonce == "" {
		fmt.Fprintf(&b, "```json\n{\"verdict\":\"fail\",\"summary\":\"%s\"}\n```\n\n", reviewExampleSummary)
	} else {
		fmt.Fprintf(&b, "```json\n{\"verdict\":\"fail\",\"summary\":\"%s\",\"nonce\":\"%s\"}\n```\n\n", reviewExampleSummary, nonce)
		fmt.Fprintf(&b, "Copy the nonce `%s` exactly into your answer; an answer without it is not a verdict.\n\n", nonce)
	}
	b.WriteString("The JSON object must be the final message on screen: say nothing after it. Answer `pass` only when you would merge this diff yourself. ")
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
//
// When nonce is set, only an object carrying that exact nonce counts: the diff was
// snapshotted before the nonce existed, so no quotation in it can carry one.
func parseReviewVerdict(text, nonce string) (reviewerAnswer, bool) {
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
		if nonce != "" && answer.Nonce != nonce {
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

// reviewNonce is the token one review's verdict must carry.
func (d *Daemon) reviewNonce() string {
	if d.Nonce != nil {
		return d.Nonce()
	}
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("read random nonce: %v", err))
	}
	return hex.EncodeToString(buf)
}

// reviewApproves is the whole approval rule: a parsed pass from a reviewer that
// did not end in error. Malformed output, a missing answer, a timeout and a failed
// process all reject, so a run never lands on a verdict the reviewer did not give.
func reviewApproves(parsed bool, answer reviewerAnswer, runErr error) bool {
	return parsed && answer.Verdict == reviewPass && runErr == nil
}
