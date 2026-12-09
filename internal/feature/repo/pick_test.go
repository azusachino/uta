package repo_test

import (
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

// --pick is reached by its own flag, and that flag must refuse rather than block
// when nobody is there to answer: an agent's block has streams, so the gate has to
// say no before a prompt would.
func TestPickRefusesWithoutTheOptIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"context", []string{"context", "--pick"}},
		{"forall", []string{"forall", "--pick", "--", "true"}},
		{"sync", []string{"sync", "--pick"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, catalog, "vendor/alpha")
			code, stdout, stderr := runRepoCmd(envFor(root, nil), tc.args...)

			if code != cli.ExitUsage {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, cli.ExitUsage, stdout, stderr)
			}
			if !strings.Contains(stderr, "UTA_INTERACTIVE=1") {
				t.Fatalf("stderr = %q, want the flag's requirement", stderr)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want nothing written before a choice", stdout)
			}
		})
	}
}

// The picker is the whole selection: a name or -g beside it would be dropped
// silently, so it is a usage error instead.
func TestPickRefusesASecondSelection(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"name", []string{"context", "alpha", "--pick"}},
		{"group", []string{"sync", "-g", "delta", "--pick"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, catalog, "vendor/alpha")
			env := envFor(root, nil)
			env.EnvVar = func(key string) string {
				if key == "UTA_INTERACTIVE" {
					return "1"
				}
				return ""
			}
			code, stdout, stderr := runRepoCmd(env, tc.args...)
			if code != cli.ExitUsage {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, cli.ExitUsage, stdout, stderr)
			}
			if !strings.Contains(stderr, "cannot be combined") {
				t.Fatalf("stderr = %q, want the conflict named", stderr)
			}
		})
	}
}

// The plain path must not change: no --pick, no picker, no extra output.
func TestPickIsNotImplicit(t *testing.T) {
	root := fixture(t, catalog, "vendor/alpha")
	env := envFor(root, nil)
	env.EnvVar = func(key string) string {
		if key == "UTA_INTERACTIVE" {
			return "1"
		}
		return ""
	}

	code, stdout, stderr := runRepoCmd(env, "forall", "alpha", "--", "true")
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
	}
	// A picker would have taken the screen; the plain run names each entry.
	if !strings.Contains(stdout, "==> alpha: true") {
		t.Fatalf("stdout = %q, want the plain per-entry line", stdout)
	}
}
