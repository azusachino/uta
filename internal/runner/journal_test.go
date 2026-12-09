package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/policy"
)

var base = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func at(offset time.Duration) time.Time { return base.Add(offset) }

func event(kind Kind, offset time.Duration) Event { return NewEvent(kind, at(offset)) }

func claimedEvent(offset time.Duration) Event {
	ev := event(KindClaimed, offset)
	ev.RunID = "alpha-42-evt-1"
	ev.Repo = "alpha"
	ev.Issue = 42
	ev.EventID = "evt-1"
	ev.Tier = policy.TierGateOnly
	ev.IssueTitle = "Add a counter"
	ev.IssueBody = "Count to three."
	return ev
}

func laneStarted(offset time.Duration, role string, round int) Event {
	ev := event(KindLaneStarted, offset)
	ev.Role = role
	ev.Round = round
	ev.Attempt = 1
	ev.Route = &Route{Harness: "pi", Model: "gateway/opencode-go/deepseek-v4.1-flash", Family: "deepseek"}
	ev.Container = "uta-alpha-42-evt-1-" + role
	ev.Cidfile = "/run/" + role + ".cid"
	return ev
}

func TestAppendAndReplayFullRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.jsonl")

	gateFail := event(KindGateResult, 3*time.Minute)
	gateFail.Verdict = GateFail
	gateFail.Tier = policy.TierGateOnly
	gateFail.ExitCode = intPtr(1)

	gatePass := event(KindGateResult, 6*time.Minute)
	gatePass.Verdict = GatePass
	gatePass.Tier = policy.TierGateOnly
	gatePass.ExitCode = intPtr(0)

	laneDone := event(KindLaneDone, 2*time.Minute)
	laneDone.Tokens = 2104
	fixDone := event(KindLaneDone, 5*time.Minute)
	// A completed fixer round is what spends a fix round, so the round is only
	// on the lane_done that finished it.
	fixDone.Round = 1
	fixDone.Tokens = 900

	prOpened := event(KindPROpened, 7*time.Minute)
	prOpened.PRNumber = 7
	prOpened.PRURL = "https://github.com/azusachino/alpha/pull/7"

	merged := event(KindMerged, 8*time.Minute)
	merged.PRNumber = 7

	for _, ev := range []Event{
		claimedEvent(0),
		laneStarted(1*time.Minute, RoleWriter, 0),
		laneDone,
		gateFail,
		laneStarted(4*time.Minute, RoleFixer, 1),
		fixDone,
		gatePass,
		prOpened,
		merged,
	} {
		if err := Append(path, ev); err != nil {
			t.Fatalf("append %s: %v", ev.Kind, err)
		}
	}

	state, err := Replay(path)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusMerged || state.Step != StepDone {
		t.Fatalf("status/step = %s/%s, want merged/done", state.Status, state.Step)
	}
	if !state.Status.Terminal() {
		t.Fatal("merged must be terminal")
	}
	if state.RunID != "alpha-42-evt-1" || state.Repo != "alpha" || state.Issue != 42 {
		t.Fatalf("run identity = %q/%q/%d", state.RunID, state.Repo, state.Issue)
	}
	if state.IssueTitle != "Add a counter" || state.IssueBody != "Count to three." {
		t.Fatalf("issue snapshot = %q / %q", state.IssueTitle, state.IssueBody)
	}
	if state.Round != 1 || state.Attempt != 1 {
		t.Fatalf("round/attempt = %d/%d, want 1/1", state.Round, state.Attempt)
	}
	if state.TokensUsed != 3004 || state.DailyTokens != 3004 || state.DailyRuns != 1 {
		t.Fatalf("tokens = %d daily %d/%d, want 3004 and 1 run", state.TokensUsed, state.DailyTokens, state.DailyRuns)
	}
	if got := state.FamiliesUsed; len(got) != 1 || got[0] != "deepseek" {
		t.Fatalf("families_used = %v, want [deepseek] once", got)
	}
	if state.GateVerdict != GatePass {
		t.Fatalf("gate verdict = %q, want pass", state.GateVerdict)
	}
	if state.PRNumber != 7 || state.PRURL == "" {
		t.Fatalf("pr = %d %q", state.PRNumber, state.PRURL)
	}
	if state.Events != 9 {
		t.Fatalf("events = %d, want 9", state.Events)
	}
	if !state.StartedAt.Equal(base) || !state.UpdatedAt.Equal(at(8*time.Minute)) {
		t.Fatalf("started/updated = %s/%s", state.StartedAt, state.UpdatedAt)
	}
}

