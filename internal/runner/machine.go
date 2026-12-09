package runner

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/azusachino/uta/internal/policy"
)

// Roles the runner starts. A writer makes the first change, a fixer answers a
// red gate or a rejected review, and the container-safe reviewer is the
// cross-family check.
const (
	RoleWriter   = "writer"
	RoleFixer    = "fixer"
	RoleReviewer = "runner-reviewer"
)

// crossReviewRoles must answer on a family the run has not used yet.
var crossReviewRoles = []string{RoleReviewer, "reviewer", "verifier"}

var (
	// ErrAllRoutesCooling means every route for a role is inside its retry
	// window. The wrapped CoolingError carries the earliest retry time.
	ErrAllRoutesCooling = errors.New("all routes cooling down")

	// ErrNoEligibleRoute means no route remains for a reason other than a
	// cooldown: no routes at all, or every family already used.
	ErrNoEligibleRoute = errors.New("no eligible route")

	// ErrUnknownStep means the run state names a step the machine cannot act on.
	ErrUnknownStep = errors.New("unknown run step")
)

// CoolingError is returned when every route for a role is cooling down. It
// satisfies errors.Is(err, ErrAllRoutesCooling).
type CoolingError struct {
	Role       string
	RetryAfter time.Time
}

// Error renders the role and the earliest retry time.
func (e *CoolingError) Error() string {
	return fmt.Sprintf("all routes for role %q cooling down until %s", e.Role, FormatTime(e.RetryAfter))
}

// Is lets errors.Is match the sentinel while keeping the retry time.
func (e *CoolingError) Is(target error) bool { return target == ErrAllRoutesCooling }

// SelectRoute picks the first route for role that is neither cooling down nor,
// for a cross-review role, on a family the run already used. Routes keep their
// runner.toml order, so the choice is deterministic.
//
// The family exclusion is checked first: a route on a used family is ineligible,
// not waiting, so an exhausted reviewer family reports ErrNoEligibleRoute even
// when the other routes happen to be cooling down.
func SelectRoute(role string, routes []policy.Route, cooldowns map[string]time.Time, familiesUsed []string, now time.Time) (policy.Route, error) {
	var earliest time.Time
	cooling := false
	for _, route := range routes {
		if slices.Contains(crossReviewRoles, role) && slices.Contains(familiesUsed, route.Family) {
			continue
		}
		if retryAfter, ok := cooldowns[RouteKey(route.Harness, route.Model)]; ok && retryAfter.After(now) {
			cooling = true
			if earliest.IsZero() || retryAfter.Before(earliest) {
				earliest = retryAfter
			}
			continue
		}
		return route, nil
	}
	if cooling {
		return policy.Route{}, &CoolingError{Role: role, RetryAfter: earliest}
	}
	return policy.Route{}, fmt.Errorf("%w: role %q has no route outside families %v", ErrNoEligibleRoute, role, familiesUsed)
}

// ActionKind is what the runner does next.
type ActionKind string

const (
	ActionRunLane       ActionKind = "run_lane"
	ActionFixLane       ActionKind = "fix_lane"
	ActionRunGate       ActionKind = "run_gate"
	ActionRunReview     ActionKind = "run_review"
	ActionLand          ActionKind = "land"
	ActionPauseCooldown ActionKind = "pause_cooldown"
	ActionStop          ActionKind = "stop"
	ActionDone          ActionKind = "done"
)

// Action is the deterministic next step. The runner performs it verbatim; it
// never re-derives a decision from a model's output.
type Action struct {
	Kind       ActionKind `json:"kind"`
	Step       Step       `json:"step"`
	Role       string     `json:"role,omitempty"`
	Tier       string     `json:"tier,omitempty"`
	RetryAfter *time.Time `json:"retry_after,omitempty"`
	NeedsOwner bool       `json:"needs_owner,omitempty"`
	Reason     string     `json:"reason,omitempty"`
}

// NextAction applies the runner's bounds and transitions to the state. It is a
// pure function of (state, config, now): replaying a journal at the same time
// always yields the same action.
//
// cfg must be a validated *policy.Runner (LoadRunner). State carries today's
// token total in DailyTokens, which Replay seeds with this run and the runner
// adds the other runs of the same day to before calling. DailyRuns is kept for
// the report only: the run cap is enforced by claim(), never here.
func NextAction(state RunState, cfg *policy.Runner, now time.Time) (Action, error) {
	if cfg == nil {
		return Action{}, errors.New("runner config is nil")
	}
	if state.Status.Terminal() {
		return Action{
			Kind:   ActionDone,
			Step:   StepDone,
			Reason: fmt.Sprintf("run is %s", state.Status),
		}, nil
	}
	if stop, reached := boundStop(state, cfg); reached {
		return stop, nil
	}
	if state.Status == StatusPaused {
		if now.Before(state.RetryAfter) {
			return cooldownAction(state.RetryAfter, "waiting out the route cooldown"), nil
		}
		return actionForStep(state.ResumeStep, state, cfg)
	}
	return actionForStep(state.Step, state, cfg)
}

