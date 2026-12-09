// Package tui holds the rules an interactive uta surface follows.
//
// A terminal is not evidence that a person is watching it: `uta loop bg` runs
// commands in a rex block with a real pty, so a check for a terminal alone would
// strand a picker or a confirmation in a block nobody reads. Interaction is
// therefore opted into with UTA_INTERACTIVE=1 and additionally requires stdout to
// be a terminal. Everything else keeps the plain, scriptable behaviour.
package tui

import (
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/azusachino/uta/internal/cli"
)

// InteractiveEnv is the variable that turns interactive surfaces on.
const InteractiveEnv = "UTA_INTERACTIVE"

// NoColorEnv is the conventional variable that turns styling off.
const NoColorEnv = "NO_COLOR"

// IsTerminal reports whether stream is a terminal, judged by a terminal-capability
// probe on its file descriptor. A character device is not enough: /dev/null is
// one, and drawing a prompt there waits for input nobody can send. It accepts an
// io.Reader or an io.Writer so stdin and stdout go through one check.
func IsTerminal(stream any) bool {
	file, ok := stream.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(file.Fd()))
}

// OptedIn reports whether the operator asked for interactive behaviour.
func OptedIn(env *cli.Env) bool {
	return truthy(env.Getenv(InteractiveEnv))
}

// Interactive reports whether an interactive surface may take over: the operator
// opted in and both ends are terminals. stdout decides where a prompt is drawn,
// stdin decides whether anyone can answer it, so a redirected either way falls
// back to the plain behaviour.
func Interactive(env *cli.Env) bool {
	if env == nil {
		return false
	}
	terminal := IsTerminal
	if env.TerminalFn != nil {
		terminal = env.TerminalFn
	}
	return OptedIn(env) && terminal(env.Stdin) && terminal(env.Stdout)
}

// NoColor reports whether styling must be skipped.
func NoColor(env *cli.Env) bool {
	return env.Getenv(NoColorEnv) != ""
}

func truthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
