package git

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

// gatewayKey is the value the push scan knows from UTA_GATEWAY_KEY.
const gatewayKey = "gw-test-secret-value"

// configuredGatewayKey is the value the push scan knows when runner.toml names
// another variable in [gateway] key_env.
const configuredGatewayKey = "configured-test-secret-value"

// fixtures writes runner.toml and platform.toml into a temp dir and returns their paths.
func fixtures(t *testing.T) (config, platform string) {
	return fixturesWith(t, runnerFixture)
}

// fixturesWith writes runner.toml from text, so a test can add a table to it.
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

// checkout returns a directory named name, as vendor/<name> is named.
func checkout(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// fakeGit answers the git commands that push runs: the changed paths, the commit
// range's patch (logText), and a successful push.
func fakeGit(logText string) *sys.FakeRunner {
	return &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		switch c.Args[0] {
		case "diff":
			return sys.Result{Stdout: "src/a.go\x00"}, nil
		case "log":
			return sys.Result{Stdout: logText}, nil
		case "push":
			return sys.Result{}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
}

// run executes `uta git` with args against runner and returns stdout and the error.
func run(t *testing.T, runner sys.Runner, args ...string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	env := &cli.Env{
		Stdout:  &stdout,
		Stderr:  &stdout,
		Runner:  runner,
		HomeDir: t.TempDir(),
		EnvVar: func(key string) string {
			switch key {
			case secretEnv:
				return gatewayKey
			case "EXAMPLE_GATEWAY_KEY":
				return configuredGatewayKey
			}
			return ""
		},
	}
	cmd := Command(env)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stdout)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), err
}

// pushed reports whether the fake runner was asked to git push.
func pushed(fake *sys.FakeRunner) bool {
	for _, c := range fake.Calls() {
		if len(c.Args) > 0 && c.Args[0] == "push" {
			return true
		}
	}
	return false
}

// exitCode returns the uta exit code carried by err, or -1 when there is none.
func exitCode(err error) int {
	var exitErr *cli.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}
	return -1
}

func TestPushAllowedCleanBranch(t *testing.T) {
	config, platform := fixtures(t)
	fake := fakeGit("commit abc\n+hello\n")
	out, err := run(t, fake, "push", "--repo", checkout(t, "alpha"), "--branch", "feat/x",
		"--config", config, "--platform", platform, "--json")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if !pushed(fake) {
		t.Fatal("no git push call")
	}
	if !strings.Contains(out, `"pushed": true`) {
		t.Fatalf("output = %s", out)
	}
}

func TestPushRefusesSecretInRange(t *testing.T) {
	config, platform := fixtures(t)
	fake := fakeGit("+++ b/src/main.go\n@@ -0,0 +1 @@\n+key = " + gatewayKey + "\n")
	out, err := run(t, fake, "push", "--repo", checkout(t, "alpha"), "--branch", "feat/x",
		"--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop {
		t.Fatalf("exit = %d, want %d\n%s", exitCode(err), cli.ExitStop, out)
	}
	if pushed(fake) {
		t.Fatal("pushed a range that holds a secret")
	}
	if !strings.Contains(out, "known-secret-literal") {
		t.Fatalf("finding not reported: %s", out)
	}
	if strings.Contains(out, gatewayKey) {
		t.Fatalf("report leaks the secret value: %s", out)
	}
}

// runner.toml's [gateway] key_env names the variable the push scan reads, so a
// setup whose key lives under another name still catches it in a diff.
func TestPushScansTheConfiguredKeyEnv(t *testing.T) {
	config, platform := fixturesWith(t, runnerFixture+"\n[gateway]\nkey_env = \"EXAMPLE_GATEWAY_KEY\"\n")
	fake := fakeGit("+++ b/src/main.go\n@@ -0,0 +1 @@\n+key = " + configuredGatewayKey + "\n")
	out, err := run(t, fake, "push", "--repo", checkout(t, "alpha"), "--branch", "feat/x",
		"--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop {
		t.Fatalf("exit = %d, want %d\n%s", exitCode(err), cli.ExitStop, out)
	}
	if pushed(fake) {
		t.Fatal("pushed a range that holds the configured gateway key")
	}
	if !strings.Contains(out, "known-secret-literal") {
		t.Fatalf("finding not reported: %s", out)
	}
	if strings.Contains(out, configuredGatewayKey) {
		t.Fatalf("report leaks the secret value: %s", out)
	}
}

// Without a [gateway] table the scan reads the neutral default variable.
func TestPushScansTheDefaultKeyEnv(t *testing.T) {
	if secretEnv != "UTA_GATEWAY_KEY" {
		t.Fatalf("secretEnv = %q, want the neutral default", secretEnv)
	}
}

func TestPushRefusesWorkflowFile(t *testing.T) {
	config, platform := fixtures(t)
	fake := &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		switch c.Args[0] {
		case "diff":
			return sys.Result{Stdout: "src/a.go\x00.github/workflows/ci.yml\x00"}, nil
		case "log":
			return sys.Result{Stdout: "commit abc\n+hello\n"}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
	out, err := run(t, fake, "push", "--repo", checkout(t, "alpha"), "--branch", "feat/x",
		"--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop {
		t.Fatalf("exit = %d, want %d\n%s", exitCode(err), cli.ExitStop, out)
	}
	if pushed(fake) {
		t.Fatal("pushed a range that touches a workflow file")
	}
	if !strings.Contains(out, `"rule": "protected-workflow-push"`) {
		t.Fatalf("output = %s", out)
	}
}

func TestPushRefusesExternalRepo(t *testing.T) {
	config, platform := fixtures(t)
	fake := fakeGit("")
	out, err := run(t, fake, "push", "--repo", checkout(t, "ext"), "--branch", "feat/x",
		"--config", config, "--platform", platform, "--json")
	if exitCode(err) != cli.ExitStop {
		t.Fatalf("exit = %d, want %d\n%s", exitCode(err), cli.ExitStop, out)
	}
	if pushed(fake) {
		t.Fatal("pushed an external repo")
	}
	if !strings.Contains(out, `"rule": "external-deny"`) {
		t.Fatalf("output = %s", out)
	}
}

func TestStatusCountsChanges(t *testing.T) {
	fake := &sys.FakeRunner{Handler: func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		switch c.Args[0] {
		case "rev-parse":
			return sys.Result{Stdout: "feat/x\n"}, nil
		case "status":
			return sys.Result{Stdout: " M a.go\n?? b.go\n"}, nil
		}
		return sys.Result{ExitCode: -1}, errors.New("unexpected: " + strings.Join(c.Args, " "))
	}}
	out, err := run(t, fake, "status", "--repo", "/x", "--json")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	for _, want := range []string{`"branch": "feat/x"`, `"clean": false`, `"changed": 1`, `"untracked": 1`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %s: %s", want, out)
		}
	}
}
