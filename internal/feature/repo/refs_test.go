package repo_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
)

const refsCatalog = `
[repo.notread]
url = "git@github.com:fixture/notread.git"
branch = "main"
gist = "The refs verb never reads the repository table."
class = "secret"

[ref.ref-one]
url = "{{REMOTES}}/ref-one.git"
gist = "Already cloned and current."
category = "shelf"
domain = "alpha"

[ref.ref-two]
url = "{{REMOTES}}/ref-two.git"
gist = "Already cloned, now stale."
category = "shelf"
domain = "alpha"

[ref.ref-three]
url = "{{REMOTES}}/ref-three.git"
gist = "Never cloned."
category = "other"
`

// refsFixture is a reference shelf with one current clone, one stale clone and
// one entry that was never cloned. The catalog's [repo.notread] entry carries
// an invalid class on purpose: a refs run must not read the repository table.
func refsFixture(t *testing.T) *gitFixture {
	t.Helper()
	f := newGitFixture(t)
	for _, name := range []string{"ref-one", "ref-two", "ref-three"} {
		f.seedRemote(t, name)
	}
	for _, dir := range []string{"shelf", "other"} {
		if err := os.MkdirAll(filepath.Join(f.root, "refs", dir), 0o755); err != nil {
			t.Fatalf("mkdir refs/%s: %v", dir, err)
		}
	}
	f.writeCatalog(t, refsCatalog)
	f.git(t, f.root, "clone", "-q", "--depth", "1", f.remotePath("ref-one"), filepath.Join(f.root, "refs", "shelf", "ref-one"))
	f.git(t, f.root, "clone", "-q", "--depth", "1", f.remotePath("ref-two"), filepath.Join(f.root, "refs", "shelf", "ref-two"))
	f.advanceRemote(t, "ref-two")
	return f
}

// refLine is one expected refs report row: the reference and what happened to it.
type refLine struct {
	entry  string
	result string
}

func checkRefRows(t *testing.T, stdout string, want []refLine) {
	t.Helper()
	got := tableRows(stdout)
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d:\n%s", len(got), len(want), stdout)
	}
	for i, line := range want {
		if len(got[i]) < 2 || got[i][0] != line.entry || got[i][1] != line.result {
			t.Errorf("row %d = %q, want [%s %s]", i, got[i], line.entry, line.result)
		}
	}
}

func TestRefs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    []refLine
		code    int
		wantErr string
		setup   func(t *testing.T, f *gitFixture)
	}{
		{
			name: "every reference is refreshed in place or cloned",
			want: []refLine{
				{"ref-one", "unchanged"},
				{"ref-two", "updated"},
				{"ref-three", "cloned"},
			},
		},
		{
			name: "a category narrows the shelf",
			args: []string{"-c", "shelf"},
			want: []refLine{
				{"ref-one", "unchanged"},
				{"ref-two", "updated"},
			},
		},
		{
			name: "a domain narrows the shelf",
			args: []string{"-d", "other"},
			want: []refLine{
				{"ref-three", "cloned"},
			},
		},
		{
			name: "a name selects one reference",
			args: []string{"ref-two"},
			want: []refLine{
				{"ref-two", "updated"},
			},
		},
		{
			name: "an unknown name fails",
			args: []string{"nosuchref"},
			code: cli.ExitFail,
		},
		{
			name:    "an unknown category lists the known ones",
			args:    []string{"-c", "nope"},
			code:    cli.ExitFail,
			wantErr: "unknown category 'nope'",
		},
		{
			name:    "an unknown domain lists the known ones",
			args:    []string{"-d", "nope"},
			code:    cli.ExitFail,
			wantErr: "unknown domain 'nope'",
		},
		{
			name: "reset re-clones every selected reference",
			args: []string{"--reset"},
			want: []refLine{
				{"ref-one", "re-cloned"},
				{"ref-two", "re-cloned"},
				{"ref-three", "cloned"},
			},
		},
		{
			name: "a directory that is not a clone is refused",
			setup: func(t *testing.T, f *gitFixture) {
				dir := filepath.Join(f.root, "refs", "other", "ref-three")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("not a clone\n"), 0o644); err != nil {
					t.Fatalf("write note: %v", err)
				}
			},
			args:    []string{"ref-three"},
			code:    cli.ExitFail,
			wantErr: "failed: ref-three",
			want: []refLine{
				{"ref-three", "failed: existing path is not a clone -- inspect before using --reset"},
			},
		},
		{
			name: "reset replaces a directory that is not a clone",
			setup: func(t *testing.T, f *gitFixture) {
				dir := filepath.Join(f.root, "refs", "other", "ref-three")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("not a clone\n"), 0o644); err != nil {
					t.Fatalf("write note: %v", err)
				}
			},
			args: []string{"ref-three", "--reset"},
			want: []refLine{
				{"ref-three", "re-cloned"},
			},
		},
		{
			name: "a symlinked reference path is refused",
			setup: func(t *testing.T, f *gitFixture) {
				if err := os.Symlink(f.work, filepath.Join(f.root, "refs", "other", "ref-three")); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			},
			args:    []string{"ref-three"},
			code:    cli.ExitFail,
			wantErr: "failed: ref-three",
			want: []refLine{
				{"ref-three", "failed: reference path is a symlink -- inspect it manually"},
			},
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
			f := refsFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			code, stdout, stderr := runRepoCmd(envFor(f.root, nil), append([]string{"refs"}, tc.args...)...)
			if code != tc.code {
				t.Fatalf("exit = %d, want %d (stdout %q stderr %q)", code, tc.code, stdout, stderr)
			}
			if tc.wantErr != "" && !strings.Contains(stderr, tc.wantErr) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr, tc.wantErr)
			}
			if len(tc.want) > 0 {
				checkRefRows(t, stdout, tc.want)
			}
		})
	}
}

