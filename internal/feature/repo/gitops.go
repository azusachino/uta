package repo

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/table"
)

// remoteProtocols is the transport allowlist every network git command carries,
// so a git URL rewrite cannot select a transport the catalog refused.
const remoteProtocols = "GIT_ALLOW_PROTOCOL=ssh:file"

// progressWidth is the number of cells in the one-line progress bar.
const progressWidth = 24

// gitRunner runs git commands in one checkout through the injected Runner.
//
// A non-zero git exit is a result, not an error: what a failed `pull` means is
// the caller's business, and every caller here classifies it explicitly.
type gitRunner struct {
	ctx   context.Context
	env   *cli.Env
	clone time.Duration // ceiling for a network clone; 0 leaves it unbounded
	fetch time.Duration // ceiling for a network fetch or pull; 0 leaves it unbounded
}

// newGitRunner builds the runner, refusing a malformed UTA_NET_TIMEOUT instead
// of quietly keeping the default: a typo must not read as "timeouts are off".
func newGitRunner(ctx context.Context, env *cli.Env) (gitRunner, error) {
	g := gitRunner{ctx: ctx, env: env}
	clone, err := sys.NetworkCeiling(env.Getenv, sys.NetworkTransfer)
	if err != nil {
		return gitRunner{}, &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	fetch, err := sys.NetworkCeiling(env.Getenv, sys.NetworkRequest)
	if err != nil {
		return gitRunner{}, &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	g.clone, g.fetch = clone, fetch
	return g, nil
}

// run executes git in dir, optionally with the network transport allowlist and
// the network ceiling. Local commands run unbounded: a slow tree is still work
// in progress, and only git on the other end of a socket can wait forever.
func (g gitRunner) run(dir string, remote bool, args ...string) sys.Result {
	cmd := sys.Cmd{Name: "git", Args: args, Dir: dir}
	if remote {
		cmd.Env = []string{remoteProtocols}
		cmd.Timeout = g.ceiling(args)
	}
	res, _ := g.env.Runner.Run(g.ctx, cmd)
	return res
}

// ceiling is the time one network command gets, by the verb the caller passed as
// its first argument.
func (g gitRunner) ceiling(args []string) time.Duration {
	if len(args) > 0 && args[0] == "clone" {
		return g.clone
	}
	return g.fetch
}

// out runs git and returns its trimmed stdout, which is empty when git failed.
// This is the reference implementation's `check: false` read.
func (g gitRunner) out(dir string, args ...string) string {
	return strings.TrimSpace(g.run(dir, false, args...).Stdout)
}

// detail is a failed command's message: its stderr, else its stdout, else its
// exit code. A killed command has none of those, so a timeout says so.
func detail(res sys.Result) string {
	if res.TimedOut {
		return "timed out"
	}
	if out := strings.TrimSpace(res.Stderr); out != "" {
		return out
	}
	if out := strings.TrimSpace(res.Stdout); out != "" {
		return out
	}
	return fmt.Sprintf("%d", res.ExitCode)
}

// failDetail is a failed command's message without the exit-code fallback, as
// the reference implementation reports a failed `pull`.
func failDetail(res sys.Result) string {
	if res.TimedOut {
		return "timed out"
	}
	if out := strings.TrimSpace(res.Stderr); out != "" {
		return out
	}
	return strings.TrimSpace(res.Stdout)
}

// headBranch is the checked-out branch, or "" for a detached HEAD, which
// `rev-parse --abbrev-ref` reports as the name HEAD.
func (g gitRunner) headBranch(dir string) string {
	name := g.out(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if name == "HEAD" {
		return ""
	}
	return name
}

// worktree counts tracked changes and untracked files separately: only the
// former stops a sync from moving a base under someone mid-edit.
func (g gitRunner) worktree(dir string) (changed, untracked int) {
	for _, line := range strings.Split(g.out(dir, "status", "--porcelain"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "??") {
			untracked++
			continue
		}
		changed++
	}
	return changed, untracked
}

// aheadBehind reads the `<behind> <ahead>` counts of one upstream revision
// range against HEAD, trying each candidate range until one reports.
func (g gitRunner) aheadBehind(dir string, ranges ...string) (behind, ahead string, ok bool) {
	for _, revRange := range ranges {
		fields := strings.Fields(g.out(dir, "rev-list", "--left-right", "--count", revRange))
		if len(fields) == 2 {
			return fields[0], fields[1], true
		}
	}
	return "", "", false
}

// progress overwrites a single progress line on stderr, silent unless stderr is
// a terminal: a redirected run must never gain carriage-return noise.
func progress(w io.Writer, done, total int) {
	file, ok := w.(*os.File)
	if !ok || !isTerminal(file) {
		return
	}
	filled := progressWidth * done / total
	bar := strings.Repeat("#", filled) + strings.Repeat("-", progressWidth-filled)
	fmt.Fprintf(file, "\r[%s] %d/%d", bar, done, total)
}

// progressDone ends the progress line, again only on a terminal.
func progressDone(w io.Writer) {
	file, ok := w.(*os.File)
	if !ok || !isTerminal(file) {
		return
	}
	fmt.Fprint(file, "\n")
}

func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// writeTable prints the header, its dash underline and the rows, matching the
// reference implementation's column padding and trailing-space trim.
func writeTable(w io.Writer, headers []string, rows [][]string) {
	fmt.Fprintln(w, table.Format(headers, withSeparator(headers, rows)))
}