func TestReplayMissingJournal(t *testing.T) {
	state, err := Replay(filepath.Join(t.TempDir(), "runner.jsonl"))
	if !errors.Is(err, ErrNoJournal) {
		t.Fatalf("err = %v, want ErrNoJournal", err)
	}
	if state.Status != StatusRunning || state.Step != StepClaimed {
		t.Fatalf("state = %+v, want a zero state", state)
	}
	if state.Cooldowns == nil {
		t.Fatal("cooldowns map must be usable")
	}
}

func TestReplayCooldownAndPause(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.jsonl")
	retry := at(40 * time.Minute)

	cooldown := event(KindCooldown, 10*time.Minute)
	cooldown.Route = &Route{Harness: "pi", Model: "gateway/a", Family: "deepseek"}
	cooldown.RetryAfter = FormatTime(retry)

	paused := event(KindPaused, 11*time.Minute)
	paused.Step = StepRunLane
	paused.RetryAfter = FormatTime(retry)
	paused.Reason = "rate limited"

	for _, ev := range []Event{
		claimedEvent(0),
		laneStarted(1*time.Minute, RoleWriter, 0),
		cooldown,
		paused,
	} {
		if err := Append(path, ev); err != nil {
			t.Fatalf("append %s: %v", ev.Kind, err)
		}
	}

	state, err := Replay(path)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusPaused || state.Step != StepPauseCooldown {
		t.Fatalf("status/step = %s/%s, want paused/pause_cooldown", state.Status, state.Step)
	}
	if state.ResumeStep != StepRunLane {
		t.Fatalf("resume step = %q, want run_lane", state.ResumeStep)
	}
	if !state.RetryAfter.Equal(retry) {
		t.Fatalf("retry_after = %s, want %s", state.RetryAfter, retry)
	}
	if got := state.Cooldowns["pi/gateway/a"]; !got.Equal(retry) {
		t.Fatalf("cooldown = %s, want %s", got, retry)
	}
	if state.Status.Terminal() {
		t.Fatal("paused must not be terminal")
	}
}

func TestReplayResumeClearsPause(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.jsonl")
	retry := at(20 * time.Minute)
	paused := event(KindPaused, 2*time.Minute)
	paused.Step = StepRunLane
	paused.RetryAfter = FormatTime(retry)

	for _, ev := range []Event{
		claimedEvent(0),
		laneStarted(time.Minute, RoleWriter, 0),
		paused,
		laneStarted(30*time.Minute, RoleWriter, 0),
	} {
		if err := Append(path, ev); err != nil {
			t.Fatalf("append %s: %v", ev.Kind, err)
		}
	}
	state, err := Replay(path)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusRunning {
		t.Fatalf("status = %q, want running after the lane restarted", state.Status)
	}
	if !state.RetryAfter.IsZero() {
		t.Fatalf("retry_after = %s, want cleared", state.RetryAfter)
	}
	if state.Step != StepRunLane {
		t.Fatalf("step = %q, want run_lane", state.Step)
	}
}

func TestReplayGateTransitions(t *testing.T) {
	cases := []struct {
		name    string
		tier    string
		verdict string
		want    Step
	}{
		{"gate-only pass lands", policy.TierGateOnly, GatePass, StepLand},
		{"owner-review pass lands", policy.TierOwnerReview, GatePass, StepLand},
		{"cross-review pass reviews", policy.TierCrossReview, GatePass, StepRunReview},
		{"failure fixes", policy.TierGateOnly, GateFail, StepFixLane},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "runner.jsonl")
			gate := event(KindGateResult, 2*time.Minute)
			gate.Verdict = tc.verdict
			gate.Tier = tc.tier
			for _, ev := range []Event{claimedEvent(0), laneStarted(time.Minute, RoleWriter, 0), gate} {
				if err := Append(path, ev); err != nil {
					t.Fatalf("append %s: %v", ev.Kind, err)
				}
			}
			state, err := Replay(path)
			if err != nil {
				t.Fatalf("replay: %v", err)
			}
			if state.Step != tc.want {
				t.Fatalf("step = %q, want %q", state.Step, tc.want)
			}
		})
	}
}