// boundStop applies the independent spending stop: the runner never spends past
// the day's token cap, whatever the model gateway would allow.
//
// The run cap is deliberately absent. It is enforced by claim(), so every run on
// the journal was claimed inside it, and a run that stops the ones before it
// would be the run cap eating its own in-flight work.
func boundStop(state RunState, cfg *policy.Runner) (Action, bool) {
	if cfg.DailyTokenCap > 0 && state.DailyTokens > cfg.DailyTokenCap {
		return stopAction(fmt.Sprintf("daily_token_cap %d reached (%d tokens)", cfg.DailyTokenCap, state.DailyTokens)), true
	}
	return Action{}, false
}

// dailyCapReason reports why the day's caps refuse a new claim, or "" when they
// allow one. A claim always starts a run, so the caps are checked before the
// start event is consumed rather than after the run exists: a run claimed past a
// cap could only stop immediately, and its stop would take the in-flight runs
// with it.
func dailyCapReason(cfg *policy.Runner, daily DailyTotals) string {
	switch {
	case cfg.DailyRunCap > 0 && daily.Runs >= cfg.DailyRunCap:
		return fmt.Sprintf("daily_run_cap %d reached (%d runs today)", cfg.DailyRunCap, daily.Runs)
	case cfg.DailyTokenCap > 0 && daily.Tokens >= cfg.DailyTokenCap:
		return fmt.Sprintf("daily_token_cap %d reached (%d tokens today)", cfg.DailyTokenCap, daily.Tokens)
	}
	return ""
}

func stopAction(reason string) Action {
	return Action{Kind: ActionStop, Step: StepStopBlocked, Reason: "bound reached: " + reason}
}

func cooldownAction(retryAfter time.Time, reason string) Action {
	retry := retryAfter
	return Action{Kind: ActionPauseCooldown, Step: StepPauseCooldown, RetryAfter: &retry, Reason: reason}
}

func landAction(tier string) Action {
	action := Action{Kind: ActionLand, Step: StepLand, Tier: tier}
	if tier == policy.TierOwnerReview {
		action.NeedsOwner = true
		action.Reason = "owner-review tier: open the PR and ask the owner to merge"
	}
	return action
}

func actionForStep(step Step, state RunState, cfg *policy.Runner) (Action, error) {
	tier := state.Tier
	if tier == "" {
		tier = cfg.Repos[state.Repo].Tier()
	}
	switch step {
	case "", StepClaimed, StepRunLane:
		if state.Role == RoleFixer {
			return Action{Kind: ActionFixLane, Step: StepFixLane, Role: RoleFixer, Tier: tier}, nil
		}
		return Action{Kind: ActionRunLane, Step: StepRunLane, Role: RoleWriter, Tier: tier}, nil
	case StepRunGate:
		return Action{Kind: ActionRunGate, Step: StepRunGate, Tier: tier}, nil
	case StepRunReview:
		if tier != policy.TierCrossReview {
			return landAction(tier), nil
		}
		return Action{Kind: ActionRunReview, Step: StepRunReview, Role: RoleReviewer, Tier: tier}, nil
	case StepFixLane:
		if cfg.MaxFixRounds > 0 && state.Round >= cfg.MaxFixRounds {
			return Action{
				Kind:   ActionStop,
				Step:   StepStopBlocked,
				Tier:   tier,
				Reason: fmt.Sprintf("max_fix_rounds %d used; the run needs the owner", cfg.MaxFixRounds),
			}, nil
		}
		return Action{Kind: ActionFixLane, Step: StepFixLane, Role: RoleFixer, Tier: tier}, nil
	case StepLand:
		return landAction(tier), nil
	case StepPauseCooldown:
		return cooldownAction(state.RetryAfter, "waiting out the route cooldown"), nil
	case StepStopBlocked:
		return Action{Kind: ActionStop, Step: StepStopBlocked, Tier: tier, Reason: state.Reason}, nil
	case StepDone:
		return Action{Kind: ActionDone, Step: StepDone, Tier: tier}, nil
	default:
		return Action{}, fmt.Errorf("%w: %q", ErrUnknownStep, step)
	}
}
