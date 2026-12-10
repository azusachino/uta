package repo

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/tui"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

// syncHeaders are the columns of `uta repo sync`.
var syncHeaders = []string{"entry", "branch", "result"}

// transientErrors are the network failures worth one retry: a dropped
// connection says nothing about the repository.
var transientErrors = []string{
	"connection reset",
	"connection closed",
	"could not resolve host",
	"remote end hung up unexpectedly",
	"operation timed out",
	"kex_exchange_identification",
}

// divergencePatterns are git's own words for a history that cannot fast-forward.
var divergencePatterns = []string{
	"not possible to fast-forward",
	"diverging branches",
	"divergent branches",
	"reconcile divergent branches",
	"refusing to merge unrelated histories",
}

// syncRow is one line of the sync report.
type syncRow struct {
	entry  string
	branch string
	result string
}

// syncer fast-forwards the workstation root and its catalog entries.
type syncer struct {
	git  gitRunner
	root string
}

func syncCommand(env *cli.Env) *cobra.Command {
	var (
		group      string
		workersRaw string
		rootFlag   bool
		noRootFlag bool
		pick       bool
	)
	cmd := &cobra.Command{
		Use:   "sync [names ...]",
		Short: "Fast-forward the workstation root, clone missing entries, fast-forward existing ones",
		Long: "Fast-forward workstation root, clone missing catalog entries, and fast-forward existing ones.\n\n" +
			"Safe to run while other entries have in-progress work: a dirty worktree, a branch\n" +
			"with unmerged commits and a diverged history are all left alone and reported.\n\n" +
			"Network commands are bounded: a clone gets 10m, a fetch or pull 2m, so one stalled\n" +
			"connection is reported instead of holding the run. UTA_NET_TIMEOUT overrides both\n" +
			"(a Go duration such as 20m; 0 leaves them unbounded).",
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			workers := 4
			if workersRaw != "" {
				n, err := strconv.Atoi(workersRaw)
				if err != nil || n < 1 {
					return &cli.ExitError{
						Code: cli.ExitUsage,
						Err:  fmt.Errorf("argument -j/--workers: invalid positive int value: '%s'", workersRaw),
					}
				}
				workers = n
			}

			cat, root, err := catalog(env)
			if err != nil {
				return err
			}
			if pick {
				// The picker decides the scope, so it also decides whether the
				// workstation root joins the run: picking one entry is a scoped
				// sync, exactly as naming it on the command line would be.
				args, group, err = pickSelection(env, cat, args, group, "sync which entries?")
				if err != nil {
					return err
				}
			}

			git, err := newGitRunner(c.Context(), env)
			if err != nil {
				return err
			}

			// Explicit flags win over the default rule: a full sync also pulls the
			// workstation root, a scoped one leaves it alone.
			shouldSyncRoot := !(len(args) > 0 || group != "")
			if c.Flags().Changed("no-root") && noRootFlag {
				shouldSyncRoot = false
			} else if c.Flags().Changed("with-root") {
				shouldSyncRoot = rootFlag
			}

			s := &syncer{git: git, root: root}
			rows := make([]syncRow, 0, len(args)+1)
			failed := false
			if shouldSyncRoot {
				row := s.workstation()
				rows = append(rows, row)
				if strings.HasPrefix(row.result, "failed:") {
					failed = true
				}
			}

			entries, err := selectEntries(cat, workstation.Selection{Names: args, Group: group})
			if err != nil {
				return err
			}

			entryRows := s.syncEntries(entries, workers)
			for _, row := range entryRows {
				if strings.HasPrefix(row.result, "failed:") {
					failed = true
				}
			}
			rows = append(rows, entryRows...)

			if len(rows) > 0 {
				cells := make([][]string, 0, len(rows))
				for _, row := range rows {
					cells = append(cells, []string{row.entry, row.branch, row.result})
				}
				writeTable(env.Stdout, syncHeaders, cells)
			}
			if failed {
				return &cli.ExitError{Code: cli.ExitFail}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&group, "group", "g", "", "a group from platform.toml")
	cmd.Flags().StringVarP(&workersRaw, "workers", "j", "", "parallel clones/fast-forwards (default: 4)")
	// Spelled --with-root, not --root: a local --root would shadow the global
	// workstation root flag, and `uta --root <dir> repo sync` would then read the
	// directory as an entry name.
	cmd.Flags().BoolVar(&rootFlag, "with-root", false, "pull the workstation root repository (default: true for a full sync)")
	cmd.Flags().BoolVar(&noRootFlag, "no-root", false, "leave the workstation root repository alone")
	cmd.Flags().BoolVar(&pick, "pick", false, "choose the entry or group from a picker (needs UTA_INTERACTIVE=1 and a terminal)")
	return cmd
}

// syncEntries fast-forwards or clones every entry across the worker pool, then
// reports the rows in selection order.
func (s *syncer) syncEntries(entries []workstation.Repo, workers int) []syncRow {
	rows := make([]syncRow, len(entries))
	if len(entries) == 0 {
		return rows
	}
	if workers > len(entries) {
		workers = len(entries)
	}
	bar := tui.NewProgress(s.git.env, s.git.env.Stderr)
	var (
		next      atomic.Int64
		completed atomic.Int64
		wg        sync.WaitGroup
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= len(entries) {
					return
				}
				if entries[i].Vendored(s.root) {
					rows[i] = s.entry(entries[i])
				} else {
					rows[i] = s.clone(entries[i])
				}
				bar.Step(int(completed.Add(1)), len(entries))
			}
		}()
	}
	wg.Wait()
	bar.Done()
	return rows
}

