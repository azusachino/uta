package repo_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

// mkdir creates a directory inside a fixture.
func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

// writeFile writes one fixture file.
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// worktreeFixture is a throwaway workstation with one vendor clone holding every
// worktree case a prune has to tell apart, plus a parked worktree of the root:
// merged, unmerged, dirty, untracked, locked and gone. No test reads the live
// workstation.
func worktreeFixture(t *testing.T) *gitFixture {
	t.Helper()
	f := newGitFixture(t)
	f.seedRemote(t, "root")
	f.writeRootCheckout(t, "vendor/\nplatform.toml\n.worktrees/\n")
	// worktrees reads the root, never the catalog: an empty one is enough.
	f.writeCatalog(t, "[group]\n")
	f.seedRemote(t, "main-repo")
	// The clone's own worktrees are ignored so its main checkout stays clean.
	seed := filepath.Join(f.work, "main-repo-seed")
	writeFile(t, filepath.Join(seed, ".gitignore"), ".worktrees/\n")
	f.git(t, seed, "add", ".gitignore")
	f.git(t, seed, "commit", "-q", "-m", "chore: ignore worktrees")
	f.git(t, seed, "push", "-q", "origin", "main")
	f.cloneVendor(t, "main-repo")

	repo := filepath.Join(f.root, "vendor", "main-repo")
	mkdir(t, filepath.Join(repo, ".worktrees"))

	// merged: committed on a task branch, merged into main, pushed.
	addWorktree(t, f, repo, "landed", "task/landed")
	writeFile(t, filepath.Join(repo, ".worktrees", "landed", "landed.txt"), "landed\n")
	f.git(t, filepath.Join(repo, ".worktrees", "landed"), "add", "-A")
	f.git(t, filepath.Join(repo, ".worktrees", "landed"), "commit", "-q", "-m", "feat: landed")
	f.git(t, repo, "merge", "-q", "--ff-only", "task/landed")
	f.git(t, repo, "push", "-q", "origin", "main")

	// dirty: a landed branch with one tracked file modified.
	addWorktree(t, f, repo, "dirty", "task/dirty")
	f.git(t, repo, "merge", "-q", "--ff-only", "task/dirty")
	f.git(t, repo, "push", "-q", "origin", "main")
	writeFile(t, filepath.Join(repo, ".worktrees", "dirty", "f.txt"), "two\n")

	// locked: landed, then locked so git refuses a removal by hand as well.
	addWorktree(t, f, repo, "locked", "task/locked")
	f.git(t, repo, "merge", "-q", "--ff-only", "task/locked")
	f.git(t, repo, "push", "-q", "origin", "main")
	f.git(t, repo, "worktree", "lock", filepath.Join(repo, ".worktrees", "locked"))

	// gone: the directory is deleted, so git reports a stale admin entry.
	addWorktree(t, f, repo, "gone", "task/gone")
	f.git(t, repo, "merge", "-q", "--ff-only", "task/gone")
	f.git(t, repo, "push", "-q", "origin", "main")
	if err := os.RemoveAll(filepath.Join(repo, ".worktrees", "gone")); err != nil {
		t.Fatalf("remove gone worktree: %v", err)
	}

	// untracked: a landed branch with one untracked file.
	addWorktree(t, f, repo, "untracked", "task/untracked")
	f.git(t, repo, "merge", "-q", "--ff-only", "task/untracked")
	f.git(t, repo, "push", "-q", "origin", "main")
	writeFile(t, filepath.Join(repo, ".worktrees", "untracked", "stray.txt"), "stray\n")

	// unmerged: one commit that is on no base branch.
	addWorktree(t, f, repo, "unmerged", "task/unmerged")
	writeFile(t, filepath.Join(repo, ".worktrees", "unmerged", "unique.txt"), "unique\n")
	f.git(t, filepath.Join(repo, ".worktrees", "unmerged"), "add", "-A")
	f.git(t, filepath.Join(repo, ".worktrees", "unmerged"), "commit", "-q", "-m", "feat: unique work")

	// parked: a worktree of the root itself, at the base commit.
	mkdir(t, filepath.Join(f.root, ".worktrees"))
	f.git(t, f.root, "worktree", "add", "-q", "-b", "task/parked", filepath.Join(f.root, ".worktrees", "parked"), "main")
	return f
}

