package runner

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/policy"
)

// journalPathFor is a fresh journal path for a test that builds its own events.
func journalPathFor(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "runner.jsonl")
}

func laneDoneEvent(offset time.Duration) Event {
	ev := event(KindLaneDone, offset)
	ev.Role = RoleWriter
	ev.Tokens = 100
	return ev
}

func gateEvent(offset time.Duration, verdict, tier string) Event {
	ev := event(KindGateResult, offset)
	ev.Verdict = verdict
	ev.Tier = tier
	ev.ExitCode = intPtr(0)
	return ev
}

func verdictEvent(offset time.Duration, verdict, reason string) Event {
	ev := event(KindVerdict, offset)
	ev.Verdict = verdict
	ev.Reason = reason
	ev.Route = &Route{Harness: "pi", Model: "gateway/qwen-review", Family: "qwen"}
	return ev
}

// fixerState is a run whose gate passed and whose review was rejected, which is
// the state a fixer prompt has to explain.
func fixerState(reason string) RunState {
	return RunState{
		Repo:             "alpha",
		Issue:            42,
		IssueTitle:       "Add a counter",
		IssueBody:        "Count to three.",
		GateVerdict:      GatePass,
		LastReviewReason: reason,
	}
}

func TestLanePromptCarriesTheReviewerFeedback(t *testing.T) {
	reason := "internal/x.go ignores the error it returns"
	prompt := lanePrompt(fixerState(reason), RoleFixer, "make check: ok\n")
	if !strings.Contains(prompt, "## Reviewer feedback") {
		t.Fatalf("prompt = %q, want a reviewer feedback section", prompt)
	}
	if !strings.Contains(prompt, reason) {
		t.Fatalf("prompt = %q, want the reviewer's own summary", prompt)
	}
	// The gate passed, so its log must not be presented as the failure.
	if strings.Contains(prompt, "## The failed gate") {
		t.Fatalf("prompt = %q, want no failed-gate section on a rejected review", prompt)
	}
}

func TestLanePromptCarriesTheFailedGate(t *testing.T) {
	state := fixerState("")
	state.GateVerdict = GateFail
	prompt := lanePrompt(state, RoleFixer, "make check: build failed\n")
	if !strings.Contains(prompt, "## The failed gate") || !strings.Contains(prompt, "make check: build failed") {
		t.Fatalf("prompt = %q, want the gate log of a red gate", prompt)
	}
	if strings.Contains(prompt, "## Reviewer feedback") {
		t.Fatalf("prompt = %q, want no reviewer feedback without a rejection", prompt)
	}
}

// A stale rejection must not explain a gate that already passed a second time:
// the fixer is asked to answer the gate it just failed, not the review before it.
func TestLanePromptPrefersTheFailedGateOverAStaleReview(t *testing.T) {
	state := fixerState("the earlier rejection")
	state.GateVerdict = GateFail
	prompt := lanePrompt(state, RoleFixer, "make check: build failed\n")
	if strings.Contains(prompt, "## Reviewer feedback") {
		t.Fatalf("prompt = %q, want the failing gate, not a stale review", prompt)
	}
	if !strings.Contains(prompt, "## The failed gate") {
		t.Fatalf("prompt = %q, want the failed gate", prompt)
	}
}

// The rules name what the lane container really holds and what really happens to
// uncommitted work: the model key reaches the container, and a dirty worktree
// stops the run only when nothing was committed.
func TestLanePromptStatesTheTrueRules(t *testing.T) {
	prompt := lanePrompt(fixerState(""), RoleWriter, "")
	for _, want := range []string{
		"this container holds no GitHub credential.",
		"make no commit and say in your reply what is broken.",
		"Leave the worktree clean. Anything uncommitted is discarded; if you made no commit, the run stops.",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt = %q, want the rule %q", prompt, want)
		}
	}
	for _, stale := range []string{"this container holds no credential.", "Anything uncommitted is discarded, and the run stops."} {
		if strings.Contains(prompt, stale) {
			t.Fatalf("prompt = %q, want the untrue rule %q gone", prompt, stale)
		}
	}
}

func TestLanePromptForTheWriterHasNoFixerSection(t *testing.T) {
	state := fixerState("the earlier rejection")
	prompt := lanePrompt(state, RoleWriter, "make check: build failed\n")
	for _, forbidden := range []string{"## Why you are here", "## Reviewer feedback", "## The failed gate"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("writer prompt = %q, want no %q", prompt, forbidden)
		}
	}
	if !strings.Contains(prompt, state.IssueBody) {
		t.Fatalf("writer prompt = %q, want the issue body", prompt)
	}
}

// The reviewer summary and the gate log are the only two ways a fixer learns why
// it is here, and the state machine names the tier that decides between them.
func TestVerdictRecordsAndClearsTheReviewReason(t *testing.T) {
	path := journalPathFor(t)
	for _, ev := range []Event{
		claimedEvent(0),
		laneStarted(1*time.Minute, RoleWriter, 0),
		laneDoneEvent(2 * time.Minute),
		gateEvent(3*time.Minute, GatePass, policy.TierCrossReview),
		verdictEvent(4*time.Minute, VerdictRequestChanges, "internal/x.go ignores the error it returns"),
	} {
		if err := Append(path, ev); err != nil {
			t.Fatalf("append %s: %v", ev.Kind, err)
		}
	}
	state, err := Replay(path)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.LastReviewReason != "internal/x.go ignores the error it returns" {
		t.Fatalf("last review reason = %q, want the reviewer's summary", state.LastReviewReason)
	}
	if state.Step != StepFixLane {
		t.Fatalf("step = %q, want the fix lane", state.Step)
	}

	if err := Append(path, verdictEvent(5*time.Minute, VerdictApprove, "the change is ready")); err != nil {
		t.Fatalf("append verdict: %v", err)
	}
	state, err = Replay(path)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.LastReviewReason != "" {
		t.Fatalf("last review reason = %q, want an approval to clear it", state.LastReviewReason)
	}
}
