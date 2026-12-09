package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

const (
	indexBegin = "<!-- ws:index:begin -->"
	indexEnd   = "<!-- ws:index:end -->"
	docBegin   = "<!-- ws:catalog:begin -->"
	docEnd     = "<!-- ws:catalog:end -->"
)

type playbookInfo struct {
	Slug    string
	Title   string
	Summary string
}

func indexCommand(env *cli.Env) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "index",
		Short: "Regenerate catalog blocks in AGENTS.md and docs/catalog.md",
		Long: "Regenerate the generated catalog blocks from platform.toml and docs/playbooks/.\n" +
			"Everything between the markers is generated; prose outside them is preserved.\n\n" +
			"With --check, reports stale targets and exits 1 without writing.",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runIndex(env, check)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "fail if generated blocks are stale without writing")
	return cmd
}

func runIndex(env *cli.Env, check bool) error {
	root, err := env.Root()
	if err != nil {
		return err
	}
	catalogPath := filepath.Join(root, workstation.CatalogFile)
	cat, err := workstation.LoadCatalog(catalogPath)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}

	indexPath := filepath.Join(root, "AGENTS.md")
	catalogDocPath := filepath.Join(root, "docs", "catalog.md")
	playbooksDir := filepath.Join(root, "docs", "playbooks")

	books, err := loadPlaybooks(playbooksDir)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}

	indexOld, indexNext, err := spliceBlock(indexPath, renderIndexBlock(cat, books), indexBegin, indexEnd)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	docOld, docNext, err := spliceBlock(catalogDocPath, renderCatalogDocBlock(cat), docBegin, docEnd)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}

	type target struct {
		path  string
		label string
		old   string
		next  string
	}
	targets := []target{
		{path: indexPath, label: "AGENTS.md", old: indexOld, next: indexNext},
		{path: catalogDocPath, label: "docs/catalog.md", old: docOld, next: docNext},
	}

	var stale []target
	for _, t := range targets {
		if t.old != t.next {
			stale = append(stale, t)
		}
	}

	if check {
		for _, t := range stale {
			fmt.Fprintf(env.Stderr, "%s is stale -- run `make index`\n", t.label)
		}
		if len(stale) > 0 {
			return &cli.ExitError{Code: cli.ExitFail}
		}
		return nil
	}

	for _, t := range stale {
		if err := os.WriteFile(t.path, []byte(t.next), 0o644); err != nil {
			return &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		fmt.Fprintf(env.Stdout, "wrote %s\n", t.label)
	}
	return nil
}

func loadPlaybooks(playbooksDir string) ([]playbookInfo, error) {
	entries, err := os.ReadDir(playbooksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".md") {
			files = append(files, name)
		}
	}
	sort.Strings(files)

	var found []playbookInfo
	for _, file := range files {
		slug := strings.TrimSuffix(file, ".md")
		if slug == "index" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(playbooksDir, file))
		if err != nil {
			return nil, err
		}
		rawLines := splitCRLF(string(data))
		lines := make([]string, len(rawLines))
		superseded := false
		for i, ln := range rawLines {
			trimmed := strings.TrimSpace(ln)
			lines[i] = trimmed
			if trimmed == "status: superseded" {
				superseded = true
			}
		}
		if superseded {
			continue
		}
		title := slug
		summary := ""
		for i, line := range lines {
			if strings.HasPrefix(line, "# ") || strings.HasPrefix(line, "## ") {
				title = strings.TrimSpace(strings.TrimLeft(line, "# "))
				for _, next := range lines[i+1:] {
					if next != "" {
						summary = next
						break
					}
				}
				break
			}
		}
		found = append(found, playbookInfo{Slug: slug, Title: title, Summary: summary})
	}
	return found, nil
}