// addWorktree adds one detached-branch worktree from main.
func addWorktree(t *testing.T, f *gitFixture, repo, name, branch string) {
	t.Helper()
	f.git(t, repo, "worktree", "add", "-q", "-b", branch, filepath.Join(repo, ".worktrees", name), "main")
}

// worktreeLine is one expected listing row: the columns a prune decision rests on.
type worktreeLine struct {
	name    string
	branch  string
	state   string
	landed  string
	verdict string
}

// stripFooter drops the counts line, which is not a table row.
func stripFooter(stdout string) string {
	body := strings.TrimSuffix(stdout, "\n")
	if idx := strings.LastIndex(body, "\n"); idx >= 0 {
		body = body[:idx]
	}
	return body + "\n"
}

// checkWorktreeRows compares the listing's name, branch, state, landed and
// verdict columns, leaving the commit date to the repository.
func checkWorktreeRows(t *testing.T, stdout string, want []worktreeLine) {
	t.Helper()
	got := tableRows(stripFooter(stdout))
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d:\n%s", len(got), len(want), stdout)
	}
	for i, line := range want {
		// An empty last-commit cell collapses into the padding, so a row may
		// come back as one column fewer: the verdict is always the last one.
		cells := got[i]
		if len(cells) < 6 || len(cells) > 7 {
			t.Fatalf("row %d has %d columns, want 6 or 7: %q", i, len(cells), cells)
		}
		if cells[1] != line.name || cells[2] != line.branch || cells[3] != line.state ||
			cells[4] != line.landed || cells[len(cells)-1] != line.verdict {
			t.Errorf("row %d = %q, want %+v", i, cells, line)
		}
	}
}

// listingRows are the rows of a plain listing, in git's own worktree order.
var listingRows = []worktreeLine{
	{".worktrees/parked", "task/parked", "clean", "merged", "prune (merged)"},
	{"vendor/main-repo/.worktrees/dirty", "task/dirty", "1 changed", "merged", "refuse (1 uncommitted change(s))"},
	{"vendor/main-repo/.worktrees/gone", "task/gone", "gone", "unknown", "prune (directory already gone)"},
	{"vendor/main-repo/.worktrees/landed", "task/landed", "clean", "merged", "prune (merged)"},
	{"vendor/main-repo/.worktrees/locked", "task/locked", "clean", "merged", "refuse (locked)"},
	{"vendor/main-repo/.worktrees/unmerged", "task/unmerged", "clean", "+1", "refuse (1 commit(s) not on origin/main)"},
	{"vendor/main-repo/.worktrees/untracked", "task/untracked", "1 untracked", "merged", "refuse (1 untracked file(s))"},
}

func TestWorktrees(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantRows   []worktreeLine
		wantFoot   string
		wantCode   int
		wantStderr string
	}{
		{
			name:     "every worktree that is not a main checkout",
			wantRows: listingRows,
			wantFoot: "2 repo(s); 7 worktree(s); 1 stale admin entr(ies)",
		},
		{
			name: "all includes the main checkouts",
			args: []string{"--all"},
			wantRows: []worktreeLine{
				{".", "main", "clean", "merged", "keep"},
				listingRows[0],
				{"vendor/main-repo", "main", "clean", "merged", "keep"},
				listingRows[1],
				listingRows[2],
				listingRows[3],
				listingRows[4],
				listingRows[5],
				listingRows[6],
			},
			wantFoot: "2 repo(s); 9 worktree(s); 1 stale admin entr(ies)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := worktreeFixture(t)
			code, stdout, stderr := runRepoCmd(envFor(f.root, nil), append([]string{"worktrees"}, tc.args...)...)
			if code != cli.ExitOK {
				t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty", stderr)
			}
			checkWorktreeRows(t, stdout, tc.wantRows)
			if !strings.Contains(stdout, tc.wantFoot) {
				t.Errorf("footer missing %q:\n%s", tc.wantFoot, stdout)
			}
		})
	}
}

