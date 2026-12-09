package gitx_test

import (
	"context"
	"testing"

	"github.com/azusachino/uta/internal/gitx"
	"github.com/azusachino/uta/internal/sys"
)

func TestClientCommitType(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "cat-file", "-t", "abc"),
		Result: sys.Result{Stdout: "commit\n"},
	})
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "cat-file", "-t", "tag1"),
		Result: sys.Result{Stdout: "tag\n"},
	})
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "cat-file", "-t", "missing"),
		Result: sys.Result{ExitCode: 128, Stderr: "fatal: Not a valid object name"},
	})

	c := gitx.New(fake, "/repo")
	ctx := context.Background()

	got, err := c.CommitType(ctx, "abc")
	if err != nil || got != "commit" {
		t.Fatalf("CommitType(abc) = (%q, %v), want (\"commit\", nil)", got, err)
	}
	got, err = c.CommitType(ctx, "tag1")
	if err != nil || got != "tag" {
		t.Fatalf("CommitType(tag1) = (%q, %v), want (\"tag\", nil)", got, err)
	}
	got, err = c.CommitType(ctx, "missing")
	if err == nil || got != "" {
		t.Fatalf("CommitType(missing) = (%q, %v), want (\"\", error)", got, err)
	}
	calls := fake.Calls()
	if len(calls) != 3 || calls[0].Dir != "/repo" {
		t.Fatalf("calls = %+v, want Dir=/repo", calls)
	}
}

func TestClientRevParse(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "rev-parse", "--verify", "HEAD"),
		Result: sys.Result{Stdout: "0123456789abcdef0123456789abcdef01234567\n"},
	})
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "rev-parse", "--verify", "nope"),
		Result: sys.Result{ExitCode: 128},
	})

	c := gitx.New(fake, "/repo")
	ctx := context.Background()

	sha, err := c.RevParse(ctx, "HEAD")
	if err != nil || sha != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("RevParse(HEAD) = (%q, %v)", sha, err)
	}
	sha, err = c.RevParse(ctx, "nope")
	if err == nil || sha != "" {
		t.Fatalf("RevParse(nope) = (%q, %v), want error", sha, err)
	}
}

func TestClientIsAncestor(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "merge-base", "--is-ancestor", "base", "head"),
		Result: sys.Result{ExitCode: 0},
	})
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "merge-base", "--is-ancestor", "other", "head"),
		Result: sys.Result{ExitCode: 1},
	})

	c := gitx.New(fake, "/repo")
	ctx := context.Background()

	ok, err := c.IsAncestor(ctx, "base", "head")
	if err != nil || !ok {
		t.Fatalf("IsAncestor(base, head) = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = c.IsAncestor(ctx, "other", "head")
	if err != nil || ok {
		t.Fatalf("IsAncestor(other, head) = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestClientDiffNames(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "diff", "--no-renames", "--name-only", "-z", "base..head"),
		Result: sys.Result{Stdout: "own/a.ts\x00deny/secret.md\x00"},
	})
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "diff-tree", "--no-renames", "--root", "-m", "--first-parent", "--no-commit-id", "--name-only", "-r", "-z", "head"),
		Result: sys.Result{Stdout: "own/a.ts\x00"},
	})

	c := gitx.New(fake, "/repo")
	ctx := context.Background()

	files, err := c.DiffNames(ctx, "base", "head")
	if err != nil || len(files) != 2 || files[0] != "own/a.ts" || files[1] != "deny/secret.md" {
		t.Fatalf("DiffNames = (%v, %v)", files, err)
	}
	treeFiles, err := c.DiffTreeNames(ctx, "head")
	if err != nil || len(treeFiles) != 1 || treeFiles[0] != "own/a.ts" {
		t.Fatalf("DiffTreeNames = (%v, %v)", treeFiles, err)
	}
}

func TestClientHeadBranch(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "rev-parse", "--abbrev-ref", "HEAD"),
		Result: sys.Result{Stdout: "main\n"},
	})
	c := gitx.New(fake, "/repo")

	branch, err := c.HeadBranch(context.Background())
	if err != nil || branch != "main" {
		t.Fatalf("HeadBranch = (%q, %v), want (main, nil)", branch, err)
	}
}

func TestClientHeadBranchDetached(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand("git", "rev-parse", "--abbrev-ref", "HEAD"),
		Result: sys.Result{Stdout: "HEAD\n"},
	})
	c := gitx.New(fake, "/repo")

	branch, err := c.HeadBranch(context.Background())
	if err != nil || branch != "" {
		t.Fatalf("HeadBranch = (%q, %v), want (\"\", nil) for a detached head", branch, err)
	}
}

