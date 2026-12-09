package site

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

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

// fixtureSites is a neutral uta.toml: three sites, one of them in a
// subdirectory, one declaring a dist and one an env, so a run exercises every
// key this package reads.
const fixtureSites = `
[site.docs]
label = "Docs"
aliases = ["kb"]
dist = "site"
port = 4341
slot = 9441
build = ["make", "build-docs"]

[site.docs.verbs]
check = ["check", "build-docs"]
e2e = ["e2e"]
e2e-install = ["e2e-install"]

[site.blog]
label = "Blog"
aliases = ["journal"]
dir = "vendor/blog"
dist = "vendor/blog/dist"
port = 4342
slot = 9442
build = ["bun", "run", "build"]

[site.blog.verbs]
check = ["check"]
e2e = ["e2e"]
e2e-install = ["e2e-install"]

[site.notes]
label = "Notes"
aliases = ["vault"]
dist = ".build/notes"
port = 4343
slot = 9443
build = ["make", "notes-build"]
env = ["SITE=notes"]

[site.notes.verbs]
check = ["notes-build"]
e2e = ["notes-e2e"]
e2e-install = ["e2e-install"]
`

func runSiteCmd(t *testing.T, env *cli.Env, args ...string) (code int, stdout, stderr string) {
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
	root.SetArgs(append([]string{"site"}, args...))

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

// writeSettings writes body as the root's layered settings file, and an empty
// platform.toml beside it so the directory is a workstation root.
func writeSettings(t *testing.T, root, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".config", "uta"), 0o755); err != nil {
		t.Fatalf("mkdir .config/uta: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".config", "uta", "uta.toml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write uta.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "platform.toml"), nil, 0o644); err != nil {
		t.Fatalf("write platform.toml: %v", err)
	}
}

func fixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeSettings(t, root, fixtureSites)
	return root
}

func TestResolveTargets(t *testing.T) {
	root := fixtureRoot(t)
	env := &cli.Env{RootDir: root, HomeDir: t.TempDir()}
	cases := []struct {
		arg     string
		wantIDs []string
		wantErr bool
	}{
		{arg: "", wantIDs: []string{"docs", "blog", "notes"}},
		{arg: "all", wantIDs: []string{"docs", "blog", "notes"}},
		{arg: "docs", wantIDs: []string{"docs"}},
		{arg: "kb", wantIDs: []string{"docs"}},
		{arg: "DOCS", wantIDs: []string{"docs"}},
		{arg: "blog", wantIDs: []string{"blog"}},
		{arg: "journal", wantIDs: []string{"blog"}},
		{arg: "notes", wantIDs: []string{"notes"}},
		{arg: "Vault", wantIDs: []string{"notes"}},
		{arg: "ALL", wantErr: true},
		{arg: "unknown", wantErr: true},
	}

	for _, tc := range cases {
		t.Run("arg="+tc.arg, func(t *testing.T) {
			got, err := resolveTargets(env, root, tc.arg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveTargets(%q) succeeded, want error", tc.arg)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveTargets(%q) err: %v", tc.arg, err)
			}
			gotIDs := make([]string, len(got))
			for i, s := range got {
				gotIDs[i] = s.ID
			}
			if !reflect.DeepEqual(gotIDs, tc.wantIDs) {
				t.Fatalf("ids = %v, want %v", gotIDs, tc.wantIDs)
			}
		})
	}

	t.Run("an unknown target lists the configured ids and all", func(t *testing.T) {
		_, err := resolveTargets(env, root, "nope")
		if err == nil {
			t.Fatal("resolveTargets accepted an unknown target")
		}
		want := `unknown target "nope"; available targets: docs, blog, notes, all`
		if err.Error() != want {
			t.Fatalf("err = %q, want %q", err.Error(), want)
		}
	})
}

