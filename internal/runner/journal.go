// Package runner is the deterministic core of `uta runner`: the durable
// runner.jsonl journal, the `pi --mode json` parser, the run state machine with
// route selection, and the rootless podman lane and gate executor.
//
// Nothing here decides by model. Every step, cooldown and stop is a rule over
// recorded state, so a replayed run reaches the same next action as the run
// that produced it.
package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/policy"
)

// JournalVersion is the schema version embedded in `runner.jsonl`. It is
// independent of loop.RecordVersion: the runner keeps its own log so the
// autoloop's `.tmp/<run>/run.jsonl` schema stays closed.
const JournalVersion = 1

// Gate and review verdict spellings shared by events and the state machine.
const (
	GatePass = "pass"
	GateFail = "fail"

	VerdictApprove        = "APPROVE"
	VerdictRequestChanges = "REQUEST_CHANGES"
)

// ErrInvalidEvent marks a malformed line, an unknown version or kind, or a
// missing required field.
var ErrInvalidEvent = errors.New("invalid runner event")

// ErrNoJournal means no runner.jsonl exists yet, so Replay returns a zero
// state. It is not a failure: a run directory is created before its first
// event.
var ErrNoJournal = errors.New("runner journal does not exist")

// Kind is one event kind in the closed runner.jsonl event set.
type Kind string

const (
	KindClaimed     Kind = "claimed"
	KindLaneStarted Kind = "lane_started"
	KindLaneDone    Kind = "lane_done"
	KindGateResult  Kind = "gate_result"
	KindVerdict     Kind = "verdict"
	KindCooldown    Kind = "cooldown"
	KindPaused      Kind = "paused"
	KindPROpened    Kind = "pr_opened"
	KindMerged      Kind = "merged"
	KindStopped     Kind = "stopped"
)

// KindReviewResult is one cross-family review result: the reviewer's verdict, its
// route, the tokens it spent and its summary. It is written as KindVerdict
// ("verdict"), the single journal kind Replay already folds into the run state,
// so a review verdict and the transition out of the review step stay one line.
const KindReviewResult = KindVerdict

var validKinds = map[Kind]bool{
	KindClaimed:     true,
	KindLaneStarted: true,
	KindLaneDone:    true,
	KindGateResult:  true,
	KindVerdict:     true,
	KindCooldown:    true,
	KindPaused:      true,
	KindPROpened:    true,
	KindMerged:      true,
	KindStopped:     true,
}

// Step is where a run stands, as reconstructed from the journal. The value is
// the step the runner should act on next.
type Step string

const (
	StepClaimed       Step = "claimed"
	StepRunLane       Step = "run_lane"
	StepRunGate       Step = "run_gate"
	StepRunReview     Step = "run_review"
	StepLand          Step = "land"
	StepFixLane       Step = "fix_lane"
	StepPauseCooldown Step = "pause_cooldown"
	StepStopBlocked   Step = "stop_blocked"
	StepDone          Step = "done"
)

// Status is the run's durable status. Blocked, merged and stopped are terminal.
type Status string

const (
	StatusRunning Status = "running"
	StatusPaused  Status = "paused"
	StatusBlocked Status = "blocked"
	StatusMerged  Status = "merged"
	StatusStopped Status = "stopped"
)

// Terminal reports whether the run may still act.
func (s Status) Terminal() bool {
	switch s {
	case StatusBlocked, StatusMerged, StatusStopped:
		return true
	default:
		return false
	}
}

// Route identifies the model route a step used, as recorded in runner.jsonl.
type Route struct {
	Harness string `json:"harness"`
	Model   string `json:"model"`
	Family  string `json:"family"`
}

// RouteKey is the journal's identity for a route: the cooldown map key.
func RouteKey(harness, model string) string { return harness + "/" + model }

// Key returns the route's journal identity.
func (r Route) Key() string { return RouteKey(r.Harness, r.Model) }

// RouteFromPolicy converts a runner.toml route into its journal form.
func RouteFromPolicy(r policy.Route) Route {
	return Route{Harness: r.Harness, Model: r.Model, Family: r.Family}
}

