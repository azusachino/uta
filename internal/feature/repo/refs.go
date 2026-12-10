package repo

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/tui"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

// refHeaders are the columns of `uta repo refs`.
var refHeaders = []string{"entry", "result"}

// refRow is one line of the refs report.
type refRow struct {
	entry  string
	result string
}

func refsCommand(env *cli.Env) *cobra.Command {
	var (
		domain   string
		category string
		workers  string
		reset    bool
	)
	cmd := &cobra.Command{
		Use:   "refs [names ...]",
		Short: "Refresh the read-only reference clones under refs/",
		Long: "Refresh read-only reference clones: shallow, lean, never pushed to.\n\n" +
			"First run clones at depth 1; later runs fetch and hard-reset the same clone, so\n" +
			"history never accumulates locally. A stale or broken clone is not auto-healed:\n" +
			"pass --reset to wipe and re-clone an entry from scratch.\n\n" +
			"Network commands are bounded like `repo sync`'s (UTA_NET_TIMEOUT overrides), so a\n" +
			"stalled connection is reported instead of holding the run.",
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			limit, err := parseWorkers(workers)
			if err != nil {
				return err
			}

			root, err := env.Root()
			if err != nil {
				return err
			}
			refs, order, err := workstation.LoadRefs(filepath.Join(root, workstation.CatalogFile))
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}

			chosen := order
			if len(args) > 0 {
				chosen = args
			}
			chosen = uniqueNames(chosen)
			if unknown := unknownNames(chosen, refs); len(unknown) > 0 {
				return &cli.ExitError{
					Code: cli.ExitFail,
					Err:  fmt.Errorf("not in platform.toml [ref.*]: %s", strings.Join(unknown, ", ")),
				}
			}

			if category != "" {
				known := make([]string, 0, len(refs))
				seen := make(map[string]bool, len(refs))
				for _, ref := range refs {
					if !seen[ref.Category] {
						seen[ref.Category] = true
						known = append(known, ref.Category)
					}
				}
				if !seen[category] {
					sort.Strings(known)
					return &cli.ExitError{
						Code: cli.ExitFail,
						Err:  fmt.Errorf("unknown category '%s'. known: %s", category, strings.Join(known, ", ")),
					}
				}
				chosen = filterNames(chosen, func(name string) bool { return refs[name].Category == category })
			}

			if domain != "" {
				grouped := refsByDomain(refs)
				if _, ok := grouped[domain]; !ok {
					return &cli.ExitError{
						Code: cli.ExitFail,
						Err:  fmt.Errorf("unknown domain '%s'. known: %s", domain, strings.Join(domainOrder(grouped), ", ")),
					}
				}
				chosen = filterNames(chosen, func(name string) bool { return refs[name].Domain == domain })
			}

			entries := make([]workstation.Ref, 0, len(chosen))
			for _, name := range chosen {
				entries = append(entries, refs[name])
			}
			git, err := newGitRunner(c.Context(), env)
			if err != nil {
				return err
			}
			rows := refreshAll(env, git, root, entries, reset, limit)

			cells := make([][]string, 0, len(rows))
			failed := make([]string, 0)
			for _, row := range rows {
				cells = append(cells, []string{row.entry, row.result})
				if strings.HasPrefix(row.result, "failed") {
					failed = append(failed, row.entry)
				}
			}
			writeTable(env.Stdout, refHeaders, cells)

			if len(failed) > 0 {
				fmt.Fprintf(env.Stderr, "failed: %s\n", strings.Join(failed, ", "))
				return &cli.ExitError{Code: cli.ExitFail}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&domain, "domain", "d", "", "only references read for this subject area")
	cmd.Flags().StringVarP(&category, "category", "c", "", "only references shelved under this category")
	cmd.Flags().StringVarP(&workers, "workers", "j", "4", "parallel clones/refreshes")
	cmd.Flags().BoolVarP(&reset, "reset", "r", false, "wipe and re-clone each selected reference")
	return cmd
}

// parseWorkers reads the worker count, accepting the digits a shell value
// starts with as the reference implementation's `Number.parseInt` does.
func parseWorkers(raw string) (int, error) {
	text := strings.TrimSpace(raw)
	end := 0
	if end < len(text) && (text[end] == '+' || text[end] == '-') {
		end++
	}
	digits := end
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	if end == digits {
		return 0, &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("invalid --workers value: %s", raw)}
	}
	n, err := strconv.Atoi(text[:end])
	if err != nil || n < 1 {
		return 0, &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("invalid --workers value: %s", raw)}
	}
	return n, nil
}

// refreshAll refreshes every selected reference across the worker pool and
// returns the rows in selection order.
func refreshAll(env *cli.Env, git gitRunner, root string, entries []workstation.Ref, reset bool, workers int) []refRow {
	rows := make([]refRow, len(entries))
	if len(entries) == 0 {
		return rows
	}
	if workers > len(entries) {
		workers = len(entries)
	}
	refresher := &refSync{git: git, root: root}
	bar := tui.NewProgress(env, env.Stderr)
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
				rows[i] = refresher.refresh(entries[i], reset)
				bar.Step(int(completed.Add(1)), len(entries))
			}
		}()
	}
	wg.Wait()
	bar.Done()
	return rows
}

