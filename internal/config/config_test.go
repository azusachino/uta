package config

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// fixture is a user config home and a workstation root, each of which may hold a
// uta.toml. A nil file means the layer is absent.
type fixture struct {
	home string
	root string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(base, "root")
	for _, dir := range []string{home, root} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	return fixture{home: home, root: root}
}

func (f fixture) writeUser(t *testing.T, body string) {
	t.Helper()
	writeAt(t, filepath.Join(UserDir(f.home, ""), File), body)
}

func (f fixture) writeRoot(t *testing.T, body string) {
	t.Helper()
	writeAt(t, filepath.Join(f.root, ".config", Dir, File), body)
}

func writeAt(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func load(t *testing.T, f fixture) (Settings, error) {
	t.Helper()
	return Load(f.home, "", f.root)
}

const userSettings = `
[site.docs]
label = "User Docs"
aliases = ["kb"]
dist = "site"
port = 4341
slot = 9441
build = ["make", "build-docs"]
env = ["SITE=docs"]

[site.docs.verbs]
check = ["check"]
e2e = ["e2e"]

[site.only-user]
port = 4400

[toolchain]
shared = "user/mise.toml"

[toolchain.exceptions]
"legacy:python" = "the wheels lag behind"

[skills]
owners = ["user-owner"]
`

const rootSettings = `
[site.docs]
port = 5000

[site.docs.verbs]
check = ["check", "build-docs"]

[site.only-root]
label = "Root Only"
port = 4401

[toolchain]
shared = "root/mise.toml"

[skills]
owners = ["root-owner", "root-org"]
`

func TestLoadUserOnly(t *testing.T) {
	f := newFixture(t)
	f.writeUser(t, userSettings)

	cfg, err := load(t, f)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Toolchain.Shared; got != "user/mise.toml" {
		t.Fatalf("shared = %q", got)
	}
	if got := cfg.Toolchain.Exceptions["legacy:python"]; got != "the wheels lag behind" {
		t.Fatalf("exception = %q", got)
	}
	if want := []string{"user-owner"}; !reflect.DeepEqual(cfg.Skills.Owners, want) {
		t.Fatalf("owners = %v, want %v", cfg.Skills.Owners, want)
	}
	if want := []string{"docs", "only-user"}; !reflect.DeepEqual(cfg.SiteOrder, want) {
		t.Fatalf("site order = %v, want %v", cfg.SiteOrder, want)
	}
	docs := cfg.Site["docs"]
	if docs.Label != "User Docs" || docs.Port != 4341 || docs.Slot != 9441 {
		t.Fatalf("docs = %+v", docs)
	}
	if want := []string{"check", "e2e"}; !reflect.DeepEqual(mapKeys(docs.Verbs), want) {
		t.Fatalf("docs verbs = %v, want %v", mapKeys(docs.Verbs), want)
	}
}

func TestLoadRootOnly(t *testing.T) {
	f := newFixture(t)
	f.writeRoot(t, rootSettings)

	cfg, err := load(t, f)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Toolchain.Shared; got != "root/mise.toml" {
		t.Fatalf("shared = %q", got)
	}
	if want := []string{"root-owner", "root-org"}; !reflect.DeepEqual(cfg.Skills.Owners, want) {
		t.Fatalf("owners = %v, want %v", cfg.Skills.Owners, want)
	}
	if want := []string{"docs", "only-root"}; !reflect.DeepEqual(cfg.SiteOrder, want) {
		t.Fatalf("site order = %v, want %v", cfg.SiteOrder, want)
	}
	if got := cfg.Site["only-root"].Label; got != "Root Only" {
		t.Fatalf("only-root label = %q", got)
	}
	if got := cfg.Site["docs"].Port; got != 5000 {
		t.Fatalf("docs port = %d", got)
	}
}

func TestLoadBothLayers(t *testing.T) {
	f := newFixture(t)
	f.writeUser(t, userSettings)
	f.writeRoot(t, rootSettings)

	cfg, err := load(t, f)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	t.Run("the root file overrides the keys it declares", func(t *testing.T) {
		if got := cfg.Toolchain.Shared; got != "root/mise.toml" {
			t.Fatalf("shared = %q, want the root layer", got)
		}
		if got := cfg.Site["docs"].Port; got != 5000 {
			t.Fatalf("docs port = %d, want the root layer's 5000", got)
		}
		if want := []string{"root-owner", "root-org"}; !reflect.DeepEqual(cfg.Skills.Owners, want) {
			t.Fatalf("owners = %v, want the root layer's %v", cfg.Skills.Owners, want)
		}
	})

	t.Run("keys only the user file sets survive", func(t *testing.T) {
		docs := cfg.Site["docs"]
		if docs.Label != "User Docs" {
			t.Fatalf("docs label = %q, want the user layer's", docs.Label)
		}
		if !reflect.DeepEqual(docs.Aliases, []string{"kb"}) {
			t.Fatalf("docs aliases = %v, want the user layer's", docs.Aliases)
		}
		if docs.Slot != 9441 || !reflect.DeepEqual(docs.Env, []string{"SITE=docs"}) {
			t.Fatalf("docs slot/env = %d/%v, want the user layer's", docs.Slot, docs.Env)
		}
		if got := docs.DistPath(f.root); got != filepath.Join(f.root, "site") {
			t.Fatalf("docs dist = %q, want the user layer's", got)
		}
		if got := cfg.Toolchain.Exceptions["legacy:python"]; got != "the wheels lag behind" {
			t.Fatalf("exception = %q, want the user layer's", got)
		}
	})

	t.Run("verbs merge per verb", func(t *testing.T) {
		docs := cfg.Site["docs"]
		if want := []string{"check", "build-docs"}; !reflect.DeepEqual(docs.Verbs["check"], want) {
			t.Fatalf("check verb = %v, want the root layer's %v", docs.Verbs["check"], want)
		}
		if want := []string{"e2e"}; !reflect.DeepEqual(docs.Verbs["e2e"], want) {
			t.Fatalf("e2e verb = %v, want the user layer's %v", docs.Verbs["e2e"], want)
		}
	})

	t.Run("site order is the user layer's ids, then the root only ones", func(t *testing.T) {
		if want := []string{"docs", "only-user", "only-root"}; !reflect.DeepEqual(cfg.SiteOrder, want) {
			t.Fatalf("site order = %v, want %v", cfg.SiteOrder, want)
		}
		got := make([]string, 0, len(cfg.SiteOrder))
		for _, site := range cfg.SiteList() {
			got = append(got, site.ID)
		}
		if want := []string{"docs", "only-user", "only-root"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("SiteList() = %v, want %v", got, want)
		}
	})
}

func TestLoadWithoutFiles(t *testing.T) {
	f := newFixture(t)
	cfg, err := load(t, f)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Toolchain.Shared != "" || len(cfg.Skills.Owners) != 0 || len(cfg.SiteOrder) != 0 {
		t.Fatalf("empty settings = %+v", cfg)
	}
}

func TestLoadUnknownKeyNamesTheFile(t *testing.T) {
	f := newFixture(t)
	f.writeUser(t, "[site.docs]\nport = 1\n")
	f.writeRoot(t, "[site.docs]\nportt = 2\n")

	_, err := load(t, f)
	if err == nil {
		t.Fatal("Load accepted an unknown key")
	}
	if want := filepath.Join(f.root, ".config", Dir, File); !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want the root file %q", err, want)
	}
	if !strings.Contains(err.Error(), "site.docs.portt") {
		t.Fatalf("err = %q, want the offending key", err)
	}

	t.Run("the user file's own unknown key is named too", func(t *testing.T) {
		f := newFixture(t)
		f.writeUser(t, "[toolchain]\nshare = \"x\"\n")
		_, err := load(t, f)
		if err == nil || !strings.Contains(err.Error(), filepath.Join(UserDir(f.home, ""), File)) {
			t.Fatalf("err = %v, want the user file named", err)
		}
	})
}

