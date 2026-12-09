package scratch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

// scratchFixture makes a workstation root holding an empty .tmp/ scratch area.
func scratchFixture(t *testing.T) (root, tmp string) {
	t.Helper()
	root = t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "platform.toml"), []byte("[group]\n"), 0o644); err != nil {
		t.Fatalf("write platform.toml: %v", err)
	}
	tmp = filepath.Join(root, ".tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatalf("mkdir .tmp: %v", err)
	}
	return root, tmp
}

// runScratch executes one `uta scratch` invocation and returns its exit code,
// both streams, and the capture the CLI wrote to stdout.
func runScratch(t *testing.T, env *cli.Env, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	env.Stdin = strings.NewReader("")
	env.Stdout = &outBuf
	env.Stderr = &errBuf
	root := &cobra.Command{Use: "uta", SilenceErrors: true, SilenceUsage: true}
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	root.AddCommand(Command(env))
	root.SetArgs(append([]string{"scratch"}, args...))

	err := root.ExecuteContext(context.Background())
	switch {
	case err == nil:
		code = cli.ExitOK
	case errors.As(err, new(*cli.ExitError)):
		var exitErr *cli.ExitError
		_ = errors.As(err, &exitErr)
		code = exitErr.Code
	default:
		code = cli.ExitUsage
	}
	return code, outBuf.String(), errBuf.String()
}

// stamp sets an entry's mtime to seconds on the fixture's clock.
func stamp(t *testing.T, path string, seconds float64) {
	t.Helper()
	at := time.Unix(0, int64(seconds*1e9))
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

// writeEntry writes one file inside .tmp/, creating parent directories.
func writeEntry(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// now is the fixture clock: seven days of window, judged at this instant.
var now = float64(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).Unix())

// daysAgo is a mtime this many days before now.
func daysAgo(days float64) float64 { return now - days*secondsPerDay }

func TestIdleEntries(t *testing.T) {
	cases := []struct {
		name  string
		build func(t *testing.T, tmp string)
		want  []string
		err   string
	}{
		{
			name:  "an empty .tmp/ has nothing to sweep",
			build: func(*testing.T, string) {},
			want:  nil,
		},
		{
			name: "an entry newer than the window stays",
			build: func(t *testing.T, tmp string) {
				writeEntry(t, filepath.Join(tmp, "fresh", "note.md"), "new\n")
				stamp(t, filepath.Join(tmp, "fresh", "note.md"), daysAgo(1))
				stamp(t, filepath.Join(tmp, "fresh"), daysAgo(1))
			},
			want: nil,
		},
		{
			name: "an entry older than the window is idle",
			build: func(t *testing.T, tmp string) {
				writeEntry(t, filepath.Join(tmp, "stale", "note.md"), "old\n")
				stamp(t, filepath.Join(tmp, "stale", "note.md"), daysAgo(30))
				stamp(t, filepath.Join(tmp, "stale"), daysAgo(30))
			},
			want: []string{"stale"},
		},
		{
			name: "one new file deep inside keeps the whole entry",
			build: func(t *testing.T, tmp string) {
				writeEntry(t, filepath.Join(tmp, "revived", "sub", "note.md"), "new\n")
				stamp(t, filepath.Join(tmp, "revived", "sub", "note.md"), daysAgo(0.5))
				stamp(t, filepath.Join(tmp, "revived", "sub"), daysAgo(30))
				stamp(t, filepath.Join(tmp, "revived"), daysAgo(30))
			},
			want: nil,
		},
		{
			name: "a symlink is never idle, whatever it points at",
			build: func(t *testing.T, tmp string) {
				// The target sits outside .tmp/ and is old, so only a sweeper
				// that followed the link would call the entry idle.
				target := filepath.Join(filepath.Dir(tmp), "old-target")
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatalf("mkdir target: %v", err)
				}
				stamp(t, target, daysAgo(30))
				if err := os.Symlink(target, filepath.Join(tmp, "linked")); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			},
			want: nil,
		},
		{
			name: "an entry that is a plain file is swept like any other",
			build: func(t *testing.T, tmp string) {
				writeEntry(t, filepath.Join(tmp, "note.md"), "old\n")
				stamp(t, filepath.Join(tmp, "note.md"), daysAgo(30))
			},
			want: []string{"note.md"},
		},
		{
			name: "entries are reported in name order",
			build: func(t *testing.T, tmp string) {
				for _, name := range []string{"zulu", "alpha", "mike"} {
					writeEntry(t, filepath.Join(tmp, name, "note.md"), "old\n")
					stamp(t, filepath.Join(tmp, name, "note.md"), daysAgo(30))
					stamp(t, filepath.Join(tmp, name), daysAgo(30))
				}
			},
			want: []string{"alpha", "mike", "zulu"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, tmp := scratchFixture(t)
			tc.build(t, tmp)
			got, err := idleEntries(tmp, 7, now)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			gotNames := make([]string, 0, len(got))
			for _, path := range got {
				gotNames = append(gotNames, filepath.Base(path))
				if filepath.Dir(path) != tmp {
					t.Errorf("idle entry %q is not directly under %s", path, tmp)
				}
			}
			sort.Strings(gotNames)
			if strings.Join(gotNames, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("idle entries = %v, want %v", gotNames, tc.want)
			}
		})
	}
}

