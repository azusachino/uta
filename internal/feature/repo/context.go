package repo

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

// SchemaVersion is the version of the `--format json` document. Bump it when a
// field's meaning changes, never when one is added.
const SchemaVersion = 6

// contextHeaders are the columns of the context table.
var contextHeaders = []string{"entry", "branch", "worktree", "vs upstream", "authoritative docs"}

// The JSON document, field by field in the order encoding/json emits it.
type contextData struct {
	Repositories []repository       `json:"repositories"`
	Schema       int                `json:"schema_version"`
	Workstation  workstationContext `json:"workstation"`
}

type repository struct {
	CatalogBranch string     `json:"catalog_branch"`
	Docs          []string   `json:"docs"`
	Git           gitContext `json:"git"`
	Name          string     `json:"name"`
	Path          string     `json:"path"`
}

type gitContext struct {
	Branch   *string        `json:"branch"`
	Commit   string         `json:"commit"`
	Upstream *upstreamInfo  `json:"upstream"`
	Worktree worktreeCounts `json:"worktree"`
}

type upstreamInfo struct {
	Ahead  int `json:"ahead"`
	Behind int `json:"behind"`
}

type worktreeCounts struct {
	Changed   int `json:"changed"`
	Untracked int `json:"untracked"`
}

type workstationContext struct {
	Git           gitContext     `json:"git"`
	RecentCommits []recentCommit `json:"recent_commits"`
}

type recentCommit struct {
	Commit  string `json:"commit"`
	Subject string `json:"subject"`
}

func contextCommand(env *cli.Env) *cobra.Command {
	var (
		group     string
		format    string
		installed bool
		pick      bool
	)
	cmd := &cobra.Command{
		Use:   "context [names ...]",
		Short: "Derive the current work context from catalog, Git, and docs",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if format != "human" && format != "json" {
				return &cli.ExitError{
					Code: cli.ExitUsage,
					Err:  fmt.Errorf("argument --format: invalid choice: '%s' (choose from 'human', 'json')", format),
				}
			}

			cat, root, err := catalog(env)
			if err != nil {
				return err
			}
			if pick {
				args, group, err = pickSelection(env, cat, args, group, "choose an entry or group")
				if err != nil {
					return err
				}
			}
			entries, err := selectEntries(cat, workstation.Selection{Names: args, Group: group})
			if err != nil {
				return err
			}
			if installed {
				selected := make([]workstation.Repo, 0, len(entries))
				for _, entry := range entries {
					if entry.Vendored(root) {
						selected = append(selected, entry)
					}
				}
				entries = selected
			}

			git, err := newGitRunner(c.Context(), env)
			if err != nil {
				return err
			}
			builder := &contextBuilder{
				ctx:  c.Context(),
				env:  env,
				root: root,
				git:  git,
			}
			data, err := builder.build(entries)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("context source unavailable: %w", err)}
			}

			if format == "json" {
				return writeContextJSON(env.Stdout, data)
			}
			renderContext(env.Stdout, data)
			return nil
		},
	}
	cmd.Flags().StringVarP(&group, "group", "g", "", "a group from platform.toml")
	cmd.Flags().StringVar(&format, "format", "human", "output format: human or json")
	cmd.Flags().BoolVar(&installed, "installed", false, "only selected catalog entries with a checkout")
	cmd.Flags().BoolVar(&pick, "pick", false, "choose the entry or group from a picker (needs UTA_INTERACTIVE=1 and a terminal)")
	return cmd
}

// writeContextJSON writes the document with two-space indentation, escaping
// nothing: the reference implementation's JSON.stringify leaves `<`, `>` and
// `&` alone, and commit subjects carry them.
func writeContextJSON(w io.Writer, data contextData) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("encode json: %w", err)}
	}
	return nil
}

// renderContext writes the human form: the workstation's own position and the
// per-entry table.
func renderContext(w io.Writer, data contextData) {
	work := data.Workstation.Git
	commit := work.Commit
	if len(commit) > 12 {
		commit = commit[:12]
	}
	fmt.Fprintf(w, "workstation Git:   %s @ %s (%d changed, %d untracked)\n",
		orDetached(pointerValue(work.Branch)), commit, work.Worktree.Changed, work.Worktree.Untracked)
	fmt.Fprintln(w, "recent commits:")
	for _, entry := range data.Workstation.RecentCommits {
		fmt.Fprintf(w, "  %s %s\n", entry.Commit, entry.Subject)
	}
	fmt.Fprintln(w)

	rows := make([][]string, 0, len(data.Repositories))
	for _, repo := range data.Repositories {
		drift := "no upstream"
		if repo.Git.Upstream != nil {
			drift = fmt.Sprintf("+%d/-%d", repo.Git.Upstream.Ahead, repo.Git.Upstream.Behind)
		}
		rows = append(rows, []string{
			repo.Name,
			orDetached(pointerValue(repo.Git.Branch)),
			fmt.Sprintf("%d changed, %d untracked", repo.Git.Worktree.Changed, repo.Git.Worktree.Untracked),
			drift,
			strings.Join(repo.Docs, ", "),
		})
	}
	writeTable(w, contextHeaders, rows)
}

// contextBuilder derives one context document from a fixture or live root.
type contextBuilder struct {
	ctx  context.Context
	env  *cli.Env
	root string
	git  gitRunner
}

