package repo_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/feature/repo"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

// fixture writes a catalog into a fresh temp root and creates the listed
// checkout directories inside it, so no test reads the live workstation.
func fixture(t *testing.T, catalog string, checkouts ...string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "platform.toml"), []byte(catalog), 0o644); err != nil {
		t.Fatalf("write platform.toml: %v", err)
	}
	for _, rel := range checkouts {
		if err := os.MkdirAll(filepath.Join(root, rel, ".git"), 0o755); err != nil {
			t.Fatalf("create checkout %s: %v", rel, err)
		}
	}
	return root
}

// runRepoCmd executes one `uta repo` invocation and returns its exit code and
// both streams, mirroring how internal/app maps errors to exit codes.
func runRepoCmd(env *cli.Env, args ...string) (code int, stdout, stderr string) {
	var outBuf, errBuf bytes.Buffer
	if env.Stdout == nil {
		env.Stdout = &outBuf
	}
	if env.Stderr == nil {
		env.Stderr = &errBuf
	}
	if env.Runner == nil {
		env.Runner = sys.ExecRunner{}
	}
	root := &cobra.Command{
		Use:           "uta",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	root.AddCommand(repo.Command(env))
	root.SetArgs(append([]string{"repo"}, args...))

	err := root.ExecuteContext(context.Background())
	if err == nil {
		return cli.ExitOK, bufferString(env.Stdout), bufferString(env.Stderr)
	}
	var ee *cli.ExitError
	if errors.As(err, &ee) {
		if ee.Error() != "" {
			fmt.Fprintf(env.Stderr, "uta: %v\n", ee)
		}
		return ee.Code, bufferString(env.Stdout), bufferString(env.Stderr)
	}
	return cli.ExitUsage, bufferString(env.Stdout), bufferString(env.Stderr)
}

func bufferString(w io.Writer) string {
	if b, ok := w.(*bytes.Buffer); ok {
		return b.String()
	}
	return ""
}

func envFor(root string, runner sys.Runner) *cli.Env {
	return &cli.Env{RootDir: root, Runner: runner}
}

const catalog = `
[repo.zeta]
url = "git@github.com:fixture/zeta.git"
branch = "main"
gist = "Third in the file."
stack = ["Go", "Make"]

[repo.alpha]
url = "git@github.com:fixture/alpha.git"
branch = "trunk"
class = "personal"
gist = "Second in the file."

[repo.mid]
url = "git@github.com:fixture/mid.git"
branch = "main"
gist = "First in the file."

[group]
pair = ["alpha", "zeta"]

[ref.zeta-ref]
url = "https://github.com/fixture/zeta-ref.git"
gist = "Second reference."
category = "shelf"
domain = "second"

[ref.alpha-ref]
url = "https://github.com/fixture/alpha-ref.git"
gist = "First reference."
category = "shelf"
domain = "first"

[ref.loose-ref]
url = "https://github.com/fixture/loose-ref.git"
gist = "No category at all."
`

func TestLs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		clones  []string
		want    string
		wantErr string
		code    int
	}{
		{
			name:   "every entry in document order with the vendored mark",
			args:   nil,
			clones: []string{"vendor/zeta", "vendor/alpha"},
			want: "" +
				"  zeta  [main]\n" +
				"    Third in the file.\n" +
				"    stack: Go | Make\n" +
				"  alpha  [trunk]\n" +
				"    Second in the file.\n" +
				"- mid  [main]\n" +
				"    First in the file.\n",
		},
		{
			name:   "names keep the order given",
			args:   []string{"mid", "zeta"},
			clones: []string{"vendor/mid", "vendor/zeta"},
			want: "" +
				"  mid  [main]\n" +
				"    First in the file.\n" +
				"  zeta  [main]\n" +
				"    Third in the file.\n" +
				"    stack: Go | Make\n",
		},
		{
			name:   "a group selects its members",
			args:   []string{"-g", "pair"},
			clones: []string{"vendor/zeta", "vendor/alpha"},
			want: "" +
				"  alpha  [trunk]\n" +
				"    Second in the file.\n" +
				"  zeta  [main]\n" +
				"    Third in the file.\n" +
				"    stack: Go | Make\n",
		},
		{
			name:   "refs group by domain with the clone mark and a blank line per domain",
			args:   []string{"--refs"},
			clones: []string{"refs/shelf/alpha-ref"},
			want: "" +
				"first  (1)\n" +
				"    alpha-ref\n" +
				"      First reference.\n" +
				"\n" +
				"second  (1)\n" +
				"  - zeta-ref\n" +
				"      Second reference.\n" +
				"\n" +
				"uncategorised  (1)\n" +
				"  - loose-ref\n" +
				"      No category at all.\n" +
				"\n",
		},
		{
			name:   "a domain narrows the refs",
			args:   []string{"--refs", "-d", "second"},
			clones: []string{"refs/shelf/zeta-ref"},
			want: "" +
				"second  (1)\n" +
				"    zeta-ref\n" +
				"      Second reference.\n" +
				"\n",
		},
		{
			name:    "an unknown domain lists the known ones in display order",
			args:    []string{"--refs", "-d", "nope"},
			code:    cli.ExitFail,
			wantErr: "uta: unknown domain 'nope'. known: first, second, uncategorised\n",
		},
		{
			name:    "an unknown name is a selection failure",
			args:    []string{"nope"},
			code:    cli.ExitFail,
			wantErr: "uta: not in platform.toml: nope\n",
		},
		{
			name:    "group and names together are refused",
			args:    []string{"-g", "pair", "alpha"},
			code:    cli.ExitFail,
			wantErr: "uta: choose either GROUP or NAMES, not both\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, catalog, tc.clones...)
			code, stdout, stderr := runRepoCmd(envFor(root, nil), append([]string{"ls"}, tc.args...)...)
			wantCode := tc.code
			if wantCode == 0 {
				wantCode = cli.ExitOK
			}
			if code != wantCode {
				t.Fatalf("exit = %d, want %d (stderr %q)", code, wantCode, stderr)
			}
			if stdout != tc.want {
				t.Fatalf("stdout =\n%q\nwant\n%q", stdout, tc.want)
			}
			if tc.wantErr != "" && stderr != tc.wantErr {
				t.Fatalf("stderr = %q, want %q", stderr, tc.wantErr)
			}
		})
	}
}