func TestUserDir(t *testing.T) {
	home := "/home/example"
	cases := []struct {
		name string
		xdg  string
		want string
	}{
		{name: "no XDG override uses the home's .config", want: filepath.Join(home, ".config", "uta")},
		{name: "an XDG override wins", xdg: "/xdg", want: filepath.Join("/xdg", "uta")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := UserDir(home, tc.xdg); got != tc.want {
				t.Fatalf("UserDir = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPaths(t *testing.T) {
	got := Paths("/cfg/uta", "/ws", "runner.toml")
	want := []string{filepath.Join("/cfg/uta", "runner.toml"), filepath.Join("/ws", ".config", "uta", "runner.toml")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Paths = %v, want %v", got, want)
	}

	withoutRoot := Paths("/cfg/uta", "", "uta.toml")
	if want := []string{filepath.Join("/cfg/uta", "uta.toml")}; !reflect.DeepEqual(withoutRoot, want) {
		t.Fatalf("Paths without root = %v, want %v", withoutRoot, want)
	}
}

func TestLoadTriliumLayers(t *testing.T) {
	f := newFixture(t)
	f.writeUser(t, "[trilium]\nurl = \"https://user.example\"\ntoken_env = \"USER_TOKEN\"\n")
	f.writeRoot(t, "[trilium]\nurl = \"https://root.example\"\n")

	cfg, err := load(t, f)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Trilium.URL; got != "https://root.example" {
		t.Fatalf("trilium url = %q, want the root layer's", got)
	}
	if got := cfg.Trilium.TokenEnv; got != "USER_TOKEN" {
		t.Fatalf("trilium token_env = %q, want the user layer's", got)
	}

	empty := newFixture(t)
	cfg, err = load(t, empty)
	if err != nil {
		t.Fatalf("Load empty: %v", err)
	}
	if cfg.Trilium.URL != "" {
		t.Fatalf("trilium url = %q, want empty", cfg.Trilium.URL)
	}
	if got := cfg.Trilium.TokenEnv; got != DefaultTriliumTokenEnv {
		t.Fatalf("trilium token_env = %q, want %q", got, DefaultTriliumTokenEnv)
	}
}

func TestLoadTriliumRejectsUnknownKey(t *testing.T) {
	f := newFixture(t)
	f.writeRoot(t, "[trilium]\nurl = \"https://x.example\"\ntoken = \"nope\"\n")
	_, err := load(t, f)
	if err == nil || !strings.Contains(err.Error(), "trilium.token") {
		t.Fatalf("Load err = %v, want the unknown key named", err)
	}
}

// TestDecodeLayers pins the generic path another uta-owned file reuses.
func TestDecodeLayers(t *testing.T) {
	var target struct {
		Name  string `toml:"name"`
		Count int    `toml:"count"`
	}

	dir := t.TempDir()
	low := filepath.Join(dir, "low.toml")
	high := filepath.Join(dir, "high.toml")
	missing := filepath.Join(dir, "absent.toml")
	writeAt(t, low, "name = \"low\"\ncount = 1\n")
	writeAt(t, high, "name = \"high\"\n")

	if err := Decode([]string{missing, low, high}, &target); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if target.Name != "high" {
		t.Fatalf("name = %q, want the higher layer", target.Name)
	}
	if target.Count != 1 {
		t.Fatalf("count = %d, want the lower layer's value kept", target.Count)
	}

	bad := filepath.Join(dir, "bad.toml")
	writeAt(t, bad, "nope = true\n")
	if err := Decode([]string{bad}, &target); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("Decode err = %v, want it to name %s", err, bad)
	}
}

func mapKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// TestRepoKeyMerges pins `repo` as one more site field and one more [toolchain]
// key: the layer that declares it wins, and a layer that does not keeps the
// other's value instead of clearing it.
func TestRepoKeyMerges(t *testing.T) {
	const user = `
[site.blog]
repo = "user-blog"
port = 4400

[toolchain]
repo = "user-shared"
shared = "mise.toml"
`

	t.Run("a key only the user layer declares survives", func(t *testing.T) {
		f := newFixture(t)
		f.writeUser(t, user)
		f.writeRoot(t, "[site.blog]\nport = 5000\n\n[toolchain]\nshared = \"root/mise.toml\"\n")

		cfg, err := load(t, f)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if got := cfg.Site["blog"].Repo; got != "user-blog" {
			t.Fatalf("site repo = %q, want the user layer's", got)
		}
		if got := cfg.Toolchain.Repo; got != "user-shared" {
			t.Fatalf("toolchain repo = %q, want the user layer's", got)
		}
		if got := cfg.Site["blog"].Port; got != 5000 {
			t.Fatalf("docs port = %d, want the root layer's", got)
		}
	})

	t.Run("the root layer overrides the repo it declares", func(t *testing.T) {
		f := newFixture(t)
		f.writeUser(t, user)
		f.writeRoot(t, "[site.blog]\nrepo = \"root-blog\"\n\n[toolchain]\nrepo = \"root-shared\"\n")

		cfg, err := load(t, f)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if got := cfg.Site["blog"].Repo; got != "root-blog" {
			t.Fatalf("site repo = %q, want the root layer's", got)
		}
		if got := cfg.Toolchain.Repo; got != "root-shared" {
			t.Fatalf("toolchain repo = %q, want the root layer's", got)
		}
		if got := cfg.Site["blog"].Port; got != 4400 {
			t.Fatalf("docs port = %d, want the user layer's", got)
		}
		if got := cfg.Toolchain.Shared; got != "mise.toml" {
			t.Fatalf("shared = %q, want the user layer's", got)
		}
	})
}