// TestSiteKeyDefaults pins the parts of a [site.*] table a site of its own
// cannot supply: a directory that defaults to the root and a label that defaults
// to the id.
func TestSiteKeyDefaults(t *testing.T) {
	root := t.TempDir()
	writeSettings(t, root, `
[site.min]
port = 4300
slot = 9300
build = ["make", "build"]

[site.min.verbs]
check = ["check"]
`)
	runner := &sys.FakeRunner{
		Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: 0}, nil
		},
	}
	code, stdout, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "check", "min")
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if want := "==> min: make check"; !strings.Contains(stdout, want) {
		t.Fatalf("stdout missing %q\ngot:\n%s", want, stdout)
	}
	if want := []string{"make", "-C", root, "check"}; !slices.Equal(append([]string{runner.Calls()[0].Name}, runner.Calls()[0].Args...), want) {
		t.Fatalf("call = %+v, want %v", runner.Calls()[0], want)
	}
}

// TestPreviewWithoutBuildCommand covers the one verb whose build has no default:
// a site that declares only verbs takes part in check and e2e, and preview still
// serves a dist that is already built, but a preview that must build refuses with
// a usage error naming the site and `build` rather than indexing an empty
// command slice.
func TestPreviewWithoutBuildCommand(t *testing.T) {
	root := t.TempDir()
	writeSettings(t, root, `
[site.verbs-only]
port = 4300
slot = 9300

[site.verbs-only.verbs]
check = ["check"]
`)
	runner := &sys.FakeRunner{
		Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: 0}, nil
		},
	}
	env := &cli.Env{RootDir: root, Runner: runner}

	code, stdout, stderr := runSiteCmd(t, env, "check", "verbs-only")
	if code != cli.ExitOK || !strings.Contains(stdout, "==> verbs-only: make check") {
		t.Fatalf("check of a verbs-only site: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = runSiteCmd(t, env, "preview", "verbs-only")
	if code != cli.ExitUsage {
		t.Fatalf("code = %d, want %d (stderr=%q)", code, cli.ExitUsage, stderr)
	}
	if !strings.Contains(stderr, `site "verbs-only" declares no build command`) || !strings.Contains(stderr, "build") {
		t.Fatalf("stderr does not name the site and the build key: %q", stderr)
	}
	if strings.Contains(stdout, "==> Preparing") {
		t.Fatalf("preview started work before refusing: %q", stdout)
	}
	for _, call := range runner.Calls() {
		if call.Name == "bunx" || call.Name == "tailscale" {
			t.Fatalf("preview ran %q after refusing to build: %+v", call.Name, call)
		}
	}
}

// TestPreviewWithoutBuildCommandServesExistingDist keeps the refusal narrow: with
// the build output already there, preview does not need a build command at all.
func TestPreviewWithoutBuildCommandServesExistingDist(t *testing.T) {
	root := t.TempDir()
	writeSettings(t, root, `
[site.verbs-only]
dist = "out"
port = 4300
slot = 9300

[site.verbs-only.verbs]
check = ["check"]
`)
	if err := os.MkdirAll(filepath.Join(root, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &sys.FakeRunner{
		Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: 0}, nil
		},
	}
	code, stdout, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview", "verbs-only")
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if strings.Contains(stdout, "Running build") {
		t.Fatalf("preview built a site with no build command: %q", stdout)
	}
}

func TestSiteVerbsWithFakeRunner(t *testing.T) {
	root := fixtureRoot(t)
	blogDir := filepath.Join(root, "vendor", "blog")

	cases := []struct {
		name     string
		args     []string
		wantCmds [][]string
		wantOut  []string
		wantErr  string
		wantCode int
	}{
		{
			name: "check defaults to all in order",
			args: []string{"check"},
			wantCmds: [][]string{
				{"make", "-C", root, "check", "build-docs"},
				{"make", "-C", blogDir, "check"},
				{"make", "-C", root, "notes-build"},
			},
			wantOut: []string{
				"==> Docs: make check build-docs",
				"==> Blog: make check",
				"==> Notes: make notes-build",
			},
			wantCode: cli.ExitOK,
		},
		{
			name: "e2e target alias with pass-through args",
			args: []string{"e2e", "vault", "ARGS=--grep smoke", "-n"},
			wantCmds: [][]string{
				{"make", "-C", root, "notes-e2e", "ARGS=--grep smoke", "-n"},
			},
			wantOut:  []string{"==> Notes: make notes-e2e"},
			wantCode: cli.ExitOK,
		},
		{
			name: "e2e-install on a site in its own directory",
			args: []string{"e2e-install", "journal"},
			wantCmds: [][]string{
				{"make", "-C", blogDir, "e2e-install"},
			},
			wantOut:  []string{"==> Blog: make e2e-install"},
			wantCode: cli.ExitOK,
		},
		{
			// Diverges from the TypeScript tool it replaces (exit 1, no code):
			// uta treats unknown targets as usage errors (exit 2, cli:bad-args),
			// the rule decision 0005 keeps.
			name:     "unknown target exits 2 with cli:bad-args",
			args:     []string{"check", "nope"},
			wantCode: cli.ExitUsage,
			wantErr:  "cli:bad-args: unknown target",
		},
		{
			// Diverges the same way: an unknown verb is a usage error, not a
			// failed run.
			name:     "unknown verb exits 2 with cli:bad-args",
			args:     []string{"bogus", "docs"},
			wantCode: cli.ExitUsage,
			wantErr:  "cli:bad-args: unknown verb",
		},
		{
			name:     "a root that configures no site is a usage error",
			args:     []string{"check"},
			wantCode: cli.ExitUsage,
			wantErr:  "cli:bad-args: no [site.*] tables are configured",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caseRoot := root
			if strings.Contains(tc.name, "no site") {
				caseRoot = t.TempDir()
				writeSettings(t, caseRoot, "")
			}
			runner := &sys.FakeRunner{
				Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
					if cmd.Timeout != 30*time.Minute {
						return sys.Result{ExitCode: 1}, fmt.Errorf("timeout = %v, want 30m", cmd.Timeout)
					}
					return sys.Result{ExitCode: 0}, nil
				},
			}
			code, stdout, stderr := runSiteCmd(t, &cli.Env{RootDir: caseRoot, Runner: runner}, tc.args...)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d", code, tc.wantCode)
			}
			if tc.wantErr != "" && !strings.HasPrefix(stderr, tc.wantErr) {
				t.Fatalf("stderr = %q, want prefix %q", stderr, tc.wantErr)
			}
			calls := runner.Calls()
			if len(calls) != len(tc.wantCmds) {
				t.Fatalf("calls len = %d, want %d: %+v", len(calls), len(tc.wantCmds), calls)
			}
			for i, c := range calls {
				got := append([]string{c.Name}, c.Args...)
				if !reflect.DeepEqual(got, tc.wantCmds[i]) {
					t.Fatalf("call[%d] = %v, want %v", i, got, tc.wantCmds[i])
				}
			}
			for _, sub := range tc.wantOut {
				if !strings.Contains(stdout, sub) {
					t.Fatalf("stdout missing %q\ngot:\n%s", sub, stdout)
				}
			}
		})
	}

	t.Run("propagates child exit code and stops at failing site", func(t *testing.T) {
		runner := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if slices.Contains(cmd.Args, blogDir) {
					return sys.Result{ExitCode: 4}, nil
				}
				return sys.Result{ExitCode: 0}, nil
			},
		}
		code, _, _ := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "check", "all")
		if code != 4 {
			t.Fatalf("code = %d, want 4", code)
		}
		if len(runner.Calls()) != 2 {
			t.Fatalf("expected stop at 2nd site, got %d calls", len(runner.Calls()))
		}
	})
}

