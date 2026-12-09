package runner

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/policy"
)

// testActor is the GitHub login these tests name in runner.toml's start_actor.
const testActor = "example-owner"

func testConfig() *policy.Runner {
	return &policy.Runner{
		BaseImage:            "example.com/agent-base:latest",
		CacheDir:             "/cache/uta-runner",
		MirrorDir:            "/state/mirrors",
		MaxConcurrent:        1,
		MaxConcurrentPerRepo: 1,
		MaxFixRounds:         2,
		LaneTimeout:          policy.Duration(time.Hour),
		GateTimeout:          policy.Duration(time.Hour),
		Cooldown:             policy.Duration(30 * time.Minute),
		DailyRunCap:          10,
		DailyTokenCap:        1_000_000,
		StartActor:           testActor,
		Repos: map[string]policy.RepoPolicy{
			"alpha": {Enabled: true, ReviewTier: policy.TierGateOnly},
		},
	}
}

func route(harness, model, family string) policy.Route {
	return policy.Route{Harness: harness, Model: model, Family: family, Execution: policy.ExecPodman}
}

func TestSelectRoute(t *testing.T) {
	now := at(0)
	routes := []policy.Route{
		route("pi", "gateway/a", "deepseek"),
		route("pi", "gateway/b", "glm"),
		route("pi", "gateway/c", "qwen"),
	}
	cases := []struct {
		name      string
		role      string
		routes    []policy.Route
		cooldowns map[string]time.Time
		used      []string
		wantModel string
		wantErr   error
		wantRetry time.Time
	}{
		{
			name:      "first route in order",
			role:      RoleWriter,
			routes:    routes,
			wantModel: "gateway/a",
		},
		{
			name:      "cooling route is skipped",
			role:      RoleWriter,
			routes:    routes,
			cooldowns: map[string]time.Time{"pi/gateway/a": at(10 * time.Minute)},
			wantModel: "gateway/b",
		},
		{
			name:      "expired cooldown reuses the route",
			role:      RoleWriter,
			routes:    routes,
			cooldowns: map[string]time.Time{"pi/gateway/a": at(-time.Minute)},
			wantModel: "gateway/a",
		},
		{
			name:      "cross-review skips a used family",
			role:      RoleReviewer,
			routes:    routes,
			used:      []string{"deepseek"},
			wantModel: "gateway/b",
		},
		{
			name:      "a writer may reuse a family",
			role:      RoleWriter,
			routes:    routes,
			used:      []string{"deepseek"},
			wantModel: "gateway/a",
		},
		{
			name:      "verifier is a cross-review role",
			role:      "verifier",
			routes:    routes,
			used:      []string{"deepseek", "glm"},
			wantModel: "gateway/c",
		},
		{
			name:      "all cooling reports the earliest retry",
			role:      RoleWriter,
			routes:    routes,
			cooldowns: map[string]time.Time{"pi/gateway/a": at(20 * time.Minute), "pi/gateway/b": at(5 * time.Minute), "pi/gateway/c": at(15 * time.Minute)},
			wantErr:   ErrAllRoutesCooling,
			wantRetry: at(5 * time.Minute),
		},
		{
			name:    "used families exhaust the reviewer",
			role:    RoleReviewer,
			routes:  routes,
			used:    []string{"deepseek", "glm", "qwen"},
			wantErr: ErrNoEligibleRoute,
		},
		{
			// Regression (PR #57 note 2): a used family is ineligible, not
			// cooling, so an exhausted reviewer must not report a wait.
			name:      "a used family in cooldown is ineligible, not cooling",
			role:      RoleReviewer,
			routes:    routes,
			cooldowns: map[string]time.Time{"pi/gateway/a": at(20 * time.Minute)},
			used:      []string{"deepseek", "glm", "qwen"},
			wantErr:   ErrNoEligibleRoute,
		},
		{
			name:    "no routes at all",
			role:    RoleWriter,
			wantErr: ErrNoEligibleRoute,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SelectRoute(tc.role, tc.routes, tc.cooldowns, tc.used, now)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if tc.wantRetry.IsZero() {
					return
				}
				var cooling *CoolingError
				if !errors.As(err, &cooling) {
					t.Fatalf("err = %v, want a CoolingError", err)
				}
				if !cooling.RetryAfter.Equal(tc.wantRetry) {
					t.Fatalf("retry after = %s, want %s", cooling.RetryAfter, tc.wantRetry)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if got.Model != tc.wantModel {
				t.Fatalf("model = %q, want %q", got.Model, tc.wantModel)
			}
		})
	}
}