// build assembles the context document for the selected entries.
func (b *contextBuilder) build(entries []workstation.Repo) (contextData, error) {
	data := contextData{
		Repositories: []repository{},
		Schema:       SchemaVersion,
	}

	missing := make([]string, 0)
	for _, entry := range entries {
		if !entry.Vendored(b.root) {
			missing = append(missing, entry.Rel())
		}
	}
	if len(missing) > 0 {
		return data, fmt.Errorf("selected repository source missing: %s", strings.Join(missing, ", "))
	}

	docs := make(map[string][]string, len(entries))
	missingDocs := make([]string, 0)
	for _, entry := range entries {
		docs[entry.Name] = b.entryDocs(entry)
		if len(docs[entry.Name]) == 0 {
			missingDocs = append(missingDocs, entry.Rel())
		}
	}
	if len(missingDocs) > 0 {
		return data, fmt.Errorf("authoritative repository docs missing: %s", strings.Join(missingDocs, ", "))
	}

	for _, entry := range entries {
		git, err := b.gitContext(entry.Path(b.root))
		if err != nil {
			return data, err
		}
		data.Repositories = append(data.Repositories, repository{
			CatalogBranch: entry.Branch,
			Docs:          docs[entry.Name],
			Git:           git,
			Name:          entry.Name,
			Path:          entry.Rel(),
		})
	}

	workstationGit, err := b.gitContext(b.root)
	if err != nil {
		return data, err
	}

	commits, err := b.recentCommits()
	if err != nil {
		return data, err
	}

	data.Workstation = workstationContext{
		Git:           workstationGit,
		RecentCommits: commits,
	}
	return data, nil
}

// entryDocs lists the entry's own agent docs, in the order a reader looks for
// them: the project's instructions, then its README.
func (b *contextBuilder) entryDocs(entry workstation.Repo) []string {
	docs := make([]string, 0, 3)
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", "README.md"} {
		if info, err := os.Stat(filepath.Join(entry.Path(b.root), name)); err == nil && !info.IsDir() {
			docs = append(docs, entry.Rel()+"/"+name)
		}
	}
	if docs == nil {
		docs = []string{}
	}
	return docs
}

// gitContext reads one checkout's branch, worktree counts, drift and commit.
func (b *contextBuilder) gitContext(path string) (gitContext, error) {
	var out gitContext

	read := func(args ...string) (string, error) {
		res := b.git.run(path, false, args...)
		if res.ExitCode != 0 {
			return "", fmt.Errorf("git %s failed:\n%s", strings.Join(args, " "), strings.TrimSpace(res.Stderr))
		}
		return strings.TrimSpace(res.Stdout), nil
	}

	branch, err := read("rev-parse", "--abbrev-ref", "HEAD")
	if err == nil {
		var status string
		status, err = read("status", "--porcelain")
		if err == nil {
			out.Worktree = countWorktree(status)
			upstreamRef := ""
			if branch != "HEAD" {
				upstreamRef, err = read("for-each-ref", "--format=%(upstream)", "refs/heads/"+branch)
			}
			if err == nil {
				var counts string
				if upstreamRef != "" {
					counts, err = read("rev-list", "--left-right", "--count", upstreamRef+"...HEAD")
				}
				if err == nil {
					if counts != "" {
						out.Upstream, err = parseUpstream(counts, path)
					}
					if err == nil {
						out.Commit, err = read("rev-parse", "HEAD")
					}
				}
			}
		}
	}
	if err != nil {
		return gitContext{}, fmt.Errorf("Git source unavailable for %s: %w", path, err)
	}
	if branch != "HEAD" {
		out.Branch = &branch
	}
	return out, nil
}

func countWorktree(status string) worktreeCounts {
	var counts worktreeCounts
	for _, line := range strings.Split(status, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "??") {
			counts.Untracked++
			continue
		}
		counts.Changed++
	}
	return counts
}

// parseUpstream reads `<behind> <ahead>` from a rev-list count line.
func parseUpstream(counts, path string) (*upstreamInfo, error) {
	fields := strings.Fields(strings.TrimSpace(counts))
	invalid := fmt.Errorf("Git upstream source returned invalid counts for %s", path)
	if len(fields) != 2 {
		return nil, invalid
	}
	behind, err := strconv.Atoi(fields[0])
	if err != nil {
		return nil, invalid
	}
	ahead, err := strconv.Atoi(fields[1])
	if err != nil {
		return nil, invalid
	}
	return &upstreamInfo{Ahead: ahead, Behind: behind}, nil
}

// recentCommits returns the workstation's last five commits, abbreviated.
func (b *contextBuilder) recentCommits() ([]recentCommit, error) {
	res := b.git.run(b.root, false, "log", "-5", "--format=%h\t%s")
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("workstation Git history unavailable: git log -5 --format=%%h\\t%%s failed:\n%s",
			strings.TrimSpace(res.Stderr))
	}
	commits := make([]recentCommit, 0, 5)
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		if line == "" {
			continue
		}
		if idx := strings.Index(line, "\t"); idx >= 0 {
			commits = append(commits, recentCommit{Commit: line[:idx], Subject: line[idx+1:]})
			continue
		}
		commits = append(commits, recentCommit{Commit: line})
	}
	if len(commits) == 0 {
		commits = []recentCommit{}
	}
	return commits, nil
}

// pointerValue is the string behind an optional branch, or "" for a detached HEAD.
func pointerValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