// TestWorktreesPrimaryIsNamedRelativeToTheRoot checks the name column of the
// main checkouts: the workstation's own checkout is '.', and a vendor clone is
// named by its path under the root.
func TestWorktreesPrimaryIsNamedRelativeToTheRoot(t *testing.T) {
	f := worktreeFixture(t)
	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--all")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	rows := tableRows(stripFooter(stdout))
	if rows[0][0] != "root" || rows[0][1] != "." {
		t.Errorf("primary root row = %q, want repo root at the root of the workstation", rows[0])
	}
	if rows[2][0] != "vendor/main-repo" || rows[2][1] != "vendor/main-repo" {
		t.Errorf("primary vendor row = %q, want repo vendor/main-repo named by its catalog path", rows[2])
	}
}

// TestWorktreesBareRepoHasNoRows is a deliberate divergence from the reference
// implementation, which trips over `git status` in a bare clone (ADR 0002: a
// bare repo holds no worktree, so it contributes no row and nothing to prune).
func TestWorktreesBareRepoHasNoRows(t *testing.T) {
	f := worktreeFixture(t)
	if _, err := os.Stat(filepath.Join(f.root, "vendor", "bare-clone")); err == nil {
		t.Fatal("fixture already has a bare clone")
	}
	f.git(t, f.root, "init", "-q", "--bare", filepath.Join(f.root, "vendor", "bare-clone"))

	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	checkWorktreeRows(t, stdout, listingRows)
	if !strings.Contains(stdout, "3 repo(s); 7 worktree(s);") {
		t.Errorf("footer should count the bare clone as a repo and no worktree:\n%s", stdout)
	}

	code, pruneOut, pruneErr := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune")
	if code != cli.ExitOK {
		t.Fatalf("prune exit = %d, want 0 (stderr %q)", code, pruneErr)
	}
	if strings.Contains(pruneOut, "bare-clone") {
		t.Errorf("prune should say nothing about a bare clone:\n%s", pruneOut)
	}
}

func TestWorktreesJSON(t *testing.T) {
	f := worktreeFixture(t)
	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--json")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
		t.Fatalf("decode json: %v\n%s", err, stdout)
	}
	if len(rows) != len(listingRows) {
		t.Fatalf("got %d rows, want %d", len(rows), len(listingRows))
	}
	wantKeys := []string{
		"repo", "path", "name", "branch", "head", "base", "primary", "locked",
		"prunable", "changed", "untracked", "landing", "unique", "lastCommit", "verdict",
	}
	for _, key := range wantKeys {
		if _, ok := rows[0][key]; !ok {
			t.Errorf("row is missing key %q", key)
		}
	}
	if len(rows[0]) != len(wantKeys) {
		t.Errorf("row has %d keys, want %d: %v", len(rows[0]), len(wantKeys), rows[0])
	}

	// The stale admin entry is the row with nothing to read: no landing, no commit.
	gone := rows[2]
	if gone["landing"] != nil {
		t.Errorf("landing of a prunable worktree = %v, want null", gone["landing"])
	}
	if gone["lastCommit"] != "" {
		t.Errorf("lastCommit of a prunable worktree = %v, want empty", gone["lastCommit"])
	}
	if gone["base"] != "origin/main" || gone["branch"] != "task/gone" {
		t.Errorf("gone row = %v, want base origin/main and branch task/gone", gone)
	}
	verdict, ok := gone["verdict"].(map[string]any)
	if !ok || verdict["safe"] != true || verdict["reason"] != "directory already gone" {
		t.Errorf("gone verdict = %v, want safe with 'directory already gone'", gone["verdict"])
	}
}

