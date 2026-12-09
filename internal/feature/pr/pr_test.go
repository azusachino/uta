package pr

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
)

const platformFixture = `[repo.alpha]
url = "git@github.com:azusachino/alpha.git"
branch = "main"
class = "personal"

[repo.ext]
url = "git@github.com:azusachino/ext.git"
branch = "main"
class = "external"
`

const runnerFixture = `base_image = "example.com/agent-base:1"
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

// fixtures writes runner.toml and platform.toml into a temp dir and returns their paths.
func fixtures(t *testing.T) (config, platform string) {
	t.Helper()
	dir := t.TempDir()
	config = filepath.Join(dir, "runner.toml")
	platform = filepath.Join(dir, "platform.toml")
	if err := os.WriteFile(config, []byte(runnerFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(platform, []byte(platformFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	return config, platform
}

// runWithRoot executes `uta pr` with args against runner and an explicit workstation root.
func runWithRoot(t *testing.T, root string, runner sys.Runner, args ...string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	env := &cli.Env{Stdout: &stdout, Stderr: &stdout, Runner: runner, RootDir: root, HomeDir: t.TempDir()}
	cmd := Command(env)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stdout)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), err
}

// run executes `uta pr` with args against runner and returns stdout and the error.
func run(t *testing.T, runner sys.Runner, args ...string) (string, error) {
	t.Helper()
	return runWithRoot(t, "", runner, args...)
}

// exitCode returns the uta exit code carried by err, or -1 when there is none.
func exitCode(err error) int {
	var exitErr *cli.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}
	return -1
}

func TestOpenReturnsExistingPR(t *testing.T) {
	config, platform := fixtures(t)
	fake := &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		if len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "list" {
			return sys.Result{Stdout: `[{"number":7,"url":"https://github.com/azusachino/alpha/pull/7","state":"OPEN"}]`}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
	out, err := run(t, fake, "open", "--repo", "alpha", "--dir", t.TempDir(), "--head", "feat/x",
		"--base", "main", "--title", "t", "--config", config, "--platform", platform, "--json")
	if err != nil {
		t.Fatalf("open: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"created": false`) || !strings.Contains(out, `"number": 7`) {
		t.Fatalf("output = %s", out)
	}
	for _, c := range fake.Calls() {
		if len(c.Args) > 1 && c.Args[1] == "create" {
			t.Fatal("opened a second PR for a head that already has one")
		}
	}
}

func TestOpenRefusesExternalRepo(t *testing.T) {
	config, platform := fixtures(t)
	fake := &sys.FakeRunner{}
	out, err := run(t, fake, "open", "--repo", "ext", "--dir", t.TempDir(), "--head", "feat/x",
		"--base", "main", "--title", "t", "--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop {
		t.Fatalf("exit = %d, want %d\n%s", exitCode(err), cli.ExitStop, out)
	}
	if n := len(fake.Calls()); n != 0 {
		t.Fatalf("ran %d commands for a refused action", n)
	}
}

func TestMergeRefusesProtectedPath(t *testing.T) {
	config, platform := fixtures(t)
	root := filepath.Dir(platform)
	// The caller's --paths adds to the pull request's own list; a protected path on
	// either side is enough to stop the merge.
	fake := prView(`{"headRefOid":"abc123","state":"OPEN","files":[{"path":"src/app.go"}]}`)
	out, err := runWithRoot(t, root, fake, "merge", "--repo", "alpha", "--pr", "12", "--expect-sha", "abc123",
		"--paths", "Makefile", "--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop {
		t.Fatalf("exit = %d, want %d\n%s", exitCode(err), cli.ExitStop, out)
	}
	if mergedPull(fake) {
		t.Fatal("merged a protected path")
	}
	if !strings.Contains(out, "protected-path") {
		t.Fatalf("output = %s", out)
	}
}

func TestMergeRefusesProtectedPathThatOnlyGitHubNames(t *testing.T) {
	config, platform := fixtures(t)
	root := filepath.Dir(platform)
	// The caller names no --paths at all; the pull request's own file list is the
	// only witness, and it still stops the merge.
	fake := prView(`{"headRefOid":"abc123","state":"OPEN","files":[{"path":"src/app.go"},{"path":".github/workflows/ci.yml"}]}`)
	out, err := runWithRoot(t, root, fake, "merge", "--repo", "alpha", "--pr", "12", "--expect-sha", "abc123",
		"--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop {
		t.Fatalf("exit = %d, want %d\n%s", exitCode(err), cli.ExitStop, out)
	}
	if mergedPull(fake) {
		t.Fatal("merged a workflow file the caller did not name")
	}
	if !strings.Contains(out, "protected-path") {
		t.Fatalf("output = %s", out)
	}
}