// refSync refreshes one reference clone at a time.
type refSync struct {
	git  gitRunner
	root string
}

// refresh brings one reference clone up to date, reporting what it did.
func (r *refSync) refresh(entry workstation.Ref, reset bool) refRow {
	path := entry.Path(r.root)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return refRow{entry.Name, "failed: reference path is a symlink -- inspect it manually"}
	}

	if !reset && entry.Cloned(r.root) {
		result, ok := r.fetchInPlace(entry, path)
		if ok {
			return refRow{entry.Name, result}
		}
		return refRow{entry.Name, "failed: in-place fetch/reset failed -- retry with --reset"}
	}

	_, statErr := os.Lstat(path)
	existed := statErr == nil
	if !reset && existed {
		return refRow{entry.Name, "failed: existing path is not a clone -- inspect before using --reset"}
	}

	url, err := workstation.CloneURL(entry.URL)
	if err != nil {
		return refRow{entry.Name, "failed: " + err.Error()}
	}

	if existed {
		if err := removeUnder(r.root, path); err != nil {
			return refRow{entry.Name, "failed: " + err.Error()}
		}
	}

	args := []string{"clone", "--depth", "1", "--quiet"}
	if entry.Branch != "" {
		args = append(args, "--branch", entry.Branch)
	}
	args = append(args, url, entry.Rel())
	clone := r.git.run(r.root, true, args...)
	if clone.ExitCode == 0 {
		state := "cloned"
		if existed {
			state = "re-cloned"
		}
		return refRow{entry.Name, state}
	}

	sweepPartial(r.root, path, clone.TimedOut)
	if message := detail(clone); message != "" {
		return refRow{entry.Name, "failed: clone: " + message}
	}
	return refRow{entry.Name, "failed: clone failed"}
}

// fetchInPlace fetches and hard-resets an existing shallow clone. The second
// return is false when the clone could not be read or reset at all.
func (r *refSync) fetchInPlace(entry workstation.Ref, path string) (string, bool) {
	before := r.git.run(path, false, "rev-parse", "HEAD")
	if before.ExitCode != 0 {
		return "", false
	}

	ref := entry.Branch
	if ref == "" {
		ref = "HEAD"
	}
	fetch := r.git.run(path, true, "fetch", "--depth", "1", "--quiet", "origin", ref)
	if fetch.ExitCode != 0 {
		message := detail(fetch)
		if message == "" {
			message = "git fetch failed"
		}
		return "failed: fetch: " + message, true
	}

	if reset := r.git.run(path, false, "reset", "--hard", "--quiet", "FETCH_HEAD"); reset.ExitCode != 0 {
		return "", false
	}

	after := r.git.run(path, false, "rev-parse", "HEAD")
	if before.Stdout == after.Stdout {
		return "unchanged", true
	}
	return "updated", true
}

// sweepPartial removes a half-written clone: a directory without .git, which is
// this run's own wreckage, and anything a ceiling killed, because a kill leaves a
// repository that never finished. A directory holding .git from a failure of its
// own is a real clone and stays.
func sweepPartial(root, path string, killed bool) {
	if _, err := os.Lstat(path); err != nil {
		return
	}
	if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil && !killed {
		return
	}
	_ = removeUnder(root, path)
}

// removeUnder deletes path, refusing anything outside the reference shelf: a
// wrong catalog name must never turn into a delete somewhere else.
func removeUnder(root, path string) error {
	shelf, err := filepath.Abs(filepath.Join(root, workstation.RefDir))
	if err != nil {
		return err
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(shelf, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to remove %s: outside %s", target, shelf)
	}
	return os.RemoveAll(target)
}

// refsByDomain groups references by subject area, domains sorted with the
// uncategorised bucket last, names sorted inside a domain.
func refsByDomain(refs map[string]workstation.Ref) map[string][]workstation.Ref {
	grouped := make(map[string][]workstation.Ref, len(refs))
	for _, ref := range refs {
		grouped[ref.Domain] = append(grouped[ref.Domain], ref)
	}
	for domain := range grouped {
		shelf := grouped[domain]
		sort.Slice(shelf, func(i, j int) bool { return shelf[i].Name < shelf[j].Name })
		grouped[domain] = shelf
	}
	return grouped
}

// domainOrder lists the domains in display order: sorted, uncategorised last.
func domainOrder(grouped map[string][]workstation.Ref) []string {
	order := make([]string, 0, len(grouped))
	for domain := range grouped {
		if domain != workstation.Uncategorised {
			order = append(order, domain)
		}
	}
	sort.Strings(order)
	if _, ok := grouped[workstation.Uncategorised]; ok {
		order = append(order, workstation.Uncategorised)
	}
	return order
}

// uniqueNames collapses duplicates, keeping the first occurrence's position.
func uniqueNames(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func unknownNames(names []string, refs map[string]workstation.Ref) []string {
	unknown := make([]string, 0)
	for _, name := range names {
		if _, ok := refs[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	return unknown
}

func filterNames(names []string, keep func(string) bool) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		if keep(name) {
			out = append(out, name)
		}
	}
	return out
}
