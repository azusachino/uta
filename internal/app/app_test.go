package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

func TestRun(t *testing.T) {
	cases := []struct {
		name          string
		args          []string
		wantCode      int
		wantOutSub    string
		wantErrSub    string
		wantErrPrefix string
	}{
		{
			name:       "help lists version and completion",
			args:       []string{"--help"},
			wantCode:   cli.ExitOK,
			wantOutSub: "version",
		},
		{
			name:       "help lists loop",
			args:       []string{"--help"},
			wantCode:   cli.ExitOK,
			wantOutSub: "loop",
		},
		{
			name:       "loop help lists rex verbs",
			args:       []string{"loop", "--help"},
			wantCode:   cli.ExitOK,
			wantOutSub: "dispatch",
		},
		{
			name:       "repo help lists its verbs",
			args:       []string{"repo", "--help"},
			wantCode:   cli.ExitOK,
			wantOutSub: "forall",
		},
		{
			name:       "kb help lists its verbs",
			args:       []string{"kb", "--help"},
			wantCode:   cli.ExitOK,
			wantOutSub: "sync-indexes",
		},
		{
			name:       "skills help prints description",
			args:       []string{"skills", "--help"},
			wantCode:   cli.ExitOK,
			wantOutSub: "skills.resolved.toml",
		},
		{
			name:       "toolchain help lists check",
			args:       []string{"toolchain", "--help"},
			wantCode:   cli.ExitOK,
			wantOutSub: "check",
		},
		{
			name:       "site help lists preview and check",
			args:       []string{"site", "--help"},
			wantCode:   cli.ExitOK,
			wantOutSub: "preview-stop",
		},
		{
			name:       "repo ls outside a workstation exits 2",
			args:       []string{"--root", t.TempDir(), "repo", "ls"},
			wantCode:   cli.ExitUsage,
			wantErrSub: "missing platform.toml",
		},
		{
			name:       "loop check without path exits 2",
			args:       []string{"loop", "check"},
			wantCode:   cli.ExitUsage,
			wantErrSub: "check needs a path",
		},
		{
			name:          "loop check missing flag value emits cli:bad-args and exits 2",
			args:          []string{"loop", "check", "x", "--expect"},
			wantCode:      cli.ExitUsage,
			wantErrPrefix: "cli:bad-args: ",
		},
		{
			name:       "loop packet with invalid root exits 2",
			args:       []string{"--root", t.TempDir(), "loop", "packet"},
			wantCode:   cli.ExitUsage,
			wantErrSub: "missing platform.toml",
		},
		{
			// A local flag named --root would shadow this one, and the directory would
			// be read as an entry name instead of a workstation root.
			name:       "the global --root reaches repo sync",
			args:       []string{"--root", t.TempDir(), "repo", "sync", "--no-root"},
			wantCode:   cli.ExitUsage,
			wantErrSub: "missing platform.toml",
		},
		{
			name:       "version exits 0",
			args:       []string{"version"},
			wantCode:   cli.ExitOK,
			wantOutSub: "uta ",
		},
		{
			name:       "completion zsh exits 0",
			args:       []string{"completion", "zsh"},
			wantCode:   cli.ExitOK,
			wantOutSub: "#compdef uta",
		},
		{
			name:       "unknown command exits 2",
			args:       []string{"nope"},
			wantCode:   cli.ExitUsage,
			wantErrSub: "unknown command",
		},
		{
			name:       "unknown flag exits 2",
			args:       []string{"version", "--nope"},
			wantCode:   cli.ExitUsage,
			wantErrSub: "unknown flag",
		},
		{
			name:       "extra positional arg exits 2",
			args:       []string{"version", "extra"},
			wantCode:   cli.ExitUsage,
			wantErrSub: "unknown command",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), tc.args, strings.NewReader(""), &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantOutSub != "" && !strings.Contains(stdout.String(), tc.wantOutSub) {
				t.Fatalf("stdout = %q, want substring %q", stdout.String(), tc.wantOutSub)
			}
			if tc.wantErrSub != "" && !strings.Contains(stderr.String(), tc.wantErrSub) {
				t.Fatalf("stderr = %q, want substring %q", stderr.String(), tc.wantErrSub)
			}
			if tc.wantErrPrefix != "" && !strings.HasPrefix(stderr.String(), tc.wantErrPrefix) {
				t.Fatalf("stderr = %q, want prefix %q", stderr.String(), tc.wantErrPrefix)
			}
		})
	}

	t.Run("help output includes completion", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"--help"}, strings.NewReader(""), &stdout, &stderr)
		if code != cli.ExitOK {
			t.Fatalf("code = %d, want 0", code)
		}
		if !strings.Contains(stdout.String(), "completion") {
			t.Fatalf("help missing completion command: %s", stdout.String())
		}
	})
}

func TestExitCodeMapping(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode int
	}{
		{name: "nil returns 0", err: nil, wantCode: cli.ExitOK},
		{name: "plain error returns 1", err: errors.New("check failed"), wantCode: cli.ExitFail},
		{name: "ExitError 1 returns 1", err: &cli.ExitError{Code: cli.ExitFail, Err: errors.New("fail")}, wantCode: cli.ExitFail},
		{name: "ExitError 2 returns 2", err: &cli.ExitError{Code: cli.ExitUsage, Err: errors.New("usage")}, wantCode: cli.ExitUsage},
		{name: "ExitError 3 returns 3", err: &cli.ExitError{Code: cli.ExitStop, Err: errors.New("stall")}, wantCode: cli.ExitStop},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := []Feature{
				func(_ *cli.Env) *cobra.Command {
					return &cobra.Command{
						Use: "probe",
						RunE: func(_ *cobra.Command, _ []string) error {
							return tc.err
						},
					}
				},
			}
			var stdout, stderr bytes.Buffer
			env := &cli.Env{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr}
			code := runWithFeatures(context.Background(), []string{"probe"}, env, reg)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d", code, tc.wantCode)
			}
		})
	}
}