// clone clones one missing entry onto its catalog branch. Only the gitignored
// vendor/<name>/ directory is touched; a full clone, since these are worked in.
func (s *syncer) clone(entry workstation.Repo) syncRow {
	url, err := workstation.CloneURL(entry.URL)
	if err != nil {
		return syncRow{entry.Name, entry.Branch, "failed: " + err.Error()}
	}
	path := entry.Path(s.root)
	res := s.git.run(s.root, true, "clone", "--branch", entry.Branch, url, path)
	if res.ExitCode != 0 {
		return syncRow{entry.Name, entry.Branch, "failed: clone: " + detail(res) + s.clearWreckage(path, res)}
	}
	return syncRow{entry.Name, entry.Branch, "cloned"}
}

// clearWreckage removes a clone the ceiling killed. The kill leaves .git behind,
// which the next run would otherwise read as a vendored entry and report on as if
// it were a real checkout. Only a directory this run half-wrote is touched: the
// clone path is taken only when the entry had no .git of its own, and git refuses
// a non-empty destination.
func (s *syncer) clearWreckage(path string, res sys.Result) string {
	if !res.TimedOut || !hasGit(path) {
		return ""
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Sprintf(" (partial clone left in place: %v)", err)
	}
	return " (partial clone removed)"
}

// entry fast-forwards one checked-out entry, returning it to its catalog branch
// first when it is somewhere safe to leave.
func (s *syncer) entry(entry workstation.Repo) syncRow {
	dir := entry.Path(s.root)
	branch := s.git.headBranch(dir)
	changed, untracked := s.git.worktree(dir)

	// Checked before the branch check, so a dirty repo is left alone even when it
	// sits on its own catalog branch.
	if changed > 0 {
		return syncRow{entry.Name, orDetached(branch), fmt.Sprintf("skipped: %d uncommitted change(s)", changed)}
	}
	note := ""
	switch {
	case branch != "" && branch != entry.Branch:
		merged := s.branchMerged(dir, branch, entry.Branch)
		if !merged {
			if fetch := s.git.run(dir, true, "fetch", "-q", "origin", entry.Branch); fetch.ExitCode == 0 {
				merged = s.branchMerged(dir, branch, entry.Branch)
			}
		}
		if !merged {
			return syncRow{entry.Name, branch, fmt.Sprintf("skipped: on %s, not %s", branch, entry.Branch)}
		}
		note = fmt.Sprintf(" (returned from merged %s)", branch)
	case branch == "":
		refs := s.git.out(dir, "for-each-ref", "--contains", "HEAD", "--format=%(refname)", "refs/heads", "refs/tags")
		if refs == "" {
			return syncRow{entry.Name, "detached", "skipped: detached commit has no containing local branch or tag; create one first"}
		}
		note = " (returned from detached HEAD)"
	}

	if checkout := s.git.run(dir, false, "checkout", entry.Branch); checkout.ExitCode != 0 {
		message := detail(checkout)
		if strings.Contains(strings.ToLower(message), "untracked working tree files would be overwritten") {
			return syncRow{entry.Name, entry.Branch, "skipped: untracked files conflict with branch checkout"}
		}
		return syncRow{entry.Name, entry.Branch, "failed: checkout: " + message}
	}

	before := s.git.out(dir, "rev-parse", "HEAD")
	pull := s.pull(dir, entry.Branch, true)
	after := s.git.out(dir, "rev-parse", "HEAD")

	result := s.outcome(dir, pull, before, after, note, []string{"origin/" + entry.Branch + "...HEAD", "@{u}...HEAD"}, true)
	if untracked > 0 {
		result = fmt.Sprintf("%s, %d untracked", result, untracked)
	}
	return syncRow{entry.Name, entry.Branch, result}
}

