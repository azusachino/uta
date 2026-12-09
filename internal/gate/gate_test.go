package gate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
)

// envFor is a gate environment with a scripted runner and a pinned environment.
func envFor(runner sys.Runner, timeout string) *cli.Env {
	return &cli.Env{
		Runner: runner,
		EnvVar: func(name string) string {
			if name == sys.NetworkTimeoutEnv {
				return timeout
			}
			return ""
		},
	}
}

// single answers every command with one scripted result.
func single(res sys.Result) *sys.FakeRunner {
	return &sys.FakeRunner{Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
		return res, nil
	}}
}

func TestGateCeilings(t *testing.T) {
	cases := []struct {
		name string
		run  func(env *cli.Env) (string, error)
		want time.Duration
	}{
		{
			name: "a request carries the request ceiling",
			run:  func(env *cli.Env) (string, error) { return Request(env, "/r", "gh", "pr", "view", "1") },
			want: sys.NetworkRequestTimeout,
		},
		{
			name: "a transfer carries the transfer ceiling",
			run:  func(env *cli.Env) (string, error) { return Transfer(env, "/r", "git", "push", "origin", "task/x") },
			want: sys.NetworkTransferTimeout,
		},
		{
			name: "a local read stays unbounded",
			run:  func(env *cli.Env) (string, error) { return Output(env, "/r", "git", "log", "-p") },
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := single(sys.Result{Stdout: "ok\n"})
			out, err := tc.run(envFor(fake, ""))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if out != "ok\n" {
				t.Fatalf("stdout = %q, want %q", out, "ok\n")
			}
			calls := fake.Calls()
			if len(calls) != 1 {
				t.Fatalf("calls = %d, want 1", len(calls))
			}
			if calls[0].Timeout != tc.want {
				t.Fatalf("timeout = %s, want %s", calls[0].Timeout, tc.want)
			}
		})
	}
}

func TestGateCeilingOverrideAndRefusal(t *testing.T) {
	t.Run("UTA_NET_TIMEOUT overrides the network ceilings only", func(t *testing.T) {
		fake := single(sys.Result{})
		if _, err := Request(envFor(fake, "45s"), "/r", "gh", "pr", "view", "1"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if _, err := Output(envFor(fake, "45s"), "/r", "git", "log"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		calls := fake.Calls()
		if calls[0].Timeout != 45*time.Second {
			t.Fatalf("request timeout = %s, want 45s", calls[0].Timeout)
		}
		if calls[1].Timeout != 0 {
			t.Fatalf("local timeout = %s, want none", calls[1].Timeout)
		}
	})

	t.Run("a malformed ceiling is a usage error before any command runs", func(t *testing.T) {
		fake := single(sys.Result{})
		_, err := Request(envFor(fake, "2 minutes"), "/r", "gh", "pr", "view", "1")
		var exitErr *cli.ExitError
		if !errors.As(err, &exitErr) || exitErr.Code != cli.ExitUsage {
			t.Fatalf("err = %v, want a usage ExitError", err)
		}
		if calls := fake.Calls(); len(calls) != 0 {
			t.Fatalf("ran %d commands under an unreadable ceiling", len(calls))
		}
	})

	t.Run("a timeout is reported as one", func(t *testing.T) {
		fake := single(sys.Result{ExitCode: -1, TimedOut: true})
		_, err := Request(envFor(fake, ""), "/r", "gh", "pr", "view", "1")
		if err == nil {
			t.Fatal("expected an error for a timed-out request")
		}
		if !strings.Contains(err.Error(), "timed out after "+sys.NetworkRequestTimeout.String()) {
			t.Fatalf("err = %q, want it to name the ceiling", err)
		}
	})

	t.Run("a failed command carries its stderr", func(t *testing.T) {
		fake := &sys.FakeRunner{Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: 1, Stderr: "could not resolve host"}, nil
		}}
		_, err := Request(envFor(fake, ""), "/r", "gh", "pr", "view", "1")
		if err == nil || !strings.Contains(err.Error(), "could not resolve host") {
			t.Fatalf("err = %q, want the command's own message", err)
		}
	})
}
