package loop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
)

// authCheckTimeout bounds one sign-in probe. The measured probes are local and
// fast (`claude auth status`, `pi auth check`); the ceiling only stops a hang.
const authCheckTimeout = 30 * time.Second

// signedOut reports a CLI that proved it is not signed in, in the shape the
// trust-dialog refusal uses: a `loop:` line on stderr and exit 3 (#4).
func signedOut(env *cli.Env, bin, hint string) error {
	fmt.Fprintf(env.Stderr, "loop:signed-out %s: not signed in; run `%s`, then dispatch again\n", bin, hint)
	return &cli.ExitError{Code: cli.ExitStop}
}

// checkSignedIn refuses a dispatch whose CLI is proved signed out, before a
// block is started for the lead to find a sign-in screen on. It refuses only
// on positive evidence measured per CLI, so a probe that fails any other way
// (no binary, a timeout, odd output) never blocks a dispatch it cannot prove
// is signed out:
//
//   - claude: `claude auth status` exits 1 with `"loggedIn": false`.
//   - pi: `pi auth check --model <m> --no-refresh` prints `invalid` or
//     `not_ready` (exit 2 or 1; ready is exit 0).
//   - agy: no OAuth token under ~/.gemini/antigravity-cli/ and `agy usage`
//     answers `Please sign in ...`. The token file is checked first because a
//     signed-in `agy usage` is a several-second quota call; the usage answer
//     confirms, so a moved token path alone never refuses.
func checkSignedIn(ctx context.Context, env *cli.Env, runner sys.Runner, command string) error {
	bin := looppkg.CliOf(command)
	switch bin {
	case "claude":
		res, _ := runner.Run(ctx, sys.Cmd{Name: bin, Args: []string{"auth", "status"}, Timeout: authCheckTimeout})
		if res.ExitCode == 0 {
			return nil
		}
		if strings.Contains(res.Stdout+res.Stderr, `"loggedIn": false`) {
			return signedOut(env, bin, "claude auth login")
		}
	case "pi":
		model := looppkg.ModelOf(command)
		if model == "default" {
			return nil
		}
		res, _ := runner.Run(ctx, sys.Cmd{Name: bin, Args: []string{"auth", "check", "--model", model, "--no-refresh"}, Timeout: authCheckTimeout})
		if res.ExitCode == 0 {
			return nil
		}
		fields := strings.Fields(res.Stdout + res.Stderr)
		if len(fields) > 0 && (fields[0] == "invalid" || fields[0] == "not_ready") {
			provider, _, _ := strings.Cut(model, "/")
			return signedOut(env, bin, "pi auth login "+provider)
		}
	case "agy":
		home := env.Getenv("HOME")
		if home == "" {
			return nil
		}
		token := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
		if _, err := os.Stat(token); err == nil {
			return nil
		}
		res, _ := runner.Run(ctx, sys.Cmd{Name: bin, Args: []string{"usage"}, Timeout: authCheckTimeout})
		if strings.Contains(res.Stdout+res.Stderr, "Please sign in") {
			return signedOut(env, bin, "agy")
		}
	}
	return nil
}