func TestWorktreesPruneDryRun(t *testing.T) {
	f := worktreeFixture(t)
	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	want := []string{
		"would clear vendor/main-repo: vendor/main-repo/.worktrees/gone",
		"refuse vendor/main-repo/.worktrees/dirty: 1 uncommitted change(s)",
		"refuse vendor/main-repo/.worktrees/locked: locked",
		"refuse vendor/main-repo/.worktrees/unmerged: 1 commit(s) not on origin/main",
		"refuse vendor/main-repo/.worktrees/untracked: 1 untracked file(s)",
		"would remove vendor/main-repo/.worktrees/landed (task/landed, merged)",
		"would remove .worktrees/parked (task/parked, merged)",
		"removable: 2; refused: 4",
	}
	if got := strings.TrimSuffix(stdout, "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("prune dry run output:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	// A dry run removes nothing.
	for _, name := range []string{"landed", "dirty", "locked", "unmerged", "untracked"} {
		if _, err := os.Stat(filepath.Join(f.root, "vendor", "main-repo", ".worktrees", name)); err != nil {
			t.Errorf("dry run removed %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, ".worktrees", "parked")); err != nil {
		t.Errorf("dry run removed the parked worktree: %v", err)
	}
}

// TestWorktreesPruneApply is the gate on the destructive path: it must remove the
// landed worktrees and refuse every one whose work has not landed or is not
// committed.
func TestWorktreesPruneApply(t *testing.T) {
	f := worktreeFixture(t)
	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune", "--apply")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	for _, want := range []string{
		"prune vendor/main-repo: cleared 1 stale admin entry",
		"removed vendor/main-repo/.worktrees/landed (merged)",
		"deleted branch task/landed in vendor/main-repo",
		"removed .worktrees/parked (merged)",
		"deleted branch task/parked in root",
		"removed: 2; refused: 4",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output missing %q:\n%s", want, stdout)
		}
	}

	repo := filepath.Join(f.root, "vendor", "main-repo")
	for _, name := range []string{"landed"} {
		if _, err := os.Stat(filepath.Join(repo, ".worktrees", name)); !os.IsNotExist(err) {
			t.Errorf("landed worktree %s should be gone, stat error %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, ".worktrees", "parked")); !os.IsNotExist(err) {
		t.Errorf("parked worktree should be gone, stat error %v", err)
	}

	// The refusals are the point: unlanded and uncommitted work survives an apply.
	keep := []struct {
		worktree string
		branch   string
		file     string
	}{
		{"unmerged", "task/unmerged", "unique.txt"},
		{"dirty", "task/dirty", "f.txt"},
		{"locked", "task/locked", "f.txt"},
		{"untracked", "task/untracked", "stray.txt"},
	}
	for _, item := range keep {
		if _, err := os.Stat(filepath.Join(repo, ".worktrees", item.worktree, item.file)); err != nil {
			t.Errorf("%s should have survived the apply: %v", item.worktree, err)
		}
		if out := f.git(t, repo, "branch", "--list", item.branch); !strings.Contains(out, item.branch) {
			t.Errorf("branch %s should have survived the apply, git branch --list said %q", item.branch, out)
		}
		if out := f.git(t, repo, "worktree", "list", "--porcelain"); !strings.Contains(out, item.worktree) {
			t.Errorf("%s should still be a registered worktree:\n%s", item.worktree, out)
		}
	}
}

// TestWorktreesPruneKeepsTheCurrentDirectory: a prune must never remove the
// worktree the command is standing in.
func TestWorktreesPruneKeepsTheCurrentDirectory(t *testing.T) {
	f := worktreeFixture(t)
	t.Chdir(filepath.Join(f.root, "vendor", "main-repo", ".worktrees", "landed"))

	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "keep   vendor/main-repo/.worktrees/landed: this is the current directory") {
		t.Errorf("output should keep the current directory:\n%s", stdout)
	}
	code, applied, errOut := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune", "--apply")
	if code != cli.ExitOK {
		t.Fatalf("apply exit = %d, want 0 (stderr %q)", code, errOut)
	}
	if strings.Contains(applied, "removed vendor/main-repo/.worktrees/landed") {
		t.Errorf("apply removed the current directory:\n%s", applied)
	}
	if _, err := os.Stat(filepath.Join(f.root, "vendor", "main-repo", ".worktrees", "landed")); err != nil {
		t.Errorf("current directory was removed: %v", err)
	}
}

func TestWorktreesUsage(t *testing.T) {
	f := worktreeFixture(t)
	t.Run("apply without prune", func(t *testing.T) {
		code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--apply")
		if code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d", code, cli.ExitUsage)
		}
		if stdout != "--apply only means something with --prune\n" {
			t.Errorf("stdout = %q", stdout)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
	})
	t.Run("unknown flag is a usage error", func(t *testing.T) {
		code, _, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--nope")
		if code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d", code, cli.ExitUsage)
		}
		if !strings.Contains(stderr, "cli:bad-args:") {
			t.Errorf("stderr = %q, want a cli:bad-args prefix", stderr)
		}
	})
	t.Run("positional arguments are refused", func(t *testing.T) {
		code, _, _ := runRepoCmd(envFor(f.root, nil), "worktrees", "extra")
		if code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d", code, cli.ExitUsage)
		}
	})
	t.Run("a root without a catalog is an environment error", func(t *testing.T) {
		code, _, _ := runRepoCmd(envFor(t.TempDir(), nil), "worktrees")
		if code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d", code, cli.ExitUsage)
		}
	})
}

