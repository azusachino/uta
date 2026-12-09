package repo_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

const contextCatalog = `
[repo.alpha]
url = "{{REMOTES}}/alpha.git"
branch = "main"
gist = "First in the file."
stack = ["Go"]

[repo.beta]
url = "{{REMOTES}}/beta.git"
branch = "main"
gist = "Second in the file."

[repo.nodocs]
url = "{{REMOTES}}/nodocs.git"
branch = "main"
gist = "No agent docs at all."

[repo.missing]
url = "{{REMOTES}}/missing.git"
branch = "main"
gist = "Never cloned."

[group]
pair = ["beta", "alpha"]
`

// contextFixture is a workstation whose entries carry their own docs, with one
// entry that has no docs and one that was never cloned.
func contextFixture(t *testing.T) *gitFixture {
	t.Helper()
	f := newGitFixture(t)
	for _, name := range []string{"root", "alpha", "beta", "nodocs"} {
		f.seedRemote(t, name)
	}
	f.writeRootCheckout(t, "vendor/\nplatform.toml\n")
	f.writeCatalog(t, contextCatalog)
	f.cloneVendor(t, "alpha")
	f.cloneVendor(t, "beta")
	f.cloneVendor(t, "nodocs")

	if err := os.WriteFile(filepath.Join(f.root, "vendor", "nodocs", "README.md"), []byte("gone\n"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}
	f.git(t, filepath.Join(f.root, "vendor", "nodocs"), "commit", "-q", "-am", "chore: drop readme")
	if err := os.Remove(filepath.Join(f.root, "vendor", "nodocs", "README.md")); err != nil {
		t.Fatalf("remove readme: %v", err)
	}

	if err := os.WriteFile(filepath.Join(f.root, "vendor", "alpha", "AGENTS.md"), []byte("alpha instructions\n"), 0o644); err != nil {
		t.Fatalf("write agents: %v", err)
	}
	f.git(t, filepath.Join(f.root, "vendor", "alpha"), "add", "AGENTS.md")
	f.git(t, filepath.Join(f.root, "vendor", "alpha"), "commit", "-q", "-m", "docs: agents")

	return f
}

// decodeJSON decodes a context document into generic maps, so assertions name
// the fields a consumer reads rather than the Go struct.
func decodeJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var doc map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode json: %v\n%s", err, raw)
	}
	return doc
}

// child walks a decoded document's object fields.
func child(t *testing.T, value any, path ...string) any {
	t.Helper()
	current := value
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("field %s is not an object: %T", strings.Join(path, "."), current)
		}
		next, ok := object[key]
		if !ok {
			t.Fatalf("field %s missing", strings.Join(path, "."))
		}
		current = next
	}
	return current
}

// assertSortedKeys fails when any object in the document lists its keys out of
// order: the JSON contract is the reference implementation's sorted output.
func assertSortedKeys(t *testing.T, raw string) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var walk func() error
	walk = func() error {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			keys := make([]string, 0)
			for dec.More() {
				keyToken, err := dec.Token()
				if err != nil {
					return err
				}
				key, _ := keyToken.(string)
				keys = append(keys, key)
				if err := walk(); err != nil {
					return err
				}
			}
			if !sort.StringsAreSorted(keys) {
				return fmt.Errorf("unsorted object keys: %v", keys)
			}
			_, err = dec.Token()
			return err
		case '[':
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		}
		return nil
	}
	if err := walk(); err != nil {
		t.Fatalf("json key order: %v\n%s", err, raw)
	}
}

