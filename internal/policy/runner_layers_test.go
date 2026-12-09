package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// layers is a home and a workstation root, each of which may hold a runner.toml.
// RunnerPaths resolves the user layer under home and the root layer under root,
// so no test reads the machine's own home, and xdg stays empty unless a test
// pins the override.
type layers struct {
	home string
	root string
}

func newLayers(t *testing.T) layers {
	t.Helper()
	base := t.TempDir()
	l := layers{home: filepath.Join(base, "home"), root: filepath.Join(base, "root")}
	for _, dir := range []string{l.home, l.root} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	return l
}

// files is the lookup RunnerPaths resolves for this fixture.
func (l layers) files() []string { return RunnerPaths(l.home, "", l.root) }

func (l layers) writeUser(t *testing.T, body string) {
	t.Helper()
	writeAt(t, l.files()[0], body)
}

func (l layers) writeRoot(t *testing.T, body string) {
	t.Helper()
	writeAt(t, l.files()[1], body)
}

func (l layers) load() (*Runner, error) { return LoadRunnerLayers(l.files()) }

func writeAt(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

const userLayer = runnerBounds + `
git_email = "user@example.com"
start_actor = "user-owner"

[gateway]
key_env = "USER_GATEWAY_KEY"
` + runnerWriterRoute + runnerRepos

const rootLayer = `
max_concurrent = 4

[gateway]
host = "gw.internal"
`

func TestLoadRunnerLayersUserOnly(t *testing.T) {
	l := newLayers(t)
	l.writeUser(t, userLayer)

	r, err := l.load()
	if err != nil {
		t.Fatalf("LoadRunnerLayers: %v", err)
	}
	if r.MaxConcurrent != 2 || r.BaseImage != "example.com/agent-base:1" {
		t.Fatalf("bounds = %d/%q, want the user layer's", r.MaxConcurrent, r.BaseImage)
	}
	if got := r.GitIdentityEmail(); got != "user@example.com" {
		t.Fatalf("git identity email = %q, want the user layer's", got)
	}
	if got := r.Gateway.KeyEnvName(); got != "USER_GATEWAY_KEY" {
		t.Fatalf("gateway key env = %q, want the user layer's", got)
	}
	if !r.Repos["alpha"].Enabled {
		t.Fatalf("alpha = %+v, want it enabled by the user layer", r.Repos["alpha"])
	}
}

func TestLoadRunnerLayersRootOnly(t *testing.T) {
	l := newLayers(t)
	l.writeRoot(t, rootOnlyLayer())

	r, err := l.load()
	if err != nil {
		t.Fatalf("LoadRunnerLayers: %v", err)
	}
	if r.MaxConcurrent != 4 {
		t.Fatalf("max_concurrent = %d, want the root layer's 4", r.MaxConcurrent)
	}
	if got := r.Gateway.Host; got != "gw.internal" {
		t.Fatalf("gateway.host = %q, want the root layer's", got)
	}
	if got := r.Roles["writer"].Routes[0].Model; got != "deepseek-v4-pro" {
		t.Fatalf("writer model = %q, want the root layer's", got)
	}
	if got := r.GitIdentityEmail(); got != DefaultGitEmail {
		t.Fatalf("git identity email = %q, want the default", got)
	}
}

// rootOnlyLayer is one complete runner.toml, so the root layer can be exercised
// without a user file under it.
func rootOnlyLayer() string {
	body := strings.Replace(runnerText(runnerWriterRoute), "max_concurrent = 2", "max_concurrent = 4", 1)
	return body + `
[gateway]
host = "gw.internal"
`
}

func TestLoadRunnerLayersBoth(t *testing.T) {
	l := newLayers(t)
	l.writeUser(t, userLayer)
	l.writeRoot(t, rootLayer)

	r, err := l.load()
	if err != nil {
		t.Fatalf("LoadRunnerLayers: %v", err)
	}

	t.Run("the root file overrides the keys it declares", func(t *testing.T) {
		if r.MaxConcurrent != 4 {
			t.Fatalf("max_concurrent = %d, want the root layer's 4", r.MaxConcurrent)
		}
	})

	t.Run("keys only the user file sets survive", func(t *testing.T) {
		if got := r.BaseImage; got != "example.com/agent-base:1" {
			t.Fatalf("base_image = %q, want the user layer's", got)
		}
		if got := r.StartActor; got != "user-owner" {
			t.Fatalf("start_actor = %q, want the user layer's", got)
		}
		if got := r.Roles["writer"].Routes[0].Model; got != "deepseek-v4-pro" {
			t.Fatalf("writer model = %q, want the user layer's", got)
		}
		if !reflect.DeepEqual(r.Repos["uta"].ExtraProtectedPaths, []string{"scripts/**"}) {
			t.Fatalf("uta extra_protected_paths = %v, want the user layer's", r.Repos["uta"].ExtraProtectedPaths)
		}
		if got := r.GitIdentityEmail(); got != "user@example.com" {
			t.Fatalf("git identity email = %q, want the user layer's", got)
		}
	})

	t.Run("one table merges key by key", func(t *testing.T) {
		if got := r.Gateway.Host; got != "gw.internal" {
			t.Fatalf("gateway.host = %q, want the root layer's", got)
		}
		if got := r.Gateway.KeyEnvName(); got != "USER_GATEWAY_KEY" {
			t.Fatalf("gateway key env = %q, want the user layer's", got)
		}
	})
}

// A [repos.<name>] entry is one key: a layer that declares the entry replaces
// the whole entry rather than adding to it, because that is how a table decodes
// into a map. Pinning it keeps the next reader from assuming a field merge.
func TestLoadRunnerLayersRepoEntryIsOneKey(t *testing.T) {
	l := newLayers(t)
	l.writeUser(t, userLayer)
	l.writeRoot(t, rootLayer+`
[repos.alpha]
enabled = true
`)

	r, err := l.load()
	if err != nil {
		t.Fatalf("LoadRunnerLayers: %v", err)
	}
	if got := r.Repos["alpha"].GateCmd; got != "" {
		t.Fatalf("alpha gate_cmd = %q, want the root layer's entry to replace the user's", got)
	}
	if !r.Repos["alpha"].Enabled || !r.Repos["uta"].Enabled {
		t.Fatalf("repos = %+v, want both still enabled", r.Repos)
	}
}

func TestLoadRunnerLayersUnknownKeyNamesTheFile(t *testing.T) {
	t.Run("the root layer's unknown key", func(t *testing.T) {
		l := newLayers(t)
		l.writeUser(t, userLayer)
		l.writeRoot(t, "max_concurren = 2\n"+rootLayer)

		_, err := l.load()
		if err == nil {
			t.Fatal("LoadRunnerLayers accepted an unknown key")
		}
		if rootFile := l.files()[1]; !strings.Contains(err.Error(), rootFile) {
			t.Fatalf("err = %q, want the root file %q", err, rootFile)
		}
		if !strings.Contains(err.Error(), "max_concurren") {
			t.Fatalf("err = %q, want the offending key", err)
		}
	})

	t.Run("the user layer's unknown key", func(t *testing.T) {
		l := newLayers(t)
		l.writeUser(t, userLayer+"base_imgae = \"x\"\n")

		_, err := l.load()
		if err == nil {
			t.Fatal("LoadRunnerLayers accepted an unknown key")
		}
		if userFile := l.files()[0]; !strings.Contains(err.Error(), userFile) {
			t.Fatalf("err = %q, want the user file %q", err, userFile)
		}
	})
}

func TestLoadRunnerLayersWithoutFilesNamesBothPaths(t *testing.T) {
	l := newLayers(t)

	_, err := l.load()
	if err == nil {
		t.Fatal("LoadRunnerLayers loaded a config with neither file present")
	}
	if !strings.Contains(err.Error(), "no runner.toml") {
		t.Fatalf("err = %q, want it to say no runner.toml was found", err)
	}
	for _, path := range l.files() {
		if !strings.Contains(err.Error(), path) {
			t.Fatalf("err = %q, want it to name %q", err, path)
		}
	}
}

func TestRunnerPaths(t *testing.T) {
	home, root := "/home/example", "/ws"
	cases := []struct {
		name string
		xdg  string
		want []string
	}{
		{
			name: "no XDG override searches the home's .config",
			want: []string{
				filepath.Join(home, ".config", "uta", "runner.toml"),
				filepath.Join(root, ".config", "uta", "runner.toml"),
			},
		},
		{
			name: "an XDG override replaces the home's .config",
			xdg:  "/xdg",
			want: []string{
				filepath.Join("/xdg", "uta", "runner.toml"),
				filepath.Join(root, ".config", "uta", "runner.toml"),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RunnerPaths(home, tc.xdg, root); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("RunnerPaths = %v, want %v", got, tc.want)
			}
		})
	}
}
