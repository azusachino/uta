package workstation

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeCatalog writes body as platform.toml under a fresh temp root and returns the root.
func writeCatalog(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, CatalogFile), []byte(body), 0o644); err != nil {
		t.Fatalf("write platform.toml: %v", err)
	}
	return root
}

const fixtureCatalog = `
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
dupes = ["mid", "mid", "zeta"]

[ref.zeta-ref]
url = "https://github.com/fixture/zeta-ref.git"
gist = "A reference in the second domain."
category = "shelf"
domain = "second"

[ref.alpha-ref]
url = "https://github.com/fixture/alpha-ref.git"
gist = "A reference in the first domain."
category = "shelf"
domain = "first"

[ref.loose-ref]
url = "https://github.com/fixture/loose-ref.git"
gist = "A reference with no category, so it is uncategorised."
`

func TestLoadCatalogModel(t *testing.T) {
	root := writeCatalog(t, fixtureCatalog)
	cat, err := LoadCatalog(filepath.Join(root, CatalogFile))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	t.Run("keeps document order", func(t *testing.T) {
		want := []string{"zeta", "alpha", "mid"}
		if !reflect.DeepEqual(cat.RepoOrder, want) {
			t.Fatalf("RepoOrder = %v, want %v", cat.RepoOrder, want)
		}
		got := []string{}
		for _, entry := range cat.Entries() {
			got = append(got, entry.Name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Entries() = %v, want %v", got, want)
		}
	})

	t.Run("repo fields and defaults", func(t *testing.T) {
		alpha := cat.Repos["alpha"]
		if alpha.Branch != "trunk" || alpha.Class != "personal" || alpha.Gist != "Second in the file." {
			t.Fatalf("alpha = %+v", alpha)
		}
		if alpha.Rel() != "vendor/alpha" || alpha.Path(root) != filepath.Join(root, "vendor", "alpha") {
			t.Fatalf("alpha rel=%q path=%q", alpha.Rel(), alpha.Path(root))
		}
		if got := cat.Repos["zeta"].Class; got != "live" {
			t.Fatalf("default class = %q, want live", got)
		}
	})

	t.Run("refs keep category domain and document order", func(t *testing.T) {
		want := []string{"zeta-ref", "alpha-ref", "loose-ref"}
		if !reflect.DeepEqual(cat.RefOrder, want) {
			t.Fatalf("RefOrder = %v, want %v", cat.RefOrder, want)
		}
		loose := cat.Refs["loose-ref"]
		if loose.Domain != Uncategorised {
			t.Fatalf("loose ref domain = %q, want %q", loose.Domain, Uncategorised)
		}
		zeta := cat.Refs["zeta-ref"]
		if zeta.Category != "shelf" || zeta.Domain != "second" || zeta.Cloned(root) {
			t.Fatalf("zeta ref = %+v", zeta)
		}
		if zeta.Rel() != "refs/shelf/zeta-ref" {
			t.Fatalf("zeta ref rel = %q", zeta.Rel())
		}
	})

	t.Run("group repos defaults to every entry", func(t *testing.T) {
		if got := cat.Groups["repos"]; !reflect.DeepEqual(got, cat.RepoOrder) {
			t.Fatalf("repos group = %v, want %v", got, cat.RepoOrder)
		}
	})
}

func TestLoadCatalogRejects(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "unknown class",
			body: "[repo.bad]\nurl = \"u\"\nbranch = \"main\"\nclass = \"secret\"\ngist = \"g\"\n",
			want: "invalid class",
		},
		{
			name: "malformed toml",
			body: "[repo.broken\nurl = \"",
			want: "parse",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeCatalog(t, tc.body)
			_, err := LoadCatalog(filepath.Join(root, CatalogFile))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadCatalog error = %v, want containing %q", err, tc.want)
			}
		})
	}

	t.Run("missing file", func(t *testing.T) {
		if _, err := LoadCatalog(filepath.Join(t.TempDir(), CatalogFile)); err == nil {
			t.Fatal("expected error for a missing catalog")
		}
	})
}