func renderIndexBlock(cat *workstation.Catalog, books []playbookInfo) string {
	out := []string{
		indexBegin,
		"",
		"## Catalog",
		"",
		"Each repo is at `vendor/<name>/`. `uta repo ls` adds branch and stack;" +
			" [docs/catalog.md](docs/catalog.md) describes declared paths and the read-only" +
			" `refs/` shelf. `uta repo context` discovers each selected checkout's instructions." +
			" An entry is class `live` unless marked `(personal)` or `(external)`.",
		"",
	}

	for _, name := range cat.RepoNames() {
		entry := cat.Repos[name]
		mark := ""
		if entry.Class != "live" {
			mark = fmt.Sprintf(" (%s)", entry.Class)
		}
		out = append(out, fmt.Sprintf("- **%s**%s — %s", entry.Name, mark, entry.Gist))
	}
	out = append(out, "")

	if len(books) > 0 {
		out = append(out,
			"## Playbooks",
			"",
			"Repeatable workstation workflows. Select one for every task; each points to"+
				" owning instructions and targets, never copied project values.",
			"",
		)
		for _, b := range books {
			out = append(out, fmt.Sprintf("- **[%s](docs/playbooks/%s.md)** — %s", b.Title, b.Slug, b.Summary))
		}
		out = append(out, "")
	}

	out = append(out, "## Groups", "", "A group is the set of entries one job spans.", "")
	groupNames := make([]string, 0, len(cat.Groups))
	for name := range cat.Groups {
		groupNames = append(groupNames, name)
	}
	sort.Strings(groupNames)
	for _, n := range groupNames {
		members := cat.Groups[n]
		formatted := make([]string, len(members))
		for i, r := range members {
			formatted[i] = "`" + r + "`"
		}
		out = append(out, fmt.Sprintf("- **%s** — %s", n, strings.Join(formatted, ", ")))
	}
	out = append(out, "", indexEnd)
	return strings.Join(out, "\n")
}

func renderCatalogDocBlock(cat *workstation.Catalog) string {
	out := []string{
		docBegin,
		"",
		"### projects",
		"",
		"Each entry is a repo declared under `vendor/`.",
		"",
		"Paths and branches below are catalog declarations. Run `uta repo status` for local checkout state, and `uta repo context <repo>` for its authoritative docs.",
		"",
	}

	for _, name := range cat.RepoNames() {
		entry := cat.Repos[name]
		out = append(out, fmt.Sprintf("#### %s", entry.Name), "", entry.Gist, "")
		out = append(out, fmt.Sprintf("- **Where**: `%s/` on `%s`", entry.Rel(), entry.Branch))
		if len(entry.Stack) > 0 {
			out = append(out, fmt.Sprintf("- **Stack**: %s", strings.Join(entry.Stack, " | ")))
		}
		out = append(out, "")
	}

	out = append(out,
		"### references",
		"",
		"Read-only clones under `refs/`, grouped by domain. "+
			"These are other people's repos: grep them, never commit to them.",
		"",
	)
	for _, group := range cat.RefsByDomain() {
		out = append(out, fmt.Sprintf("#### %s", group.Domain), "")
		for _, r := range group.Refs {
			out = append(out, fmt.Sprintf("- **%s** — %s", r.Name, r.Gist))
		}
		out = append(out, "")
	}

	out = append(out, docEnd)
	return strings.Join(out, "\n")
}

func spliceBlock(path, block, begin, end string) (oldText, nextText string, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", "", err
		}
		oldText = ""
	} else {
		oldText = string(data)
	}

	beginIdx := strings.Index(oldText, begin)
	endIdx := strings.Index(oldText, end)
	if beginIdx != -1 && endIdx != -1 && endIdx >= beginIdx {
		return oldText, oldText[:beginIdx] + block + oldText[endIdx+len(end):], nil
	}
	if oldText != "" {
		trimmed := strings.TrimRightFunc(oldText, unicode.IsSpace)
		return oldText, trimmed + "\n\n" + block + "\n", nil
	}
	return oldText, block + "\n", nil
}