// gitStub scripts one checkout's git reads for the status tests.
type gitStub struct {
	branch  string // "" means a detached HEAD
	status  string // `git status --porcelain` output
	counts  string // `git rev-list --left-right --count @{u}...HEAD` output
	noUpstr bool   // exit 128 from rev-list, i.e. no upstream branch
}

// gitHandler answers NUM git reads by working directory.
func gitHandler(stubs map[string]gitStub) func(context.Context, sys.Cmd) (sys.Result, error) {
	return func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		stub, ok := stubs[filepath.Base(cmd.Dir)]
		if !ok {
			return sys.Result{}, fmt.Errorf("unexpected dir %s", cmd.Dir)
		}
		switch strings.Join(cmd.Args, " ") {
		case "rev-parse --abbrev-ref HEAD":
			if stub.branch == "" {
				return sys.Result{Stdout: "HEAD\n"}, nil
			}
			return sys.Result{Stdout: stub.branch + "\n"}, nil
		case "status --porcelain":
			return sys.Result{Stdout: stub.status}, nil
		case "rev-list --left-right --count @{u}...HEAD":
			if stub.noUpstr {
				return sys.Result{ExitCode: 128, Stderr: "fatal: no upstream configured"}, nil
			}
			return sys.Result{Stdout: stub.counts}, nil
		}
		return sys.Result{}, fmt.Errorf("unexpected git args %v", cmd.Args)
	}
}