// parkedFixture is the reference implementation's own fixture shape: a root
// checkout on main with no remote, a vendor/ and .worktrees/ shelf, and one
// parked worktree whose branch is already on main. The cases below hang their
// nested clones off that parked worktree.
//
// The ignore entry for the shelf is anchored and has no trailing slash, as the
// reference's is: a worktree may link the whole shelf instead of holding one,
// and a link is a file.
func parkedFixture(t *testing.T) (f *gitFixture, parent string) {
	t.Helper()
	f = newGitFixture(t)
	writeFile(t, filepath.Join(f.root, ".gitignore"), ".worktrees/\n/vendor\nplatform.toml\n")
	writeFile(t, filepath.Join(f.root, "README.md"), "base\n")
	f.git(t, f.root, "init", "-q", "-b", "main")
	f.git(t, f.root, "add", ".")
	f.git(t, f.root, "commit", "-q", "-m", "base")
	f.writeCatalog(t, "[group]\n")
	parent = filepath.Join(f.root, ".worktrees", "parked")
	f.git(t, f.root, "worktree", "add", "-q", parent, "-b", "task/parked")
	return f, parent
}

// nestedClone makes dir a clone of its own, with one base commit.
func nestedClone(t *testing.T, f *gitFixture, dir string) {
	t.Helper()
	mkdir(t, dir)
	f.git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(dir, "file.txt"), "x\n")
	f.git(t, dir, "add", ".")
	f.git(t, dir, "commit", "-q", "-m", "nested base")
}

// TestWorktreesNestedUniqueWorkRefusesTheParent mirrors the reference case at
// tools/tests/worktrees.test.ts:112: a worktree can carry its own clones, so a
// clone inside it holding commits off the base refuses the parent, and the
// parent goes once that work lands the way a cherry-pick leaves it.
func TestWorktreesNestedUniqueWorkRefusesTheParent(t *testing.T) {
	f, parent := parkedFixture(t)
	inner := filepath.Join(parent, "vendor", "nested")
	nestedClone(t, f, inner)
	innerWorktree := filepath.Join(parent, ".worktrees", "inner")
	f.git(t, inner, "worktree", "add", "-q", innerWorktree, "-b", "task/inner")
	writeFile(t, filepath.Join(innerWorktree, "unique.txt"), "x\n")
	f.git(t, innerWorktree, "add", ".")
	f.git(t, innerWorktree, "commit", "-q", "-m", "nested unique")

	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune", "--apply")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("the parent worktree was removed while a nested clone held unique work: %v", err)
	}
	want := "refuse .worktrees/parked: nested .worktrees/parked/vendor/nested keeps 1 commit(s) not on main"
	if !strings.Contains(stdout, want) {
		t.Fatalf("output should refuse the parent with the nested reason %q:\n%s", want, stdout)
	}

	// Land the nested work the way a cherry-pick would, then the parent goes.
	f.git(t, inner, "cherry-pick", "task/inner")
	code, applied, errOut := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune", "--apply")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, errOut)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("the parent should be gone once the nested work landed, stat error %v\n%s", err, applied)
	}
	if !strings.Contains(applied, "removed .worktrees/parked (merged)") {
		t.Errorf("output should record the removal:\n%s", applied)
	}
}

