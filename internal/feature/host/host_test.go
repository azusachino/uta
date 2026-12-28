package host_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/feature/host"
	"github.com/azusachino/uta/internal/sys"
)

const catalog = `
[host.host-a]
system = "x86_64-linux"
role = "The homelab server."
natives = ["k3s", "podman"]

[host.host-b]
system = "aarch64-darwin"
role = "An Apple Silicon Mac mini."

[repo.probe]
url = "git@github.com:azusachino/probe.git"
`

func newRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "platform.toml"), []byte(catalog), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// run executes one host invocation and returns the exit code and both streams.
func run(t *testing.T, root, hostname string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	env := &cli.Env{
		Stdout:   &out,
		Stderr:   &errOut,
		RootDir:  root,
		Runner:   &sys.FakeRunner{},
		Hostname: func() (string, error) { return hostname, nil },
	}
	cmd := host.Command(env)
	cmd.SetArgs(args)
	code := cli.ExitOK
	if err := cmd.Execute(); err != nil {
		// The app prints the error to stderr and maps the code; here the test is
		// the app, so it does both.
		fmt.Fprintf(&errOut, "uta: %v\n", err)
		var ee *cli.ExitError
		if errors.As(err, &ee) {
			code = ee.Code
		} else {
			code = cli.ExitFail
		}
	}
	return code, out.String(), errOut.String()
}

func TestHostNamesTheMachine(t *testing.T) {
	root := newRoot(t)
	code, stdout, stderr := run(t, root, "host-a")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	for _, want := range []string{"host: host-a", "machine: host-a", "system: x86_64-linux", "role: The homelab server.", "natives: k3s, podman"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected %q in:\n%s", want, stdout)
		}
	}
	if stderr != "" {
		t.Fatalf("a catalogued host must not warn, got stderr=%q", stderr)
	}
}

func TestHostMatchesTheShortNameWhenTheHostnameCarriesADomain(t *testing.T) {
	root := newRoot(t)
	code, stdout, stderr := run(t, root, "host-a.tailnet.ts.net")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	for _, want := range []string{"host: host-a.tailnet.ts.net", "machine: host-a", "system: x86_64-linux"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected %q in:\n%s", want, stdout)
		}
	}
	if stderr != "" {
		t.Fatalf("a catalogued host must not warn, got stderr=%q", stderr)
	}
}

func TestHostSaysWhenTheMachineIsUnknown(t *testing.T) {
	root := newRoot(t)
	code, stdout, stderr := run(t, root, "some-new-box")
	if code != cli.ExitOK {
		t.Fatalf("an unknown machine still answers the question, code=%d", code)
	}
	if !strings.Contains(stdout, "machine: unknown") {
		t.Fatalf("expected machine: unknown in:\n%s", stdout)
	}
	if !strings.Contains(stderr, "host:unknown-machine:") {
		t.Fatalf("expected host:unknown-machine on stderr, got %q", stderr)
	}
}

func TestHostUnknownDottedNameStillWarns(t *testing.T) {
	root := newRoot(t)
	code, stdout, stderr := run(t, root, "some-new-box.tailnet.ts.net")
	if code != cli.ExitOK {
		t.Fatalf("an unknown machine still answers the question, code=%d", code)
	}
	if !strings.Contains(stdout, "machine: unknown") {
		t.Fatalf("expected machine: unknown in:\n%s", stdout)
	}
	if !strings.Contains(stderr, "host:unknown-machine:") {
		t.Fatalf("expected host:unknown-machine on stderr, got %q", stderr)
	}
}

func TestHostJSON(t *testing.T) {
	root := newRoot(t)
	code, stdout, _ := run(t, root, "host-a", "--json")
	if code != cli.ExitOK {
		t.Fatalf("code=%d", code)
	}
	for _, want := range []string{`"host":"host-a"`, `"machine":"host-a"`, `"known":true`, `"system":"x86_64-linux"`} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected %s in %s", want, stdout)
		}
	}
}

func TestHostIs(t *testing.T) {
	root := newRoot(t)

	t.Run("0 when this machine is the named one", func(t *testing.T) {
		code, stdout, stderr := run(t, root, "host-a", "is", "host-a")
		if code != cli.ExitOK || stderr != "" || !strings.Contains(stdout, "this machine is host-a") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("1 when the step belongs on another machine", func(t *testing.T) {
		code, _, stderr := run(t, root, "host-a", "is", "host-b")
		if code != cli.ExitFail || !strings.Contains(stderr, "host:not-this-host:") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if !strings.Contains(stderr, "this machine is host-a, not host-b") {
			t.Fatalf("the refusal must name both machines, got %q", stderr)
		}
	})

	t.Run("2 when the name is not in the catalog", func(t *testing.T) {
		code, _, stderr := run(t, root, "host-a", "is", "host-imaginary")
		if code != cli.ExitUsage || !strings.Contains(stderr, "host:unknown-machine:") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("0 when the hostname carries a domain and the short name is the machine", func(t *testing.T) {
		code, stdout, stderr := run(t, root, "host-a.tailnet.ts.net", "is", "host-a")
		if code != cli.ExitOK || stderr != "" || !strings.Contains(stdout, "this machine is host-a") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}
