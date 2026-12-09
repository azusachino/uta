package toolchain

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
	"github.com/spf13/cobra"
)

func runToolchainCmd(env *cli.Env, args ...string) (code int, stdout, stderr string) {
	var outBuf, errBuf bytes.Buffer
	if env.Stdout == nil {
		env.Stdout = &outBuf
	}
	if env.Stderr == nil {
		env.Stderr = &errBuf
	}
	root := &cobra.Command{
		Use:           "uta",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	root.AddCommand(Command(env))
	root.SetArgs(append([]string{"toolchain"}, args...))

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

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

const sharedConfigFixture = `
[tools]
bun = "1.4"
python = "3.15"
uv = "0.13"
ruff = "0.11"
node = "26.13"
java = "corretto-25.0"
"aqua:crate-ci/typos" = "1.52"
`

// sharedConfigPath is where the fixture settings point [toolchain] shared: a
// root-relative path, so a settings file never names an absolute machine path.
const sharedConfigPath = "shared/mise.toml"

// writeSettings writes body as the root's uta.toml: uta's own settings, beside
// the catalog that names the repositories.
func writeSettings(t *testing.T, root, body string) {
	t.Helper()
	writeFile(t, filepath.Join(root, ".config", "uta", "uta.toml"), body)
}

// envFor is an Env whose home holds no settings, so only the root's layer is
// read, and whose environment is empty: $XDG_CONFIG_HOME moves the user layer,
// and the real one belongs to whoever runs the suite.
func envFor(t *testing.T, root string) *cli.Env {
	t.Helper()
	return &cli.Env{RootDir: root, HomeDir: t.TempDir(), EnvVar: func(string) string { return "" }}
}

func TestToolchainCheck(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(t *testing.T, root string)
		wantCode   int
		wantOutSub []string
		wantErrSub string
	}{
		{
			name: "no [toolchain] shared exits 2 and names the key",
			setup: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "platform.toml"), "")
				writeSettings(t, root, "")
			},
			wantCode:   cli.ExitUsage,
			wantErrSub: "no [toolchain] shared configured in uta.toml",
		},
		{
			name: "clean match across root, repo, major.minor, table pin, exception, provider, and nix develop",
			setup: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, sharedConfigPath), sharedConfigFixture)
				writeSettings(t, root, `
[toolchain]
shared = "`+sharedConfigPath+`"

[toolchain.exceptions]
"legacy:python" = "the LLM libraries lag a release behind"
`)
				writeFile(t, filepath.Join(root, "platform.toml"), `
[repo.alpha]
url = "git@github.com:o/alpha.git"
branch = "main"
gist = "Alpha."

[repo.legacy]
url = "git@github.com:o/legacy.git"
branch = "main"
gist = "Exception repo."

[repo.flakerepo]
url = "git@github.com:o/nixrepo.git"
branch = "main"
gist = "Flake repo."

[repo.notcloned]
url = "git@github.com:o/notcloned.git"
branch = "main"
gist = "Not cloned."
`)
				writeFile(t, filepath.Join(root, ".mise.toml"), `
[tools]
bun = "1.4.9"
typos = "1.52.1"
`)
				writeFile(t, filepath.Join(root, "vendor/alpha/mise.toml"), `
[tools]
node = { version = "26.13.1" }
java = "corretto-25.0.2"
`)
				writeFile(t, filepath.Join(root, "vendor/alpha/Makefile"), `
MISE := mise exec --
check: lint
lint:
	@$(MISE) uv run ruff check .
`)
				writeFile(t, filepath.Join(root, "vendor/alpha/.github/workflows/ci.yml"), `
steps:
  - uses: astral-sh/setup-uv@v5
  - run: make -j 2 check
`)
				// Documented exception: legacy:python
				writeFile(t, filepath.Join(root, "vendor/legacy/.mise.toml"), `
[tools]
python = "3.12"
`)
				// nix develop short-circuits CI checks even when Makefile uses uv without pinning
				writeFile(t, filepath.Join(root, "vendor/flakerepo/Makefile"), "check:\n\tuv run pytest\n")
				writeFile(t, filepath.Join(root, "vendor/flakerepo/.github/workflows/ci.yaml"), "steps:\n  - run: nix develop --command make check\n")
				// Unmanaged directory under vendor/ with mismatched pin should be ignored
				writeFile(t, filepath.Join(root, "vendor/retired/.mise.toml"), "[tools]\nrust = \"stable\"\n")
			},
			wantCode:   cli.ExitOK,
			wantOutSub: []string{"toolchain: 4 mise config(s) match the shared pins and what CI runs"},
		},
		{
			name: "[toolchain] repo resolves shared against that catalog checkout",
			setup: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "platform.toml"), `
[repo.shared]
url = "git@github.com:o/shared.git"
`)
				writeFile(t, filepath.Join(root, "vendor", "shared", "mise.shared.toml"), sharedConfigFixture)
				writeSettings(t, root, `
[toolchain]
repo = "shared"
shared = "mise.shared.toml"
`)
				writeFile(t, filepath.Join(root, ".mise.toml"), "[tools]\nbun = \"1.4.9\"\n")
			},
			wantCode:   cli.ExitOK,
			wantOutSub: []string{"toolchain: 2 mise config(s) match the shared pins and what CI runs"},
		},
		{
			name: "detects rust pin, version mismatch, unset version, and unpinned CI tool",
			setup: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, sharedConfigPath), sharedConfigFixture)
				writeSettings(t, root, "[toolchain]\nshared = \""+sharedConfigPath+"\"\n")
				writeFile(t, filepath.Join(root, "platform.toml"), `
[repo.beta]
url = "git@github.com:o/beta.git"
branch = "main"
gist = "Beta."
`)
				writeFile(t, filepath.Join(root, ".mise.toml"), `
[tools]
rust = "1.80"
bun = "1.3.0"
`)
				writeFile(t, filepath.Join(root, "vendor/beta/.mise.toml"), `
[tools]
node = {}
`)
				writeFile(t, filepath.Join(root, "vendor/beta/Makefile"), `
CI_RUN = mise exec --
check: test
test:
	$(CI_RUN) uv run pytest
`)
				writeFile(t, filepath.Join(root, "vendor/beta/.github/workflows/ci.yml"), `
steps:
  - run: make check
`)
			},
			wantCode: cli.ExitFail,
			wantOutSub: []string{
				"root: rust is pinned in mise; rustup owns Rust",
				"root: bun 1.3 differs from shared 1.4",
				"beta: node ? differs from shared 26.13",
				`beta: CI runs "test" which needs uv, but beta does not pin it (shared 0.13)`,
				"toolchain: 4 problem(s); pin the shared version or change the shared config",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			code, stdout, stderr := runToolchainCmd(envFor(t, root), "check")
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout, stderr)
			}
			for _, sub := range tc.wantOutSub {
				if !strings.Contains(stdout, sub) {
					t.Fatalf("stdout missing %q\ngot:\n%s", sub, stdout)
				}
			}
			if tc.wantErrSub != "" && !strings.Contains(stderr, tc.wantErrSub) {
				t.Fatalf("stderr = %q, want substring %q", stderr, tc.wantErrSub)
			}
		})
	}

	t.Run("a configured shared config that is not there shows the path", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "platform.toml"), "")
		writeSettings(t, root, "[toolchain]\nshared = \""+sharedConfigPath+"\"\n")
		code, _, stderr := runToolchainCmd(envFor(t, root), "check")
		if code != cli.ExitUsage || !strings.Contains(stderr, "missing shared mise config: "+filepath.Join(root, sharedConfigPath)) {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("missing platform.toml exits 2", func(t *testing.T) {
		code, _, stderr := runToolchainCmd(envFor(t, t.TempDir()), "check")
		if code != cli.ExitUsage || !strings.Contains(stderr, "missing platform.toml") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	// `repo` names a [repo.*] entry, so a name the catalog does not have is a
	// usage error naming the key that set it and the name it was given.
	t.Run("an unknown toolchain repo exits 2 naming the key and the name", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "platform.toml"), `
[repo.shared]
url = "git@github.com:o/shared.git"
`)
		writeFile(t, filepath.Join(root, "shared", "mise.shared.toml"), sharedConfigFixture)
		writeSettings(t, root, `
[toolchain]
repo = "shred"
shared = "mise.shared.toml"
`)
		code, _, stderr := runToolchainCmd(envFor(t, root), "check")
		if code != cli.ExitUsage {
			t.Fatalf("code=%d, want %d (stderr=%q)", code, cli.ExitUsage, stderr)
		}
		for _, want := range []string{"toolchain.repo", `"shred"`, "shared"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr, want)
			}
		}
	})
}