// Event is one JSONL line in `runner.jsonl`. Only the fields a kind needs are
// set; the rest are omitted, so the log stays readable and diffable.
type Event struct {
	V    int    `json:"v"`
	At   string `json:"at"`
	Kind Kind   `json:"kind"`

	RunID string `json:"run_id,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Issue int    `json:"issue,omitempty"`
	// EventID is the GitHub timeline event that started the run. It names the
	// branch, so a retry after blocked never collides with an earlier push.
	EventID string `json:"event_id,omitempty"`

	Step    Step   `json:"step,omitempty"`
	Role    string `json:"role,omitempty"`
	Route   *Route `json:"route,omitempty"`
	Attempt int    `json:"attempt,omitempty"`
	Round   int    `json:"round,omitempty"`

	Container string `json:"container,omitempty"`
	Cidfile   string `json:"cidfile,omitempty"`

	ExitCode *int  `json:"exit_code,omitempty"`
	Tokens   int64 `json:"tokens,omitempty"`

	Status     Status `json:"status,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	Tier       string `json:"tier,omitempty"`
	RetryAfter string `json:"retry_after,omitempty"`

	IssueTitle string `json:"issue_title,omitempty"`
	IssueBody  string `json:"issue_body,omitempty"`

	PRURL    string `json:"pr_url,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`

	Reason string `json:"reason,omitempty"`
}