// TestWorktreesSymlinkedVendorEntryIsAMirror mirrors
// tools/tests/worktrees.test.ts:139: a symlinked vendor entry points at the
// checkout it mirrors, so removing the worktree deletes the link, never that
// checkout, and its work must not refuse the parent. The uncommitted file in the
// mirrored checkout is what makes the skip load-bearing: without it the parent
// would be refused for uncommitted nested work.
func TestWorktreesSymlinkedVendorEntryIsAMirror(t *testing.T) {
	f, parent := parkedFixture(t)
	outside := filepath.Join(f.work, "outside")
	nestedClone(t, f, outside)
	writeFile(t, filepath.Join(outside, "wip.txt"), "uncommitted\n")
	mkdir(t, filepath.Join(parent, "vendor"))
	if err := os.Symlink(outside, filepath.Join(parent, "vendor", "mirror")); err != nil {
		t.Fatalf("symlink mirror: %v", err)
	}

	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune", "--apply")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("a mirrored vendor entry should not refuse its parent, stat error %v\n%s", err, stdout)
	}
	if _, err := os.Stat(filepath.Join(outside, "wip.txt")); err != nil {
		t.Errorf("the mirrored checkout's work should have survived: %v", err)
	}
}

// TestWorktreesLinkedVendorShelfIsPruned mirrors tools/tests/worktrees.test.ts:157:
// a worktree that links the whole vendor shelf holds none of it, so the parent is
// pruned and the shelf keeps its work. The shelf's uncommitted file is what makes
// the skip load-bearing.
func TestWorktreesLinkedVendorShelfIsPruned(t *testing.T) {
	f, parent := parkedFixture(t)
	shelf := filepath.Join(f.work, "shelf")
	kept := filepath.Join(shelf, "kept")
	nestedClone(t, f, kept)
	writeFile(t, filepath.Join(kept, "wip.txt"), "uncommitted\n")
	if err := os.Symlink(shelf, filepath.Join(parent, "vendor")); err != nil {
		t.Fatalf("symlink shelf: %v", err)
	}

	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune", "--apply")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("a linked vendor shelf should not refuse its worktree, stat error %v\n%s", err, stdout)
	}
	if _, err := os.Stat(filepath.Join(kept, "wip.txt")); err != nil {
		t.Errorf("the shelf's work should have survived: %v", err)
	}
}

// TestWorktreesSquashMergedIsIdentical mirrors tools/tests/worktrees.test.ts:71:
// a squash merge leaves the same tree on a different history, which lands the
// branch for a prune as 'identical' rather than 'merged'.
func TestWorktreesSquashMergedIsIdentical(t *testing.T) {
	f, parent := parkedFixture(t)
	writeFile(t, filepath.Join(parent, "done.txt"), "work\n")
	f.git(t, parent, "add", ".")
	f.git(t, parent, "commit", "-q", "-m", "done: work")
	f.git(t, f.root, "merge", "-q", "--squash", "task/parked")
	f.git(t, f.root, "commit", "-q", "-m", "done: work (#1)")

	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "worktrees")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	checkWorktreeRows(t, stdout, []worktreeLine{
		{".worktrees/parked", "task/parked", "clean", "identical", "prune (identical)"},
	})

	code, applied, errOut := runRepoCmd(envFor(f.root, nil), "worktrees", "--prune", "--apply")
	if code != cli.ExitOK {
		t.Fatalf("apply exit = %d, want 0 (stderr %q)", code, errOut)
	}
	if !strings.Contains(applied, "removed .worktrees/parked (identical)") {
		t.Errorf("output should record an identical landing:\n%s", applied)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("a squash-merged worktree should be pruned, stat error %v", err)
	}
	if out := f.git(t, f.root, "branch", "--list", "task/parked"); out != "" {
		t.Errorf("branch task/parked should have been deleted, git said %q", out)
	}
}

