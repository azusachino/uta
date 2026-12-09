package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
)

// ghRunner scripts gh and git responses by their exact command line, so an
// unexpected call fails the test instead of passing silently.
func ghRunner(t *testing.T, responses map[string]string) *sys.FakeRunner {
	t.Helper()
	f := &sys.FakeRunner{}
	f.Handler = func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		key := cmd.Name + " " + strings.Join(cmd.Args, " ")
		out, ok := responses[key]
		if !ok {
			return sys.Result{}, fmt.Errorf("unexpected command: %s", key)
		}
		return sys.Result{Stdout: out}, nil
	}
	return f
}

// mustJSON marshals v the way gh prints it.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}

// issue builds one entry of `gh issue list --json` output.
func issue(number int, login, actorType string, labels ...string) map[string]any {
	out := make([]map[string]any, 0, len(labels))
	for _, l := range labels {
		out = append(out, map[string]any{"name": l})
	}
	return map[string]any{
		"number": number,
		"state":  "OPEN",
		"title":  fmt.Sprintf("Issue %d", number),
		"body":   fmt.Sprintf("Body of issue %d", number),
		"author": map[string]any{"login": login, "type": actorType},
		"labels": out,
	}
}

// labeled builds one `labeled` timeline event.
func labeled(id int64, label, login, actorType string) map[string]any {
	return labeledBy(id, label, map[string]any{"login": login, "type": actorType})
}

// labeledBy builds one `labeled` timeline event with the actor JSON given, so a
// test can script the null actor GitHub reports for an event it cannot attribute.
func labeledBy(id int64, label string, actor any) map[string]any {
	return map[string]any{
		"id":     id,
		"event":  "labeled",
		"label":  map[string]any{"name": label},
		"actor":  actor,
		"commit": nil,
	}
}

// unlabeled builds one `unlabeled` timeline event.
func unlabeled(id int64, label string) map[string]any {
	return map[string]any{
		"id":    id,
		"event": "unlabeled",
		"label": map[string]any{"name": label},
		"actor": map[string]any{"login": testActor, "type": StartActorType},
	}
}

// timelinePath is the gh api invocation the poller makes for one issue.
func timelinePath(slug string, number int) string {
	return fmt.Sprintf("gh api --paginate repos/%s/issues/%d/timeline", slug, number)
}