func TestIdleEntriesRoot(t *testing.T) {
	t.Run("a missing .tmp/ has nothing to sweep", func(t *testing.T) {
		root := t.TempDir()
		got, err := idleEntries(filepath.Join(root, ".tmp"), 7, now)
		if err != nil || len(got) != 0 {
			t.Fatalf("idleEntries = %v, %v; want none and no error", got, err)
		}
	})
	t.Run("a .tmp/ that is a file is an error", func(t *testing.T) {
		root := t.TempDir()
		file := filepath.Join(root, ".tmp")
		writeEntry(t, file, "not a directory\n")
		_, err := idleEntries(file, 7, now)
		if err == nil || !strings.Contains(err.Error(), "scratch root is not a directory") {
			t.Fatalf("error = %v, want a not-a-directory error", err)
		}
	})
	t.Run("a .tmp/ that is a symlink is an error", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "real")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		link := filepath.Join(root, ".tmp")
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := idleEntries(link, 7, now); err == nil {
			t.Fatal("a symlinked scratch root should be refused")
		}
	})
}

// stubTrash replaces the OS Trash call for one test.
func stubTrash(t *testing.T, fn func(ctx context.Context, path string) error) {
	t.Helper()
	previous := moveToTrash
	moveToTrash = func(_ *cli.Env, ctx context.Context, path string) error { return fn(ctx, path) }
	t.Cleanup(func() { moveToTrash = previous })
}

