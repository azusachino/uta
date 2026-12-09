package skills

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

func runSkillsCmd(t *testing.T, env *cli.Env, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	if env.HomeDir == "" {
		env.HomeDir = t.TempDir()
	}
	if env.EnvVar == nil {
		// No machine value may reach a test: the user settings layer follows
		// $XDG_CONFIG_HOME, and the real one belongs to whoever runs the suite.
		env.EnvVar = func(string) string { return "" }
	}
	var outBuf, errBuf bytes.Buffer
	if env.Stdout == nil {
		env.Stdout = &outBuf
	}
	if env.Stderr == nil {
		env.Stderr = &errBuf
	}
	if env.Stdin == nil {
		env.Stdin = strings.NewReader("")
	}
	if env.Runner == nil {
		env.Runner = &sys.FakeRunner{}
	}
	root := &cobra.Command{
		Use:           "uta",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	root.AddCommand(Command(env))
	root.SetArgs(append([]string{"skills"}, args...))

	err := root.ExecuteContext(context.Background())
	if err == nil {
		return cli.ExitOK, bufStr(env.Stdout), bufStr(env.Stderr)
	}
	var ee *cli.ExitError
	if errors.As(err, &ee) {
		if ee.Error() != "" {
			fmt.Fprintf(env.Stderr, "uta: %v\n", ee)
		}
		return ee.Code, bufStr(env.Stdout), bufStr(env.Stderr)
	}
	return cli.ExitUsage, bufStr(env.Stdout), bufStr(env.Stderr)
}

func bufStr(w io.Writer) string {
	if b, ok := w.(*bytes.Buffer); ok {
		return b.String()
	}
	return ""
}

func writeFixtureCatalog(t *testing.T, body string) string {
	t.Helper()
	return writeFixture(t, body, "")
}

// writeFixture writes the catalog and the root's uta.toml settings, and returns
// the root.
func writeFixture(t *testing.T, catalog, settings string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "platform.toml"), []byte(catalog), 0o644); err != nil {
		t.Fatalf("write platform.toml: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".config", "uta"), 0o755); err != nil {
		t.Fatalf("mkdir .config/uta: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".config", "uta", "uta.toml"), []byte(settings), 0o644); err != nil {
		t.Fatalf("write uta.toml: %v", err)
	}
	return root
}

func TestSourceSpec(t *testing.T) {
	root := "/ws/root"
	cases := []struct {
		name string
		src  Source
		want string
	}{
		{
			name: "github url becomes shorthand",
			src:  Source{URL: "https://github.com/DietrichGebert/ponytail.git", Select: []string{"ponytail"}},
			want: "DietrichGebert/ponytail",
		},
		{
			name: "github url with subdir",
			src:  Source{URL: "https://github.com/o/r", Select: []string{"x"}, Subdir: "skills"},
			want: "o/r/skills",
		},
		{
			name: "local path resolves against root",
			src:  Source{URL: "vendor/skills", Select: []string{"toolbelt"}},
			want: filepath.Join(root, "vendor/skills"),
		},
		{
			name: "ssh url passes through with subdir",
			src:  Source{URL: "git@github.com:o/r.git", Select: []string{"x"}, Subdir: "sub"},
			want: "git@github.com:o/r.git/sub",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.src.Spec(root); got != tc.want {
				t.Fatalf("Spec(%q) = %q, want %q", root, got, tc.want)
			}
		})
	}
}

func TestIsOwned(t *testing.T) {
	owners := []string{"example-owner", "example-org"}
	cases := []struct {
		name string
		src  Source
		want bool
	}{
		{name: "a local path is always ours", src: Source{URL: "vendor/skills"}, want: true},
		{name: "a listed owner is ours", src: Source{URL: "https://github.com/example-owner/tracker.git"}, want: true},
		{name: "a listed organisation is ours", src: Source{URL: "https://github.com/example-org/skills"}, want: true},
		{name: "an unlisted owner is third-party", src: Source{URL: "https://github.com/stranger/skills"}, want: false},
		{name: "an ssh address is not a GitHub web URL, so it waits out the cooldown", src: Source{URL: "git@github.com:example-owner/tracker.git"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.src.IsOwned(owners); got != tc.want {
				t.Fatalf("IsOwned(%q) = %v, want %v", tc.src.URL, got, tc.want)
			}
		})
	}

	t.Run("no configured owner makes every remote third-party", func(t *testing.T) {
		src := Source{URL: "https://github.com/example-owner/tracker.git"}
		if src.IsOwned(nil) {
			t.Fatal("IsOwned returned true with no [skills] owners configured")
		}
	})
}