func TestSiteVerbWithFakeMakeOnPath(t *testing.T) {
	root := fixtureRoot(t)
	binDir := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "make.log")
	fakeMake := filepath.Join(binDir, "make")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\n", logFile)
	if err := os.WriteFile(fakeMake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	env := &cli.Env{RootDir: root, Runner: sys.ExecRunner{}}
	code, stdout, stderr := runSiteCmd(t, env, "e2e", "kb", "ARGS=--project=chromium")
	if code != cli.ExitOK {
		t.Fatalf("code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("-C %s e2e ARGS=--project=chromium\n", root)
	if string(raw) != want {
		t.Fatalf("make argv = %q, want %q", string(raw), want)
	}
}

func TestPreviewAndStop(t *testing.T) {
	t.Run("preview builds when dist missing, claims owner, and prints tailnet banner", func(t *testing.T) {
		root := fixtureRoot(t)
		runner := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "tailscale" && slices.Contains(cmd.Args, "--json") {
					return sys.Result{Stdout: `{"Self":{"DNSName":"host-c.tail123.ts.net."}}`, ExitCode: 0}, nil
				}
				return sys.Result{ExitCode: 0}, nil
			},
		}

		code, stdout, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview", "notes")
		if code != cli.ExitOK {
			t.Fatalf("code = %d, stderr=%q", code, stderr)
		}
		for _, want := range []string{
			"==> Preparing Notes (production preview, port 4343, tailnet slot 9443)...",
			"    Running build for Notes...",
			"  Tailnet Previews Active",
			fmt.Sprintf("  %-16s : https://%s:%d/", "Notes", "host-c.tail123.ts.net", 9443),
		} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("stdout missing %q\ngot:\n%s", want, stdout)
			}
		}

		ownerBytes, err := os.ReadFile(filepath.Join(root, ".astro", "preview-server.site"))
		if err != nil || string(ownerBytes) != "notes" {
			t.Fatalf("owner = %q (err=%v), want notes", string(ownerBytes), err)
		}

		var sawBuild, sawStart, sawTSServe bool
		for _, c := range runner.Calls() {
			if c.Name == "make" && slices.Equal(c.Args, []string{"notes-build"}) {
				sawBuild = true
			}
			if c.Name == "bunx" && slices.Equal(c.Args, []string{"--bun", "astro", "preview", "--host", "127.0.0.1", "--port", "4343", "--background"}) {
				if slices.Contains(c.Env, "SITE=notes") {
					sawStart = true
				}
			}
			if c.Name == "tailscale" && slices.Equal(c.Args, []string{"serve", "--bg", "--https=9443", "http://127.0.0.1:4343"}) {
				sawTSServe = true
			}
		}
		if !sawBuild || !sawStart || !sawTSServe {
			t.Fatalf("missing expected calls: build=%v start=%v ts=%v", sawBuild, sawStart, sawTSServe)
		}
	})

	t.Run("preview skips build when dist exists unless --rebuild", func(t *testing.T) {
		root := fixtureRoot(t)
		if err := os.MkdirAll(filepath.Join(root, "site"), 0o755); err != nil {
			t.Fatal(err)
		}
		runner := &sys.FakeRunner{
			Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
				return sys.Result{ExitCode: 0}, nil
			},
		}
		code, stdout, _ := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview", "docs")
		if code != cli.ExitOK {
			t.Fatalf("code = %d", code)
		}
		if strings.Contains(stdout, "Running build") {
			t.Fatalf("unexpected build when dist exists: %s", stdout)
		}

		code, stdout, _ = runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview", "-r", "docs")
		if code != cli.ExitOK || !strings.Contains(stdout, "Running build for Docs...") {
			t.Fatalf("expected rebuild with -r: code=%d stdout=%q", code, stdout)
		}
	})

	t.Run("preview --dev skips build and starts dev server", func(t *testing.T) {
		root := fixtureRoot(t)
		runner := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "tailscale" && slices.Contains(cmd.Args, "--json") {
					return sys.Result{Stdout: `{"Self":{"DNSName":"box.ts.net."}}`, ExitCode: 0}, nil
				}
				return sys.Result{ExitCode: 0}, nil
			},
		}
		code, stdout, _ := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview", "--dev", "blog")
		if code != cli.ExitOK {
			t.Fatalf("code = %d", code)
		}
		if !strings.Contains(stdout, "Tailnet Dev (Hot-Reload) Active") || !strings.Contains(stdout, "Starting hot-reloading dev server for Blog...") {
			t.Fatalf("unexpected stdout: %s", stdout)
		}
		var sawDevStart bool
		for _, c := range runner.Calls() {
			if c.Name == "bunx" && slices.Contains(c.Args, "dev") && slices.Contains(c.Args, "4342") {
				sawDevStart = true
			}
		}
		if !sawDevStart {
			t.Fatal("expected astro dev start on port 4342")
		}
	})

	t.Run("preview refuses when another site owns running server in same root", func(t *testing.T) {
		root := fixtureRoot(t)
		if err := os.MkdirAll(filepath.Join(root, ".astro"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".astro", "preview-server.site"), []byte("docs"), 0o644); err != nil {
			t.Fatal(err)
		}
		runner := &sys.FakeRunner{
			Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "bunx" && slices.Contains(cmd.Args, "status") {
					return sys.Result{Stdout: "Running on 4341", ExitCode: 0}, nil
				}
				return sys.Result{ExitCode: 0}, nil
			},
		}
		code, _, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview", "notes")
		if code != cli.ExitFail || !strings.Contains(stderr, "docs preview server is running") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("preview-stop skips server owned by another site and stops own server", func(t *testing.T) {
		root := fixtureRoot(t)
		if err := os.MkdirAll(filepath.Join(root, ".astro"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".astro", "dev-server.site"), []byte("docs"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".astro", "preview-server.site"), []byte("notes"), 0o644); err != nil {
			t.Fatal(err)
		}
		runner := &sys.FakeRunner{
			Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
				return sys.Result{ExitCode: 0}, nil
			},
		}
		code, stdout, _ := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview-stop", "notes")
		if code != cli.ExitOK {
			t.Fatalf("code = %d", code)
		}
		if !strings.Contains(stdout, "==> Stopping Notes server...") ||
			!strings.Contains(stdout, "  Tailscale slot 9443 released.") ||
			!strings.Contains(stdout, "\nServers stopped.\n\n") {
			t.Fatalf("unexpected stdout: %q", stdout)
		}
		// docs' dev owner file must remain; notes' preview owner file must be gone.
		if _, err := os.Stat(filepath.Join(root, ".astro", "dev-server.site")); err != nil {
			t.Fatalf("docs dev owner file should remain: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, ".astro", "preview-server.site")); !os.IsNotExist(err) {
			t.Fatalf("notes preview owner file should be removed: %v", err)
		}
		for _, c := range runner.Calls() {
			if c.Name == "bunx" && slices.Contains(c.Args, "dev") {
				t.Fatalf("should not stop dev server owned by docs: %+v", c)
			}
		}
	})

	t.Run("missing platform.toml exits 2", func(t *testing.T) {
		code, _, stderr := runSiteCmd(t, &cli.Env{RootDir: t.TempDir()}, "check")
		if code != cli.ExitUsage || !strings.Contains(stderr, "missing platform.toml") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

// TestSitesFromBothLayers pins the wiring, not just the loader: `uta site` reads
// the user's uta.toml and then the root's, and the root overrides what it says.
func TestSitesFromBothLayers(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()

	writeSettings(t, root, `
[site.docs]
label = "Root Docs"
port = 5000
slot = 9000
[site.docs.verbs]
check = ["check"]
`)
	userDir := filepath.Join(home, ".config", "uta")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	user := `
[site.docs]
label = "User Docs"
aliases = ["kb"]
port = 4341
[site.memo]
label = "Memo"
port = 4400
slot = 9400
[site.memo.verbs]
check = ["check"]
`
	if err := os.WriteFile(filepath.Join(userDir, "uta.toml"), []byte(user), 0o644); err != nil {
		t.Fatal(err)
	}

	env := &cli.Env{RootDir: root, HomeDir: home, EnvVar: func(string) string { return "" }}
	sites, err := resolveTargets(env, root, "all")
	if err != nil {
		t.Fatalf("resolveTargets: %v", err)
	}
	got := make([]string, len(sites))
	for i, s := range sites {
		got[i] = s.ID
	}
	if want := []string{"docs", "memo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v, want the user layer's ids first, then the root only ones (want %v)", got, want)
	}
	docs := sites[0]
	if docs.Label != "Root Docs" {
		t.Fatalf("docs label = %q, want the root layer's", docs.Label)
	}
	if !slices.Equal(docs.Aliases, []string{"kb"}) {
		t.Fatalf("docs aliases = %v, want the user layer's", docs.Aliases)
	}
	if docs.Port != 5000 {
		t.Fatalf("docs port = %d, want the root layer's 5000", docs.Port)
	}

	t.Run("a site only the user file declares runs", func(t *testing.T) {
		runner := &sys.FakeRunner{
			Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
				return sys.Result{ExitCode: 0}, nil
			},
		}
		env := &cli.Env{RootDir: root, HomeDir: home, Runner: runner, EnvVar: func(string) string { return "" }}
		code, stdout, stderr := runSiteCmd(t, env, "check", "memo")
		if code != cli.ExitOK {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(stdout, "==> Memo: make check") {
			t.Fatalf("stdout missing the user site's run:\n%s", stdout)
		}
	})
}

// TestVerbNotDeclaredByTheSite: a site names its own verbs, so asking for one it
// does not declare reports the site and what it does declare.
func TestVerbNotDeclaredByTheSite(t *testing.T) {
	root := t.TempDir()
	writeSettings(t, root, `
[site.min]
port = 4300
slot = 9300

[site.min.verbs]
check = ["check"]
e2e = ["e2e"]
`)

	runner := &sys.FakeRunner{
		Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: 0}, nil
		},
	}
	code, _, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "e2e-install", "min")
	if code != cli.ExitUsage {
		t.Fatalf("code = %d, want %d (stderr=%q)", code, cli.ExitUsage, stderr)
	}
	want := `cli:bad-args: unknown verb "e2e-install" for site "min"; available verbs: check, e2e`
	if !strings.HasPrefix(stderr, want) {
		t.Fatalf("stderr = %q, want prefix %q", stderr, want)
	}
	if len(runner.Calls()) != 0 {
		t.Fatalf("a refused verb ran %d command(s)", len(runner.Calls()))
	}
}

