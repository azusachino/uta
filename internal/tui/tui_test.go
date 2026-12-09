package tui

import (
	"bytes"
	"os"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

func TestIsTerminalRejectsBuffersAndAcceptsDevices(t *testing.T) {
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
}

// The opt-in is what separates a person at a prompt from an agent's pty, so a
// terminal alone must never be enough and the variable alone must never be enough.
func TestInteractiveNeedsBothTheOptInAndATerminal(t *testing.T) {
	env := func(vars map[string]string) *cli.Env {
		return &cli.Env{
			Stdout: &bytes.Buffer{},
			EnvVar: func(key string) string { return vars[key] },
		}
	}

	cases := []struct {
		name string
		env  *cli.Env
		want bool
	}{
		{"no opt-in, no terminal", env(nil), false},
		{"opt-in, no terminal", env(map[string]string{InteractiveEnv: "1"}), false},
		{"opt-in off value", env(map[string]string{InteractiveEnv: "0"}), false},
	}
	for _, tc := range cases {
		if got := Interactive(tc.env); got != tc.want {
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