func TestRefsRefreshKeepsTheClone(t *testing.T) {
	f := refsFixture(t)
	oldHead := f.git(t, filepath.Join(f.root, "refs", "shelf", "ref-two"), "rev-parse", "HEAD")

	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "refs", "ref-two")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d (stdout %q stderr %q)", code, stdout, stderr)
	}

	path := filepath.Join(f.root, "refs", "shelf", "ref-two")
	newHead := f.git(t, path, "rev-parse", "HEAD")
	want := f.git(t, f.remotePath("ref-two"), "rev-parse", "refs/heads/main")
	if newHead != want {
		t.Fatalf("HEAD = %s, want the remote's %s", newHead, want)
	}
	if oldHead == newHead {
		t.Fatal("the stale clone was reported as updated but its HEAD did not move")
	}
	// A refresh is not a re-clone: the same .git directory must survive.
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		t.Fatalf("refresh lost the clone: %v", err)
	}
}

// TestRefsPartialCloneIsSwept covers the wreckage rule: a directory a failed
// clone wrote and left without .git is this run's own, so it goes; a directory
// holding .git from a failure of its own is a real clone and stays; and anything
// a ceiling killed goes too, because a kill leaves a repository that never
// finished.
func TestRefsPartialCloneIsSwept(t *testing.T) {
	cases := []struct {
		name     string
		writeG   bool // the clone wrote .git before it failed
		timedOut bool // the failure was the ceiling killing it
		wantRow  refLine
		wantGone bool
	}{
		{
			name:     "a directory without .git is swept",
			wantRow:  refLine{"ref-three", "failed: clone: 128"},
			wantGone: true,
		},
		{
			name:    "a directory holding .git is a clone and stays",
			writeG:  true,
			wantRow: refLine{"ref-three", "failed: clone: 128"},
		},
		{
			name:     "a clone the ceiling killed is swept even though it holds .git",
			writeG:   true,
			timedOut: true,
			wantRow:  refLine{"ref-three", "failed: clone: timed out"},
			wantGone: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := refsFixture(t)
			target := filepath.Join(f.root, "refs", "other", "ref-three")
			fake := &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				// refs clones with a path relative to the workstation root.
				dest := filepath.Join(cmd.Dir, cmd.Args[len(cmd.Args)-1])
				if err := os.MkdirAll(dest, 0o755); err != nil {
					return sys.Result{}, err
				}
				if tc.writeG {
					if err := os.MkdirAll(filepath.Join(dest, ".git"), 0o755); err != nil {
						return sys.Result{}, err
					}
				}
				return sys.Result{ExitCode: 128, TimedOut: tc.timedOut}, nil
			}}

			code, stdout, stderr := runRepoCmd(envFor(f.root, fake), "refs", "ref-three")
			if code != cli.ExitFail {
				t.Fatalf("exit = %d, want %d (stdout %q stderr %q)", code, cli.ExitFail, stdout, stderr)
			}
			checkRefRows(t, stdout, []refLine{tc.wantRow})

			_, err := os.Lstat(target)
			switch {
			case tc.wantGone && !os.IsNotExist(err):
				t.Fatalf("partial clone survived at %s: %v", target, err)
			case !tc.wantGone && err != nil:
				t.Fatalf("a directory holding .git was removed: %v", err)
			}
		})
	}
}
