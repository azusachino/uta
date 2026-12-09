package repo

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/tui"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

// parkedDir is where the root keeps the checkouts of parallel sessions: a
// worktree of the root, carrying its own vendor/ and refs/ trees.
const parkedDir = ".worktrees"

// worktreeHeaders are the columns of `uta repo worktrees`.
var worktreeHeaders = []string{"repo", "worktree", "branch", "state", "landed", "last commit", "verdict"}

// worktreesCommand builds `uta repo worktrees`: the explicit read of every
// worktree the root and its clones keep on disk, and the only thing that
// deletes one.
func worktreesCommand(env *cli.Env) *cobra.Command {
	var (
		prune   bool
		apply   bool
		every   bool
		asJSON  bool
		noColor bool
	)
	cmd := &cobra.Command{
		Use:   "worktrees",
		Short: "Every root and repo worktree, with what blocks removing it",
		Long: `Every worktree under the root and its repos, with what blocks removal.

  uta repo worktrees                  every worktree that is not a main checkout
  uta repo worktrees --all            include the main checkouts
  uta repo worktrees --prune          show what a prune would remove
  uta repo worktrees --prune --apply  remove it, then delete the landed branch

A prune removes a worktree only when it is clean, its branch is landed on the
repo's base branch, it is not locked, and no nested clone holds unique work.
Stale admin entries whose directory is already gone are cleared by git itself.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			root, err := env.Root()
			if err != nil {
				return err
			}
			git, err := newGitRunner(c.Context(), env)
			if err != nil {
				return err
			}
			scan := &worktreeScan{git: git, root: canonicalRoot(root)}
			if apply && !prune {
				fmt.Fprintln(env.Stdout, "--apply only means something with --prune")
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			if prune {
				if apply && tui.Interactive(env) {
					// Say what would go before asking: a confirmation whose only
					// evidence is the word "prune" is a guess. When nothing is
					// removable there is nothing to answer.
					removable, err := scan.preview(env.Stdout)
					if err != nil {
						return err
					}
					if removable > 0 {
						if err := tui.RunConfirm(env, fmt.Sprintf("remove these %d worktree(s) and their landed branches?", removable), nil); err != nil {
							return err
						}
					}
				}
				return scan.prune(apply, env.Stdout)
			}
			return scan.report(every, asJSON, env.Stdout)
		},
	}
	cmd.Flags().BoolVar(&prune, "prune", false, "show what a prune would remove")
	cmd.Flags().BoolVar(&apply, "apply", false, "remove the worktrees and delete their landed branches")
	cmd.Flags().BoolVar(&every, "all", false, "include the main checkouts")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the listing as JSON")
	cmd.Flags().BoolVar(&noColor, "no-color", false, "accepted for parity: this output never uses color")
	return cmd
}

// worktreeScan reads worktrees under one workstation root through git.
type worktreeScan struct {
	git  gitRunner
	root string
}

// worktreeRepo is one checkout that can hold worktrees: the root, a catalog
// clone, or a clone a parked worktree carries with it.
type worktreeRepo struct {
	label     string
	path      string
	commonDir string
}

// worktreeLanding is how a branch reached the base branch, which is the whole
// question a prune answers. Empty means it has not landed.
type worktreeLanding string

const (
	// landingMerged is a branch that is an ancestor of the base branch.
	landingMerged worktreeLanding = "merged"
	// landingIdentical is the same tree with rewritten history: a squash or rebase merge.
	landingIdentical worktreeLanding = "identical"
	// landingApplied means every commit is patch-equivalent upstream: a cherry-pick.
	landingApplied worktreeLanding = "applied"
)

// porcelain is one entry of `git worktree list --porcelain`.
type porcelain struct {
	path     string
	head     string
	branch   string
	bare     bool
	locked   bool
	prunable bool
}

// worktree is one row of the listing: a checkout plus everything a prune needs
// to decide about it.
type worktree struct {
	repo       worktreeRepo
	path       string
	name       string
	branch     string
	head       string
	base       string
	hasBase    bool
	primary    bool
	locked     bool
	prunable   bool
	changed    int
	untracked  int
	landing    worktreeLanding
	unique     int
	lastCommit string
}

// verdict says whether a worktree can be removed, and why not when it cannot.
type verdict struct {
	safe   bool
	reason string
}

// verdictJSON is the verdict as `--json` publishes it.
type verdictJSON struct {
	Safe   bool   `json:"safe"`
	Reason string `json:"reason"`
}

// worktreeJSON is one listing row in the reference implementation's JSON shape:
// the repo label flattens into a string, and a missing branch, base or landing
// is null rather than empty.
type worktreeJSON struct {
	Repo       string      `json:"repo"`
	Path       string      `json:"path"`
	Name       string      `json:"name"`
	Branch     *string     `json:"branch"`
	Head       string      `json:"head"`
	Base       *string     `json:"base"`
	Primary    bool        `json:"primary"`
	Locked     bool        `json:"locked"`
	Prunable   bool        `json:"prunable"`
	Changed    int         `json:"changed"`
	Untracked  int         `json:"untracked"`
	Landing    *string     `json:"landing"`
	Unique     int         `json:"unique"`
	LastCommit string      `json:"lastCommit"`
	Verdict    verdictJSON `json:"verdict"`
}

// isRepo reports whether path holds a clone. A symlinked vendor entry in a
// worktree points at the checkout it mirrors, so its worktrees are the same
// worktrees; the common-dir dedupe drops them.
func (s *worktreeScan) isRepo(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		return false
	}
	return s.git.out(path, "rev-parse", "--git-common-dir") != ""
}

// commonDir is the clone's shared .git directory, which is what makes two paths
// the same repository: every worktree of one clone reports the same value.
func (s *worktreeScan) commonDir(path string) string {
	raw := s.git.out(path, "rev-parse", "--git-common-dir")
	if raw == "" {
		return ""
	}
	resolved := raw
	if !filepath.IsAbs(raw) {
		resolved = filepath.Join(path, raw)
	}
	if real, err := filepath.EvalSymlinks(resolved); err == nil {
		return real
	}
	return resolved
}

// repos lists the directories whose repos can hold worktrees: the root, every
// catalog checkout, and the checkouts a parked worktree carries with it.
func (s *worktreeScan) repos() []worktreeRepo {
	found := make([]worktreeRepo, 0, 8)
	seen := make(map[string]bool, 8)
	add := func(label, path string) {
		if !s.isRepo(path) {
			return
		}
		common := s.commonDir(path)
		if common == "" || seen[common] {
			return
		}
		seen[common] = true
		found = append(found, worktreeRepo{label: label, path: path, commonDir: common})
	}

	add("root", s.root)
	for _, dir := range []string{workstation.RepoDir, workstation.RefDir} {
		base := filepath.Join(s.root, dir)
		if !exists(base) {
			continue
		}
		for _, name := range sortedNames(base) {
			path := filepath.Join(base, name)
			if dir == workstation.RefDir {
				// refs/<category>/<name>
				if info, err := os.Lstat(path); err != nil || !info.IsDir() {
					continue
				}
				for _, nested := range sortedNames(path) {
					add(dir+"/"+name+"/"+nested, filepath.Join(path, nested))
				}
				continue
			}
			add(dir+"/"+name, path)
		}
	}

	parked := filepath.Join(s.root, parkedDir)
	if exists(parked) {
		for _, name := range sortedNames(parked) {
			vendor := filepath.Join(parked, name, workstation.RepoDir)
			if !exists(vendor) {
				continue
			}
			for _, nested := range sortedNames(vendor) {
				add(parkedDir+"/"+name+"/"+workstation.RepoDir+"/"+nested, filepath.Join(vendor, nested))
			}
		}
	}
	return found
}

// parsePorcelain reads `git worktree list --porcelain`: blank lines separate
// entries, and a branch is recorded without its refs/heads/ prefix.
func parsePorcelain(text string) []porcelain {
	entries := make([]porcelain, 0, 4)
	var current porcelain
	started := false
	flush := func() {
		if started && current.path != "" {
			entries = append(entries, current)
		}
		current = porcelain{}
		started = false
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			flush()
			continue
		}
		started = true
		switch {
		case strings.HasPrefix(line, "worktree "):
			current.path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "HEAD "):
			current.head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			current.branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case line == "bare":
			current.bare = true
		case line == "locked" || strings.HasPrefix(line, "locked "):
			current.locked = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			current.prunable = true
		case strings.HasPrefix(line, "detached"):
			current.branch = ""
		}
	}
	flush()
	return entries
}

// baseBranch is the branch everything is measured against: the remote default
// when there is one, because a local main is often the stale copy on a parked
// worktree.
func (s *worktreeScan) baseBranch(dir string) (string, bool) {
	if head := s.git.out(dir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); head != "" {
		return strings.TrimPrefix(head, "refs/remotes/"), true
	}
	for _, candidate := range []string{"origin/main", "origin/master", "main", "master"} {
		if s.git.out(dir, "rev-parse", "--verify", "--quiet", candidate) != "" {
			return candidate, true
		}
	}
	return "", false
}

// landing asks whether head has reached base, in the three ways a branch can
// arrive: merged, identical after a squash or rebase, or applied commit by
// commit. Anything else is unique work, counted in unique.
func (s *worktreeScan) landing(dir, head, branch, base string) (worktreeLanding, int) {
	if base == "" || head == "" {
		return "", 0
	}
	if branch != "" && branch == strings.TrimPrefix(base, "origin/") {
		return landingMerged, 0
	}
	if s.git.run(dir, false, "merge-base", "--is-ancestor", head, base).ExitCode == 0 {
		return landingMerged, 0
	}
	if s.git.run(dir, false, "diff", "--quiet", base, head).ExitCode == 0 {
		return landingIdentical, 0
	}
	if cherry := s.git.out(dir, "cherry", base, head); cherry != "" {
		unique := 0
		for _, line := range strings.Split(cherry, "\n") {
			if strings.HasPrefix(line, "+") {
				unique++
			}
		}
		if unique == 0 {
			return landingApplied, 0
		}
		return "", unique
	}
	unique, err := strconv.Atoi(s.git.out(dir, "rev-list", "--count", base+".."+head))
	if err != nil {
		return "", 0
	}
	return "", unique
}

// dirtCounts separates tracked changes from untracked files: either one stops a
// prune, but they read differently in the listing.
func (s *worktreeScan) dirtCounts(dir string) (changed, untracked int, err error) {
	res := s.git.run(dir, false, "status", "--porcelain")
	if res.ExitCode != 0 {
		return 0, 0, &cli.ExitError{
			Code: cli.ExitFail,
			Err:  fmt.Errorf("git status --porcelain failed:\n%s", strings.TrimSpace(res.Stderr)),
		}
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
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
	return changed, untracked, nil
}

// list reads every worktree of every repo under the root, in git's own order.
func (s *worktreeScan) list() ([]worktree, error) {
	out := make([]worktree, 0, 8)
	for _, repo := range s.repos() {
		entries := parsePorcelain(s.git.out(repo.path, "worktree", "list", "--porcelain"))
		base, hasBase := s.baseBranch(repo.path)
		for i, entry := range entries {
			// A bare clone reports itself and nothing else: it holds no
			// worktree, so it contributes no row and nothing to prune. The
			// reference implementation trips over `git status` here instead.
			if entry.bare {
				continue
			}
			item := worktree{
				repo:     repo,
				path:     entry.path,
				name:     relativeName(s.root, entry.path),
				branch:   entry.branch,
				head:     entry.head,
				base:     base,
				hasBase:  hasBase,
				primary:  i == 0,
				locked:   entry.locked,
				prunable: entry.prunable,
			}
			if !entry.prunable {
				changed, untracked, err := s.dirtCounts(entry.path)
				if err != nil {
					return nil, err
				}
				item.changed, item.untracked = changed, untracked
				item.landing, item.unique = s.landing(repo.path, entry.head, entry.branch, base)
				item.lastCommit = s.git.out(entry.path, "log", "-1", "--format=%cs")
			}
			out = append(out, item)
		}
	}
	return out, nil
}

// nestedState refuses a worktree whose own clones would be deleted with it:
// removing the parent deletes them too, so unique or uncommitted work inside has
// to stop it.
func (s *worktreeScan) nestedState(path string) (verdict, error) {
	nested := make([]worktreeRepo, 0, 4)
	seen := make(map[string]bool, 4)
	addRepo := func(label, dir string) {
		info, err := os.Lstat(dir)
		if err != nil || !s.isRepo(dir) {
			return
		}
		// A parked worktree mirrors the main checkouts with symlinks. Removing
		// the worktree deletes the link, never the checkout behind it, so its
		// work is not at risk and must not refuse this one.
		if info.Mode()&os.ModeSymlink != 0 {
			return
		}
		common := s.commonDir(dir)
		if common == "" || seen[common] {
			return
		}
		seen[common] = true
		nested = append(nested, worktreeRepo{label: label, path: dir, commonDir: common})
	}
	named := func(label string) string {
		return relativeNameFallback(s.root, filepath.Join(path, label), label)
	}

	for _, dir := range []string{workstation.RepoDir, workstation.RefDir} {
		base := filepath.Join(path, dir)
		if !exists(base) {
			continue
		}
		// A worktree that links the whole shelf holds none of it: removing the
		// worktree deletes the link, never the checkouts behind it.
		if info, err := os.Lstat(base); err == nil && info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		for _, name := range sortedNames(base) {
			addRepo(named(dir+"/"+name), filepath.Join(base, name))
		}
	}
	inner := filepath.Join(path, parkedDir)
	if exists(inner) {
		for _, name := range sortedNames(inner) {
			addRepo(named(parkedDir+"/"+name), filepath.Join(inner, name))
		}
	}

	for _, repo := range nested {
		entries := parsePorcelain(s.git.out(repo.path, "worktree", "list", "--porcelain"))
		base, _ := s.baseBranch(repo.path)
		for i, entry := range entries {
			if entry.bare {
				continue
			}
			changed, untracked, err := s.dirtCounts(entry.path)
			if err != nil {
				return verdict{}, err
			}
			if changed > 0 || untracked > 0 {
				return verdict{false, fmt.Sprintf("nested %s has uncommitted work", repo.label)}, nil
			}
			landed, unique := s.landing(repo.path, entry.head, entry.branch, base)
			if i == 0 && entry.branch != "" && landed == landingMerged && unique == 0 && entry.branch == strings.TrimPrefix(base, "origin/") {
				continue
			}
			if landed == "" {
				return verdict{false, fmt.Sprintf("nested %s keeps %d commit(s) not on %s", repo.label, unique, baseOr(base))}, nil
			}
		}
	}
	return verdict{true, ""}, nil
}

// verdictFor is the prune decision for one worktree, in the reference
// implementation's order: each refusal names the first thing that blocks it.
func (s *worktreeScan) verdictFor(item worktree) (verdict, error) {
	switch {
	case item.primary:
		return verdict{false, "primary checkout"}, nil
	case item.prunable:
		return verdict{true, "directory already gone"}, nil
	case item.locked:
		return verdict{false, "locked"}, nil
	case item.changed > 0:
		return verdict{false, fmt.Sprintf("%d uncommitted change(s)", item.changed)}, nil
	case item.untracked > 0:
		return verdict{false, fmt.Sprintf("%d untracked file(s)", item.untracked)}, nil
	case item.landing == "":
		return verdict{false, fmt.Sprintf("%d commit(s) not on %s", item.unique, baseOr(item.base))}, nil
	}
	nested, err := s.nestedState(item.path)
	if err != nil {
		return verdict{}, err
	}
	if !nested.safe {
		return nested, nil
	}
	return verdict{true, string(item.landing)}, nil
}

// prune clears stale admin entries and removes the worktrees whose work has
// landed, deepest first: a worktree can own worktrees, and removing the parent
// would delete the child's directory out from under its own removal step.
func (s *worktreeScan) prune(apply bool, w io.Writer) error {
	_, err := s.pruneWith(apply, w, true)
	return err
}

// preview prints what a prune would change, without the summary line: the count
// is in the question, and printing it twice reads as two findings.
func (s *worktreeScan) preview(w io.Writer) (int, error) {
	return s.pruneWith(false, w, false)
}

func (s *worktreeScan) pruneWith(apply bool, w io.Writer, summary bool) (int, error) {
	items, err := s.list()
	if err != nil {
		return 0, err
	}
	// The session's own directory decides the one worktree a prune must keep,
	// so it is read the same way git reports paths.
	cwd, _ := os.Getwd()
	cwd = canonicalRoot(cwd)
	removed, refused := 0, 0

	for _, repo := range s.repos() {
		stale := make([]worktree, 0, 2)
		for _, item := range items {
			if item.repo.commonDir == repo.commonDir && item.prunable {
				stale = append(stale, item)
			}
		}
		if len(stale) == 0 {
			continue
		}
		if !apply {
			names := make([]string, 0, len(stale))
			for _, item := range stale {
				names = append(names, item.name)
			}
			fmt.Fprintf(w, "would clear %s: %s\n", repo.label, strings.Join(names, ", "))
			continue
		}
		if res := s.git.run(repo.path, false, "worktree", "prune"); res.ExitCode != 0 {
			return 0, &cli.ExitError{
				Code: cli.ExitFail,
				Err:  fmt.Errorf("git worktree prune failed:\n%s", strings.TrimSpace(res.Stderr)),
			}
		}
		noun := "entries"
		if len(stale) == 1 {
			noun = "entry"
		}
		fmt.Fprintf(w, "prune %s: cleared %d stale admin %s\n", repo.label, len(stale), noun)
	}

	candidates := make([]worktree, 0, len(items))
	for _, item := range items {
		if item.primary {
			continue
		}
		check, err := s.verdictFor(item)
		if err != nil {
			return 0, err
		}
		if !check.safe {
			if !item.prunable {
				fmt.Fprintf(w, "refuse %s: %s\n", item.name, check.reason)
				refused++
			}
			continue
		}
		if item.prunable {
			continue
		}
		if holdsCwd(cwd, item.path) {
			fmt.Fprintf(w, "keep   %s: this is the current directory\n", item.name)
			refused++
			continue
		}
		candidates = append(candidates, item)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return pathDepth(candidates[i].path) > pathDepth(candidates[j].path)
	})

	for _, item := range candidates {
		check, err := s.verdictFor(item)
		if err != nil {
			return 0, err
		}
		if !check.safe {
			fmt.Fprintf(w, "refuse %s: %s\n", item.name, check.reason)
			refused++
			continue
		}
		branch := item.branch
		if branch == "" {
			branch = "detached"
		}
		if !apply {
			fmt.Fprintf(w, "would remove %s (%s, %s)\n", item.name, branch, check.reason)
			removed++
			continue
		}
		if res := s.git.run(item.repo.path, false, "worktree", "remove", item.path); res.ExitCode != 0 {
			fmt.Fprintf(w, "failed %s: %s\n", item.name, firstLine(res.Stderr))
			refused++
			continue
		}
		fmt.Fprintf(w, "removed %s (%s)\n", item.name, check.reason)
		removed++
		if item.branch != "" {
			if del := s.git.run(item.repo.path, false, "branch", "-D", item.branch); del.ExitCode == 0 {
				fmt.Fprintf(w, "deleted branch %s in %s\n", item.branch, item.repo.label)
			}
		}
	}

	verb := "removable"
	if apply {
		verb = "removed"
	}
	if summary {
		fmt.Fprintf(w, "%s: %d; refused: %d\n", verb, removed, refused)
	}
	return removed, nil
}

// report prints the listing, or its JSON form, then the counts line.
func (s *worktreeScan) report(every, asJSON bool, w io.Writer) error {
	items, err := s.list()
	if err != nil {
		return err
	}
	shown := items
	if !every {
		shown = make([]worktree, 0, len(items))
		for _, item := range items {
			if item.primary {
				continue
			}
			shown = append(shown, item)
		}
	}

	if asJSON {
		payload := make([]worktreeJSON, 0, len(shown))
		for _, item := range shown {
			check, err := s.verdictFor(item)
			if err != nil {
				return err
			}
			payload = append(payload, newWorktreeJSON(item, check))
		}
		return cli.WriteJSON(w, payload)
	}

	rows := make([][]string, 0, len(shown))
	for _, item := range shown {
		check, err := s.verdictFor(item)
		if err != nil {
			return err
		}
		rows = append(rows, []string{
			item.repo.label,
			item.name,
			item.branchLabel(),
			item.stateLabel(),
			item.landedLabel(),
			item.lastCommit,
			item.verdictLabel(check),
		})
	}
	writeTable(w, worktreeHeaders, rows)

	stale := 0
	for _, item := range items {
		if item.prunable {
			stale++
		}
	}
	fmt.Fprintf(w, "%d repo(s); %d worktree(s); %d stale admin entr(ies)\n", len(s.repos()), len(shown), stale)
	return nil
}

// branchLabel names the branch, or says a detached checkout is detached.
func (w worktree) branchLabel() string {
	if w.branch == "" {
		return "detached"
	}
	return w.branch
}

// stateLabel is the worktree's own state: how much is uncommitted, or that the
// directory git records is already gone.
func (w worktree) stateLabel() string {
	if w.prunable {
		return "gone"
	}
	parts := make([]string, 0, 2)
	if w.changed > 0 {
		parts = append(parts, fmt.Sprintf("%d changed", w.changed))
	}
	if w.untracked > 0 {
		parts = append(parts, fmt.Sprintf("%d untracked", w.untracked))
	}
	if len(parts) == 0 {
		return "clean"
	}
	return strings.Join(parts, ", ")
}

// landedLabel says how the branch arrived, or how many commits it holds alone.
func (w worktree) landedLabel() string {
	if w.landing != "" {
		return string(w.landing)
	}
	if w.unique > 0 {
		return fmt.Sprintf("+%d", w.unique)
	}
	return "unknown"
}

// verdictLabel is the listing's last column: a prune that would go through, or
// the reason it would not.
func (w worktree) verdictLabel(check verdict) string {
	switch {
	case check.safe:
		return fmt.Sprintf("prune (%s)", check.reason)
	case w.primary:
		return "keep"
	default:
		return fmt.Sprintf("refuse (%s)", check.reason)
	}
}

// newWorktreeJSON flattens one row into the reference implementation's JSON shape.
func newWorktreeJSON(item worktree, check verdict) worktreeJSON {
	entry := worktreeJSON{
		Repo:       item.repo.label,
		Path:       item.path,
		Name:       item.name,
		Head:       item.head,
		Primary:    item.primary,
		Locked:     item.locked,
		Prunable:   item.prunable,
		Changed:    item.changed,
		Untracked:  item.untracked,
		Unique:     item.unique,
		LastCommit: item.lastCommit,
		Verdict:    verdictJSON{Safe: check.safe, Reason: check.reason},
	}
	if item.branch != "" {
		branch := item.branch
		entry.Branch = &branch
	}
	if item.hasBase {
		base := item.base
		entry.Base = &base
	}
	if item.landing != "" {
		landing := string(item.landing)
		entry.Landing = &landing
	}
	return entry
}

// holdsCwd reports whether the running session stands inside path, which is the
// one worktree a prune must never remove under itself.
func holdsCwd(cwd, path string) bool {
	if cwd == "" || path == "" {
		return false
	}
	return cwd == path || strings.HasPrefix(cwd, path+string(filepath.Separator))
}

// pathDepth counts a path's segments, which is how the prune orders its work.
func pathDepth(path string) int {
	return len(strings.Split(strings.Trim(path, string(filepath.Separator)), string(filepath.Separator)))
}

// baseOr names the branch a landing is measured against, for a message that has
// to read sensibly when the repo has none.
func baseOr(base string) string {
	if base == "" {
		return "a base branch"
	}
	return base
}

// firstLine is a failed command's first stderr line, without the rest of git's advice.
func firstLine(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	return strings.Split(trimmed, "\n")[0]
}

// canonicalRoot resolves the root's symlinks, which is how git reports every
// path it prints: without it a checkout reached through a link would name every
// worktree by an escape route instead of its place under the root.
func canonicalRoot(root string) string {
	if real, err := filepath.EvalSymlinks(root); err == nil {
		return real
	}
	return root
}

// relativeName is a path under root as the listing names it. When path is
// outside root (for example when running from a lane worktree), it resolves
// against the enclosing workstation root if one exists, or else the parent of
// root's realpath, reserving "." for root itself.
func relativeName(root, path string) string {
	if rel, ok := relativeUnder(root, path); ok {
		return rel
	}
	if wsRoot, err := workstation.FindRootFrom(filepath.Dir(root)); err == nil {
		wsRoot = canonicalRoot(wsRoot)
		if rel, ok := relativeUnder(wsRoot, path); ok {
			if rel != "." {
				return rel
			}
			// path is the enclosing workstation root itself, not root.
			if rel, err := filepath.Rel(filepath.Dir(wsRoot), path); err == nil && rel != "" {
				return rel
			}
		}
	}
	if rel, err := filepath.Rel(filepath.Dir(root), path); err == nil && rel != "" {
		return rel
	}
	return "."
}

// relativeNameFallback prefers the path relative to root, and falls back to
// fallback when the two have nothing in common.
func relativeNameFallback(root, path, fallback string) string {
	if rel, ok := relativeUnder(root, path); ok {
		return rel
	}
	return fallback
}

// relativeUnder returns path relative to root when path is root or inside it.
func relativeUnder(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "" {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// exists reports whether path is there, following symlinks as the reference
// implementation's existsSync does.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// sortedNames lists a directory's entries in sorted order, which is the order
// the reference implementation walks the shelves in.
func sortedNames(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}