func TestReplayVerdictTransitions(t *testing.T) {
	for _, tc := range []struct {
		verdict string
		want    Step
	}{
		{VerdictApprove, StepLand},
		{VerdictRequestChanges, StepFixLane},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "runner.jsonl")
			gate := event(KindGateResult, 2*time.Minute)
			gate.Verdict = GatePass
			gate.Tier = policy.TierCrossReview
			verdict := event(KindVerdict, 3*time.Minute)
			verdict.Verdict = tc.verdict
			verdict.Route = &Route{Harness: "host", Model: "gemini-4-carbon-high", Family: "gemini"}
			verdict.Tokens = 500
			for _, ev := range []Event{claimedEvent(0), laneStarted(time.Minute, RoleWriter, 0), gate, verdict} {
				if err := Append(path, ev); err != nil {
					t.Fatalf("append %s: %v", ev.Kind, err)
				}
			}
			state, err := Replay(path)
			if err != nil {
				t.Fatalf("replay: %v", err)
			}
			if state.Step != tc.want {
				t.Fatalf("step = %q, want %q", state.Step, tc.want)
			}
			if state.TokensUsed != 500 {
				t.Fatalf("tokens = %d, want the reviewer's 500", state.TokensUsed)
			}
			if got := state.FamiliesUsed; len(got) != 2 || got[0] != "deepseek" || got[1] != "gemini" {
				t.Fatalf("families_used = %v, want [deepseek gemini]", got)
			}
		})
	}
}

func TestReplayStopped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.jsonl")
	stopped := event(KindStopped, time.Minute)
	stopped.Status = StatusBlocked
	stopped.Reason = "gate failed"
	for _, ev := range []Event{claimedEvent(0), stopped} {
		if err := Append(path, ev); err != nil {
			t.Fatalf("append %s: %v", ev.Kind, err)
		}
	}
	state, err := Replay(path)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusBlocked || state.Step != StepStopBlocked || state.Reason != "gate failed" {
		t.Fatalf("state = %+v, want a blocked stop", state)
	}
	if !state.Status.Terminal() {
		t.Fatal("blocked must be terminal")
	}
}

func TestValidateEvent(t *testing.T) {
	retry := FormatTime(at(time.Hour))
	cases := []struct {
		name string
		ev   Event
	}{
		{"version", func() Event { ev := claimedEvent(0); ev.V = 2; return ev }()},
		{"kind", func() Event { ev := event("unknown", 0); return ev }()},
		{"missing at", func() Event { ev := claimedEvent(0); ev.At = ""; return ev }()},
		{"bad at", func() Event { ev := claimedEvent(0); ev.At = "yesterday"; return ev }()},
		{"claimed without run", func() Event { ev := claimedEvent(0); ev.RunID = ""; return ev }()},
		{"claimed without issue", func() Event { ev := claimedEvent(0); ev.Issue = 0; return ev }()},
		{"claimed without title", func() Event { ev := claimedEvent(0); ev.IssueTitle = ""; return ev }()},
		{"claimed without event", func() Event { ev := claimedEvent(0); ev.EventID = ""; return ev }()},
		{"lane without role", func() Event { ev := laneStarted(time.Minute, "", 0); return ev }()},
		{"lane without route", func() Event { ev := laneStarted(time.Minute, RoleWriter, 0); ev.Route = nil; return ev }()},
		{"lane without container", func() Event { ev := laneStarted(time.Minute, RoleWriter, 0); ev.Container = ""; return ev }()},
		{"negative tokens", func() Event {
			ev := event(KindLaneDone, time.Minute)
			ev.Tokens = -1
			return ev
		}()},
		{"gate verdict", func() Event {
			ev := event(KindGateResult, time.Minute)
			ev.Verdict = "maybe"
			return ev
		}()},
		{"gate without tier", func() Event {
			ev := event(KindGateResult, time.Minute)
			ev.Verdict = GatePass
			return ev
		}()},
		{"review verdict", func() Event {
			ev := event(KindVerdict, time.Minute)
			ev.Verdict = "LGTM"
			return ev
		}()},
		{"cooldown without route", func() Event {
			ev := event(KindCooldown, time.Minute)
			ev.RetryAfter = retry
			return ev
		}()},
		{"cooldown without retry", func() Event {
			ev := event(KindCooldown, time.Minute)
			ev.Route = &Route{Harness: "pi", Model: "gateway/a", Family: "deepseek"}
			return ev
		}()},
		{"paused without retry", event(KindPaused, time.Minute)},
		{"pr without number", func() Event {
			ev := event(KindPROpened, time.Minute)
			ev.PRURL = "https://example.test/pull/1"
			return ev
		}()},
		{"stopped without reason", func() Event {
			ev := event(KindStopped, time.Minute)
			ev.Status = StatusBlocked
			return ev
		}()},
		{"stopped with running status", func() Event {
			ev := event(KindStopped, time.Minute)
			ev.Status = StatusRunning
			ev.Reason = "why"
			return ev
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateEvent(tc.ev); !errors.Is(err, ErrInvalidEvent) {
				t.Fatalf("err = %v, want ErrInvalidEvent", err)
			}
		})
	}
}

func TestAppendRejectsInvalidEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.jsonl")
	if err := Append(path, event(KindClaimed, 0)); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("err = %v, want ErrInvalidEvent", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an invalid event must not create the journal: %v", err)
	}
}

func TestAppendReportsFilesystemErrors(t *testing.T) {
	// A journal whose directory is missing must fail loudly: a silent drop
	// would lose the only durable record of a run.
	path := filepath.Join(t.TempDir(), "missing", "runner.jsonl")
	if err := Append(path, claimedEvent(0)); err == nil {
		t.Fatal("append into a missing directory must fail")
	}
}

func TestReplayRejectsCorruption(t *testing.T) {
	valid := func() string {
		line, err := MarshalEvent(claimedEvent(0))
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return line
	}()
	other, err := MarshalEvent(laneStarted(time.Minute, RoleWriter, 0))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	cases := []struct {
		name  string
		lines string
	}{
		{"empty file", ""},
		{"not claimed first", other},
		{"blank line", valid + "\n\n" + other},
		{"broken json", valid + "\n{\n"},
		{"unknown kind", valid + "\n{\"v\":1,\"at\":\"2026-12-07T10:01:00Z\",\"kind\":\"ghost\"}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "runner.jsonl")
			if err := os.WriteFile(path, []byte(tc.lines), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			if _, err := Replay(path); !errors.Is(err, ErrInvalidEvent) {
				t.Fatalf("err = %v, want ErrInvalidEvent", err)
			}
		})
	}
}

func TestAppendWritesOneLinePerEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.jsonl")
	events := []Event{claimedEvent(0), laneStarted(time.Minute, RoleWriter, 0), event(KindLaneDone, 2*time.Minute)}
	for _, ev := range events {
		if err := Append(path, ev); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := string(data)
	if got := strings.Count(text, "\n"); got != len(events) {
		t.Fatalf("newlines = %d, want %d (one line per event)", got, len(events))
	}
	if !strings.HasSuffix(text, "\n") {
		t.Fatal("journal must end with a newline")
	}
	if strings.Contains(text, "<") {
		t.Fatal("journal must not HTML-escape")
	}
}

func TestRunIDAndJournalPath(t *testing.T) {
	if got := RunID("alpha", 42, "E1/2 3"); got != "alpha-42-e1-2-3" {
		t.Fatalf("run id = %q", got)
	}
	got := JournalPath("/var/lib/uta", "alpha-42-e1-2-3")
	want := filepath.Join("/var/lib/uta", "runs", "alpha-42-e1-2-3", "runner.jsonl")
	if got != want {
		t.Fatalf("journal path = %q, want %q", got, want)
	}
}

func TestRouteFromPolicy(t *testing.T) {
	route := RouteFromPolicy(policy.Route{Harness: "pi", Model: "gateway/m", Family: "glm", Execution: policy.ExecPodman})
	if route.Key() != "pi/gateway/m" {
		t.Fatalf("key = %q", route.Key())
	}
	if route.Family != "glm" {
		t.Fatalf("family = %q", route.Family)
	}
}

func intPtr(v int) *int { return &v }