func TestNilStdinDefaultsToEmptyReader(t *testing.T) {
	var readBytes []byte
	reg := []Feature{
		func(env *cli.Env) *cobra.Command {
			return &cobra.Command{
				Use: "readstdin",
				RunE: func(_ *cobra.Command, _ []string) error {
					var err error
					readBytes, err = io.ReadAll(env.Stdin)
					return err
				},
			}
		},
	}

	var stdout, stderr bytes.Buffer
	env := &cli.Env{Stdout: &stdout, Stderr: &stderr}
	code := runWithFeatures(context.Background(), []string{"readstdin"}, env, reg)
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	if len(readBytes) != 0 {
		t.Fatalf("read %d bytes from nil Stdin, want 0", len(readBytes))
	}
}

func TestSiteVerbWithRootFlagAndPassthroughFlags(t *testing.T) {
	root := t.TempDir()
	// A site is a [site.*] table in uta.toml now, so the fixture declares the one
	// the run selects by alias and the e2e target it passes through to make.
	settings := `
[site.docs]
label = "Docs"
aliases = ["kb"]
port = 4341
slot = 9441

[site.docs.verbs]
e2e = ["e2e"]
`
	if err := os.WriteFile(filepath.Join(root, "platform.toml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".config", "uta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".config", "uta", "uta.toml"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &sys.FakeRunner{
		Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: 0}, nil
		},
	}
	var stdout, stderr bytes.Buffer
	env := &cli.Env{
		Stdin:   strings.NewReader(""),
		Stdout:  &stdout,
		Stderr:  &stderr,
		Runner:  runner,
		HomeDir: t.TempDir(),
		EnvVar:  func(string) string { return "" },
	}
	code := RunWithEnv(context.Background(), []string{"--root", root, "site", "e2e", "kb", "-n", "--project=chromium"}, env)
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	calls := runner.Calls()
	if len(calls) != 1 || calls[0].Name != "make" {
		t.Fatalf("calls = %+v", calls)
	}
	wantArgs := []string{"-C", root, "e2e", "-n", "--project=chromium"}
	if strings.Join(calls[0].Args, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("args = %v, want %v", calls[0].Args, wantArgs)
	}
}

// runnerBounds is a complete runner.toml apart from the tables a test adds.
const runnerBounds = `
base_image = "example.com/agent-base:1"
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
`

const runnerPlatform = `
[repo.alpha]
url = "git@github.com:azusachino/alpha.git"
branch = "main"
class = "personal"
`

// writeTree writes each root-relative path under root.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
}

// policyCheck runs one `uta policy check` with no --config, so the verb has to
// find runner.toml the way uta finds its own files: the user's
// $XDG_CONFIG_HOME/uta/runner.toml and then the root's .config/uta/runner.toml.
// The user layer carries the bounds and the root layer the repo, so an allow
// means both were read and decoded into one config.
func TestRunnerConfigLayers(t *testing.T) {
	t.Run("the user layer and the root layer are both read", func(t *testing.T) {
		root, home := t.TempDir(), t.TempDir()
		writeTree(t, root, map[string]string{
			"platform.toml":           runnerPlatform,
			".config/uta/runner.toml": "[repos.alpha]\nenabled = true\n",
		})
		writeTree(t, home, map[string]string{".config/uta/runner.toml": runnerBounds})

		var stdout, stderr bytes.Buffer
		env := &cli.Env{
			Stdin:   strings.NewReader(""),
			Stdout:  &stdout,
			Stderr:  &stderr,
			HomeDir: home,
			EnvVar:  func(string) string { return "" },
		}
		code := RunWithEnv(context.Background(), []string{"--root", root,
			"policy", "check", "merge", "--repo", "alpha", "--paths", "src/a.go", "--json"}, env)
		if code != cli.ExitOK {
			t.Fatalf("code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), `"verdict": "allow"`) {
			t.Fatalf("stdout = %q, want an allow verdict", stdout.String())
		}
	})

	t.Run("with neither file the error names both searched paths", func(t *testing.T) {
		root, home := t.TempDir(), t.TempDir()
		writeTree(t, root, map[string]string{"platform.toml": runnerPlatform})

		var stdout, stderr bytes.Buffer
		env := &cli.Env{
			Stdin:   strings.NewReader(""),
			Stdout:  &stdout,
			Stderr:  &stderr,
			HomeDir: home,
			EnvVar:  func(string) string { return "" },
		}
		code := RunWithEnv(context.Background(), []string{"--root", root,
			"policy", "check", "merge", "--repo", "alpha"}, env)
		if code != cli.ExitUsage {
			t.Fatalf("code = %d, want %d (stderr=%q)", code, cli.ExitUsage, stderr.String())
		}
		for _, path := range []string{
			filepath.Join(home, ".config", "uta", "runner.toml"),
			filepath.Join(root, ".config", "uta", "runner.toml"),
		} {
			if !strings.Contains(stderr.String(), path) {
				t.Fatalf("stderr = %q, want it to name %q", stderr.String(), path)
			}
		}
	})
}