func TestLoadValidation(t *testing.T) {
	sha := strings.Repeat("a", 40)
	cases := []struct {
		name        string
		body        string
		wantSources int
		wantLocal   []string
		wantErrSub  string
	}{
		{
			name:        "reads sources and ignores rest of catalog",
			body:        "[repo.demo]\nurl = \"u\"\n\n[[skills.source]]\nurl = \"https://github.com/o/r.git\"\nselect = [\"a\", \"b\"]\n",
			wantSources: 1,
		},
		{
			name:        "no skills table means nothing declared",
			body:        "[repo.demo]\nurl = \"u\"\n",
			wantSources: 0,
		},
		{
			name:      "reads self-maintained local names",
			body:      "[skills]\nlocal = [\"router\"]\n",
			wantLocal: []string{"router"},
		},
		{
			name:        "accepts 40-hex commit ref",
			body:        "[[skills.source]]\nurl = \"https://github.com/o/r\"\nselect = [\"a\"]\nref = \"" + sha + "\"\n",
			wantSources: 1,
		},
		{
			name:       "rejects branch ref",
			body:       "[[skills.source]]\nurl = \"https://github.com/o/r\"\nselect = [\"a\"]\nref = \"main\"\n",
			wantErrSub: "full 40-character commit SHA",
		},
		{
			name:       "rejects short sha ref",
			body:       "[[skills.source]]\nurl = \"https://github.com/o/r\"\nselect = [\"a\"]\nref = \"" + sha[:12] + "\"\n",
			wantErrSub: "full 40-character commit SHA",
		},
		{
			name:       "rejects empty selection",
			body:       "[[skills.source]]\nurl = \"https://github.com/o/a\"\nselect = []\n",
			wantErrSub: "at least one skill",
		},
		{
			name:       "rejects duplicate selection across sources",
			body:       "[[skills.source]]\nurl = \"https://github.com/o/a\"\nselect = [\"dup\"]\n[[skills.source]]\nurl = \"https://github.com/o/b\"\nselect = [\"dup\"]\n",
			wantErrSub: "selected by both",
		},
		{
			name:       "rejects name both local and selected",
			body:       "[skills]\nlocal = [\"x\"]\n[[skills.source]]\nurl = \"https://github.com/o/a\"\nselect = [\"x\"]\n",
			wantErrSub: "listed as local and selected",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeFixtureCatalog(t, tc.body)
			sources, local, err := load(filepath.Join(root, "platform.toml"))
			if tc.wantErrSub != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
					t.Fatalf("load() err = %v, want substring %q", err, tc.wantErrSub)
				}
				return
			}
			if err != nil {
				t.Fatalf("load() unexpected err: %v", err)
			}
			if len(sources) != tc.wantSources {
				t.Fatalf("len(sources) = %d, want %d", len(sources), tc.wantSources)
			}
			for _, name := range tc.wantLocal {
				if !local[name] {
					t.Fatalf("local missing %q", name)
				}
			}
		})
	}
}

func TestUndeclared(t *testing.T) {
	sources := []Source{{URL: "https://github.com/o/r", Select: []string{"keep", "new"}}}
	local := map[string]bool{"router": true}
	installed := map[string]bool{"keep": true, "old": true, "gone": true, "router": true}

	got := undeclared(sources, local, installed)
	want := []string{"gone", "old"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("undeclared = %v, want %v", got, want)
	}
}