func TestStatus(t *testing.T) {
	const statusCatalog = `
[repo.clean]
url = "git@github.com:fixture/clean.git"
branch = "main"
gist = "In sync."

[repo.drift]
url = "git@github.com:fixture/drift.git"
branch = "main"
gist = "Both ways."

[repo.dirty]
url = "git@github.com:fixture/dirty.git"
branch = "main"
gist = "Mid-edit."

[repo.detached]
url = "git@github.com:fixture/detached.git"
branch = "main"
gist = "Off a branch."

[repo.missing]
url = "git@github.com:fixture/missing.git"
branch = "main"
gist = "Never cloned."

[repo.noupstream]
url = "git@github.com:fixture/noupstream.git"
branch = "main"
gist = "Local only."

[group]
shipped = ["drift", "missing"]
`
	clones := []string{"vendor/clean", "vendor/drift", "vendor/dirty", "vendor/detached", "vendor/noupstream"}
	stubs := map[string]gitStub{
		"clean":      {branch: "main", status: "", counts: "0\t0\n"},
		"drift":      {branch: "main", status: "", counts: "1\t2\n"},
		"dirty":      {branch: "main", status: " M a.txt\n?? b.txt\n", counts: "0\t0\n"},
		"detached":   {branch: "", status: "", counts: "0\t0\n"},
		"noupstream": {branch: "local", status: "", noUpstr: true},
	}

	wantTable := "" +
		"entry       branch    worktree                vs upstream\n" +
		"----------  --------  ----------------------  -----------\n" +
		"clean       main      clean                   in sync\n" +
		"drift       main      clean                   +2/-1\n" +
		"dirty       main      1 changed, 1 untracked  in sync\n" +
		"detached    detached  clean                   in sync\n" +
		"missing     -         not vendored\n" +
		"noupstream  local     clean                   no upstream\n"

	root := fixture(t, statusCatalog, clones...)
	fake := &sys.FakeRunner{Handler: gitHandler(stubs)}

	code, stdout, stderr := runRepoCmd(envFor(root, fake), "status")
	if code != cli.ExitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	if stdout != wantTable {
		t.Fatalf("stdout =\n%s\nwant\n%s", stdout, wantTable)
	}

	// The selection happens before any git read, so a group narrows both the
	// rows and the collected output.
	code, stdout, _ = runRepoCmd(envFor(root, &sys.FakeRunner{Handler: gitHandler(stubs)}), "status", "-g", "shipped")
	wantGroup := "" +
		"entry    branch  worktree      vs upstream\n" +
		"-------  ------  ------------  -----------\n" +
		"drift    main    clean         +2/-1\n" +
		"missing  -       not vendored\n"
	if code != cli.ExitOK || stdout != wantGroup {
		t.Fatalf("group status =\n%s\nwant\n%s", stdout, wantGroup)
	}
}

func TestStatusGitFailure(t *testing.T) {
	root := fixture(t, `
[repo.broken]
url = "git@github.com:fixture/broken.git"
branch = "main"
gist = "Not a repository."
`, "vendor/broken")
	fake := &sys.FakeRunner{Handler: func(context.Context, sys.Cmd) (sys.Result, error) {
		return sys.Result{ExitCode: 128, Stderr: "fatal: not a git repository"}, nil
	}}

	code, _, stderr := runRepoCmd(envFor(root, fake), "status")
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d", code, cli.ExitFail)
	}
	if !strings.Contains(stderr, "not a git repository") {
		t.Fatalf("stderr = %q", stderr)
	}
}