func TestVendoredAndCloned(t *testing.T) {
	root := writeCatalog(t, fixtureCatalog)
	cat, err := LoadCatalog(filepath.Join(root, CatalogFile))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, dir := range []string{
		filepath.Join(root, "vendor", "alpha", ".git"),
		filepath.Join(root, "refs", "shelf", "zeta-ref", ".git"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if !cat.Repos["alpha"].Vendored(root) {
		t.Fatal("alpha should be vendored")
	}
	if cat.Repos["zeta"].Vendored(root) {
		t.Fatal("zeta should not be vendored")
	}
	if !cat.Refs["zeta-ref"].Cloned(root) {
		t.Fatal("zeta-ref should be cloned")
	}
	if cat.Refs["alpha-ref"].Cloned(root) {
		t.Fatal("alpha-ref should not be cloned")
	}
}

func TestSelect(t *testing.T) {
	root := writeCatalog(t, fixtureCatalog)
	cat, err := LoadCatalog(filepath.Join(root, CatalogFile))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	names := func(entries []Repo) []string {
		out := make([]string, 0, len(entries))
		for _, entry := range entries {
			out = append(out, entry.Name)
		}
		return out
	}

	cases := []struct {
		name    string
		sel     Selection
		want    []string
		wantErr string
	}{
		{
			name: "no selection takes every entry in document order",
			sel:  Selection{},
			want: []string{"zeta", "alpha", "mid"},
		},
		{
			name: "names keep the order given and collapse duplicates",
			sel:  Selection{Names: []string{"mid", "zeta", "mid"}},
			want: []string{"mid", "zeta"},
		},
		{
			name: "group members keep the catalog order",
			sel:  Selection{Group: "pair"},
			want: []string{"alpha", "zeta"},
		},
		{
			name: "group members collapse duplicates like names do",
			sel:  Selection{Group: "dupes"},
			want: []string{"mid", "zeta"},
		},
		{
			name: "the default repos group is selectable",
			sel:  Selection{Group: "repos"},
			want: []string{"zeta", "alpha", "mid"},
		},
		{
			name:    "group and names together are refused",
			sel:     Selection{Names: []string{"alpha"}, Group: "pair"},
			wantErr: "choose either GROUP or NAMES, not both",
		},
		{
			name:    "unknown group lists the known ones sorted",
			sel:     Selection{Group: "nope"},
			wantErr: "unknown group 'nope'. known: dupes, pair, repos",
		},
		{
			name:    "unknown names are listed in the order given",
			sel:     Selection{Names: []string{"nope", "alpha", "also-nope"}},
			wantErr: "not in platform.toml: nope, also-nope",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cat.Select(tc.sel)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("Select error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := names(got); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Select = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRefsByDomain(t *testing.T) {
	root := writeCatalog(t, `
[ref.zeta-ref]
url = "https://github.com/fixture/zeta-ref.git"
gist = "Second domain, second name."
category = "shelf"
domain = "second"

[ref.beta-ref]
url = "https://github.com/fixture/beta-ref.git"
gist = "First domain, second name."
category = "shelf"
domain = "first"

[ref.alpha-ref]
url = "https://github.com/fixture/alpha-ref.git"
gist = "First domain, first name."
category = "shelf"
domain = "first"

[ref.loose-ref]
url = "https://github.com/fixture/loose-ref.git"
gist = "No category at all."
`)
	cat, err := LoadCatalog(filepath.Join(root, CatalogFile))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got := []string{}
	for _, group := range cat.RefsByDomain() {
		names := make([]string, 0, len(group.Refs))
		for _, ref := range group.Refs {
			names = append(names, ref.Name)
		}
		got = append(got, group.Domain+": "+strings.Join(names, ","))
	}
	want := []string{"first: alpha-ref,beta-ref", "second: zeta-ref", Uncategorised + ": loose-ref"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RefsByDomain = %v, want %v", got, want)
	}
}

func TestCloneURL(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want string
		err  bool
	}{
		{name: "a GitHub web URL becomes SSH", url: "https://github.com/owner/repo.git", want: "git@github.com:owner/repo.git"},
		{name: "a GitHub web URL without the suffix", url: "https://github.com/owner/repo", want: "git@github.com:owner/repo.git"},
		{name: "a trailing slash is accepted", url: "https://github.com/owner/repo/", want: "git@github.com:owner/repo.git"},
		{name: "an SSH address passes through", url: "git@github.com:owner/repo.git", want: "git@github.com:owner/repo.git"},
		{name: "an ssh scheme passes through", url: "ssh://git@host/owner/repo.git", want: "ssh://git@host/owner/repo.git"},
		{name: "a file URL passes through", url: "file:///srv/repo.git", want: "file:///srv/repo.git"},
		{name: "an absolute local path passes through", url: "/srv/repo.git", want: "/srv/repo.git"},
		{name: "a relative local path passes through", url: "../repo.git", want: "../repo.git"},
		{name: "an https non-GitHub URL is refused", url: "https://example.com/owner/repo.git", err: true},
		{name: "a bare host path is refused", url: "example.com/owner/repo.git", err: true},
		{name: "an empty URL is refused", url: "", err: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CloneURL(tc.url)
			if tc.err {
				if err == nil {
					t.Fatalf("CloneURL(%q) = %q, want an error", tc.url, got)
				}
				if err != ErrCloneURL {
					t.Fatalf("error = %v, want %v", err, ErrCloneURL)
				}
				return
			}
			if err != nil {
				t.Fatalf("CloneURL(%q): %v", tc.url, err)
			}
			if got != tc.want {
				t.Fatalf("CloneURL(%q) = %q, want %q", tc.url, got, tc.want)
			}
		})
	}
}

func TestLoadRefsIgnoresTheRepoTable(t *testing.T) {
	root := writeCatalog(t, `
[repo.broken]
url = "git@github.com:fixture/broken.git"
branch = "main"
gist = "An invalid class the catalog reader rejects."
class = "secret"

[ref.shelved]
url = "https://github.com/fixture/shelved.git"
gist = "Shelved under a category."
category = "shelf"

[ref.loose]
url = "https://github.com/fixture/loose.git"
gist = "No category at all."
`)
	if _, err := LoadCatalog(filepath.Join(root, CatalogFile)); err == nil {
		t.Fatal("LoadCatalog accepted an invalid class; the refs comparison is meaningless")
	}

	refs, order, err := LoadRefs(filepath.Join(root, CatalogFile))
	if err != nil {
		t.Fatalf("LoadRefs: %v", err)
	}
	if !reflect.DeepEqual(order, []string{"shelved", "loose"}) {
		t.Fatalf("order = %v, want document order", order)
	}
	if got := refs["shelved"].Domain; got != "shelf" {
		t.Fatalf("domain = %q, want the category fallback", got)
	}
	if got := refs["loose"].Domain; got != Uncategorised {
		t.Fatalf("domain = %q, want %q", got, Uncategorised)
	}
}
