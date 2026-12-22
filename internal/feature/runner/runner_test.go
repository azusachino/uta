package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	runnercore "github.com/azusachino/uta/internal/runner"
	"github.com/azusachino/uta/internal/sys"
)

const runnerFixture = `base_image = "example.com/agent-base:1"
cache_dir = "/c"
mirror_dir = "/m"
max_concurrent = 2
max_concurrent_per_repo = 1
max_fix_rounds = 2
lane_timeout = "2h"
gate_timeout = "30m"
cooldown = "30m"
daily_run_cap = 20
daily_token_cap = 5000000
start_actor = "example-owner"

[[roles.writer.routes]]
harness = "pi"
model = "gateway/deepseek-v4"
family = "deepseek"
execution = "podman"

[repos.alpha]
enabled = true
gate_cmd = "make check"
`

const platformFixture = `[repo.alpha]
url = "git@github.com:azusachino/alpha.git"
branch = "main"
class = "personal"
`

// fixtures writes runner.toml and platform.toml into a temp dir.
func fixtures(t *testing.T) (config, platform string) {
	return fixturesWith(t, runnerFixture)
}

// fixturesWith writes runner.toml from text, so a test can vary one key.
func fixturesWith(t *testing.T, runnerText string) (config, platform string) {
	t.Helper()
	dir := t.TempDir()
	config = filepath.Join(dir, "runner.toml")
	platform = filepath.Join(dir, "platform.toml")
	if err := os.WriteFile(config, []byte(runnerText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(platform, []byte(platformFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	return config, platform
}

// run executes `uta runner` against runner and returns stdout and the error.
func run(t *testing.T, runner sys.Runner, args ...string) (string, error) {
	t.Helper()
	return runContext(t, context.Background(), runner, args...)
}

// runContext executes `uta runner` under ctx, so a verb that wrongly keeps
// working exits instead of holding the test open.
func runContext(t *testing.T, ctx context.Context, runner sys.Runner, args ...string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	env := &cli.Env{Stdout: &stdout, Stderr: &stdout, Runner: runner, Now: func() time.Time { return testClock }, HomeDir: t.TempDir()}
	cmd := Command(env)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stdout)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(ctx)
	return stdout.String(), err
}

// exitCode is the uta exit code an error carries, or -1.
func exitCode(err error) int {
	var exit *cli.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return -1
}

var testClock = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

// ghRunner answers the poll reads and fails on anything else, so a dry run that
// touched GitHub's write side would fail the test.
func ghRunner(t *testing.T) *sys.FakeRunner {
	t.Helper()
	f := &sys.FakeRunner{}
	f.Handler = func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		key := cmd.Name + " " + strings.Join(cmd.Args, " ")
		switch {
		case strings.HasPrefix(key, "gh issue list --repo azusachino/alpha"):
			return sys.Result{Stdout: issueListJSON(t)}, nil
		case strings.HasPrefix(key, "gh api --paginate repos/azusachino/alpha/issues/42/timeline"):
			return sys.Result{Stdout: timelineJSON(t)}, nil
		default:
			return sys.Result{}, fmt.Errorf("unexpected command: %s", key)
		}
	}
	return f
}

func issueListJSON(t *testing.T) string {
	t.Helper()
	data, err := json.Marshal([]any{map[string]any{
		"number": 42,
		"state":  "OPEN",
		"title":  "Add a counter",
		"body":   "Count to three.",
		"author": map[string]any{"login": "example-owner", "type": "User"},
		"labels": []any{map[string]any{"name": "run"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func timelineJSON(t *testing.T) string {
	t.Helper()
	data, err := json.Marshal([]any{map[string]any{
		"id":     101,
		"event":  "labeled",
		"label":  map[string]any{"name": "run"},
		"actor":  map[string]any{"login": "example-owner", "type": "User"},
		"commit": nil,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestOnceDryRunReportsWithoutWriting(t *testing.T) {
	config, platform := fixtures(t)
	stateDir := filepath.Join(t.TempDir(), "state")

	out, err := run(t, ghRunner(t), "once", "--dry-run", "--json",
		"--config", config, "--platform", platform, "--state-dir", stateDir)
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	var report runnercore.StepReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if !report.DryRun {
		t.Fatal("report must say it was a dry run")
	}
	if len(report.Claims) != 1 || report.Claims[0].Issue != 42 || report.Claims[0].Claimed {
		t.Fatalf("claims = %+v, want one planned claim", report.Claims)
	}
	if report.Claims[0].Tier != "gate-only" || report.Claims[0].EventID != "101" {
		t.Fatalf("claim = %+v, want the resolved tier and event id", report.Claims[0])
	}
	if runs, err := runnercore.ListRuns(stateDir); err != nil || len(runs) != 0 {
		t.Fatalf("runs = %v (err %v), want a dry run to record nothing", runs, err)
	}
}

func TestOnceHumanOutputNamesThePlan(t *testing.T) {
	config, platform := fixtures(t)
	stateDir := filepath.Join(t.TempDir(), "state")

	out, err := run(t, ghRunner(t), "once", "--dry-run",
		"--config", config, "--platform", platform, "--state-dir", stateDir)
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, want := range []string{"dry run", "today: 0 run(s)", "alpha", "#42", "gate-only"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q must mention %q", out, want)
		}
	}
}

func TestOnceRejectsAMissingConfig(t *testing.T) {
	_, platform := fixtures(t)
	_, err := run(t, ghRunner(t), "once", "--config", filepath.Join(t.TempDir(), "absent.toml"),
		"--platform", platform, "--state-dir", t.TempDir())
	if got := exitCode(err); got != cli.ExitUsage {
		t.Fatalf("exit = %d (%v), want %d", got, err, cli.ExitUsage)
	}
}

// Without start_actor no label names the actor allowed to ask for a run, so the
// runner refuses to start one instead of polling for a login it cannot name.
func TestOnceAndStartRequireAStartActor(t *testing.T) {
	text := strings.Replace(runnerFixture, "start_actor = \"example-owner\"\n", "", 1)
	config, platform := fixturesWith(t, text)
	cases := map[string][]string{
		"once":  {"once", "--dry-run"},
		"start": {"start"},
	}
	for verb, args := range cases {
		t.Run(verb, func(t *testing.T) {
			args := append(args, "--config", config, "--platform", platform, "--state-dir", t.TempDir())
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out, err := runContext(t, ctx, ghRunner(t), args...)
			if got := exitCode(err); got != cli.ExitUsage {
				t.Fatalf("exit = %d (%v), want %d\n%s", got, err, cli.ExitUsage, out)
			}
			if !strings.Contains(err.Error(), "start_actor") {
				t.Fatalf("error = %v, want it to name start_actor", err)
			}
		})
	}
}

// status only reads the state directory, so it works without a start_actor.
func TestStatusDoesNotNeedAStartActor(t *testing.T) {
	text := strings.Replace(runnerFixture, "start_actor = \"example-owner\"\n", "", 1)
	config, _ := fixturesWith(t, text)
	out, err := run(t, &sys.FakeRunner{}, "status", "--config", config, "--state-dir", t.TempDir())
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if !strings.Contains(out, "no runs recorded") {
		t.Fatalf("output = %q, want the empty message", out)
	}
}

func TestStatusListsRuns(t *testing.T) {
	stateDir := t.TempDir()
	journal := runnercore.JournalPath(stateDir, "alpha-42-101")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	claimed := runnercore.NewEvent(runnercore.KindClaimed, testClock)
	claimed.RunID, claimed.Repo, claimed.Issue, claimed.EventID = "alpha-42-101", "alpha", 42, "101"
	claimed.Tier, claimed.IssueTitle = "gate-only", "Add a counter"
	if err := runnercore.Append(journal, claimed); err != nil {
		t.Fatal(err)
	}

	out, err := run(t, &sys.FakeRunner{}, "status", "--state-dir", stateDir, "--json")
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	var runs []runnercore.RunHandle
	if err := json.Unmarshal([]byte(out), &runs); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if len(runs) != 1 || runs[0].RunID != "alpha-42-101" || runs[0].State.Step != runnercore.StepRunLane {
		t.Fatalf("runs = %+v, want the claimed run", runs)
	}

	out, err = run(t, &sys.FakeRunner{}, "status", "--state-dir", stateDir)
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, want := range []string{"RUN", "alpha-42-101", "running", "run_lane", "gate-only"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q must mention %q", out, want)
		}
	}
}

func TestStatusWithoutRuns(t *testing.T) {
	out, err := run(t, &sys.FakeRunner{}, "status", "--state-dir", t.TempDir())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "no runs recorded") {
		t.Fatalf("output = %q, want the empty message", out)
	}
}

func TestLoopStepsRunsUntilCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var (
		mu    sync.Mutex
		count int
	)
	err := loopSteps(ctx, time.Millisecond, func(context.Context) bool {
		mu.Lock()
		defer mu.Unlock()
		count++
		if count == 3 {
			cancel()
		}
		return false
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if count != 3 {
		t.Fatalf("steps = %d, want 3", count)
	}
}

func TestLoopStepsDrainsActiveWorkWithoutWaitingInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	count := 0
	start := time.Now()
	err := loopSteps(ctx, time.Hour, func(context.Context) bool {
		count++
		if count < 3 {
			return true
		}
		cancel()
		return false
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if count != 3 {
		t.Fatalf("steps = %d, want 3", count)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("draining 3 active steps took %s, should not sleep the interval", time.Since(start))
	}
}

func TestLoopStepsRejectsANonPositiveInterval(t *testing.T) {
	called := false
	err := loopSteps(context.Background(), 0, func(context.Context) bool { called = true; return false })
	if got := exitCode(err); got != cli.ExitUsage {
		t.Fatalf("exit = %d (%v), want %d", got, err, cli.ExitUsage)
	}
	if called {
		t.Fatal("a bad interval must not step")
	}
}

func TestStateDirDefaultsUnderHome(t *testing.T) {
	home := t.TempDir()
	var stdout bytes.Buffer
	env := &cli.Env{Stdout: &stdout, Stderr: &stdout, Runner: &sys.FakeRunner{}, EnvVar: func(key string) string {
		if key == "HOME" {
			return home
		}
		return ""
	}}
	cmd := statusCommand(env)
	cmd.SetOut(&stdout)
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(stdout.String(), "no runs recorded") {
		t.Fatalf("output = %q", stdout.String())
	}
	// The default directory is resolved without creating anything.
	if _, err := os.Stat(filepath.Join(home, ".local", "state", "uta")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status must not create the state dir: %v", err)
	}
}

// The daemon's own logger drops everything, so the command has to wire it.
func TestDaemonLogsToStderr(t *testing.T) {
	config, platform := fixtures(t)
	var stderr bytes.Buffer
	env := &cli.Env{Stdout: &bytes.Buffer{}, Stderr: &stderr, Runner: ghRunner(t), Now: func() time.Time { return testClock }, HomeDir: t.TempDir()}
	d, err := (&options{configPath: config, platformPath: platform, stateDir: t.TempDir()}).daemon(env)
	if err != nil {
		t.Fatal(err)
	}
	d.Logf("%s: finish issue: %v", "r1", errors.New("offline"))
	if got, want := stderr.String(), "runner: r1: finish issue: offline\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}