// RunState is the reconstruction of one run from its journal.
type RunState struct {
	Version int    `json:"v"`
	RunID   string `json:"run_id"`
	Repo    string `json:"repo"`
	Issue   int    `json:"issue"`
	EventID string `json:"event_id,omitempty"`

	Step   Step   `json:"step"`
	Status Status `json:"status"`
	Role   string `json:"role,omitempty"`

	Attempt int `json:"attempt"`
	Round   int `json:"round"`

	Container string `json:"container,omitempty"`
	Cidfile   string `json:"cidfile,omitempty"`

	FamiliesUsed []string             `json:"families_used"`
	Cooldowns    map[string]time.Time `json:"cooldowns"`
	TokensUsed   int64                `json:"tokens_used"`

	IssueTitle string `json:"issue_title,omitempty"`
	IssueBody  string `json:"issue_body,omitempty"`

	PRURL    string `json:"pr_url,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`

	Tier        string    `json:"tier,omitempty"`
	Verdict     string    `json:"verdict,omitempty"`
	GateVerdict string    `json:"gate_verdict,omitempty"`
	ResumeStep  Step      `json:"resume_step,omitempty"`
	RetryAfter  time.Time `json:"retry_after,omitempty"`
	Reason      string    `json:"reason,omitempty"`

	// LastReviewReason is the summary of the newest rejected review, kept until
	// a fixer round can answer it so the fixer prompt carries what the reviewer
	// asked for. An approving review clears it.
	LastReviewReason string `json:"last_review_reason,omitempty"`

	// DailyRuns and DailyTokens are today's totals across every run on this
	// host. Replay seeds them with this run alone (one claim, its tokens); the
	// runner adds the other runs of the same day before NextAction.
	DailyRuns   int   `json:"daily_runs"`
	DailyTokens int64 `json:"daily_tokens"`

	StartedAt time.Time `json:"started_at,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	Events    int       `json:"events"`
}

// FormatTime renders a journal timestamp. UTC keeps lines comparable as text.
func FormatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// NewEvent returns an event of kind stamped at t, ready for Append.
func NewEvent(kind Kind, t time.Time) Event {
	return Event{V: JournalVersion, At: FormatTime(t), Kind: kind}
}

var runIDRe = regexp.MustCompile(`[^a-z0-9._-]+`)

// RunID is the durable run directory name, `<repo>-<issue>-<event_id>`, with
// everything outside podman and filesystem-safe characters folded to "-".
func RunID(repo string, issue int, eventID string) string {
	raw := fmt.Sprintf("%s-%d-%s", repo, issue, eventID)
	id := runIDRe.ReplaceAllString(strings.ToLower(raw), "-")
	return strings.Trim(id, "-")
}

// JournalPath returns the runner.jsonl path for a run under stateDir.
func JournalPath(stateDir, runID string) string {
	return filepath.Join(stateDir, "runs", runID, "runner.jsonl")
}

// ValidateEvent checks one event against the journal schema.
func ValidateEvent(ev Event) error {
	if ev.V != JournalVersion {
		return fmt.Errorf("%w: version %d (want %d)", ErrInvalidEvent, ev.V, JournalVersion)
	}
	if !validKinds[ev.Kind] {
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidEvent, ev.Kind)
	}
	if ev.At == "" {
		return fmt.Errorf("%w: %s needs \"at\"", ErrInvalidEvent, ev.Kind)
	}
	if _, err := time.Parse(time.RFC3339Nano, ev.At); err != nil {
		return fmt.Errorf("%w: at %q: %v", ErrInvalidEvent, ev.At, err)
	}
	switch ev.Kind {
	case KindClaimed:
		if ev.RunID == "" || ev.Repo == "" || ev.Issue <= 0 {
			return fmt.Errorf("%w: claimed needs run_id, repo and a positive issue", ErrInvalidEvent)
		}
		if strings.TrimSpace(ev.IssueTitle) == "" {
			return fmt.Errorf("%w: claimed needs the snapshotted issue_title", ErrInvalidEvent)
		}
		if strings.TrimSpace(ev.EventID) == "" {
			return fmt.Errorf("%w: claimed needs the triggering event_id", ErrInvalidEvent)
		}
	case KindLaneStarted:
		if ev.Role == "" {
			return fmt.Errorf("%w: lane_started needs a role", ErrInvalidEvent)
		}
		if ev.Route == nil || ev.Route.Model == "" || ev.Route.Family == "" {
			return fmt.Errorf("%w: lane_started needs a route with model and family", ErrInvalidEvent)
		}
		if ev.Container == "" || ev.Cidfile == "" {
			return fmt.Errorf("%w: lane_started needs container and cidfile", ErrInvalidEvent)
		}
	case KindLaneDone:
		if ev.Tokens < 0 {
			return fmt.Errorf("%w: lane_done tokens must not be negative", ErrInvalidEvent)
		}
	case KindGateResult:
		if ev.Verdict != GatePass && ev.Verdict != GateFail {
			return fmt.Errorf("%w: gate_result verdict %q (want %q or %q)", ErrInvalidEvent, ev.Verdict, GatePass, GateFail)
		}
		// The tier decides whether a passing gate lands or still needs a
		// reviewer, so a gate result without one cannot be replayed.
		if ev.Tier == "" {
			return fmt.Errorf("%w: gate_result needs the resolved tier", ErrInvalidEvent)
		}
	case KindVerdict:
		if ev.Verdict != VerdictApprove && ev.Verdict != VerdictRequestChanges {
			return fmt.Errorf("%w: verdict %q (want %q or %q)", ErrInvalidEvent, ev.Verdict, VerdictApprove, VerdictRequestChanges)
		}
	case KindCooldown:
		if ev.Route == nil || ev.Route.Model == "" {
			return fmt.Errorf("%w: cooldown needs a route", ErrInvalidEvent)
		}
		if _, err := time.Parse(time.RFC3339Nano, ev.RetryAfter); err != nil {
			return fmt.Errorf("%w: cooldown retry_after %q: %v", ErrInvalidEvent, ev.RetryAfter, err)
		}
	case KindPaused:
		if _, err := time.Parse(time.RFC3339Nano, ev.RetryAfter); err != nil {
			return fmt.Errorf("%w: paused retry_after %q: %v", ErrInvalidEvent, ev.RetryAfter, err)
		}
	case KindPROpened:
		if ev.PRNumber <= 0 || ev.PRURL == "" {
			return fmt.Errorf("%w: pr_opened needs pr_number and pr_url", ErrInvalidEvent)
		}
	case KindMerged:
	case KindStopped:
		if strings.TrimSpace(ev.Reason) == "" {
			return fmt.Errorf("%w: stopped needs a reason", ErrInvalidEvent)
		}
		if ev.Status != StatusBlocked && ev.Status != StatusStopped {
			return fmt.Errorf("%w: stopped status %q (want %q or %q)", ErrInvalidEvent, ev.Status, StatusBlocked, StatusStopped)
		}
	}
	return nil
}

// MarshalEvent encodes one event as compact single-line JSON without HTML
// escaping.
func MarshalEvent(ev Event) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ev); err != nil {
		return "", err
	}
	return b.String(), nil
}

// Append validates ev and appends it as one line to the journal at path,
// fsyncing the file (and, when the journal is created, its directory) before
// returning. The caller owns the timestamp, so a replayed run is reproducible.
func Append(path string, ev Event) error {
	if err := ValidateEvent(ev); err != nil {
		return err
	}
	line, err := MarshalEvent(ev)
	if err != nil {
		return err
	}
	_, statErr := os.Stat(path)
	created := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !created {
		return fmt.Errorf("stat %s: %w", path, statErr)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("sync %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if created {
		if err := syncDir(filepath.Dir(path)); err != nil {
			return err
		}
	}
	return nil
}

// syncDir fsyncs a directory so a newly created journal's name is durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// Replay reads runner.jsonl at path and rebuilds the run state. A missing
// journal returns an empty state and ErrNoJournal.
func Replay(path string) (RunState, error) {
	state := newRunState()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, ErrNoJournal
		}
		return RunState{}, fmt.Errorf("read %s: %w", path, err)
	}
	lines := strings.Split(string(data), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	if len(lines) == 0 {
		return state, fmt.Errorf("%w: %s is empty", ErrInvalidEvent, path)
	}
	for i, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		if strings.TrimSpace(line) == "" {
			return RunState{}, fmt.Errorf("%w: %s line %d is blank", ErrInvalidEvent, path, i+1)
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return RunState{}, fmt.Errorf("%w: %s line %d: %v", ErrInvalidEvent, path, i+1, err)
		}
		if err := ValidateEvent(ev); err != nil {
			return RunState{}, fmt.Errorf("%s line %d: %w", path, i+1, err)
		}
		if i == 0 && ev.Kind != KindClaimed {
			return RunState{}, fmt.Errorf("%w: %s line 1 must have kind %q", ErrInvalidEvent, path, KindClaimed)
		}
		if err := applyEvent(&state, ev); err != nil {
			return RunState{}, fmt.Errorf("%s line %d: %w", path, i+1, err)
		}
		state.Events++
	}
	state.DailyRuns = 1
	state.DailyTokens = state.TokensUsed
	return state, nil
}

func newRunState() RunState {
	return RunState{
		Version:      JournalVersion,
		Status:       StatusRunning,
		Step:         StepClaimed,
		FamiliesUsed: []string{},
		Cooldowns:    map[string]time.Time{},
	}
}

// applyEvent folds one validated event into the state.
func applyEvent(state *RunState, ev Event) error {
	at, err := time.Parse(time.RFC3339Nano, ev.At)
	if err != nil {
		return fmt.Errorf("%w: at %q: %v", ErrInvalidEvent, ev.At, err)
	}
	state.UpdatedAt = at
	if state.StartedAt.IsZero() {
		state.StartedAt = at
	}
	if ev.RunID != "" {
		state.RunID = ev.RunID
	}
	if ev.Repo != "" {
		state.Repo = ev.Repo
	}
	if ev.Issue != 0 {
		state.Issue = ev.Issue
	}
	if ev.EventID != "" {
		state.EventID = ev.EventID
	}
	if ev.Tier != "" {
		state.Tier = ev.Tier
	}
	if ev.Attempt != 0 {
		state.Attempt = ev.Attempt
	}
	// A step that acted means the pause is over, even before the next event
	// rewrites the step.
	switch ev.Kind {
	case KindLaneStarted, KindLaneDone, KindGateResult, KindVerdict, KindPROpened:
		if state.Status == StatusPaused {
			state.Status = StatusRunning
			state.RetryAfter = time.Time{}
		}
	}

	switch ev.Kind {
	case KindClaimed:
		state.Status = StatusRunning
		state.Step = StepRunLane
		state.IssueTitle = ev.IssueTitle
		state.IssueBody = ev.IssueBody
	case KindLaneStarted:
		state.Step = StepRunLane
		state.Role = ev.Role
		if ev.Route != nil {
			state.addFamily(ev.Route.Family)
		}
		state.Container = ev.Container
		state.Cidfile = ev.Cidfile
	case KindLaneDone:
		state.Step = StepRunGate
		state.TokensUsed += ev.Tokens
		// A fix round is spent when the lane finished it, never when it started:
		// a rate-limited attempt records lane_started and then a cooldown, and
		// its retry has to stay on the same fix round.
		if ev.Round != 0 {
			state.Round = ev.Round
		}
	case KindGateResult:
		state.GateVerdict = ev.Verdict
		if ev.Tier != "" {
			state.Tier = ev.Tier
		}
		if ev.Verdict == GatePass {
			state.Step = nextAfterGate(state.Tier)
		} else {
			state.Step = StepFixLane
		}
	case KindVerdict:
		state.Verdict = ev.Verdict
		state.TokensUsed += ev.Tokens
		if ev.Route != nil {
			state.addFamily(ev.Route.Family)
		}
		// The rejection summary is what the fixer has to answer, so it is kept
		// until it is fixed; an approval clears it so a later gate failure is
		// not explained by a review that already passed.
		if ev.Verdict == VerdictApprove {
			state.LastReviewReason = ""
			state.Step = StepLand
		} else {
			state.LastReviewReason = ev.Reason
			state.Step = StepFixLane
		}
	case KindCooldown:
		retryAfter, err := time.Parse(time.RFC3339Nano, ev.RetryAfter)
		if err != nil {
			return fmt.Errorf("%w: retry_after %q: %v", ErrInvalidEvent, ev.RetryAfter, err)
		}
		state.Cooldowns[ev.Route.Key()] = retryAfter
		// A rate-limited attempt spent tokens without producing a lane_done.
		state.TokensUsed += ev.Tokens
	case KindPaused:
		retryAfter, err := time.Parse(time.RFC3339Nano, ev.RetryAfter)
		if err != nil {
			return fmt.Errorf("%w: retry_after %q: %v", ErrInvalidEvent, ev.RetryAfter, err)
		}
		state.ResumeStep = state.Step
		if ev.Step != "" {
			state.ResumeStep = ev.Step
		}
		state.Status = StatusPaused
		state.Step = StepPauseCooldown
		state.RetryAfter = retryAfter
		if ev.Reason != "" {
			state.Reason = ev.Reason
		}
	case KindPROpened:
		state.Step = StepLand
		state.PRURL = ev.PRURL
		state.PRNumber = ev.PRNumber
	case KindMerged:
		state.Status = StatusMerged
		state.Step = StepDone
		state.RetryAfter = time.Time{}
		if ev.PRURL != "" {
			state.PRURL = ev.PRURL
		}
		if ev.PRNumber != 0 {
			state.PRNumber = ev.PRNumber
		}
	case KindStopped:
		state.Status = ev.Status
		state.Step = StepStopBlocked
		state.Reason = ev.Reason
	}
	return nil
}

// nextAfterGate picks the step after a passing gate: a cross-review tier still
// needs its reviewer, the other tiers go straight to landing.
func nextAfterGate(tier string) Step {
	if tier == policy.TierCrossReview {
		return StepRunReview
	}
	return StepLand
}

func (state *RunState) addFamily(family string) {
	if family == "" || slices.Contains(state.FamiliesUsed, family) {
		return
	}
	state.FamiliesUsed = append(state.FamiliesUsed, family)
}