func TestSkillsCommandFlow(t *testing.T) {
	// The ceiling is read through the process environment here, so pin it: an
	// exported UTA_NET_TIMEOUT must not decide this test.
	t.Setenv(sys.NetworkTimeoutEnv, "")
	const fixedNow = int64(1794000000)
	const pinSHA = "0123456789abcdef0123456789abcdef01234567"
	const tagSHA = "1111111111111111111111111111111111111111"
	const headSHA = "2222222222222222222222222222222222222222"

	const settings = `
[skills]
owners = ["example-owner"]
`

	catalog := fmt.Sprintf(`
[skills]
local = ["self-skill"]

[[skills.source]]
url = "vendor/skills"
select = ["toolbelt"]

[[skills.source]]
url = "https://github.com/example-owner/tracker.git"
select = ["tracker"]

[[skills.source]]
url = "https://github.com/example/pinned.git"
select = ["pin-skill"]
subdir = "skills"
ref = %q

[[skills.source]]
url = "https://github.com/example/tagged.git"
select = ["tag-skill"]
`, pinSHA)

	root := writeFixture(t, catalog, settings)

	// Pre-populate skills-lock.json and .agents/skills/ with declared, local, undeclared, and dot-dir.
	if err := os.WriteFile(filepath.Join(root, "skills-lock.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"toolbelt", "self-skill", "stale-b", "stale-a", ".hidden"} {
		if err := os.MkdirAll(filepath.Join(root, ".agents", "skills", dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var cloneTimeouts []time.Duration
	runner := &sys.FakeRunner{
		Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if cmd.Name == "mise" {
				return sys.Result{ExitCode: 0}, nil
			}
			if cmd.Name != "git" {
				return sys.Result{ExitCode: 1}, fmt.Errorf("unexpected cmd %s", cmd.Name)
			}
			// Simulate git clone creating checkout/.git so RemoveAll works cleanly.
			if len(cmd.Args) > 0 && cmd.Args[0] == "clone" {
				dest := cmd.Args[len(cmd.Args)-1]
				cloneTimeouts = append(cloneTimeouts, cmd.Timeout)
				if err := os.MkdirAll(filepath.Join(dest, ".git"), 0o755); err != nil {
					return sys.Result{ExitCode: 1}, err
				}
				return sys.Result{ExitCode: 0}, nil
			}
			if slices.Contains(cmd.Args, "rev-parse") {
				return sys.Result{Stdout: headSHA + "\n", ExitCode: 0}, nil
			}
			if slices.Contains(cmd.Args, "tag") {
				// Return one recent tag (1793913600 > cutoff 1793740800) and one eligible tag (1793568000 <= cutoff).
				out := fmt.Sprintf("1793913600 v2.0 %s %s\n1793568000 v1.0 %s %s\n",
					strings.Repeat("9", 40), strings.Repeat("8", 40), tagSHA, strings.Repeat("7", 40))
				return sys.Result{Stdout: out, ExitCode: 0}, nil
			}
			if slices.Contains(cmd.Args, "checkout") {
				return sys.Result{ExitCode: 0}, nil
			}
			return sys.Result{ExitCode: 1}, fmt.Errorf("unexpected git args: %v", cmd.Args)
		},
	}

	env := &cli.Env{
		RootDir: root,
		Runner:  runner,
		Now:     func() time.Time { return time.Unix(fixedNow, 0) },
	}

	code, stdout, stderr := runSkillsCmd(t, env)
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	wantLines := []string{
		fmt.Sprintf("==> %s: toolbelt", filepath.Join(root, "vendor/skills")),
		fmt.Sprintf("==> example-owner/tracker (HEAD @ %s): tracker", headSHA[:12]),
		fmt.Sprintf("==> example/pinned/skills (pin @ %s): pin-skill", pinSHA[:12]),
		"==> example/tagged (tag v1.0): tag-skill",
		"==> removing undeclared: stale-a, stale-b",
	}
	for _, want := range wantLines {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q\ngot:\n%s", want, stdout)
		}
	}

	// Every clone of a remote source is bounded: one stalled source must not hold
	// the whole reconcile.
	if len(cloneTimeouts) == 0 {
		t.Fatal("no clone ran, so the ceiling was never exercised")
	}
	for _, ceiling := range cloneTimeouts {
		if ceiling != sys.NetworkTransferTimeout {
			t.Fatalf("clone ceiling = %s, want %s", ceiling, sys.NetworkTransferTimeout)
		}
	}

	// Verify skills-lock.json was removed.
	if _, err := os.Stat(filepath.Join(root, "skills-lock.json")); !os.IsNotExist(err) {
		t.Fatalf("skills-lock.json still exists (err=%v)", err)
	}

	// Verify undeclared dirs were removed, while local, declared, and dot-prefixed dirs stay.
	for _, gone := range []string{"stale-a", "stale-b"} {
		if _, err := os.Stat(filepath.Join(root, ".agents", "skills", gone)); !os.IsNotExist(err) {
			t.Fatalf("undeclared dir %q was not removed", gone)
		}
	}
	for _, kept := range []string{"toolbelt", "self-skill", ".hidden"} {
		if _, err := os.Stat(filepath.Join(root, ".agents", "skills", kept)); err != nil {
			t.Fatalf("dir %q should remain: %v", kept, err)
		}
	}

	// Verify .agents/skills.resolved.toml shape and contents.
	resolvedBytes, err := os.ReadFile(filepath.Join(root, ".agents", "skills.resolved.toml"))
	if err != nil {
		t.Fatalf("read skills.resolved.toml: %v", err)
	}
	var parsed struct {
		Source []struct {
			URL      string `toml:"url"`
			Commit   string `toml:"commit"`
			Resolved string `toml:"resolved"`
		} `toml:"source"`
	}
	if _, err := toml.Decode(string(resolvedBytes), &parsed); err != nil {
		t.Fatalf("decode skills.resolved.toml: %v", err)
	}
	if len(parsed.Source) != 4 {
		t.Fatalf("len(parsed.Source) = %d, want 4", len(parsed.Source))
	}
	if parsed.Source[0].Commit != "" || parsed.Source[0].Resolved != "local path" {
		t.Fatalf("local source record = %+v", parsed.Source[0])
	}
	if parsed.Source[1].Commit != headSHA || parsed.Source[1].Resolved != "HEAD @ "+headSHA[:12] {
		t.Fatalf("owned source record = %+v", parsed.Source[1])
	}
	if parsed.Source[2].Commit != pinSHA || parsed.Source[2].Resolved != "pin @ "+pinSHA[:12] {
		t.Fatalf("pinned source record = %+v", parsed.Source[2])
	}
	if parsed.Source[3].Commit != tagSHA || parsed.Source[3].Resolved != "tag v1.0" {
		t.Fatalf("tagged source record = %+v", parsed.Source[3])
	}

	// Verify runner received SSH clone URL, GIT_ALLOW_PROTOCOL=ssh:file, and skills CLI args + DISABLE_TELEMETRY=1.
	calls := runner.Calls()
	var sawAllowProto, sawSSHClone, sawSkillsEnv, sawSubdirAdd bool
	for _, c := range calls {
		if c.Name == "git" && len(c.Args) > 0 && c.Args[0] == "clone" {
			if slices.Contains(c.Env, "GIT_ALLOW_PROTOCOL=ssh:file") {
				sawAllowProto = true
			}
			if slices.Contains(c.Args, "git@github.com:example/pinned.git") {
				sawSSHClone = true
			}
		}
		if c.Name == "mise" {
			if slices.Contains(c.Env, "DISABLE_TELEMETRY=1") {
				sawSkillsEnv = true
			}
			if len(c.Args) >= 8 && strings.HasSuffix(c.Args[7], filepath.Join("src", "skills")) {
				sawSubdirAdd = true
			}
		}
	}
	if !sawAllowProto || !sawSSHClone || !sawSkillsEnv || !sawSubdirAdd {
		t.Fatalf("runner assertions failed: allowProto=%v sshClone=%v skillsEnv=%v subdirAdd=%v",
			sawAllowProto, sawSSHClone, sawSkillsEnv, sawSubdirAdd)
	}

	// Verify temporary staging dirs under .tmp/ were cleaned up.
	tmpEntries, err := os.ReadDir(filepath.Join(root, ".tmp"))
	if err == nil && len(tmpEntries) > 0 {
		t.Fatalf("staging directories left behind in .tmp: %v", tmpEntries)
	}
}

func TestSkillsCooldownFallbackAndFailures(t *testing.T) {
	const fixedNow = int64(1794000000)
	const oldHeadSHA = "3333333333333333333333333333333333333333"

	cases := []struct {
		name       string
		catalog    string
		handler    func(context.Context, sys.Cmd) (sys.Result, error)
		wantCode   int
		wantOutSub string
		wantErrSub string
	}{
		{
			name: "falls back to log --before when no eligible tag",
			catalog: `
[[skills.source]]
url = "https://github.com/example/notags.git"
select = ["demo"]
`,
			handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "git" && len(cmd.Args) > 0 && cmd.Args[0] == "clone" {
					return sys.Result{ExitCode: 0}, nil
				}
				if cmd.Name == "git" && slices.Contains(cmd.Args, "tag") {
					return sys.Result{Stdout: "", ExitCode: 0}, nil
				}
				if cmd.Name == "git" && slices.Contains(cmd.Args, "log") {
					return sys.Result{Stdout: oldHeadSHA + "\n", ExitCode: 0}, nil
				}
				if cmd.Name == "git" && slices.Contains(cmd.Args, "checkout") {
					return sys.Result{ExitCode: 0}, nil
				}
				if cmd.Name == "mise" {
					return sys.Result{ExitCode: 0}, nil
				}
				return sys.Result{ExitCode: 1}, fmt.Errorf("unexpected %v", cmd)
			},
			wantCode:   cli.ExitOK,
			wantOutSub: fmt.Sprintf("==> example/notags (HEAD @ %s): demo", oldHeadSHA[:12]),
		},
		{
			name: "fails when no tag or commit satisfies 3-day cooldown",
			catalog: `
[[skills.source]]
url = "https://github.com/example/fresh.git"
select = ["demo"]
`,
			handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "git" && len(cmd.Args) > 0 && cmd.Args[0] == "clone" {
					return sys.Result{ExitCode: 0}, nil
				}
				if cmd.Name == "git" && slices.Contains(cmd.Args, "tag") {
					return sys.Result{Stdout: "1793913600 v1.0 " + oldHeadSHA + " " + oldHeadSHA + "\n", ExitCode: 0}, nil
				}
				if cmd.Name == "git" && slices.Contains(cmd.Args, "log") {
					return sys.Result{Stdout: "", ExitCode: 0}, nil
				}
				return sys.Result{ExitCode: 1}, fmt.Errorf("unexpected %v", cmd)
			},
			wantCode:   cli.ExitFail,
			wantErrSub: "3-day cooldown",
		},
		{
			name: "git clone failure exits 1 without retry",
			catalog: `
[[skills.source]]
url = "https://github.com/example/skills.git"
select = ["demo"]
ref = "` + strings.Repeat("a", 40) + `"
`,
			handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
				return sys.Result{ExitCode: 128, Stderr: "SSH denied"}, nil
			},
			wantCode:   cli.ExitFail,
			wantErrSub: "git clone failed: SSH denied",
		},
		{
			name: "non-ssh transport refused",
			catalog: `
[[skills.source]]
url = "https://example.com/o/r.git"
select = ["demo"]
`,
			wantCode:   cli.ExitFail,
			wantErrSub: "Git source must use SSH or an explicit local path",
		},
		{
			name: "skills CLI non-zero exit fails command",
			catalog: `
[[skills.source]]
url = "vendor/local"
select = ["demo"]
`,
			handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "mise" {
					return sys.Result{ExitCode: 3}, nil
				}
				return sys.Result{ExitCode: 0}, nil
			},
			wantCode:   cli.ExitFail,
			wantErrSub: "skills CLI exited with status 3",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeFixtureCatalog(t, tc.catalog)
			runner := &sys.FakeRunner{Handler: tc.handler}
			env := &cli.Env{
				RootDir: root,
				Runner:  runner,
				Now:     func() time.Time { return time.Unix(fixedNow, 0) },
			}
			code, stdout, stderr := runSkillsCmd(t, env)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout, stderr)
			}
			if tc.wantOutSub != "" && !strings.Contains(stdout, tc.wantOutSub) {
				t.Fatalf("stdout = %q, want %q", stdout, tc.wantOutSub)
			}
			if tc.wantErrSub != "" && !strings.Contains(stderr, tc.wantErrSub) {
				t.Fatalf("stderr = %q, want %q", stderr, tc.wantErrSub)
			}
		})
	}

	t.Run("missing platform.toml exits 2", func(t *testing.T) {
		env := &cli.Env{RootDir: t.TempDir()}
		code, _, stderr := runSkillsCmd(t, env)
		if code != cli.ExitUsage || !strings.Contains(stderr, "missing platform.toml") {
			t.Fatalf("code=%d stderr=%q, want ExitUsage and missing platform.toml", code, stderr)
		}
	})
}
