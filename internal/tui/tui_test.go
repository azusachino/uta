package tui

import (
	"bytes"
	"io"
	"os"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

func TestIsTerminalRejectsBuffersFilesAndDevNull(t *testing.T) {
	if IsTerminal(&bytes.Buffer{}) {
		t.Fatal("a buffer is not a terminal")
	}
	file, err := os.CreateTemp(t.TempDir(), "not-a-tty")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	defer file.Close()
	if IsTerminal(file) {
		t.Fatal("a regular file is not a terminal")
	}
	// /dev/null is a character device, which a mode-bit check accepts. Drawing a
	// prompt there waits for input nobody can send.
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer devNull.Close()
	if IsTerminal(devNull) {
		t.Fatalf("%s must not count as a terminal", os.DevNull)
	}
}

// fakeTTY is a stream the injected probe calls a terminal; a buffer is not one.
type fakeTTY struct{}

func (fakeTTY) Read([]byte) (int, error)    { return 0, io.EOF }
func (fakeTTY) Write(p []byte) (int, error) { return len(p), nil }

// The opt-in is what separates a person at a prompt from an agent's pty, so each
// half of the gate must be able to fail on its own.
func TestInteractiveNeedsTheOptInAndBothStreams(t *testing.T) {
	newEnv := func(opted string, stdinTTY, stdoutTTY bool) *cli.Env {
		var stdin io.Reader = &bytes.Buffer{}
		if stdinTTY {
			stdin = fakeTTY{}
		}
		var stdout io.Writer = &bytes.Buffer{}
		if stdoutTTY {
			stdout = fakeTTY{}
		}
		return &cli.Env{
			Stdin:  stdin,
			Stdout: stdout,
			EnvVar: func(key string) string {
				if key == InteractiveEnv {
					return opted
				}
				return ""
			},
			TerminalFn: func(stream any) bool {
				_, ok := stream.(fakeTTY)
				return ok
			},
		}
	}

	cases := []struct {
		name      string
		opted     string
		stdinTTY  bool
		stdoutTTY bool
		want      bool
	}{
		{"opted in, both terminals", "1", true, true, true},
		{"terminals, no opt-in", "", true, true, false},
		{"opt-in off value, both terminals", "0", true, true, false},
		{"opted in, stdin redirected", "1", false, true, false},
		{"opted in, stdout redirected", "1", true, false, false},
		{"opted in, neither terminal", "1", false, false, false},
	}
	for _, tc := range cases {
		if got := Interactive(newEnv(tc.opted, tc.stdinTTY, tc.stdoutTTY)); got != tc.want {
			t.Fatalf("%s: Interactive = %v, want %v", tc.name, got, tc.want)
		}
	}
	if Interactive(nil) {
		t.Fatal("a nil Env must not be interactive")
	}
}

func TestOptedInReadsThroughEnv(t *testing.T) {
	for value, want := range map[string]bool{
		"1": true, "true": true, "YES": true, " on ": true,
		"": false, "0": false, "false": false, "2": false,
	} {
		env := &cli.Env{EnvVar: func(string) string { return value }}
		if got := OptedIn(env); got != want {
			t.Fatalf("OptedIn(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestNoColorReadsThroughEnv(t *testing.T) {
	env := &cli.Env{EnvVar: func(string) string { return "1" }}
	if !NoColor(env) {
		t.Fatal("NO_COLOR=1 must disable styling")
	}
	env = &cli.Env{EnvVar: func(string) string { return "" }}
	if NoColor(env) {
		t.Fatal("an unset NO_COLOR must leave styling on")
	}
}