// writeCatalog writes platform.toml beside the settings: the catalog a site or
// the toolchain points at with `repo`.
func writeCatalog(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "platform.toml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write platform.toml: %v", err)
	}
}

// TestSiteRepoResolvesAgainstTheCheckout pins the point of `repo`: a site names a
// catalog entry instead of spelling out the workspace's vendor layout, and its
// `dir` (defaulting to the checkout itself) and `dist` are relative to that
// checkout. An entry without `repo` keeps resolving against the root.
func TestSiteRepoResolvesAgainstTheCheckout(t *testing.T) {
	root := t.TempDir()
	writeSettings(t, root, `
[site.blog]
label = "Blog"
repo = "blog"
dist = "dist"
port = 4342
slot = 9442
build = ["bun", "run", "build"]

[site.blog.verbs]
check = ["check"]

[site.docs]
label = "Docs"
repo = "docs"
dir = "site"
dist = "public"
port = 4341
slot = 9441

[site.docs.verbs]
check = ["check"]

[site.kb]
label = "Kb"
dir = "site"
port = 4343
slot = 9443

[site.kb.verbs]
check = ["check"]
`)
	writeCatalog(t, root, `
[repo.blog]
url = "git@github.com:o/blog.git"

[repo.docs]
url = "git@github.com:o/docs.git"
`)

	checkout := func(name string) string { return filepath.Join(root, "vendor", name) }
	okRunner := func() *sys.FakeRunner {
		return &sys.FakeRunner{
			Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
				return sys.Result{ExitCode: 0}, nil
			},
		}
	}

	t.Run("dir defaults to the checkout", func(t *testing.T) {
		runner := okRunner()
		code, stdout, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "check", "blog")
		if code != cli.ExitOK {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if want := "==> Blog: make check"; !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q\ngot:\n%s", want, stdout)
		}
		call := runner.Calls()[0]
		if want := []string{"make", "-C", checkout("blog"), "check"}; !slices.Equal(append([]string{call.Name}, call.Args...), want) {
			t.Fatalf("call = %+v, want %v", call, want)
		}
	})

	t.Run("dir and dist are relative to the checkout", func(t *testing.T) {
		runner := okRunner()
		code, _, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "check", "docs")
		if code != cli.ExitOK {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
		}
		call := runner.Calls()[0]
		if want := []string{"make", "-C", filepath.Join(checkout("docs"), "site"), "check"}; !slices.Equal(append([]string{call.Name}, call.Args...), want) {
			t.Fatalf("call = %+v, want %v", call, want)
		}

		// A dist that exists in the checkout is found there: preview serves it
		// without building.
		if err := os.MkdirAll(filepath.Join(checkout("docs"), "public"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview", "docs")
		if code != cli.ExitOK {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if strings.Contains(stdout, "Running build") {
			t.Fatalf("preview rebuilt a dist that exists in the checkout:\n%s", stdout)
		}
	})

	t.Run("preview builds in the checkout when its dist is missing", func(t *testing.T) {
		runner := okRunner()
		code, stdout, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "preview", "blog")
		if code != cli.ExitOK {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(stdout, "Running build for Blog...") {
			t.Fatalf("preview did not build the missing dist:\n%s", stdout)
		}
		var sawBuild bool
		for _, call := range runner.Calls() {
			if call.Name == "bun" && slices.Equal(call.Args, []string{"run", "build"}) {
				sawBuild = true
				if call.Dir != checkout("blog") {
					t.Fatalf("build dir = %q, want the checkout %q", call.Dir, checkout("blog"))
				}
			}
		}
		if !sawBuild {
			t.Fatalf("preview never ran the build: %+v", runner.Calls())
		}
	})

	t.Run("a site without repo stays root-relative", func(t *testing.T) {
		runner := okRunner()
		code, _, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "check", "kb")
		if code != cli.ExitOK {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr)
		}
		call := runner.Calls()[0]
		if want := []string{"make", "-C", filepath.Join(root, "site"), "check"}; !slices.Equal(append([]string{call.Name}, call.Args...), want) {
			t.Fatalf("call = %+v, want %v", call, want)
		}
	})
}

// TestSiteUnknownRepoIsAUsageError: `repo` names a catalog entry, so a name the
// catalog does not have is refused before any command runs, and the error says
// which key and which name.
func TestSiteUnknownRepoIsAUsageError(t *testing.T) {
	root := t.TempDir()
	writeSettings(t, root, `
[site.blog]
repo = "blag"
port = 4342
slot = 9442

[site.blog.verbs]
check = ["check"]
`)
	writeCatalog(t, root, `
[repo.blog]
url = "git@github.com:o/blog.git"
`)
	runner := &sys.FakeRunner{
		Handler: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{ExitCode: 0}, nil
		},
	}
	code, _, stderr := runSiteCmd(t, &cli.Env{RootDir: root, Runner: runner}, "check", "blog")
	if code != cli.ExitUsage {
		t.Fatalf("code = %d, want %d (stderr=%q)", code, cli.ExitUsage, stderr)
	}
	for _, want := range []string{"cli:bad-args:", "site.blog.repo", `"blag"`, "blog"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	if len(runner.Calls()) != 0 {
		t.Fatalf("a refused site ran %d command(s)", len(runner.Calls()))
	}
}
