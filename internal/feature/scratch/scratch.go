// Package scratch implements `uta scratch`: the age-based sweeper for the
// workstation's .tmp/ scratch area, which moves idle entries to the OS Trash.
package scratch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

// secondsPerDay is the idle window's unit: --days counts whole or fractional days.
const secondsPerDay = 86400.0

// defaultDays is the idle limit — the same one a task tracker uses to abandon
// a task.
const defaultDays = "7"

// Command builds `uta scratch`.
func Command(env *cli.Env) *cobra.Command {
	days := defaultDays
	dryRun := false
	cmd := &cobra.Command{
		Use:   "scratch",
		Short: "Move .tmp/ entries nobody has touched for a while to the OS Trash",
		Long: `Move scratch under .tmp/ that nobody has touched for a while to the OS Trash.

Scratch lives in .tmp/<task>/ and is disposable. An entry is idle when neither it
nor anything inside it changed for --days days (default 7, the same idle limit
a task tracker uses to abandon a task). Only idle entries move, so a folder an
agent is still writing to stays, whoever started it. Nothing inside is run;
--dry-run lists what it would move and moves nothing.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			window, ok := jsNumber(days)
			if !ok {
				fmt.Fprintf(env.Stderr, "invalid --days value: %s\n", days)
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			root, err := scratchDir(env)
			if err != nil {
				return err
			}
			sweep := &sweeper{
				env:  env,
				ctx:  c.Context(),
				root: root,
				days: window,
				now:  float64(env.Clock().UnixNano()) / 1e9,
			}
			return sweep.run(dryRun)
		},
	}
	cmd.Flags().StringVar(&days, "days", defaultDays, "idle days before an entry moves to the Trash")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "list what would move without moving anything")
	return cmd
}

// sweeper moves one scratch root's idle entries to the Trash.
type sweeper struct {
	env  *cli.Env
	ctx  context.Context
	root string
	days float64
	now  float64
}

// run moves every idle entry and reports each one, then the empty case.
// A failed move is reported and makes the command fail, without stopping the rest.
func (s *sweeper) run(dryRun bool) error {
	candidates, err := idleEntries(s.root, s.days, s.now)
	if err != nil {
		fmt.Fprintf(s.env.Stderr, "%v\n", err)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	failed := 0
	for _, path := range candidates {
		name := filepath.Base(path)
		if dryRun {
			fmt.Fprintf(s.env.Stdout, "would move .tmp/%s\n", name)
			continue
		}
		if err := moveToTrash(s.env, s.ctx, path); err != nil {
			fmt.Fprintf(s.env.Stderr, "%v\n", err)
			failed++
			continue
		}
		fmt.Fprintf(s.env.Stdout, "moved .tmp/%s to Trash\n", name)
	}
	if len(candidates) == 0 {
		fmt.Fprintf(s.env.Stdout, "nothing in .tmp/ has been idle for %s days\n", formatDays(s.days))
	}
	if failed > 0 {
		return &cli.ExitError{Code: cli.ExitFail}
	}
	return nil
}

// scratchDir resolves the scratch area to sweep: the workstation's .tmp/ when
// one is in scope, so the answer does not depend on which checkout the command
// runs in. Outside a workstation the enclosing git checkout's .tmp/ is used, and
// failing that the working directory's.
func scratchDir(env *cli.Env) (string, error) {
	if env.RootDir != "" {
		root, err := env.Root()
		if err != nil {
			return "", err
		}
		return filepath.Join(root, ".tmp"), nil
	}
	if explicit := env.Getenv("UTA_ROOT"); explicit != "" {
		root, err := workstation.ValidateRoot(explicit)
		if err != nil {
			return "", &cli.ExitError{Code: cli.ExitUsage, Err: err}
		}
		return filepath.Join(root, ".tmp"), nil
	}
	if root, err := workstation.FindRoot(); err == nil {
		return filepath.Join(root, ".tmp"), nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	if top := gitTopLevel(env, cwd); top != "" {
		return filepath.Join(top, ".tmp"), nil
	}
	return filepath.Join(cwd, ".tmp"), nil
}

// gitTopLevel is the enclosing checkout's root, or "" when this is not one.
func gitTopLevel(env *cli.Env, dir string) string {
	res, err := env.Runner.Run(context.Background(), sys.Cmd{
		Name: "git",
		Args: []string{"rev-parse", "--show-toplevel"},
		Dir:  dir,
	})
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

// idleEntries lists the entries of root that have been idle for days, judged
// against now. A missing root has nothing to sweep; a root that is not a
// directory is an error, not an empty sweep.
func idleEntries(root string, days, now float64) ([]string, error) {
	info, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("scratch root is not a directory: %s", root)
	}

	cutoff := now - days*secondsPerDay
	names, err := entryNames(root)
	if err != nil {
		return nil, err
	}
	idle := make([]string, 0, len(names))
	for _, name := range names {
		full := filepath.Join(root, name)
		entry, err := os.Lstat(full)
		if err != nil {
			return nil, err
		}
		// A symlink is left alone: what it points at is not this entry's to expire.
		if entry.Mode()&os.ModeSymlink != 0 {
			continue
		}
		newest, err := newestChange(full)
		if err != nil {
			return nil, err
		}
		if newest < cutoff {
			idle = append(idle, full)
		}
	}
	return idle, nil
}

// newestChange is the latest mtime of path or anything below it, never
// following a link: scratch is idle only when nothing inside it moved either.
func newestChange(path string) (float64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	newest := mtimeSeconds(info)
	if !info.IsDir() {
		return newest, nil
	}
	stack := []string{path}
	for len(stack) > 0 {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, err := os.ReadDir(dir)
		if err != nil {
			return 0, err
		}
		for _, entry := range entries {
			full := filepath.Join(dir, entry.Name())
			info, err := os.Lstat(full)
			if err != nil {
				return 0, err
			}
			if stamp := mtimeSeconds(info); stamp > newest {
				newest = stamp
			}
			if info.IsDir() {
				stack = append(stack, full)
			}
		}
	}
	return newest, nil
}

func mtimeSeconds(info os.FileInfo) float64 {
	return float64(info.ModTime().UnixNano()) / 1e9
}

func entryNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names, nil
}

// moveToTrash is the OS Trash call, replaced by tests so no case moves real files.
var moveToTrash = trashViaOS

// lookTrash finds the platform's Trash command; a var so a test can pin the
// Linux path without depending on what the machine running the suite has.
var lookTrash = exec.LookPath

// trashViaOS moves path to the OS Trash: /usr/bin/trash on macOS, gio elsewhere.
// It checks that the path is gone afterwards, so a command that reported success
// without moving anything is still a failure.
func trashViaOS(env *cli.Env, ctx context.Context, path string) error {
	var command sys.Cmd
	if runtime.GOOS == "darwin" {
		command = sys.Cmd{Name: "/usr/bin/trash", Args: []string{path}}
	} else {
		if _, err := lookTrash("gio"); err != nil {
			return errors.New("no OS Trash command is available")
		}
		command = sys.Cmd{Name: "gio", Args: []string{"trash", path}}
	}

	res, _ := env.Runner.Run(ctx, command)
	if res.ExitCode == 0 {
		if _, statErr := os.Lstat(path); os.IsNotExist(statErr) {
			return nil
		}
	}
	detail := strings.TrimSpace(res.Stderr)
	if detail == "" {
		detail = fmt.Sprintf("exit %d", res.ExitCode)
	}
	return fmt.Errorf("could not move %s to Trash: %s", filepath.Base(path), detail)
}

// jsNumber reads a numeric flag the way JavaScript's Number() does, because the
// reference implementation parses --days with it: an empty value is 0, surrounding
// whitespace is ignored, and a radix prefix such as 0x10 is honoured.
func jsNumber(raw string) (float64, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0, true
	}
	sign := 1.0
	body := text
	if strings.HasPrefix(body, "+") {
		body = body[1:]
	} else if strings.HasPrefix(body, "-") {
		sign = -1
		body = body[1:]
	}
	for _, radix := range []struct {
		prefix string
		base   int
	}{{"0x", 16}, {"0o", 8}, {"0b", 2}} {
		digits := strings.TrimPrefix(strings.TrimPrefix(body, radix.prefix), strings.ToUpper(radix.prefix))
		if len(digits) == len(body) {
			continue
		}
		n, err := strconv.ParseUint(digits, radix.base, 64)
		if err != nil {
			return 0, false
		}
		return sign * float64(n), true
	}
	if strings.ContainsAny(text, " \t\n\r\v\f") {
		return 0, false
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// formatDays prints the idle window the way the reference implementation's
// template literal does: a whole number without a trailing zero.
func formatDays(days float64) string {
	return strconv.FormatFloat(days, 'g', -1, 64)
}