func TestClientWorktreeCounts(t *testing.T) {
	cases := []struct {
		name          string
		porcelain     string
		wantChanged   int
		wantUntracked int
	}{
		{name: "clean", porcelain: "", wantChanged: 0, wantUntracked: 0},
		{name: "tracked only", porcelain: " M a.txt\nM  b.txt\n", wantChanged: 2},
		{name: "untracked only", porcelain: "?? scratch.txt\n", wantUntracked: 1},
		{name: "both, trailing newline and blank lines", porcelain: " M a.txt\n?? one.txt\n?? two.txt\n\n", wantChanged: 1, wantUntracked: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &sys.FakeRunner{}
			fake.Add(sys.Stub{
				Match:  sys.OnCommand("git", "status", "--porcelain"),
				Result: sys.Result{Stdout: tc.porcelain},
			})
			c := gitx.New(fake, "/repo")
			changed, untracked, err := c.WorktreeCounts(context.Background())
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if changed != tc.wantChanged || untracked != tc.wantUntracked {
				t.Fatalf("WorktreeCounts = (%d, %d), want (%d, %d)", changed, untracked, tc.wantChanged, tc.wantUntracked)
			}
		})
	}
}

func TestClientUpstreamCounts(t *testing.T) {
	t.Run("ahead and behind", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("git", "rev-list", "--left-right", "--count", "@{u}...HEAD"),
			Result: sys.Result{Stdout: "1\t2\n"},
		})
		behind, ahead, tracked, err := gitx.New(fake, "/repo").UpstreamCounts(context.Background())
		if err != nil || behind != 1 || ahead != 2 || !tracked {
			t.Fatalf("UpstreamCounts = (%d, %d, %v, %v), want (1, 2, true, nil)", behind, ahead, tracked, err)
		}
	})

	t.Run("no upstream is not an error", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("git", "rev-list", "--left-right", "--count", "@{u}...HEAD"),
			Result: sys.Result{ExitCode: 128, Stderr: "fatal: no upstream configured for branch"},
		})
		behind, ahead, tracked, err := gitx.New(fake, "/repo").UpstreamCounts(context.Background())
		if err != nil || behind != 0 || ahead != 0 || tracked {
			t.Fatalf("UpstreamCounts = (%d, %d, %v, %v), want (0, 0, false, nil)", behind, ahead, tracked, err)
		}
	})
}

func TestClientCheckoutFreshness(t *testing.T) {
	ctx := context.Background()

	t.Run("current checkout", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--abbrev-ref", "HEAD"), Result: sys.Result{Stdout: "main\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--verify", "HEAD"), Result: sys.Result{Stdout: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--is-shallow-repository"), Result: sys.Result{Stdout: "false\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-list", "--count", "HEAD..origin/main"), Result: sys.Result{Stdout: "0\n"}})

		got := gitx.New(fake, "/repo").CheckoutFreshness(ctx)
		if !got.Known || got.Branch != "main" || got.Behind != 0 || got.Head != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("behind origin/main", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--abbrev-ref", "HEAD"), Result: sys.Result{Stdout: "main\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--verify", "HEAD"), Result: sys.Result{Stdout: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--is-shallow-repository"), Result: sys.Result{Stdout: "false\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-list", "--count", "HEAD..origin/main"), Result: sys.Result{Stdout: "10\n"}})

		got := gitx.New(fake, "/repo").CheckoutFreshness(ctx)
		if !got.Known || got.Branch != "main" || got.Behind != 10 {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("shallow clone reports unknown", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--abbrev-ref", "HEAD"), Result: sys.Result{Stdout: "main\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--verify", "HEAD"), Result: sys.Result{Stdout: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--is-shallow-repository"), Result: sys.Result{Stdout: "true\n"}})

		got := gitx.New(fake, "/repo").CheckoutFreshness(ctx)
		if got.Known || got.Branch != "main" {
			t.Fatalf("got = %+v, want Known=false", got)
		}
	})

	t.Run("missing origin/main reports unknown", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--abbrev-ref", "HEAD"), Result: sys.Result{Stdout: "main\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--verify", "HEAD"), Result: sys.Result{Stdout: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-parse", "--is-shallow-repository"), Result: sys.Result{Stdout: "false\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("git", "rev-list", "--count", "HEAD..origin/main"), Result: sys.Result{ExitCode: 128}})

		got := gitx.New(fake, "/repo").CheckoutFreshness(ctx)
		if got.Known || got.Branch != "main" {
			t.Fatalf("got = %+v, want Known=false", got)
		}
	})
}
