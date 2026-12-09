package repo_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
)

// networkCeilings is the default a network command carries and the fixture the
// sync timeout cases start from: one vendored entry to pull, one missing entry
// to clone. A fetch (the branch-return path) shares the pull ceiling.
var networkCeilings = map[string]time.Duration{
	"clone": 10 * time.Minute,
	"pull":  2 * time.Minute,
}

const timeoutCatalog = `
[repo.local]
url = "git@github.com:fixture/local.git"
branch = "main"
gist = "Already here."

[repo.absent]
url = "git@github.com:fixture/absent.git"
branch = "main"
gist = "Never cloned."
`

// timeoutHandler answers the reads `repo sync` makes for the two entries above,
// so the ceilings can be inspected without a network or a real git.
func timeoutHandler(clone sys.Result) func(context.Context, sys.Cmd) (sys.Result, error) {
	return func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch strings.Join(cmd.Args, " ") {
		case "rev-parse --abbrev-ref HEAD":
			return sys.Result{Stdout: "main\n"}, nil
		case "status --porcelain":
			return sys.Result{}, nil
		case "checkout main":
			return sys.Result{}, nil
		case "rev-parse HEAD":
			return sys.Result{Stdout: "1111111\n"}, nil
		case "pull --ff-only":
			return sys.Result{}, nil
		case "rev-list --left-right --count origin/main...HEAD":
			return sys.Result{Stdout: "0\t0\n"}, nil
		}
		if cmd.Args[0] == "clone" {
			return clone, nil
		}
		return sys.Result{}, fmt.Errorf("unexpected git args %v", cmd.Args)
	}
}

// timeoutEnv is a workstation with the catalog above, its one vendored entry,
// and a pinned UTA_NET_TIMEOUT (empty leaves the variable unset).
func timeoutEnv(t *testing.T, fake *sys.FakeRunner, override string) *cli.Env {
	t.Helper()
	env := envFor(fixture(t, timeoutCatalog, "vendor/local"), fake)
	env.EnvVar = func(name string) string {
		if name == sys.NetworkTimeoutEnv {
			return override
		}
		return ""
	}
	return env
}

// timeoutsOf is the ceiling each recorded command carried, keyed by verb.
func timeoutsOf(calls []sys.Cmd) map[string][]time.Duration {
	got := make(map[string][]time.Duration)
	for _, cmd := range calls {
		if len(cmd.Args) == 0 {
			continue
		}
		got[cmd.Args[0]] = append(got[cmd.Args[0]], cmd.Timeout)
	}
	return got
}

func TestSyncNetworkTimeouts(t *testing.T) {
	cases := []struct {
		name     string
		override string
		want     map[string]time.Duration // nil value means "must be unbounded"
	}{
		{name: "defaults bound the network and nothing else", want: networkCeilings},
		{name: "UTA_NET_TIMEOUT overrides both", override: "45s", want: map[string]time.Duration{"clone": 45 * time.Second, "pull": 45 * time.Second}},
		{name: "zero disables them", override: "0", want: map[string]time.Duration{"clone": 0, "pull": 0}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &sys.FakeRunner{Handler: timeoutHandler(sys.Result{})}
			code, _, stderr := runRepoCmd(timeoutEnv(t, fake, tc.override), "sync", "--no-root")
			if code != cli.ExitOK {
				t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitOK, stderr)
			}

			got := timeoutsOf(fake.Calls())
			for verb, want := range tc.want {
				ceilings, ok := got[verb]
				if !ok {
					t.Fatalf("no %s was run: %v", verb, got)
				}
				for _, ceiling := range ceilings {
					if ceiling != want {
						t.Errorf("%s ceiling = %s, want %s", verb, ceiling, want)
					}
				}
			}
			// Local reads are bounded by the disk, and a slow tree is still work in
			// progress; a ceiling there would abort a run git is finishing fine.
			for _, verb := range []string{"rev-parse", "status", "checkout", "rev-list"} {
				for _, ceiling := range got[verb] {
					if ceiling != 0 {
						t.Errorf("%s carried %s, want no ceiling", verb, ceiling)
					}
				}
			}
		})
	}
}

func TestSyncTimeoutOverrideRefused(t *testing.T) {
	fake := &sys.FakeRunner{Handler: timeoutHandler(sys.Result{})}
	code, _, stderr := runRepoCmd(timeoutEnv(t, fake, "2 minutes"), "sync", "--no-root")
	if code != cli.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitUsage, stderr)
	}
	if !strings.Contains(stderr, `UTA_NET_TIMEOUT: "2 minutes" is not a duration`) {
		t.Fatalf("stderr = %q, want it to name the offending value", stderr)
	}
	if calls := fake.Calls(); len(calls) != 0 {
		t.Fatalf("ran %d git commands with an unreadable ceiling", len(calls))
	}
}

func TestSyncTimedOutPull(t *testing.T) {
	handler := timeoutHandler(sys.Result{})
	fake := &sys.FakeRunner{Handler: func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Args[0] == "pull" {
			return sys.Result{ExitCode: -1, TimedOut: true}, nil
		}
		return handler(ctx, cmd)
	}}

	code, stdout, stderr := runRepoCmd(timeoutEnv(t, fake, ""), "sync", "--no-root", "local")
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitFail, stderr)
	}
	checkRows(t, stdout, []syncLine{{"local", "main", "failed: pull: timed out"}})

	// The retry exists for a dropped connection. Retrying a hang would spend the
	// ceiling twice on the same stalled socket.
	pulls := 0
	for _, cmd := range fake.Calls() {
		if cmd.Args[0] == "pull" {
			pulls++
		}
	}
	if pulls != 1 {
		t.Fatalf("pull ran %d times after a timeout, want 1", pulls)
	}
}

func TestSyncTimedOutCloneClearsWreckage(t *testing.T) {
	var target string
	handler := timeoutHandler(sys.Result{})
	fake := &sys.FakeRunner{Handler: func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Args[0] == "clone" {
			// A killed clone leaves a directory holding .git, which the next run
			// would read as a vendored entry.
			target = cmd.Args[len(cmd.Args)-1]
			if err := os.MkdirAll(filepath.Join(target, ".git"), 0o755); err != nil {
				t.Fatalf("create partial clone: %v", err)
			}
			return sys.Result{ExitCode: -1, TimedOut: true}, nil
		}
		return handler(ctx, cmd)
	}}

	code, stdout, stderr := runRepoCmd(timeoutEnv(t, fake, ""), "sync", "--no-root", "absent")
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitFail, stderr)
	}
	checkRows(t, stdout, []syncLine{{"absent", "main", "failed: clone: timed out (partial clone removed)"}})
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("partial clone survived at %s: %v", target, err)
	}
}

func TestSyncFailedCloneKeepsDirectory(t *testing.T) {
	// Only a timeout is the ceiling's doing. A clone that failed on its own
	// reports git's message and leaves whatever git left.
	handler := timeoutHandler(sys.Result{})
	fake := &sys.FakeRunner{Handler: func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Args[0] == "clone" {
			if err := os.MkdirAll(filepath.Join(cmd.Args[len(cmd.Args)-1], ".git"), 0o755); err != nil {
				t.Fatalf("create clone dir: %v", err)
			}
			return sys.Result{ExitCode: 128, Stderr: "fatal: unable to access"}, nil
		}
		return handler(ctx, cmd)
	}}

	code, stdout, stderr := runRepoCmd(timeoutEnv(t, fake, ""), "sync", "--no-root", "absent")
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitFail, stderr)
	}
	checkRows(t, stdout, []syncLine{{"absent", "main", "failed: clone: fatal: unable to access"}})
}
