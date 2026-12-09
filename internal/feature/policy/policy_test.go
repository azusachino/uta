package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/policy"
)

const cliPlatform = `
[repo.alpha]
url = "git@github.com:azusachino/alpha.git"
branch = "main"
class = "personal"

[repo.ext]
url = "git@github.com:azusachino/ext.git"
branch = "main"
class = "external"
`

const cliRunner = `base_image = "example.com/agent-base:1"
cache_dir = "/c"
mirror_dir = "/m"
max_concurrent = 2
max_concurrent_per_repo = 1
max_fix_rounds = 3
lane_timeout = "2h"
gate_timeout = "30m"
cooldown = "30m"
daily_run_cap = 20
daily_token_cap = 5000000

[repos.alpha]
enabled = true

[repos.ext]
enabled = true
`

var fixedNow = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

// fixture writes runner.toml and platform.toml into a temp dir and returns their paths.
func fixture(t *testing.T) (config, platform string) {
	t.Helper()
	dir := t.TempDir()
	config = filepath.Join(dir, "runner.toml")
	platform = filepath.Join(dir, "platform.toml")
	if err := os.WriteFile(config, []byte(cliRunner), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(platform, []byte(cliPlatform), 0o644); err != nil {
		t.Fatal(err)
	}
	return config, platform
}

// run executes `uta policy` with args and returns its stdout and error.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	env := &cli.Env{Stdout: &stdout, Stderr: &stdout, Now: func() time.Time { return fixedNow }, HomeDir: t.TempDir()}
	cmd := Command(env)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stdout)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), err
}

func TestCheckJSONAndAudit(t *testing.T) {
	config, platform := fixture(t)
	audit := filepath.Join(t.TempDir(), "audit.jsonl")

	out, err := run(t, "check", "merge", "--repo", "alpha", "--paths", "src/a.go,Makefile",
		"--config", config, "--platform", platform, "--audit", audit, "--json")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if got["verdict"] != policy.VerdictAsk || got["rule"] != "protected-path" || got["review_tier"] != policy.TierOwnerReview {
		t.Fatalf("decision = %v", got)
	}
	if got["reason"] == "" {
		t.Errorf("reason is empty: %v", got)
	}

	data, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	var rec policy.AuditRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("audit is not JSON: %v\n%s", err, data)
	}
	want := policy.AuditRecord{
		Timestamp: "2026-12-07T09:00:00Z",
		Action:    policy.ActionMerge,
		Repo:      "alpha",
		Verdict:   policy.VerdictAsk,
		Rule:      "protected-path",
		Reason:    rec.Reason,
	}
	if rec != want {
		t.Fatalf("audit record = %+v, want %+v", rec, want)
	}
}

func TestCheckTextOutput(t *testing.T) {
	config, platform := fixture(t)
	out, err := run(t, "check", "merge", "--repo", "alpha", "--paths", "src/a.go",
		"--config", config, "--platform", platform)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !strings.HasPrefix(out, "allow rule=runner-review-tier review=gate-only: ") {
		t.Fatalf("text output = %q", out)
	}
}

func TestCheckWithoutPathsAsksOwner(t *testing.T) {
	config, platform := fixture(t)
	out, err := run(t, "check", "merge", "--repo", "alpha", "--config", config, "--platform", platform, "--json")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !strings.Contains(out, `"rule": "paths-unknown"`) || !strings.Contains(out, `"verdict": "ask"`) {
		t.Fatalf("output = %s", out)
	}
}

func TestCheckUsageErrors(t *testing.T) {
	config, platform := fixture(t)
	cases := []struct {
		name string
		args []string
	}{
		{name: "missing repo", args: []string{"check", "merge", "--config", config, "--platform", platform}},
		{name: "missing action", args: []string{"check", "--repo", "alpha", "--config", config, "--platform", platform}},
		{name: "missing runner config", args: []string{"check", "merge", "--repo", "alpha", "--config", "/nonexistent/runner.toml", "--platform", platform}},
		{name: "unknown repo", args: []string{"check", "merge", "--repo", "nope", "--config", config, "--platform", platform}},
		{name: "path escapes repo", args: []string{"check", "merge", "--repo", "alpha", "--paths", "../x", "--config", config, "--platform", platform}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := run(t, tc.args...)
			if err == nil {
				t.Fatal("check succeeded, want a usage error")
			}
			var exitErr *cli.ExitError
			if errors.As(err, &exitErr) && exitErr.Code != cli.ExitUsage {
				t.Fatalf("exit code = %d, want %d", exitErr.Code, cli.ExitUsage)
			}
		})
	}
}

func TestSplitCSV(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{in: "", want: []string{}},
		{in: "a", want: []string{"a"}},
		{in: " a , ,b,", want: []string{"a", "b"}},
	}
	for _, tc := range cases {
		if got := splitCSV(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("splitCSV(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}
