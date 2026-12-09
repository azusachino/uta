// Package tui holds the rules an interactive uta surface follows.
//
// A terminal is not evidence that a person is watching it: `uta loop bg` runs
// commands in a rex block with a real pty, so a check for a terminal alone would
// strand a picker or a confirmation in a block nobody reads. Interaction is
// therefore opted into with UTA_INTERACTIVE=1 and additionally requires stdout to
// be a terminal. Everything else keeps the plain, scriptable behaviour.
package tui

import (
	"io"
	"os"
	"strings"

	"github.com/azusachino/uta/internal/cli"
)

// InteractiveEnv is the variable that turns interactive surfaces on.
const InteractiveEnv = "UTA_INTERACTIVE"

// NoColorEnv is the conventional variable that turns styling off.
const NoColorEnv = "NO_COLOR"

// IsTerminal reports whether w is a terminal, judged by the character-device bit
// of its file mode. A buffer, a pipe or a regular file is not one.
func IsTerminal(w io.Writer) bool {
	file, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// OptedIn reports whether the operator asked for interactive behaviour.
func OptedIn(env *cli.Env) bool {
	return truthy(env.Getenv(InteractiveEnv))
}

// Interactive reports whether an interactive surface may take over: the operator
// opted in and stdout is a terminal. Both are required, so a redirected run and an
// agent-driven block behave as they always have.
func Interactive(env *cli.Env) bool {
	if env == nil {
		return false
	}
	return OptedIn(env) && IsTerminal(env.Stdout)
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
