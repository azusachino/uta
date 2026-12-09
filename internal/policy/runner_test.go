package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const runnerBounds = `base_image = "example.com/agent-base:1"
cache_dir = "/home/u/.cache/uta-runner"
mirror_dir = "/home/u/.local/state/uta/mirrors"
max_concurrent = 2
max_concurrent_per_repo = 1
max_fix_rounds = 3
lane_timeout = "2h"
gate_timeout = "30m"
cooldown = "30m"
daily_run_cap = 20
daily_token_cap = 5000000
protected_paths = ["docs/**"]
`

const runnerWriterRoute = `
[[roles.writer.routes]]
harness = "pi"
model = "deepseek-v4-pro"
family = "deepseek"
execution = "podman"

[[roles.runner-reviewer.routes]]
harness = "claude"
model = "claude-sonnet-5-5"
family = "anthropic"
execution = "host-readonly"
`

const runnerRepos = `
[repos.alpha]
enabled = true
gate_cmd = "make check"
env = { GOFLAGS = "-mod=readonly" }

[repos.uta]
enabled = true
review_tier = "gate-only"
extra_protected_paths = ["scripts/**"]
`

// runnerText assembles a complete runner.toml from the given roles section.
func runnerText(roles string) string {
	return runnerBounds + roles + runnerRepos
}

func loadRunnerText(t *testing.T, text string) (*Runner, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runner.toml")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return LoadRunner(path)
}

func TestLoadRunnerValid(t *testing.T) {
	r, err := loadRunnerText(t, runnerText(runnerWriterRoute))
	if err != nil {
		t.Fatalf("LoadRunner: %v", err)
	}
	if r.MaxConcurrent != 2 || r.DailyTokenCap != 5000000 {
		t.Errorf("bounds = %d/%d, want 2/5000000", r.MaxConcurrent, r.DailyTokenCap)
	}
	if time.Duration(r.LaneTimeout) != 2*time.Hour {
		t.Errorf("lane_timeout = %v, want 2h", time.Duration(r.LaneTimeout))
	}
	if got := r.Roles["writer"].Routes[0].Model; got != "deepseek-v4-pro" {
		t.Errorf("writer model = %q", got)
	}
	if got := r.Repos["alpha"].Env["GOFLAGS"]; got != "-mod=readonly" {
		t.Errorf("alpha env GOFLAGS = %q", got)
	}
	if got := r.Repos["alpha"].Tier(); got != TierGateOnly {
		t.Errorf("alpha tier = %q, want default gate-only", got)
	}
	if got := r.Repos["uta"].ExtraProtectedPaths; len(got) != 1 || got[0] != "scripts/**" {
		t.Errorf("uta extra_protected_paths = %v", got)
	}
}

func TestLoadRunnerOwnKeys(t *testing.T) {
	r, err := loadRunnerText(t, runnerBounds+`
git_email = "runner@example.com"
start_actor = "example-owner"

[gateway]
host = "gw.example.com"
key_env = "EXAMPLE_GATEWAY_KEY"

[repos.alpha]
enabled = true
guard = "alpha changes always go to owner review"
`)
	if err != nil {
		t.Fatalf("LoadRunner: %v", err)
	}
	if got := r.GitIdentityEmail(); got != "runner@example.com" {
		t.Errorf("git identity email = %q, want the configured git_email", got)
	}
	if got := r.StartActor; got != "example-owner" {
		t.Errorf("start_actor = %q, want example-owner", got)
	}
	if got := r.Gateway.Host; got != "gw.example.com" {
		t.Errorf("gateway.host = %q, want gw.example.com", got)
	}
	if got := r.Gateway.KeyEnvName(); got != "EXAMPLE_GATEWAY_KEY" {
		t.Errorf("gateway key env = %q, want the configured key_env", got)
	}
	if got := r.Repos["alpha"].Guard; got != "alpha changes always go to owner review" {
		t.Errorf("alpha guard = %q, want the configured reason", got)
	}
}

// A runner.toml that sets none of the keys newer than the bounds still loads, and
// every omitted value falls back to a neutral default rather than a private one.
func TestLoadRunnerDefaultsAreNeutral(t *testing.T) {
	r, err := loadRunnerText(t, runnerBounds)
	if err != nil {
		t.Fatalf("LoadRunner: %v", err)
	}
	if DefaultGatewayKeyEnv != "UTA_GATEWAY_KEY" {
		t.Errorf("DefaultGatewayKeyEnv = %q, want UTA_GATEWAY_KEY", DefaultGatewayKeyEnv)
	}
	if DefaultGitEmail != "uta-runner@localhost" {
		t.Errorf("DefaultGitEmail = %q, want uta-runner@localhost", DefaultGitEmail)
	}
	if got := r.Gateway.KeyEnvName(); got != DefaultGatewayKeyEnv {
		t.Errorf("gateway key env = %q, want the default", got)
	}
	if got := r.Gateway.Host; got != "" {
		t.Errorf("gateway.host = %q, want empty", got)
	}
	if got := r.GitIdentityEmail(); got != DefaultGitEmail {
		t.Errorf("git identity email = %q, want the default", got)
	}
	if got := r.StartActor; got != "" {
		t.Errorf("start_actor = %q, want empty so no run can start", got)
	}
}