// TestWorktreesFromLaneCheckout verifies that running `uta repo worktrees`
// from inside a lane worktree gives sibling lanes and vendor worktrees unique,
// meaningful names instead of collapsing every outside path to ".".
func TestWorktreesFromLaneCheckout(t *testing.T) {
	t.Run("enclosing workstation root", func(t *testing.T) {
		f := newGitFixture(t)
		f.seedRemote(t, "root")
		f.writeRootCheckout(t, "vendor\nvendor/\n.worktrees/\n")
		f.writeCatalog(t, "[group]\n")
		f.git(t, f.root, "add", "platform.toml")
		f.git(t, f.root, "commit", "-q", "-m", "chore: track platform.toml")
		f.git(t, f.root, "push", "-q", "origin", "main")

		f.seedRemote(t, "lib")
		seed := filepath.Join(f.work, "lib-seed")
		writeFile(t, filepath.Join(seed, ".gitignore"), ".worktrees/\n")
		f.git(t, seed, "add", ".gitignore")
		f.git(t, seed, "commit", "-q", "-m", "chore: ignore worktrees")
		f.git(t, seed, "push", "-q", "origin", "main")
		f.cloneVendor(t, "lib")

		libRepo := filepath.Join(f.root, "vendor", "lib")
		mkdir(t, filepath.Join(libRepo, ".worktrees"))
		addWorktree(t, f, libRepo, "feat", "task/feat")

		mkdir(t, filepath.Join(f.root, ".worktrees"))
		laneA := filepath.Join(f.root, ".worktrees", "lane-a")
		laneB := filepath.Join(f.root, ".worktrees", "lane-b")
		f.git(t, f.root, "worktree", "add", "-q", "-b", "task/lane-a", laneA, "main")
		f.git(t, f.root, "worktree", "add", "-q", "-b", "task/lane-b", laneB, "main")
		// Mirror vendor/ into lane-a the way a lane checkout does.
		if err := os.Symlink(filepath.Join(f.root, "vendor"), filepath.Join(laneA, "vendor")); err != nil {
			t.Fatalf("symlink vendor: %v", err)
		}

		t.Setenv("UTA_ROOT", "")
		t.Chdir(laneA)

		code, stdout, stderr := runRepoCmd(envFor("", nil), "worktrees", "--json")
		if code != cli.ExitOK {
			t.Fatalf("worktrees --json exit = %d, want 0 (stderr %q)", code, stderr)
		}
		var rows []struct {
			Repo string `json:"repo"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
			t.Fatalf("decode json: %v\n%s", err, stdout)
		}
		if len(rows) != 3 {
			t.Fatalf("got %d rows, want 3:\n%s", len(rows), stdout)
		}
		names := make(map[string]bool, len(rows))
		for _, row := range rows {
			names[row.Name] = true
		}
		for _, want := range []string{".", ".worktrees/lane-b", "vendor/lib/.worktrees/feat"} {
			if !names[want] {
				t.Errorf("missing expected worktree name %q in %v", want, rows)
			}
		}

		code, pruneOut, pruneErr := runRepoCmd(envFor("", nil), "worktrees", "--prune")
		if code != cli.ExitOK {
			t.Fatalf("worktrees --prune exit = %d, want 0 (stderr %q)", code, pruneErr)
		}
		if !strings.Contains(pruneOut, "would remove .worktrees/lane-b") {
			t.Errorf("prune output should name sibling lane:\n%s", pruneOut)
		}
		if !strings.Contains(pruneOut, "would remove vendor/lib/.worktrees/feat") {
			t.Errorf("prune output should name vendor worktree:\n%s", pruneOut)
		}
		if !strings.Contains(pruneOut, "keep   .: this is the current directory") {
			t.Errorf("prune output should keep current lane:\n%s", pruneOut)
		}
	})

	t.Run("no enclosing workstation root falls back to parent", func(t *testing.T) {
		f := newGitFixture(t)
		parent := filepath.Join(f.work, "repos")
		laneA := filepath.Join(parent, "lane-a")
		laneB := filepath.Join(parent, "lane-b")
		mkdir(t, laneA)
		f.git(t, laneA, "init", "-q", "-b", "main")
		writeFile(t, filepath.Join(laneA, "platform.toml"), "[group]\n")
		f.git(t, laneA, "add", "platform.toml")
		f.git(t, laneA, "commit", "-q", "-m", "base")
		f.git(t, laneA, "worktree", "add", "-q", "-b", "task/lane-b", laneB, "main")

		t.Setenv("UTA_ROOT", "")
		t.Chdir(laneA)

		code, stdout, stderr := runRepoCmd(envFor("", nil), "worktrees", "--all", "--json")
		if code != cli.ExitOK {
			t.Fatalf("worktrees --all --json exit = %d, want 0 (stderr %q)", code, stderr)
		}
		var rows []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
			t.Fatalf("decode json: %v\n%s", err, stdout)
		}
		if len(rows) != 2 {
			t.Fatalf("got %d rows, want 2:\n%s", len(rows), stdout)
		}
		if rows[0].Name != "." || rows[1].Name != "lane-b" {
			t.Errorf("names = [%q, %q], want [\".\", \"lane-b\"]", rows[0].Name, rows[1].Name)
		}
	})
}

// A declined confirmation must leave every worktree and branch in place: the
// question is asked before anything is removed, and "no" is the safe answer.
func TestWorktreesPruneDeclinedRemovesNothing(t *testing.T) {
	f := worktreeFixture(t)
	env := envFor(f.root, nil)
	env.Stdin = strings.NewReader("n")
	env.TerminalFn = func(any) bool { return true }
	env.EnvVar = func(key string) string {
		if key == "UTA_INTERACTIVE" {
			return "1"
		}
		return ""
	}

	code, stdout, stderr := runRepoCmd(env, "worktrees", "--prune", "--apply")
	if code != cli.ExitStop {
		t.Fatalf("exit = %d, want %d (stdout %q stderr %q)", code, cli.ExitStop, stdout, stderr)
	}
	if !strings.Contains(stdout, "would clear") {
		t.Fatalf("stdout = %q, want the listing the question was about", stdout)
	}
	repo := filepath.Join(f.root, "vendor", "main-repo")
	if _, err := os.Stat(filepath.Join(repo, ".worktrees", "landed")); err != nil {
		t.Fatalf("a declined prune removed a worktree: %v", err)
	}
	if out := f.git(t, repo, "branch", "--list", "task/landed"); !strings.Contains(out, "task/landed") {
		t.Fatalf("a declined prune deleted a branch: %q", out)
	}
}

// A [y/N] question accepts only y: Enter is the likeliest stray key, so it takes
// the capital letter and declines like n.
func TestWorktreesPruneEnterDeclines(t *testing.T) {
	f := worktreeFixture(t)
	env := envFor(f.root, nil)
	env.Stdin = strings.NewReader("\r")
	env.TerminalFn = func(any) bool { return true }
	env.EnvVar = func(key string) string {
		if key == "UTA_INTERACTIVE" {
			return "1"
		}
		return ""
	}

	code, _, stderr := runRepoCmd(env, "worktrees", "--prune", "--apply")
	if code != cli.ExitStop {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitStop, stderr)
	}
	repo := filepath.Join(f.root, "vendor", "main-repo")
	if _, err := os.Stat(filepath.Join(repo, ".worktrees", "landed")); err != nil {
		t.Fatalf("Enter removed a worktree: %v", err)
	}
}