func TestScratchDryRun(t *testing.T) {
	root, tmp := scratchFixture(t)
	writeEntry(t, filepath.Join(tmp, "stale", "note.md"), "old\n")
	stamp(t, filepath.Join(tmp, "stale", "note.md"), daysAgo(30))
	stamp(t, filepath.Join(tmp, "stale"), daysAgo(30))
	writeEntry(t, filepath.Join(tmp, "fresh", "note.md"), "new\n")

	calls := 0
	stubTrash(t, func(context.Context, string) error {
		calls++
		return nil
	})

	code, stdout, stderr := runScratch(t, &cli.Env{RootDir: root}, "--dry-run")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != "would move .tmp/stale\n" {
		t.Fatalf("stdout = %q, want the stale entry only", stdout)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
	if calls != 0 {
		t.Errorf("dry run moved %d entries, want 0", calls)
	}
	if _, err := os.Stat(filepath.Join(tmp, "stale")); err != nil {
		t.Errorf("dry run removed the stale entry: %v", err)
	}
}

func TestScratchNotEmpty(t *testing.T) {
	root, _ := scratchFixture(t)
	code, stdout, stderr := runScratch(t, &cli.Env{RootDir: root}, "--dry-run")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != "nothing in .tmp/ has been idle for 7 days\n" {
		t.Fatalf("stdout = %q", stdout)
	}
}

func TestScratchMoves(t *testing.T) {
	root, tmp := scratchFixture(t)
	for _, name := range []string{"alpha", "zulu"} {
		writeEntry(t, filepath.Join(tmp, name, "note.md"), "old\n")
		stamp(t, filepath.Join(tmp, name, "note.md"), daysAgo(30))
		stamp(t, filepath.Join(tmp, name), daysAgo(30))
	}

	var moved []string
	stubTrash(t, func(_ context.Context, path string) error {
		moved = append(moved, path)
		return nil
	})

	code, stdout, stderr := runScratch(t, &cli.Env{RootDir: root})
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != "moved .tmp/alpha to Trash\nmoved .tmp/zulu to Trash\n" {
		t.Fatalf("stdout = %q", stdout)
	}
	want := []string{filepath.Join(tmp, "alpha"), filepath.Join(tmp, "zulu")}
	if strings.Join(moved, ",") != strings.Join(want, ",") {
		t.Fatalf("moved = %v, want %v", moved, want)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
}

func TestScratchTrashFailure(t *testing.T) {
	root, tmp := scratchFixture(t)
	for _, name := range []string{"alpha", "zulu"} {
		writeEntry(t, filepath.Join(tmp, name, "note.md"), "old\n")
		stamp(t, filepath.Join(tmp, name, "note.md"), daysAgo(30))
		stamp(t, filepath.Join(tmp, name), daysAgo(30))
	}

	stubTrash(t, func(_ context.Context, path string) error {
		if filepath.Base(path) == "alpha" {
			return fmt.Errorf("could not move alpha to Trash: exit 1")
		}
		return nil
	})

	code, stdout, stderr := runScratch(t, &cli.Env{RootDir: root})
	if code != cli.ExitFail {
		t.Fatalf("exit = %d, want %d", code, cli.ExitFail)
	}
	if !strings.Contains(stderr, "could not move alpha to Trash: exit 1") {
		t.Errorf("stderr = %q, want the failure", stderr)
	}
	// One failed move does not stop the rest.
	if stdout != "moved .tmp/zulu to Trash\n" {
		t.Errorf("stdout = %q, want the surviving move", stdout)
	}
}

func TestScratchDays(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    []string
		wantMsg string
		wantErr bool
	}{
		{
			name: "a wider window sweeps nothing",
			args: []string{"--dry-run", "--days", "60"},
			want: nil,
		},
		{
			name: "a narrower window sweeps the entry",
			args: []string{"--dry-run", "--days", "1"},
			want: []string{"would move .tmp/entry"},
		},
		{
			name: "a fractional window is read as a number",
			args: []string{"--dry-run", "--days", "1.5"},
			want: []string{"would move .tmp/entry"},
		},
		{
			name: "an empty window is zero, as the reference reads it",
			args: []string{"--dry-run", "--days", ""},
			want: []string{"would move .tmp/entry"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, tmp := scratchFixture(t)
			writeEntry(t, filepath.Join(tmp, "entry", "note.md"), "old\n")
			stamp(t, filepath.Join(tmp, "entry", "note.md"), now-2*secondsPerDay)
			stamp(t, filepath.Join(tmp, "entry"), now-2*secondsPerDay)

			code, stdout, stderr := runScratch(t, &cli.Env{RootDir: root, Now: func() time.Time {
				return time.Unix(0, int64(now*1e9))
			}}, tc.args...)
			if code != cli.ExitOK {
				t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
			}
			if strings.Join(strings.Split(strings.TrimSuffix(stdout, "\n"), "\n"), "|") != strings.Join(tc.want, "|") {
				if !(len(tc.want) == 0 && strings.HasPrefix(stdout, "nothing in .tmp/")) {
					t.Fatalf("stdout = %q, want %v", stdout, tc.want)
				}
			}
		})
	}
}

func TestScratchInvalidDays(t *testing.T) {
	root, _ := scratchFixture(t)
	code, stdout, stderr := runScratch(t, &cli.Env{RootDir: root}, "--dry-run", "--days", "abc")
	if code != cli.ExitUsage {
		t.Fatalf("exit = %d, want %d", code, cli.ExitUsage)
	}
	if stderr != "invalid --days value: abc\n" {
		t.Errorf("stderr = %q", stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
}

func TestScratchUsage(t *testing.T) {
	root, _ := scratchFixture(t)
	t.Run("an unknown flag is a usage error", func(t *testing.T) {
		if code, _, _ := runScratch(t, &cli.Env{RootDir: root}, "--nope"); code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d", code, cli.ExitUsage)
		}
	})
	t.Run("positional arguments are refused", func(t *testing.T) {
		if code, _, _ := runScratch(t, &cli.Env{RootDir: root}, "extra"); code != cli.ExitUsage {
			t.Fatalf("exit = %d, want %d", code, cli.ExitUsage)
		}
	})
	t.Run("a scratch root that is not a directory fails", func(t *testing.T) {
		brokenRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(brokenRoot, "platform.toml"), []byte("[group]\n"), 0o644); err != nil {
			t.Fatalf("write platform.toml: %v", err)
		}
		if err := os.WriteFile(filepath.Join(brokenRoot, ".tmp"), []byte("not a directory\n"), 0o644); err != nil {
			t.Fatalf("write .tmp: %v", err)
		}
		code, _, stderr := runScratch(t, &cli.Env{RootDir: brokenRoot})
		if code != cli.ExitFail {
			t.Fatalf("exit = %d, want %d", code, cli.ExitFail)
		}
		if !strings.Contains(stderr, "scratch root is not a directory") {
			t.Errorf("stderr = %q", stderr)
		}
	})
}

func TestJsNumber(t *testing.T) {
	cases := []struct {
		raw  string
		want float64
		ok   bool
	}{
		{"7", 7, true},
		{" 7 ", 7, true},
		{"", 0, true},
		{"1.5", 1.5, true},
		{"-2", -2, true},
		{"+2", 2, true},
		{"1e3", 1000, true},
		{"0x10", 16, true},
		{"0o17", 15, true},
		{"0b101", 5, true},
		{"abc", 0, false},
		{"7x", 0, false},
		{"7 7", 0, false},
		{"0xzz", 0, false},
	}
	for _, tc := range cases {
		got, ok := jsNumber(tc.raw)
		if ok != tc.ok {
			t.Errorf("jsNumber(%q) ok = %v, want %v", tc.raw, ok, tc.ok)
			continue
		}
		if ok && got != tc.want {
			t.Errorf("jsNumber(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

// TestTrashViaOS covers the only code that actually moves a file, which the
// command-level cases replace with a stub. The verification matters as much as
// the call: a command that reports success without moving anything must fail.
func TestTrashViaOS(t *testing.T) {
	// Both subtests below drive the Linux branch explicitly; the macOS branch is a
	// different binary name and no test on this host can reach it.
	if runtime.GOOS == "darwin" {
		t.Skip("the Linux trash command is not what this host uses")
	}

	found := func(string) (string, error) { return "/usr/bin/gio", nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }

	cases := []struct {
		name    string
		look    func(string) (string, error)
		result  sys.Result
		trash   bool // the scripted command really removes the path
		wantErr string
	}{
		{
			name:   "a moved path succeeds",
			look:   found,
			result: sys.Result{},
			trash:  true,
		},
		{
			name:    "success without moving anything still fails",
			look:    found,
			result:  sys.Result{},
			wantErr: "could not move entry to Trash: exit 0",
		},
		{
			name:    "a failed command carries its stderr",
			look:    found,
			result:  sys.Result{ExitCode: 1, Stderr: "gio: operation not supported"},
			wantErr: "operation not supported",
		},
		{
			name:    "a missing trash command is named",
			look:    missing,
			result:  sys.Result{},
			wantErr: "no OS Trash command is available",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "entry")
			if err := os.WriteFile(path, []byte("scratch\n"), 0o644); err != nil {
				t.Fatalf("write entry: %v", err)
			}

			previous := lookTrash
			lookTrash = tc.look
			t.Cleanup(func() { lookTrash = previous })

			var calls []sys.Cmd
			runner := &sys.FakeRunner{Handler: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				calls = append(calls, cmd)
				if tc.trash {
					if err := os.RemoveAll(path); err != nil {
						return sys.Result{}, err
					}
				}
				return tc.result, nil
			}}

			err := trashViaOS(&cli.Env{Runner: runner}, context.Background(), path)

			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(calls) != 1 || calls[0].Name != "gio" || !slices.Equal(calls[0].Args, []string{"trash", path}) {
				t.Fatalf("calls = %+v, want one `gio trash %s`", calls, path)
			}
			if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
				t.Fatalf("path still exists after a successful trash: %v", statErr)
			}
		})
	}
}