// workstation fast-forwards the workstation root repository itself, under the
// same safety rules: skip when dirty, diverged, detached or off main. The row is
// named after the root directory, so a checkout reaches no verdict from a name
// it does not carry.
func (s *syncer) workstation() syncRow {
	name := filepath.Base(s.root)
	if !hasGit(s.root) {
		return syncRow{name, "unknown", "skipped: not a git repository"}
	}

	branch := s.git.headBranch(s.root)
	changed, untracked := s.git.worktree(s.root)
	if changed > 0 {
		return syncRow{name, orDetached(branch), fmt.Sprintf("skipped: %d uncommitted change(s)", changed)}
	}
	if branch == "" {
		return syncRow{name, "detached", "skipped: detached HEAD"}
	}
	if branch != "main" {
		return syncRow{name, branch, fmt.Sprintf("skipped: on %s, not main", branch)}
	}

	if s.git.out(s.root, "rev-parse", "--abbrev-ref", "@{u}") == "" {
		return syncRow{name, branch, "skipped: no upstream configured"}
	}

	before := s.git.out(s.root, "rev-parse", "HEAD")
	pull := s.pull(s.root, "main", false)
	after := s.git.out(s.root, "rev-parse", "HEAD")

	result := s.outcome(s.root, pull, before, after, "", []string{"origin/main...HEAD", "@{u}...HEAD"}, false)
	if untracked > 0 {
		result = fmt.Sprintf("%s, %d untracked", result, untracked)
	}
	return syncRow{name, branch, result}
}

// pull runs `git pull --ff-only`, retrying once on a transient network error and
// setting the upstream when the branch has none. A timeout is not retried: it is
// the ceiling doing its job, and waiting twice as long for the same answer is the
// failure this command was made to escape.
func (s *syncer) pull(dir, branch string, setUpstream bool) sys.Result {
	pull := s.git.run(dir, true, "pull", "--ff-only")
	if pull.ExitCode == 0 || pull.TimedOut {
		return pull
	}
	err := failDetail(pull)
	if containsAny(strings.ToLower(err), transientErrors) {
		time.Sleep(500 * time.Millisecond)
		pull = s.git.run(dir, true, "pull", "--ff-only")
		err = failDetail(pull)
	}
	if setUpstream && pull.ExitCode != 0 && strings.Contains(strings.ToLower(err), "no tracking information") {
		s.git.run(dir, false, "branch", "--set-upstream-to=origin/"+branch, branch)
		pull = s.git.run(dir, true, "pull", "--ff-only")
	}
	return pull
}

// outcome names what a pull achieved, or why it did not run: the one piece of
// prose an operator reads before deciding whether to intervene.
func (s *syncer) outcome(dir string, pull sys.Result, before, after, note string, ranges []string, hasRemoteRef bool) string {
	if pull.ExitCode != 0 {
		err := failDetail(pull)
		if pull.TimedOut {
			// Nothing was fetched, so a count against upstream would claim a state
			// this pull never reached.
			return "failed: pull: " + err
		}
		lower := strings.ToLower(err)
		diverged := containsAny(lower, divergencePatterns)
		ahead := false
		aheadCount := "0"
		if !diverged {
			if behind, count, ok := s.git.aheadBehind(dir, ranges...); ok {
				aheadCount = count
				switch {
				case behind != "0" && aheadCount != "0":
					diverged = true
				case behind == "0" && aheadCount != "0":
					ahead = true
				}
			}
		}
		switch {
		case diverged:
			return "skipped: diverged from upstream"
		case ahead:
			return fmt.Sprintf("up to date (ahead of upstream by %s commit(s))%s", aheadCount, note)
		case strings.Contains(lower, "untracked working tree files would be overwritten"):
			return "skipped: untracked files conflict with upstream"
		case hasRemoteRef && strings.Contains(lower, "no such ref was fetched"):
			return "skipped: upstream ref not found on remote"
		}
		if err == "" {
			return fmt.Sprintf("failed: pull: %d", pull.ExitCode)
		}
		return "failed: pull: " + err
	}

	if before != after {
		return "updated" + note
	}
	_, count, ok := s.git.aheadBehind(dir, ranges...)
	if ok && count != "0" {
		return fmt.Sprintf("up to date (ahead of upstream by %s commit(s))%s", count, note)
	}
	return "up to date" + note
}

// branchMerged reports whether branch's own commits are all incorporated into
// the entry's catalog branch, so returning to it would not lose work.
func (s *syncer) branchMerged(dir, branch, entryBranch string) bool {
	branchSHA := s.git.out(dir, "rev-parse", branch)
	entrySHA := s.git.out(dir, "rev-parse", entryBranch)
	if branchSHA == "" || entrySHA == "" || branchSHA == entrySHA {
		return false
	}
	for _, target := range []string{entryBranch, "origin/" + entryBranch} {
		if s.git.out(dir, "rev-parse", target) == "" {
			continue
		}
		if s.git.run(dir, false, "merge-base", "--is-ancestor", branch, target).ExitCode == 0 {
			return true
		}
		cherry := s.git.out(dir, "cherry", target, branch)
		if cherry != "" && !hasLinePrefix(cherry, "+") {
			return true
		}
	}
	return false
}

// orDetached is a branch name for a report cell: the branch, or its absence.
func orDetached(branch string) string {
	if branch == "" {
		return "detached"
	}
	return branch
}

// hasGit reports whether dir holds a git repository of its own.
func hasGit(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func containsAny(lower string, needles []string) bool {
	for _, needle := range needles {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func hasLinePrefix(text, prefix string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSuffix(line, "\r"), prefix) {
			return true
		}
	}
	return false
}
