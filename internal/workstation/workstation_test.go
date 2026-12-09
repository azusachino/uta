package workstation

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestFindRoot(t *testing.T) {
	fixtureRoot, err := filepath.Abs(filepath.Join("testdata", "valid"))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("UTA_ROOT overrides working directory", func(t *testing.T) {
		t.Setenv("UTA_ROOT", fixtureRoot)
		t.Chdir(t.TempDir())

		got, err := FindRoot()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != fixtureRoot {
			t.Fatalf("FindRoot() = %q, want %q", got, fixtureRoot)
		}
	})

	t.Run("invalid UTA_ROOT fails", func(t *testing.T) {
		t.Setenv("UTA_ROOT", t.TempDir())

		if _, err := FindRoot(); err == nil {
			t.Fatal("expected error for UTA_ROOT missing platform.toml")
		}
	})

	t.Run("walks up from nested working directory", func(t *testing.T) {
		t.Setenv("UTA_ROOT", "")
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, CatalogFile), []byte("[group]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		nested := filepath.Join(root, "a", "b", "c")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(nested)

		got, err := FindRoot()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		gotReal, err := filepath.EvalSymlinks(got)
		if err != nil {
			t.Fatal(err)
		}
		wantReal, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatal(err)
		}
		if gotReal != wantReal {
			t.Fatalf("FindRoot() = %q (resolved %q), want %q", got, gotReal, wantReal)
		}
	})

	t.Run("returns ErrRootNotFound outside workstation", func(t *testing.T) {
		t.Setenv("UTA_ROOT", "")
		t.Chdir(t.TempDir())

		_, err := FindRoot()
		if !errors.Is(err, ErrRootNotFound) {
			t.Fatalf("FindRoot() error = %v, want ErrRootNotFound", err)
		}
	})
}

func TestLoadCatalog(t *testing.T) {
	t.Run("parses repos classes stacks and groups", func(t *testing.T) {
		cat, err := LoadCatalog(filepath.Join("testdata", "valid", CatalogFile))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		wantNames := []string{"cpython", "gamma", "uta"}
		if got := cat.RepoNames(); !reflect.DeepEqual(got, wantNames) {
			t.Fatalf("RepoNames() = %v, want %v", got, wantNames)
		}

		uta := cat.Repos["uta"]
		if uta.Name != "uta" || uta.URL != "git@github.com:azusachino/uta.git" || uta.Branch != "main" || uta.Class != "personal" || uta.Gist != "Personal Go CLI toolset." {
			t.Fatalf("unexpected uta repo: %+v", uta)
		}
		if !reflect.DeepEqual(uta.Stack, []string{"Go", "mise", "Make"}) {
			t.Fatalf("uta.Stack = %v, want [Go mise Make]", uta.Stack)
		}

		if got := cat.Repos["gamma"].Class; got != "live" {
			t.Fatalf("default class = %q, want %q", got, "live")
		}
		if got := cat.Repos["cpython"].Class; got != "external" {
			t.Fatalf("cpython class = %q, want %q", got, "external")
		}
		if got := cat.Groups["cli"]; !reflect.DeepEqual(got, []string{"uta", "gamma"}) {
			t.Fatalf("group cli = %v, want [uta gamma]", got)
		}
	})

	t.Run("rejects invalid files", func(t *testing.T) {
		cases := []struct {
			name string
			path string
		}{
			{name: "unknown class", path: filepath.Join("testdata", "invalid_class", CatalogFile)},
			{name: "malformed toml", path: filepath.Join("testdata", "invalid_toml", CatalogFile)},
			{name: "missing file", path: filepath.Join("testdata", "missing", CatalogFile)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := LoadCatalog(tc.path); err == nil {
					t.Fatal("expected error, got nil")
				}
			})
		}
	})
}