// Only a routing group is refused: the rule is the second path segment, not a
// substring, so a concrete model whose id happens to contain "group" passes.
func TestOpaqueModelGroup(t *testing.T) {
	cases := []struct {
		model   string
		wantErr string
	}{
		{"any/group/x", "opaque routing group"},
		{"vendor/group/whatever", "opaque routing group"},
		{"vendor/grouped/x", ""},
		{"gateway/opencode-go/deepseek-v4", ""},
		{"deepseek-v4-pro", ""},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			text := runnerBounds + `
[[roles.writer.routes]]
harness = "pi"
model = "` + tc.model + `"
family = "deepseek"
execution = "podman"
` + runnerRepos
			_, err := loadRunnerText(t, text)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("LoadRunner: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadRunnerRejects(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		wantErr string
	}{
		{
			name:    "missing base_image",
			text:    strings.Replace(runnerText(runnerWriterRoute), "base_image = \"example.com/agent-base:1\"\n", "", 1),
			wantErr: "base_image is required",
		},
		{
			name:    "zero max_concurrent",
			text:    strings.Replace(runnerText(runnerWriterRoute), "max_concurrent = 2", "max_concurrent = 0", 1),
			wantErr: "max_concurrent must be positive",
		},
		{
			name:    "non-positive duration",
			text:    strings.Replace(runnerText(runnerWriterRoute), `gate_timeout = "30m"`, `gate_timeout = "-1m"`, 1),
			wantErr: "gate_timeout must be a positive duration",
		},
		{
			name:    "unparseable duration",
			text:    strings.Replace(runnerText(runnerWriterRoute), `cooldown = "30m"`, `cooldown = "soon"`, 1),
			wantErr: "parse",
		},
		{
			name:    "unknown top-level key is a typo",
			text:    strings.Replace(runnerText(runnerWriterRoute), "max_fix_rounds = 3", "max_fix_round = 3", 1),
			wantErr: "unknown key(s): max_fix_round",
		},
		{
			name:    "unknown repo key",
			text:    strings.Replace(runnerText(runnerWriterRoute), "gate_cmd = \"make check\"", "gate_cmd = \"make check\"\ngate_comand = \"x\"", 1),
			wantErr: "unknown key",
		},
		{
			name: "opaque gateway group model",
			text: runnerBounds + `
[[roles.writer.routes]]
harness = "pi"
model = "any/group/smart"
family = "deepseek"
execution = "podman"
` + runnerRepos,
			wantErr: "opaque routing group",
		},
		{
			name: "unknown family",
			text: runnerBounds + `
[[roles.writer.routes]]
harness = "pi"
model = "some-model"
family = "mistral"
execution = "podman"
` + runnerRepos,
			wantErr: `family "mistral"`,
		},
		{
			name: "unknown execution",
			text: runnerBounds + `
[[roles.writer.routes]]
harness = "pi"
model = "some-model"
family = "glm"
execution = "docker"
` + runnerRepos,
			wantErr: `execution "docker"`,
		},
		{
			name: "mutating role on host-readonly",
			text: runnerBounds + `
[[roles.writer.routes]]
harness = "claude"
model = "claude-sonnet-5-5"
family = "anthropic"
execution = "host-readonly"
` + runnerRepos,
			wantErr: `role "writer", which may mutate`,
		},
		{
			name: "route missing harness",
			text: runnerBounds + `
[[roles.writer.routes]]
model = "some-model"
family = "glm"
execution = "podman"
` + runnerRepos,
			wantErr: "harness is required",
		},
		{
			name:    "invalid review_tier",
			text:    strings.Replace(runnerText(runnerWriterRoute), `review_tier = "gate-only"`, `review_tier = "yolo"`, 1),
			wantErr: `review_tier "yolo"`,
		},
		{
			name:    "invalid protected glob",
			text:    strings.Replace(runnerText(runnerWriterRoute), `protected_paths = ["docs/**"]`, `protected_paths = ["docs/["]`, 1),
			wantErr: "invalid glob",
		},
		{
			name:    "invalid extra protected glob",
			text:    strings.Replace(runnerText(runnerWriterRoute), `"scripts/**"`, `"scripts/["`, 1),
			wantErr: "invalid glob",
		},
		{
			name:    "malformed toml",
			text:    "base_image = ",
			wantErr: "parse",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadRunnerText(t, tc.text)
			if err == nil {
				t.Fatalf("LoadRunner succeeded, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestStrictestTier(t *testing.T) {
	cases := []struct {
		a, b string
		want string
	}{
		{TierGateOnly, TierGateOnly, TierGateOnly},
		{TierGateOnly, TierCrossReview, TierCrossReview},
		{TierOwnerReview, TierCrossReview, TierOwnerReview},
		{TierCrossReview, TierOwnerReview, TierOwnerReview},
		{"", TierCrossReview, TierCrossReview},
		{"", "", TierGateOnly},
	}
	for _, tc := range cases {
		if got := StrictestTier(tc.a, tc.b); got != tc.want {
			t.Fatalf("StrictestTier(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
}