func TestMergeNeedsVerdictForIssueLabelGitHubNames(t *testing.T) {
	config, platform := fixtures(t)
	root := filepath.Dir(platform)
	// A gate-only repo, a caller that passes no --labels and no --verdict-file:
	// the issue's own run:review label still forces the verdict check.
	fake := &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		switch {
		case len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "view":
			return sys.Result{Stdout: `{"headRefOid":"abc123","state":"OPEN","files":[{"path":"src/app.go"}]}`}, nil
		case len(c.Args) > 1 && c.Args[0] == "issue" && c.Args[1] == "view":
			return sys.Result{Stdout: `{"state":"OPEN","labels":[{"name":"running"},{"name":"run:review"}]}`}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
	out, err := runWithRoot(t, root, fake, "merge", "--repo", "alpha", "--pr", "12", "--expect-sha", "abc123",
		"--issue", "5", "--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop || !strings.Contains(out, "review-verdict") {
		t.Fatalf("exit=%d out=%s", exitCode(err), out)
	}
	if mergedPull(fake) {
		t.Fatal("merged a cross-review issue without a verdict")
	}
	if !strings.Contains(out, "cross-review needs --verdict-file") {
		t.Fatalf("output = %s", out)
	}
}

// prView is a fake runner that answers `gh pr view` with the given JSON.
func prView(viewJSON string) *sys.FakeRunner {
	return &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		if len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "view" {
			return sys.Result{Stdout: viewJSON}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
}

// mergedPull reports whether the fake runner was asked to `gh pr merge`.
func mergedPull(fake *sys.FakeRunner) bool {
	for _, c := range fake.Calls() {
		if len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "merge" {
			return true
		}
	}
	return false
}

func TestMergeRefusesSHAMismatch(t *testing.T) {
	config, platform := fixtures(t)
	root := filepath.Dir(platform)
	fake := &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		if len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "view" {
			return sys.Result{Stdout: `{"headRefOid":"different999","state":"OPEN"}`}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
	out, err := runWithRoot(t, root, fake, "merge", "--repo", "alpha", "--pr", "12", "--expect-sha", "abc123",
		"--paths", "src/app.go", "--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop || !strings.Contains(out, "head-sha-mismatch") {
		t.Fatalf("exit=%d out=%s", exitCode(err), out)
	}
}

func TestMergeRefusesCrossReviewSameFamily(t *testing.T) {
	config, platform := fixtures(t)
	root := filepath.Dir(platform)
	verdictPath := filepath.Join(root, "verdict.json")
	if err := os.WriteFile(verdictPath, []byte(`{"verdict":"APPROVE","head_sha":"abc123","reviewer_family":"deepseek","families_used":["deepseek"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		if len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "view" {
			return sys.Result{Stdout: `{"headRefOid":"abc123","state":"OPEN"}`}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
	out, err := runWithRoot(t, root, fake, "merge", "--repo", "alpha", "--pr", "12", "--expect-sha", "abc123",
		"--paths", "src/app.go", "--labels", "run:review", "--verdict-file", verdictPath,
		"--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop || !strings.Contains(out, "review-verdict") {
		t.Fatalf("exit=%d out=%s", exitCode(err), out)
	}
}

func TestMergeRefusesClosedIssue(t *testing.T) {
	config, platform := fixtures(t)
	root := filepath.Dir(platform)
	fake := &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		if len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "view" {
			return sys.Result{Stdout: `{"headRefOid":"abc123","state":"OPEN"}`}, nil
		}
		if len(c.Args) > 1 && c.Args[0] == "issue" && c.Args[1] == "view" {
			return sys.Result{Stdout: `{"state":"CLOSED","labels":[{"name":"running"}]}`}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
	out, err := runWithRoot(t, root, fake, "merge", "--repo", "alpha", "--pr", "12", "--expect-sha", "abc123",
		"--paths", "src/app.go", "--issue", "5", "--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop || !strings.Contains(out, "issue-not-running") {
		t.Fatalf("exit=%d out=%s", exitCode(err), out)
	}
}

func TestMergeHappyPathGateOnly(t *testing.T) {
	config, platform := fixtures(t)
	root := filepath.Dir(platform)
	var merged bool
	fake := &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		if len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "view" {
			return sys.Result{Stdout: `{"headRefOid":"abc123","state":"OPEN"}`}, nil
		}
		if len(c.Args) > 1 && c.Args[0] == "issue" && c.Args[1] == "view" {
			return sys.Result{Stdout: `{"state":"OPEN","labels":[{"name":"running"}]}`}, nil
		}
		if len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "merge" {
			merged = true
			return sys.Result{Stdout: "merged"}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
	out, err := runWithRoot(t, root, fake, "merge", "--repo", "alpha", "--pr", "12", "--expect-sha", "abc123",
		"--paths", "src/app.go", "--issue", "5", "--config", config, "--platform", platform, "--json")
	if err != nil {
		t.Fatalf("merge failed: %v\n%s", err, out)
	}
	if !merged || !strings.Contains(out, `"merged": true`) {
		t.Fatalf("expected merge; merged=%v out=%s", merged, out)
	}
}