func TestSelectRouteAlwaysReturnsSomethingOrASentinel(t *testing.T) {
	routes := []policy.Route{route("pi", "gateway/a", "deepseek")}
	// A cooldown for an unknown route must not block the only known route.
	got, err := SelectRoute(RoleWriter, routes, map[string]time.Time{"pi/other": at(time.Hour)}, nil, at(0))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if got.Model != "gateway/a" {
		t.Fatalf("model = %q", got.Model)
	}
}

func TestNextAction(t *testing.T) {
	retry := at(20 * time.Minute)
	crossReview := testConfig()
	crossReview.Repos["alpha"] = policy.RepoPolicy{Enabled: true, ReviewTier: policy.TierCrossReview}
	ownerReview := testConfig()
	ownerReview.Repos["alpha"] = policy.RepoPolicy{Enabled: true, ReviewTier: policy.TierOwnerReview}

	cases := []struct {
		name       string
		state      RunState
		cfg        *policy.Runner
		wantKind   ActionKind
		wantStep   Step
		wantRole   string
		wantOwner  bool
		wantRetry  time.Time
		wantReason string
	}{
		{
			name:     "claimed writer lane",
			state:    RunState{Step: StepRunLane, Status: StatusRunning, Repo: "alpha"},
			wantKind: ActionRunLane,
			wantStep: StepRunLane,
			wantRole: RoleWriter,
		},
		{
			name:     "empty step behaves as claimed",
			state:    RunState{Status: StatusRunning},
			wantKind: ActionRunLane,
			wantStep: StepRunLane,
			wantRole: RoleWriter,
		},
		{
			name:     "gate",
			state:    RunState{Step: StepRunGate, Status: StatusRunning, Repo: "alpha"},
			wantKind: ActionRunGate,
			wantStep: StepRunGate,
		},
		{
			name:     "gate-only lands without an owner",
			state:    RunState{Step: StepLand, Status: StatusRunning, Repo: "alpha", Tier: policy.TierGateOnly},
			wantKind: ActionLand,
			wantStep: StepLand,
		},
		{
			name:      "owner-review asks the owner",
			state:     RunState{Step: StepLand, Status: StatusRunning, Repo: "alpha", Tier: policy.TierOwnerReview},
			wantKind:  ActionLand,
			wantStep:  StepLand,
			wantOwner: true,
		},
		{
			name:      "tier falls back to runner.toml",
			state:     RunState{Step: StepLand, Status: StatusRunning, Repo: "alpha"},
			cfg:       ownerReview,
			wantKind:  ActionLand,
			wantStep:  StepLand,
			wantOwner: true,
		},
		{
			name:     "cross-review does not land yet",
			state:    RunState{Step: StepRunReview, Status: StatusRunning, Repo: "alpha", Tier: policy.TierCrossReview},
			wantKind: ActionRunReview,
			wantStep: StepRunReview,
			wantRole: RoleReviewer,
		},
		{
			name:     "a gate-only run skips the reviewer",
			state:    RunState{Step: StepRunReview, Status: StatusRunning, Repo: "alpha", Tier: policy.TierGateOnly},
			wantKind: ActionLand,
			wantStep: StepLand,
		},
		{
			name:     "fix round under the bound",
			state:    RunState{Step: StepFixLane, Status: StatusRunning, Repo: "alpha", Round: 1},
			wantKind: ActionFixLane,
			wantStep: StepFixLane,
			wantRole: RoleFixer,
		},
		{
			name:       "max fix rounds stop",
			state:      RunState{Step: StepFixLane, Status: StatusRunning, Repo: "alpha", Round: 2},
			wantKind:   ActionStop,
			wantStep:   StepStopBlocked,
			wantReason: "max_fix_rounds",
		},
		{
			name:      "paused before the retry time",
			state:     RunState{Status: StatusPaused, Step: StepPauseCooldown, ResumeStep: StepRunLane, Repo: "alpha", RetryAfter: retry},
			wantKind:  ActionPauseCooldown,
			wantStep:  StepPauseCooldown,
			wantRetry: retry,
		},
		{
			name:     "paused and expired resumes the writer",
			state:    RunState{Status: StatusPaused, Step: StepPauseCooldown, ResumeStep: StepRunLane, Role: RoleWriter, Repo: "alpha", RetryAfter: at(-time.Minute)},
			wantKind: ActionRunLane,
			wantStep: StepRunLane,
			wantRole: RoleWriter,
		},
		{
			name:     "paused fixer resumes as a fixer",
			state:    RunState{Status: StatusPaused, Step: StepPauseCooldown, ResumeStep: StepRunLane, Role: RoleFixer, Repo: "alpha", RetryAfter: at(-time.Minute)},
			wantKind: ActionFixLane,
			wantStep: StepFixLane,
			wantRole: RoleFixer,
		},
		{
			name: "daily run cap never stops a claimed run",
			// Every run on the journal was claimed inside the cap, so the cap
			// itself can never be the reason an in-flight run stops (audit
			// 2026-12-07 P2-1).
			state:    RunState{Step: StepRunLane, Status: StatusRunning, Repo: "alpha", DailyRuns: 11},
			wantKind: ActionRunLane,
			wantStep: StepRunLane,
			wantRole: RoleWriter,
		},
		{
			name:       "daily token cap",
			state:      RunState{Step: StepRunGate, Status: StatusRunning, Repo: "alpha", DailyTokens: 1_000_001},
			wantKind:   ActionStop,
			wantStep:   StepStopBlocked,
			wantReason: "daily_token_cap",
		},
		{
			name:     "exactly at the daily caps may continue",
			state:    RunState{Step: StepRunGate, Status: StatusRunning, Repo: "alpha", DailyRuns: 10, DailyTokens: 1_000_000},
			wantKind: ActionRunGate,
			wantStep: StepRunGate,
		},
		{
			name:     "merged is done",
			state:    RunState{Status: StatusMerged, Step: StepDone, Repo: "alpha"},
			wantKind: ActionDone,
			wantStep: StepDone,
		},
		{
			name:     "blocked is done",
			state:    RunState{Status: StatusBlocked, Step: StepStopBlocked, Repo: "alpha"},
			wantKind: ActionDone,
			wantStep: StepDone,
		},
		{
			name:       "stop step repeats the stop",
			state:      RunState{Status: StatusRunning, Step: StepStopBlocked, Repo: "alpha", Reason: "gate failed"},
			wantKind:   ActionStop,
			wantStep:   StepStopBlocked,
			wantReason: "gate failed",
		},
		{
			name:     "done step",
			state:    RunState{Status: StatusRunning, Step: StepDone, Repo: "alpha"},
			wantKind: ActionDone,
			wantStep: StepDone,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			if cfg == nil {
				cfg = testConfig()
			}
			got, err := NextAction(tc.state, cfg, at(0))
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if got.Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if got.Step != tc.wantStep {
				t.Fatalf("step = %q, want %q", got.Step, tc.wantStep)
			}
			if got.Role != tc.wantRole {
				t.Fatalf("role = %q, want %q", got.Role, tc.wantRole)
			}
			if got.NeedsOwner != tc.wantOwner {
				t.Fatalf("needs_owner = %v, want %v", got.NeedsOwner, tc.wantOwner)
			}
			if !tc.wantRetry.IsZero() {
				if got.RetryAfter == nil || !got.RetryAfter.Equal(tc.wantRetry) {
					t.Fatalf("retry_after = %v, want %s", got.RetryAfter, tc.wantRetry)
				}
			}
			if tc.wantReason != "" && !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("reason = %q, want it to mention %q", got.Reason, tc.wantReason)
			}
		})
	}
}

