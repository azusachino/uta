package repo_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

// gitFixture is a throwaway workstation made of local bare repositories: no test
// reads the live platform.toml, the network, or another checkout.
type gitFixture struct {
	root    string
	remotes string
	work    string
}

func newGitFixture(t *testing.T) *gitFixture {
	t.Helper()
	base := t.TempDir()
	f := &gitFixture{
		root:    filepath.Join(base, "workspace"),
		remotes: filepath.Join(base, "remotes"),
		work:    filepath.Join(base, "work"),
	}
	for _, dir := range []string{f.root, f.remotes, f.work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	return f
}

// gitEnv pins identity and timestamps so a fixture's commits are reproducible.
var gitEnv = []string{
	"GIT_AUTHOR_DATE=2000-01-01T00:00:00 +0000",
	"GIT_COMMITTER_DATE=2000-01-01T00:00:00 +0000",
	"GIT_CONFIG_GLOBAL=/dev/null",
	"GIT_CONFIG_SYSTEM=/dev/null",
}

func (f *gitFixture) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	argv := append([]string{"-c", "user.name=Parity", "-c", "user.email=parity@example.com"}, args...)
	cmd := exec.Command("git", argv...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// seedRemote creates one bare remote holding a single commit on main.
func (f *gitFixture) seedRemote(t *testing.T, name string) {
	t.Helper()
	bare := filepath.Join(f.remotes, name+".git")
	seed := filepath.Join(f.work, name+"-seed")
	f.git(t, f.remotes, "init", "-q", "--bare", bare)
	f.git(t, f.work, "clone", "-q", bare, seed)
	f.git(t, seed, "checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "f.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatalf("write f.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	f.git(t, seed, "add", "-A")
	f.git(t, seed, "commit", "-q", "-m", "feat: init "+name)
	f.git(t, seed, "push", "-q", "-u", "origin", "main")
	f.git(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
}

// remotePath is the clone URL a fixture catalog uses for a remote.
func (f *gitFixture) remotePath(name string) string {
	return filepath.Join(f.remotes, name+".git")
}

// cloneVendor clones a remote into vendor/<name> the way `uta repo sync` would.
func (f *gitFixture) cloneVendor(t *testing.T, name string) {
	t.Helper()
	f.git(t, f.root, "clone", "-q", f.remotePath(name), filepath.Join(f.root, "vendor", name))
}

// advanceRemote adds a commit to the remote, as another machine would.
func (f *gitFixture) advanceRemote(t *testing.T, name string) {
	t.Helper()
	seed := filepath.Join(f.work, name+"-seed")
	if err := os.WriteFile(filepath.Join(seed, "f.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatalf("write f.txt: %v", err)
	}
	f.git(t, seed, "commit", "-q", "-am", "feat: advance "+name)
	f.git(t, seed, "push", "-q", "origin", "main")
}

func (f *gitFixture) writeCatalog(t *testing.T, catalog string) {
	t.Helper()
	body := strings.ReplaceAll(catalog, "{{REMOTES}}", f.remotes)
	if err := os.WriteFile(filepath.Join(f.root, "platform.toml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write platform.toml: %v", err)
	}
}

// writeRootCheckout makes the fixture root a git checkout of its own origin,
// with the fixture files ignored so the worktree starts clean.
func (f *gitFixture) writeRootCheckout(t *testing.T, names string) {
	t.Helper()
	seed := filepath.Join(f.work, "root-seed")
	ignore := filepath.Join(seed, ".gitignore")
	if err := os.WriteFile(ignore, []byte(names), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	f.git(t, seed, "add", ".gitignore")
	f.git(t, seed, "commit", "-q", "-m", "chore: ignore fixtures")
	f.git(t, seed, "push", "-q", "origin", "main")

	bare := f.remotes + "/root.git"
	f.git(t, f.root, "init", "-q")
	f.git(t, f.root, "remote", "add", "origin", bare)
	f.git(t, f.root, "fetch", "-q", "origin", "main")
	f.git(t, f.root, "checkout", "-q", "-B", "main", "origin/main")
	f.git(t, f.root, "branch", "-q", "--set-upstream-to=origin/main", "main")
}

// tableRows parses a rendered table into its cells: the header and dash lines
// are dropped, and cells are separated by the renderer's two-space padding.
func tableRows(text string) [][]string {
	splitter := regexp.MustCompile(`\s{2,}`)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) < 2 {
		return nil
	}
	rows := make([][]string, 0, len(lines)-2)
	for _, line := range lines[2:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		rows = append(rows, splitter.Split(strings.TrimRight(line, " "), -1))
	}
	return rows
}

// syncLine is one expected report row.
type syncLine struct {
	entry  string
	branch string
	result string
}

func checkRows(t *testing.T, stdout string, want []syncLine) {
	t.Helper()
	got := tableRows(stdout)
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d:\n%s", len(got), len(want), stdout)
	}
	for i, line := range want {
		if len(got[i]) < 3 {
			t.Fatalf("row %d has %d cells: %q", i, len(got[i]), got[i])
		}
		if got[i][0] != line.entry || got[i][1] != line.branch || got[i][2] != line.result {
			t.Errorf("row %d = %q, want [%s %s %s]", i, got[i], line.entry, line.branch, line.result)
		}
	}
}

const syncCatalog = `
[repo.insync]
url = "{{REMOTES}}/insync.git"
branch = "main"
gist = "In sync."

[repo.behind]
url = "{{REMOTES}}/behind.git"
branch = "main"
gist = "One behind."

[repo.ahead]
url = "{{REMOTES}}/ahead.git"
branch = "main"
gist = "One ahead."

[repo.diverged]
url = "{{REMOTES}}/diverged.git"
branch = "main"
gist = "Both ways."

[repo.dirty]
url = "{{REMOTES}}/dirty.git"
branch = "main"
gist = "Mid-edit."

[repo.missing]
url = "{{REMOTES}}/missing.git"
branch = "main"
gist = "Never cloned."

[repo.otherbranch]
url = "{{REMOTES}}/otherbranch.git"
branch = "main"
gist = "On a feature branch with unique commits."

[repo.mergedbranch]
url = "{{REMOTES}}/mergedbranch.git"
branch = "main"
gist = "On a merged feature branch."

[repo.detached]
url = "{{REMOTES}}/detached.git"
branch = "main"
gist = "Off a branch."

[repo.untracked]
url = "{{REMOTES}}/untracked.git"
branch = "main"
gist = "Scratch file only."

[repo.badurl]
url = "http://example.com/badurl.git"
branch = "main"
gist = "A transport the catalog refuses."

[group]
pair = ["behind", "insync"]
`

// smallSyncCatalog is the two-entry catalogue the selection cases use, so a
// narrowing case does not also clone entries it never mentions.
const smallSyncCatalog = `
[repo.insync]
url = "{{REMOTES}}/insync.git"
branch = "main"
gist = "In sync."

[repo.behind]
url = "{{REMOTES}}/behind.git"
branch = "main"
gist = "One behind."

[group]
pair = ["behind", "insync"]
`

// syncStates builds the catalogue every sync case starts from: one entry per
// state the command has to tell apart, all of them local.
func syncStates(t *testing.T) *gitFixture {
	t.Helper()
	f := newGitFixture(t)
	names := []string{"insync", "behind", "ahead", "diverged", "dirty", "missing", "otherbranch", "mergedbranch", "detached", "untracked", "root"}
	for _, name := range names {
		f.seedRemote(t, name)
	}
	f.writeRootCheckout(t, "vendor/\nrefs/\nplatform.toml\n")
	f.writeCatalog(t, syncCatalog)

	f.cloneVendor(t, "insync")
	f.cloneVendor(t, "behind")
	f.cloneVendor(t, "ahead")
	f.cloneVendor(t, "diverged")
	f.cloneVendor(t, "dirty")
	f.cloneVendor(t, "otherbranch")
	f.cloneVendor(t, "mergedbranch")
	f.cloneVendor(t, "detached")
	f.cloneVendor(t, "untracked")

	f.advanceRemote(t, "behind")

	ahead := filepath.Join(f.root, "vendor", "ahead")
	if err := os.WriteFile(filepath.Join(ahead, "f.txt"), []byte("ahead\n"), 0o644); err != nil {
		t.Fatalf("write ahead: %v", err)
	}
	f.git(t, ahead, "commit", "-q", "-am", "feat: local work")

	diverged := filepath.Join(f.root, "vendor", "diverged")
	if err := os.WriteFile(filepath.Join(diverged, "f.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatalf("write diverged: %v", err)
	}
	f.git(t, diverged, "commit", "-q", "-am", "feat: local work")
	f.advanceRemote(t, "diverged")

	if err := os.WriteFile(filepath.Join(f.root, "vendor", "dirty", "f.txt"), []byte("one\nedit\n"), 0o644); err != nil {
		t.Fatalf("write dirty: %v", err)
	}

	other := filepath.Join(f.root, "vendor", "otherbranch")
	f.git(t, other, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(other, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatalf("write feature: %v", err)
	}
	f.git(t, other, "add", "-A")
	f.git(t, other, "commit", "-q", "-m", "feat: unfinished")

	merged := filepath.Join(f.root, "vendor", "mergedbranch")
	f.git(t, merged, "checkout", "-q", "-b", "feature2")
	if err := os.WriteFile(filepath.Join(merged, "merged.txt"), []byte("merged\n"), 0o644); err != nil {
		t.Fatalf("write merged: %v", err)
	}
	f.git(t, merged, "add", "-A")
	f.git(t, merged, "commit", "-q", "-m", "feat: finished")
	f.git(t, merged, "checkout", "-q", "main")
	f.git(t, merged, "merge", "-q", "--no-ff", "-m", "merge feature2", "feature2")
	f.git(t, merged, "checkout", "-q", "feature2")

	f.git(t, filepath.Join(f.root, "vendor", "detached"), "checkout", "-q", "--detach", "HEAD")

	if err := os.WriteFile(filepath.Join(f.root, "vendor", "untracked", "scratch.txt"), []byte("scratch\n"), 0o644); err != nil {
		t.Fatalf("write scratch: %v", err)
	}
	return f
}

func TestSyncStates(t *testing.T) {
	f := syncStates(t)
	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "sync")
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitFail, stderr)
	}
	checkRows(t, stdout, []syncLine{
		{"workspace", "main", "up to date"},
		{"insync", "main", "up to date"},
		{"behind", "main", "updated"},
		{"ahead", "main", "up to date (ahead of upstream by 1 commit(s))"},
		{"diverged", "main", "skipped: diverged from upstream"},
		{"dirty", "main", "skipped: 1 uncommitted change(s)"},
		{"missing", "main", "cloned"},
		{"otherbranch", "feature", "skipped: on feature, not main"},
		{"mergedbranch", "main", "up to date (ahead of upstream by 2 commit(s)) (returned from merged feature2)"},
		{"detached", "main", "up to date (returned from detached HEAD)"},
		{"untracked", "main", "up to date, 1 untracked"},
		{"badurl", "main", "failed: Git source must use SSH or an explicit local path"},
	})

	// The clone and the fast-forward are the whole point: check the checkouts,
	// not just the report.
	if _, err := os.Stat(filepath.Join(f.root, "vendor", "missing", ".git")); err != nil {
		t.Fatalf("missing entry was not cloned: %v", err)
	}
	if got := f.git(t, filepath.Join(f.root, "vendor", "behind"), "rev-parse", "HEAD"); got != f.git(t, f.remotes+"/behind.git", "rev-parse", "refs/heads/main") {
		t.Fatalf("behind was not fast-forwarded: %s", got)
	}
	if got := f.git(t, filepath.Join(f.root, "vendor", "dirty"), "status", "--porcelain"); got == "" {
		t.Fatal("dirty entry lost its edit")
	}
	if got := f.git(t, filepath.Join(f.root, "vendor", "otherbranch"), "rev-parse", "--abbrev-ref", "HEAD"); got != "feature" {
		t.Fatalf("otherbranch moved to %s, want feature", got)
	}
}

func TestSyncSelectionAndRoot(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		want  []syncLine
		code  int
		setup func(t *testing.T, f *gitFixture)
	}{
		{
			name: "names narrow the run and leave the root alone",
			args: []string{"insync", "behind"},
			want: []syncLine{
				{"insync", "main", "up to date"},
				{"behind", "main", "updated"},
			},
		},
		{
			name: "a group selects its members in catalog order",
			args: []string{"-g", "pair"},
			want: []syncLine{
				{"behind", "main", "updated"},
				{"insync", "main", "up to date"},
			},
		},
		{
			name: "--with-root adds the workstation to a scoped run",
			args: []string{"--with-root", "insync"},
			want: []syncLine{
				{"workspace", "main", "up to date"},
				{"insync", "main", "up to date"},
			},
		},
		{
			name: "--no-root drops it from a full run",
			args: []string{"--no-root", "insync"},
			want: []syncLine{
				{"insync", "main", "up to date"},
			},
		},
		{
			name: "a dirty workstation is left alone",
			args: []string{"--with-root", "insync"},
			setup: func(t *testing.T, f *gitFixture) {
				if err := os.WriteFile(filepath.Join(f.root, ".gitignore"), []byte("vendor/\n"), 0o644); err != nil {
					t.Fatalf("write .gitignore: %v", err)
				}
			},
			want: []syncLine{
				{"workspace", "main", "skipped: 1 uncommitted change(s)"},
				{"insync", "main", "up to date"},
			},
		},
		{
			name: "a workstation behind its upstream is updated",
			args: []string{"--with-root", "insync"},
			setup: func(t *testing.T, f *gitFixture) {
				f.advanceRemote(t, "root")
			},
			want: []syncLine{
				{"workspace", "main", "updated"},
				{"insync", "main", "up to date"},
			},
		},
		{
			name: "a workstation off main is left alone",
			args: []string{"--with-root", "insync"},
			setup: func(t *testing.T, f *gitFixture) {
				f.git(t, f.root, "checkout", "-q", "-b", "side")
			},
			want: []syncLine{
				{"workspace", "side", "skipped: on side, not main"},
				{"insync", "main", "up to date"},
			},
		},
		{
			name: "a workstation with no upstream is left alone",
			args: []string{"--with-root", "insync"},
			setup: func(t *testing.T, f *gitFixture) {
				f.git(t, f.root, "branch", "-q", "--unset-upstream")
			},
			want: []syncLine{
				{"workspace", "main", "skipped: no upstream configured"},
				{"insync", "main", "up to date"},
			},
		},
		{
			name: "a workstation that is not a repository is skipped",
			args: []string{"--with-root", "insync"},
			setup: func(t *testing.T, f *gitFixture) {
				if err := os.RemoveAll(filepath.Join(f.root, ".git")); err != nil {
					t.Fatalf("remove .git: %v", err)
				}
			},
			want: []syncLine{
				{"workspace", "unknown", "skipped: not a git repository"},
				{"insync", "main", "up to date"},
			},
		},
		{
			name: "an unknown name is a selection failure",
			args: []string{"nosuchen"},
			code: cli.ExitFail,
		},
		{
			name: "group and names together are refused",
			args: []string{"-g", "pair", "insync"},
			code: cli.ExitFail,
		},
		{
			name: "a worker count below one is a usage error",
			args: []string{"-j", "0"},
			code: cli.ExitUsage,
		},
		{
			name: "a worker count that is not a number is a usage error",
			args: []string{"-j", "abc"},
			code: cli.ExitUsage,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newGitFixture(t)
			for _, name := range []string{"insync", "behind", "root"} {
				f.seedRemote(t, name)
			}
			f.writeRootCheckout(t, "vendor/\nrefs/\nplatform.toml\n")
			f.writeCatalog(t, smallSyncCatalog)
			f.cloneVendor(t, "insync")
			f.cloneVendor(t, "behind")
			f.advanceRemote(t, "behind")
			if tc.setup != nil {
				tc.setup(t, f)
			}

			code, stdout, stderr := runRepoCmd(envFor(f.root, nil), append([]string{"sync"}, tc.args...)...)
			if code != tc.code {
				t.Fatalf("exit = %d, want %d (stderr %q)", code, tc.code, stderr)
			}
			if tc.code != cli.ExitOK {
				return
			}
			checkRows(t, stdout, tc.want)
		})
	}
}