func TestContextHuman(t *testing.T) {
	f := contextFixture(t)
	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "context", "--installed", "beta", "alpha")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitOK, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}

	head := f.git(t, f.root, "rev-parse", "HEAD")
	lines := strings.Split(stdout, "\n")
	wantGit := fmt.Sprintf("workstation Git:   main @ %s (0 changed, 0 untracked)", head[:12])
	if lines[0] != wantGit {
		t.Fatalf("first line = %q, want %q", lines[0], wantGit)
	}
	if lines[1] != "recent commits:" {
		t.Fatalf("second line = %q", lines[1])
	}

	table := strings.Join(lines[2:], "\n")
	if idx := strings.Index(table, "entry  branch"); idx >= 0 {
		table = table[idx:]
	}
	rows := tableRows(table)
	want := [][]string{
		{"beta", "main", "0 changed, 0 untracked", "+0/-0", "vendor/beta/README.md"},
		{"alpha", "main", "0 changed, 0 untracked", "+1/-0", "vendor/alpha/AGENTS.md, vendor/alpha/README.md"},
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d:\n%s", len(rows), len(want), stdout)
	}
	for i, row := range want {
		if strings.Join(rows[i], " | ") != strings.Join(row, " | ") {
			t.Errorf("row %d = %q, want %q", i, rows[i], row)
		}
	}
	// No task tracker read means no task state section at all.
	if strings.Contains(stdout, "workstation state:") || strings.Contains(stdout, "selected projects state:") {
		t.Errorf("unexpected state section without a task tracker:\n%s", stdout)
	}
}

func TestContextJSON(t *testing.T) {
	f := contextFixture(t)
	code, stdout, stderr := runRepoCmd(envFor(f.root, nil), "context", "--installed", "beta", "alpha", "--format", "json")
	if code != cli.ExitOK {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, cli.ExitOK, stderr)
	}

	doc := decodeJSON(t, stdout)
	if version := child(t, doc, "schema_version"); version != json.Number("6") {
		t.Fatalf("schema_version = %v, want 6", version)
	}

	repos := child(t, doc, "repositories").([]any)
	if len(repos) != 2 {
		t.Fatalf("repositories = %d, want 2", len(repos))
	}
	first := repos[0]
	if name := child(t, first, "name"); name != "beta" {
		t.Fatalf("first repository = %v, want beta", name)
	}
	if path := child(t, first, "path"); path != "vendor/beta" {
		t.Fatalf("path = %v", path)
	}
	if branch := child(t, first, "git", "branch"); branch != "main" {
		t.Fatalf("branch = %v", branch)
	}
	if commit := child(t, first, "git", "commit"); commit != f.git(t, filepath.Join(f.root, "vendor", "beta"), "rev-parse", "HEAD") {
		t.Fatalf("commit = %v", commit)
	}
	if ahead := child(t, first, "git", "upstream", "ahead"); ahead != json.Number("0") {
		t.Fatalf("ahead = %v", ahead)
	}
	if behind := child(t, first, "git", "upstream", "behind"); behind != json.Number("0") {
		t.Fatalf("behind = %v", behind)
	}
	docs := child(t, first, "docs").([]any)
	if len(docs) != 1 || docs[0] != "vendor/beta/README.md" {
		t.Fatalf("docs = %v", docs)
	}

	commits := child(t, doc, "workstation", "recent_commits").([]any)
	if len(commits) == 0 {
		t.Fatal("recent_commits is empty")
	}
	if subject := child(t, commits[0], "subject"); subject != "chore: ignore fixtures" {
		t.Fatalf("most recent commit subject = %v", subject)
	}

	assertSortedKeys(t, stdout)
}

func TestContextSelectionErrors(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		code    int
		wantErr string
	}{
		{
			name:    "a declared entry with no checkout stops the read",
			args:    nil,
			code:    cli.ExitFail,
			wantErr: "selected repository source missing: vendor/missing",
		},
		{
			name:    "an entry with no agent docs stops the read",
			args:    []string{"--installed"},
			code:    cli.ExitFail,
			wantErr: "authoritative repository docs missing: vendor/nodocs",
		},
		{
			name:    "an unknown name is a selection failure",
			args:    []string{"nosuchrepo"},
			code:    cli.ExitFail,
			wantErr: "not in platform.toml: nosuchrepo",
		},
		{
			name:    "an unknown format is a usage error",
			args:    []string{"--format", "yaml"},
			code:    cli.ExitUsage,
			wantErr: "invalid choice",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := contextFixture(t)
			code, _, stderr := runRepoCmd(envFor(f.root, nil), append([]string{"context"}, tc.args...)...)
			if code != tc.code {
				t.Fatalf("exit = %d, want %d (stderr %q)", code, tc.code, stderr)
			}
			if !strings.Contains(stderr, tc.wantErr) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr, tc.wantErr)
			}
		})
	}
}