func TestCoolingErrorText(t *testing.T) {
	err := &CoolingError{Role: RoleWriter, RetryAfter: at(30 * time.Minute)}
	if got := err.Error(); !strings.Contains(got, RoleWriter) || !strings.Contains(got, "2026-12-07T10:30:00Z") {
		t.Fatalf("message = %q, want role and retry time", got)
	}
	if !errors.Is(err, ErrAllRoutesCooling) {
		t.Fatal("CoolingError must match the sentinel")
	}
	if errors.Is(err, ErrNoEligibleRoute) {
		t.Fatal("CoolingError must not match another sentinel")
	}
}

func TestNextActionRejectsBadInput(t *testing.T) {
	if _, err := NextAction(RunState{}, nil, at(0)); err == nil {
		t.Fatal("nil config must fail")
	}
	if _, err := NextAction(RunState{Step: "teleport", Status: StatusRunning}, testConfig(), at(0)); !errors.Is(err, ErrUnknownStep) {
		t.Fatalf("err = %v, want ErrUnknownStep", err)
	}
}

func TestNextActionIsDeterministic(t *testing.T) {
	state := RunState{Step: StepRunReview, Status: StatusRunning, Repo: "alpha", Tier: policy.TierCrossReview}
	first, err := NextAction(state, testConfig(), at(0))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	second, err := NextAction(state, testConfig(), at(0))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if first != second {
		t.Fatalf("different actions: %+v vs %+v", first, second)
	}
}