func TestForall(t *testing.T) {
	const forallCatalog = `
[repo.zeta]
url = "git@github.com:fixture/zeta.git"
branch = "main"
gist = "Third in the file."

[repo.alpha]
url = "git@github.com:fixture/alpha.git"
branch = "main"
gist = "Second in the file."

[repo.mid]
url = "git@github.com:fixture/mid.git"
branch = "main"
gist = "First in the file."

[group]
pair = ["zeta", "alpha"]
`
	// mid is declared but never cloned, so it exercises the not-vendored path.
	clones := []string{"vendor/zeta", "vendor/alpha"}
	root := fixture(t, forallCatalog, clones...)

	t.Run("runs in each entry's directory and streams its output", func(t *testing.T) {
		fake := &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			return sys.Result{Stdout: filepath.Base(cmd.Dir) + " ran " + strings.Join(cmd.Args, " ") + "\n"}, nil
		}}
		env := envFor(root, fake)
		code, stdout, stderr := runRepoCmd(env, "forall", "-g", "pair", "--", "make", "check")
		if code != cli.ExitOK || stderr != "" {
			t.Fatalf("exit = %d, stderr = %q", code, stderr)
		}
		want := "" +
			"==> zeta: make check\n" +
			"zeta ran check\n" +
			"==> alpha: make check\n" +
			"alpha ran check\n"
		if stdout != want {
			t.Fatalf("stdout =\n%q\nwant\n%q", stdout, want)
		}

		calls := fake.Calls()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(calls))
		}
		if calls[0].Name != "make" || calls[0].Dir != filepath.Join(root, "vendor", "zeta") {
			t.Fatalf("first call = %+v", calls[0])
		}
		// The child's stdio is the command's own: that is what makes it stream.
		if calls[0].Stdout != env.Stdout || calls[0].Stderr != env.Stderr {
			t.Fatal("child stdout/stderr were not wired to uta's own streams")
		}
	})

	t.Run("a failing entry is collected and the run exits 1", func(t *testing.T) {
		fake := &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if filepath.Base(cmd.Dir) == "zeta" {
				return sys.Result{ExitCode: 3, Stdout: "zeta failed\n"}, nil
			}
			return sys.Result{Stdout: "alpha passed\n"}, nil
		}}
		code, stdout, stderr := runRepoCmd(envFor(root, fake), "forall", "zeta", "alpha", "--", "make", "check")
		if code != cli.ExitFail {
			t.Fatalf("exit = %d, want %d", code, cli.ExitFail)
		}
		if stdout != "==> zeta: make check\nzeta failed\n==> alpha: make check\nalpha passed\n" {
			t.Fatalf("stdout = %q", stdout)
		}
		if stderr != "failed in: zeta\n" {
			t.Fatalf("stderr = %q, want %q", stderr, "failed in: zeta\n")
		}
	})

	t.Run("an entry with no checkout fails without running anything", func(t *testing.T) {
		fake := &sys.FakeRunner{Handler: func(context.Context, sys.Cmd) (sys.Result, error) {
			return sys.Result{Stdout: "ran\n"}, nil
		}}
		code, stdout, stderr := runRepoCmd(envFor(root, fake), "forall", "alpha", "mid", "--", "pwd")
		if code != cli.ExitFail {
			t.Fatalf("exit = %d, want %d", code, cli.ExitFail)
		}
		want := "==> alpha: pwd\nran\n" + "failed: mid (not vendored)\n"
		if stdout != want {
			t.Fatalf("stdout = %q, want %q", stdout, want)
		}
		if stderr != "failed in: mid\n" {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("a command that cannot start stops the run", func(t *testing.T) {
		fake := &sys.FakeRunner{Handler: func(context.Context, sys.Cmd) (sys.Result, error) {
			return sys.Result{}, errors.New(`exec: "nope": executable file not found in $PATH`)
		}}
		code, stdout, stderr := runRepoCmd(envFor(root, fake), "forall", "alpha", "zeta", "--", "nope")
		if code != cli.ExitFail {
			t.Fatalf("exit = %d, want %d", code, cli.ExitFail)
		}
		if stdout != "==> alpha: nope\n" {
			t.Fatalf("stdout = %q", stdout)
		}
		if !strings.Contains(stderr, "executable file not found") {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("the separator is required", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		code, stdout, stderr := runRepoCmd(envFor(root, fake), "forall", "-g", "pair", "make", "check")
		if code != cli.ExitFail {
			t.Fatalf("exit = %d, want %d", code, cli.ExitFail)
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		if stderr != "uta: nothing to run: pass a command after --\n" {
			t.Fatalf("stderr = %q", stderr)
		}
	})
}

func TestCatalogErrors(t *testing.T) {
	t.Run("a missing catalog is an environment error", func(t *testing.T) {
		root := t.TempDir()
		code, _, stderr := runRepoCmd(envFor(root, nil), "ls")
		if code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitUsage, stderr)
		}
	})

	t.Run("a malformed catalog is an environment error", func(t *testing.T) {
		root := fixture(t, "[repo.broken\nurl = \"")
		code, _, stderr := runRepoCmd(envFor(root, nil), "ls")
		if code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitUsage, stderr)
		}
	})

	t.Run("an invalid class is an environment error", func(t *testing.T) {
		root := fixture(t, `
[repo.bad]
url = "git@github.com:fixture/bad.git"
branch = "main"
class = "secret"
gist = "Invalid class."
`)
		code, _, stderr := runRepoCmd(envFor(root, nil), "ls")
		if code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitUsage, stderr)
		}
		if !strings.Contains(stderr, "invalid class") {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("an unknown flag is a bad-args usage error", func(t *testing.T) {
		root := fixture(t, catalog)
		code, _, stderr := runRepoCmd(envFor(root, nil), "ls", "--nope")
		if code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d", code, cli.ExitUsage)
		}
		if !strings.HasPrefix(stderr, "cli:bad-args: ") {
			t.Fatalf("stderr = %q, want a cli:bad-args prefix", stderr)
		}
	})
}