func TestFindEligibleIssues(t *testing.T) {
	const slug = "azusachino/alpha"
	cases := []struct {
		name     string
		issue    map[string]any
		events   []map[string]any
		noEvents bool
		want     bool
		wantID   string
		wantTier string
	}{
		{
			name:     "the owner's run label starts a run",
			issue:    issue(7, testActor, StartActorType, LabelRun),
			events:   []map[string]any{labeled(101, LabelRun, testActor, StartActorType)},
			want:     true,
			wantID:   "101",
			wantTier: policy.TierGateOnly,
		},
		{
			name:     "run:review asks for one cross review",
			issue:    issue(8, testActor, StartActorType, LabelRun, LabelReview),
			events:   []map[string]any{labeled(102, LabelReview, testActor, StartActorType)},
			want:     true,
			wantID:   "102",
			wantTier: policy.TierCrossReview,
		},
		{
			name:     "run:pr-only is stricter than run:review",
			issue:    issue(9, testActor, StartActorType, LabelReview, LabelPROnly),
			events:   []map[string]any{labeled(103, LabelPROnly, testActor, StartActorType)},
			want:     true,
			wantID:   "103",
			wantTier: policy.TierOwnerReview,
		},
		{
			name:     "the newest unpaired label wins",
			issue:    issue(10, testActor, StartActorType, LabelRun, LabelReview),
			events:   []map[string]any{labeled(111, LabelRun, testActor, StartActorType), labeled(112, LabelReview, testActor, StartActorType)},
			want:     true,
			wantID:   "112",
			wantTier: policy.TierCrossReview,
		},
		{
			name:     "a label removed and re-added starts on the newest event",
			issue:    issue(11, testActor, StartActorType, LabelRun),
			events:   []map[string]any{labeled(106, LabelRun, testActor, StartActorType), unlabeled(107, LabelRun), labeled(108, LabelRun, testActor, StartActorType)},
			want:     true,
			wantID:   "108",
			wantTier: policy.TierGateOnly,
		},
		{
			name:   "a stale label whose later removal pairs it does not start",
			issue:  issue(12, testActor, StartActorType, LabelRun),
			events: []map[string]any{labeled(109, LabelRun, testActor, StartActorType), unlabeled(110, LabelRun)},
			want:   false,
		},
		{
			name:     "a label event for a label the issue does not carry is ignored",
			issue:    issue(13, testActor, StartActorType, LabelRun),
			events:   []map[string]any{labeled(114, LabelRun, testActor, StartActorType), labeled(113, LabelReview, testActor, StartActorType)},
			want:     true,
			wantID:   "114",
			wantTier: policy.TierGateOnly,
		},
		{
			name:   "a bot's run label cannot start a run",
			issue:  issue(14, testActor, StartActorType, LabelRun),
			events: []map[string]any{labeled(105, LabelRun, "bot[bot]", "Bot")},
			want:   false,
		},
		{
			name:   "another collaborator's run label cannot start a run",
			issue:  issue(15, testActor, StartActorType, LabelRun),
			events: []map[string]any{labeled(115, LabelRun, "someoneelse", StartActorType)},
			want:   false,
		},
		{
			name:  "an issue already running is not claimed",
			issue: issue(16, testActor, StartActorType, LabelRun, LabelRunning),

			noEvents: true,
			want:     false,
		},
		{
			name:     "finished issues are not claimed",
			issue:    issue(17, testActor, StartActorType, LabelRun, LabelDone),
			noEvents: true,
			want:     false,
		},
		{
			name:     "blocked issues are not claimed",
			issue:    issue(18, testActor, StartActorType, LabelRun, LabelBlocked),
			noEvents: true,
			want:     false,
		},
		{
			name:     "a draft issue without a run label is not claimed",
			issue:    issue(19, testActor, StartActorType, LabelDraft),
			noEvents: true,
			want:     false,
		},
		{
			name:     "an issue from an unlisted author is not claimed",
			issue:    issue(20, "mallory", StartActorType, LabelRun),
			noEvents: true,
			want:     false,
		},
		{
			name:     "a listed bot may author an issue the owner starts",
			issue:    issue(21, "bot[bot]", "Bot", LabelRun, LabelDraft),
			events:   []map[string]any{labeled(121, LabelRun, testActor, StartActorType)},
			want:     true,
			wantID:   "121",
			wantTier: policy.TierGateOnly,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responses := map[string]string{
				"gh issue list --repo " + slug + " --state open --limit 200 --json number,title,body,author,labels,state": mustJSON(t, []any{tc.issue}),
			}
			if !tc.noEvents {
				responses[timelinePath(slug, tc.issue["number"].(int))] = mustJSON(t, tc.events)
			}
			g := &GitHub{Runner: ghRunner(t, responses), StartActor: testActor}
			got, err := g.FindEligibleIssues(context.Background(), slug, []string{testActor, "bot[bot]"})
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !tc.want {
				if len(got) != 0 {
					t.Fatalf("eligible = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("eligible = %+v, want one", got)
			}
			if got[0].EventID != tc.wantID {
				t.Fatalf("event id = %q, want %q", got[0].EventID, tc.wantID)
			}
			if got[0].EffectiveTier != tc.wantTier {
				t.Fatalf("tier = %q, want %q", got[0].EffectiveTier, tc.wantTier)
			}
			if got[0].Body == "" || got[0].Title == "" {
				t.Fatalf("eligible = %+v, want the title and body snapshot", got[0])
			}
		})
	}
}

func TestFindEligibleIssuesFollowsTimelinePages(t *testing.T) {
	const slug = "azusachino/alpha"
	first := mustJSON(t, []any{labeled(1, LabelRun, "someoneelse", StartActorType)})
	second := mustJSON(t, []any{labeled(2, LabelRun, testActor, StartActorType)})
	g := &GitHub{StartActor: testActor, Runner: ghRunner(t, map[string]string{
		"gh issue list --repo " + slug + " --state open --limit 200 --json number,title,body,author,labels,state": mustJSON(t, []any{issue(5, testActor, StartActorType, LabelRun)}),
		timelinePath(slug, 5): first + second,
	})}
	got, err := g.FindEligibleIssues(context.Background(), slug, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 1 || got[0].EventID != "2" {
		t.Fatalf("eligible = %+v, want the second page's event", got)
	}
}

func TestFindEligibleIssuesDefaultsToTheOwner(t *testing.T) {
	const slug = "azusachino/alpha"
	g := &GitHub{StartActor: testActor, Runner: ghRunner(t, map[string]string{
		"gh issue list --repo " + slug + " --state open --limit 200 --json number,title,body,author,labels,state": mustJSON(t, []any{
			issue(30, "bot[bot]", "Bot", LabelRun),
			issue(31, testActor, StartActorType, LabelRun),
		}),
		timelinePath(slug, 31): mustJSON(t, []any{labeled(301, LabelRun, testActor, StartActorType)}),
	})}
	got, err := g.FindEligibleIssues(context.Background(), slug, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 1 || got[0].Number != 31 {
		t.Fatalf("eligible = %+v, want only the owner's issue", got)
	}
}

func TestFindEligibleIssuesRejectsABadSlug(t *testing.T) {
	g := &GitHub{Runner: &sys.FakeRunner{}}
	if _, err := g.FindEligibleIssues(context.Background(), "", nil); !errors.Is(err, ErrGitHub) {
		t.Fatalf("err = %v, want ErrGitHub", err)
	}
}

// A runner with no start_actor starts nothing: no login is then the one whose run
// label may start a run, so not even the timeline is read.
func TestNoStartActorStartsNothing(t *testing.T) {
	const slug = "azusachino/alpha"
	g := &GitHub{Runner: ghRunner(t, map[string]string{
		"gh issue list --repo " + slug + " --state open --limit 200 --json number,title,body,author,labels,state": mustJSON(t, []any{
			issue(40, testActor, StartActorType, LabelRun),
		}),
	})}
	got, err := g.FindEligibleIssues(context.Background(), slug, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("eligible = %+v, want none without a start_actor", got)
	}
}

// ownsStart has three conditions, and the issue queue must accept neither a
// label event with no actor nor an empty start_actor: with no configured login,
// an actor whose login is empty would otherwise look like a match. The author
// allowlist names the issue's author here, so only the start label's actor
// decides whether the issue runs.
func TestStartLabelNeedsAnActorAndAStartActor(t *testing.T) {
	const slug = "azusachino/alpha"
	cases := []struct {
		name       string
		startActor string
		event      map[string]any
	}{
		{
			name:       "no start_actor and a labeled event without an actor",
			startActor: "",
			event:      labeledBy(401, LabelRun, nil),
		},
		{
			name:       "no start_actor and a labeled event whose actor has no login",
			startActor: "",
			event:      labeledBy(402, LabelRun, map[string]any{"login": "", "type": StartActorType}),
		},
		{
			name:       "a start_actor and a labeled event without an actor",
			startActor: testActor,
			event:      labeledBy(403, LabelRun, nil),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := ghRunner(t, map[string]string{
				"gh issue list --repo " + slug + " --state open --limit 200 --json number,title,body,author,labels,state": mustJSON(t, []any{
					issue(41, testActor, StartActorType, LabelRun),
				}),
				timelinePath(slug, 41): mustJSON(t, []any{tc.event}),
			})
			g := &GitHub{StartActor: tc.startActor, Runner: fake}
			got, err := g.FindEligibleIssues(context.Background(), slug, []string{testActor})
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if len(got) != 0 {
				t.Fatalf("eligible = %+v, want none", got)
			}
			// The timeline must be read: an author filter alone would pass this
			// test without ever reaching the label's actor.
			calls := fake.Calls()
			if len(calls) != 2 || calls[1].Name+" "+strings.Join(calls[1].Args, " ") != timelinePath(slug, 41) {
				t.Fatalf("calls = %+v, want the issue list and the timeline", calls)
			}
		})
	}
}

func TestClaimIssue(t *testing.T) {
	const slug = "azusachino/alpha"
	cases := []struct {
		name   string
		labels []string
		want   []string
	}{
		{
			name:   "a claimed issue only gains running",
			labels: []string{LabelRun},
			want:   []string{"issue", "edit", "42", "--repo", slug, "--add-label", LabelRunning},
		},
		{
			name:   "a draft is removed on claim",
			labels: []string{LabelRun, LabelDraft},
			want:   []string{"issue", "edit", "42", "--repo", slug, "--add-label", LabelRunning, "--remove-label", LabelDraft},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			labels := make([]any, 0, len(tc.labels))
			for _, l := range tc.labels {
				labels = append(labels, map[string]any{"name": l})
			}
			g := &GitHub{StartActor: testActor, Runner: ghRunner(t, map[string]string{
				"gh issue view 42 --repo " + slug + " --json state,labels": mustJSON(t, map[string]any{"state": "OPEN", "labels": labels}),
				"gh " + strings.Join(tc.want, " "):                         "",
			})}
			if err := g.ClaimIssue(context.Background(), slug, 42); err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestFinishIssue(t *testing.T) {
	const slug = "azusachino/alpha"
	cases := []struct {
		name   string
		status Status
		label  string
	}{
		{"merged becomes done", StatusMerged, "done"},
		{"blocked stays blocked", StatusBlocked, "blocked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			edit := "gh issue edit 42 --repo " + slug + " --remove-label running --add-label " + tc.label
			comment := "gh issue comment 42 --repo " + slug + " --body merged 120 tokens"
			g := &GitHub{StartActor: testActor, Runner: ghRunner(t, map[string]string{edit: "", comment: ""})}
			if err := g.FinishIssue(context.Background(), slug, 42, tc.status, "merged 120 tokens"); err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestVerifyClaim(t *testing.T) {
	const slug = "azusachino/alpha"
	cases := []struct {
		name    string
		issue   map[string]any
		wantErr error
	}{
		{
			name:  "an open running issue is claimable",
			issue: map[string]any{"state": "OPEN", "labels": []any{map[string]any{"name": LabelRunning}}},
		},
		{
			name:    "a closed issue is not claimable",
			issue:   map[string]any{"state": "CLOSED", "labels": []any{map[string]any{"name": LabelRunning}}},
			wantErr: ErrNotClaimable,
		},
		{
			name:    "an issue without running is not claimable",
			issue:   map[string]any{"state": "OPEN", "labels": []any{map[string]any{"name": LabelRun}}},
			wantErr: ErrNotClaimable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := &GitHub{StartActor: testActor, Runner: ghRunner(t, map[string]string{
				"gh issue view 42 --repo " + slug + " --json state,labels": mustJSON(t, tc.issue),
			})}
			err := g.VerifyClaim(context.Background(), slug, 42)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestTierForLabels(t *testing.T) {
	cases := []struct {
		labels []string
		want   string
	}{
		{nil, policy.TierGateOnly},
		{[]string{LabelRun}, policy.TierGateOnly},
		{[]string{LabelReview}, policy.TierCrossReview},
		{[]string{LabelPROnly}, policy.TierOwnerReview},
		{[]string{LabelPROnly, LabelReview, LabelRun}, policy.TierOwnerReview},
		{[]string{LabelDraft, LabelReview}, policy.TierCrossReview},
	}
	for _, tc := range cases {
		if got := TierForLabels(tc.labels); got != tc.want {
			t.Fatalf("TierForLabels(%v) = %q, want %q", tc.labels, got, tc.want)
		}
	}
}

func TestRepoSlug(t *testing.T) {
	cases := []struct {
		url  string
		want string
		bad  bool
	}{
		{"git@github.com:azusachino/alpha.git", "azusachino/alpha", false},
		{"git@github.com:azusachino/alpha", "azusachino/alpha", false},
		{"ssh://git@github.com/azusachino/alpha.git", "azusachino/alpha", false},
		{"https://github.com/azusachino/alpha.git", "azusachino/alpha", false},
		{"azusachino/alpha", "azusachino/alpha", false},
		{"/home/u/Projects/alpha", "", true},
		{"", "", true},
	}
	for _, tc := range cases {
		got, err := RepoSlug(tc.url)
		if tc.bad {
			if err == nil {
				t.Fatalf("RepoSlug(%q) = %q, want an error", tc.url, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("RepoSlug(%q): %v", tc.url, err)
		}
		if got != tc.want {
			t.Fatalf("RepoSlug(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
}

// Every gh request is bounded: the daemon loops, so one hung request would hold
// the service for as long as the socket lives.
func TestGitHubRequestsAreBounded(t *testing.T) {
	t.Setenv(sys.NetworkTimeoutEnv, "")

	t.Run("a hung request fails with the ceiling named", func(t *testing.T) {
		fake := &sys.FakeRunner{Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: -1, TimedOut: true}, nil
		}}
		_, err := (&GitHub{Runner: fake}).output(context.Background(), "issue", "list")
		if err == nil {
			t.Fatal("expected an error for a timed-out request")
		}
		if !errors.Is(err, ErrGitHub) {
			t.Fatalf("err = %v, want it to wrap ErrGitHub", err)
		}
		if !strings.Contains(err.Error(), "timed out after "+sys.NetworkRequestTimeout.String()) {
			t.Fatalf("err = %q, want it to name the ceiling", err)
		}
	})

	t.Run("a normal request carries the request ceiling", func(t *testing.T) {
		fake := ghRunner(t, map[string]string{"gh issue list": "[]"})
		if _, err := (&GitHub{Runner: fake}).output(context.Background(), "issue", "list"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		calls := fake.Calls()
		if len(calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(calls))
		}
		if calls[0].Timeout != sys.NetworkRequestTimeout {
			t.Fatalf("timeout = %s, want %s", calls[0].Timeout, sys.NetworkRequestTimeout)
		}
	})

	t.Run("an unreadable ceiling is reported, not defaulted", func(t *testing.T) {
		t.Setenv(sys.NetworkTimeoutEnv, "2 minutes")
		fake := &sys.FakeRunner{}
		_, err := (&GitHub{Runner: fake}).output(context.Background(), "issue", "list")
		if err == nil || !strings.Contains(err.Error(), sys.NetworkTimeoutEnv) {
			t.Fatalf("err = %v, want it to name the variable", err)
		}
		if calls := fake.Calls(); len(calls) != 0 {
			t.Fatalf("ran %d gh commands under an unreadable ceiling", len(calls))
		}
	})
}
