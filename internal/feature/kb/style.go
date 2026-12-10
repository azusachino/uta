package kb

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

// Prose style: a Markdown page reads one statement per line.
//
// One rule is mechanical: wrapped-sentence, a line that ends before its sentence
// does, so the sentence continues on the next line. Rewrite it as shorter
// sentences, one per line.
//
// The judgment rules around it -- one fact per line, a stack split into a list, a
// list not left to look like the one above it -- live in
// docs/kb-conventions.md, because no checker can see a stack.

var (
	listItemRE   = regexp.MustCompile(`^(\s*)(?:[-*+]|\d+\.)\s+`)
	linkDefRE    = regexp.MustCompile(`^\[[^\]]+\]:\s`)
	frontmatterR = regexp.MustCompile(`^---\s*$`)
)

// styleProblem is one violation: the 1-based line and what is wrong with it.
type styleProblem struct {
	Line   int
	Rule   string
	Detail string
}

func (p styleProblem) String() string {
	return fmt.Sprintf("%d: %s: %s", p.Line, p.Rule, p.Detail)
}

// styleStructural reports whether a line carries structure rather than prose, so
// a sentence cannot continue through it.
func styleStructural(line string) bool {
	text := strings.TrimSpace(line)
	switch {
	case text == "",
		strings.HasPrefix(text, "#"),
		strings.HasPrefix(text, "|"),
		strings.HasPrefix(text, "```"),
		strings.HasPrefix(text, "~~~"),
		strings.HasPrefix(text, ">"),
		strings.HasPrefix(text, "<"),
		strings.HasPrefix(text, "[!["),
		listItemRE.MatchString(line),
		linkDefRE.MatchString(text),
		isRule(text):
		return true
	}
	return false
}

func isRule(text string) bool {
	if len(text) < 3 || (text[0] != '-' && text[0] != '*' && text[0] != '_') {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] != text[0] {
			return false
		}
	}
	return true
}

// codeLines marks every line that is a code fence or sits inside one: code is
// never prose, and a fence's language tag can end in any character.
func codeLines(lines []string) []bool {
	in := make([]bool, len(lines))
	fenced := false
	for i, line := range lines {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~") {
			in[i] = true
			fenced = !fenced
			continue
		}
		in[i] = fenced
	}
	return in
}

// styleTerminal reports whether the line can end a statement.
func styleTerminal(line string) bool {
	text := strings.TrimRight(line, " \t")
	if text == "" {
		return true
	}
	switch text[len(text)-1] {
	case '.', ':', ';', '!', '?', '|':
		return true
	}
	return false
}

// frontmatterEnd returns the index of the last line of the frontmatter block, or
// -1 when the document has none.
func frontmatterEnd(lines []string) int {
	if len(lines) == 0 || !frontmatterR.MatchString(lines[0]) {
		return -1
	}
	for i := 1; i < len(lines); i++ {
		if frontmatterR.MatchString(lines[i]) {
			return i
		}
	}
	return -1
}

// checkStyleText returns every prose-style violation in one document.
func checkStyleText(text string) []styleProblem {
	lines := splitDocLines(text)
	code := codeLines(lines)
	found := make([]styleProblem, 0)
	// Frontmatter is data, not prose: its lines never continue each other.
	start := frontmatterEnd(lines) + 1

	for i := start; i < len(lines); i++ {
		line := lines[i]
		if code[i] {
			continue
		}
		wraps := !styleStructural(line) || listItemRE.MatchString(line)
		if wraps && i+1 < len(lines) && !code[i+1] {
			next := lines[i+1]
			if !styleStructural(next) && !styleTerminal(line) {
				found = append(found, styleProblem{
					Line:   i + 1,
					Rule:   "wrapped-sentence",
					Detail: "the sentence continues on the next line",
				})
			}
		}
	}

	sort.Slice(found, func(a, b int) bool { return found[a].Line < found[b].Line })
	return found
}

// joinWrappedText merges a sentence that continues on the next line into one
// line, and reports how many lines it removed.
func joinWrappedText(text string) (string, int) {
	lines := splitDocLines(text)
	code := codeLines(lines)
	out := make([]string, 0, len(lines))
	start := frontmatterEnd(lines) + 1
	for i := 0; i < start && i < len(lines); i++ {
		out = append(out, lines[i])
	}
	joined := 0
	for i := start; i < len(lines); i++ {
		line := lines[i]
		if !code[i] && len(out) > start && !styleStructural(line) {
			previous := out[len(out)-1]
			openItem := !styleStructural(previous) || listItemRE.MatchString(previous)
			if openItem && !styleTerminal(previous) {
				out[len(out)-1] = strings.TrimRight(previous, " \t") + " " + strings.TrimSpace(line)
				joined++
				continue
			}
		}
		out = append(out, line)
	}
	result := strings.Join(out, "\n")
	if strings.HasSuffix(text, "\n") {
		result += "\n"
	}
	return result, joined
}

func styleCommand(env *cli.Env) *cobra.Command {
	var fix, changed bool
	cmd := &cobra.Command{
		Use:   "style [paths...]",
		Short: "Check or fix that a page reads one statement per line",
		Long: "Check that prose does not wrap a sentence onto the next line.\n" +
			"With --fix, wrapped sentences are joined in place.",
		Args: cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			return runStyle(env, fix, changed, args)
		},
	}
	cmd.Flags().BoolVar(&fix, "fix", false, "join wrapped sentences in place")
	cmd.Flags().BoolVar(&changed, "changed", false, "only Markdown that git reports as changed")
	return cmd
}

// changedMarkdown lists the Markdown files git reports as added or modified, so a
// gate can ratchet: new writing complies while older pages are curated in place.
func changedMarkdown(env *cli.Env, root string) ([]string, error) {
	runner := env.Runner
	if runner == nil {
		runner = sys.ExecRunner{}
	}
	result, err := runner.Run(context.Background(), sys.Cmd{
		Name: "git",
		Args: []string{"status", "--porcelain", "--", "*.md"},
		Dir:  root,
	})
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	out := make([]string, 0)
	for _, line := range strings.Split(result.Stdout, "\n") {
		if len(line) < 4 {
			continue
		}
		path := strings.TrimSpace(line[3:])
		if arrow := strings.LastIndex(path, " -> "); arrow >= 0 {
			path = path[arrow+4:]
		}
		path = strings.Trim(path, `"`)
		if !strings.HasSuffix(path, ".md") {
			continue
		}
		abs := filepath.Join(root, path)
		owned, err := ownedSkillFile(root, abs)
		if err != nil {
			return nil, err
		}
		if owned {
			continue
		}
		if info, err := os.Stat(abs); err == nil && !info.IsDir() {
			out = append(out, abs)
		}
	}
	sort.Strings(out)
	return out, nil
}

func runStyle(env *cli.Env, fix, changed bool, paths []string) error {
	targets, err := styleTargets(env, changed, paths)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		fmt.Fprintln(env.Stdout, "style: nothing changed")
		return nil
	}

	failed, fixed := 0, 0
	for _, target := range targets {
		raw, err := os.ReadFile(target)
		if err != nil {
			return &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		text := string(raw)
		if fix {
			joined, count := joinWrappedText(text)
			if count > 0 {
				if err := os.WriteFile(target, []byte(joined), 0o644); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				fmt.Fprintf(env.Stdout, "fixed  %s: %d line(s) joined\n", styleRel(env, target), count)
				fixed += count
				text = joined
			}
		}
		for _, problem := range checkStyleText(text) {
			fmt.Fprintf(env.Stderr, "error  %s:%s\n", styleRel(env, target), problem)
			failed++
		}
	}

	if failed > 0 {
		summary := fmt.Sprintf("\n%d style problem(s) -- see docs/kb-conventions.md (prose and lines)", failed)
		if !fix {
			summary += "; `uta kb style --fix` joins wrapped sentences"
		}
		fmt.Fprintln(env.Stderr, summary)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	if fixed > 0 && fix {
		fmt.Fprintf(env.Stdout, "style: joined %d line(s)\n", fixed)
		return nil
	}
	fmt.Fprintf(env.Stdout, "style: %d document(s) conform\n", len(targets))
	return nil
}

// ownedSkillFile reports whether path sits inside an installed skill: one under
// .agents/skills/ that platform.toml does not list as local. Its prose belongs to
// the upstream repository and `uta skills` overwrites any local edit, so a style
// gate must not report or fix it.
func ownedSkillFile(root, path string) (bool, error) {
	skillsDir := filepath.Join(root, ".agents", "skills")
	rel, err := filepath.Rel(skillsDir, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return false, nil
	}
	name := strings.SplitN(rel, string(filepath.Separator), 2)[0]
	if name == "" || name == rel {
		return false, nil // the directory itself, not a file inside a skill
	}
	local, err := localSkill(root, name)
	if err != nil {
		return false, err
	}
	return !local, nil
}

// localSkill reports whether platform.toml lists name in [skills] local.
func localSkill(root, name string) (bool, error) {
	var raw struct {
		Skills struct {
			Local []string `toml:"local"`
		} `toml:"skills"`
	}
	path := filepath.Join(root, "platform.toml")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		// No catalog: nothing is declared local, so every installed skill is
		// upstream's.
		return false, nil
	}
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		// A catalog that will not parse must not silently uncheck every local
		// skill: that is exactly when a gate should fail loudly.
		return false, &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("read %s: %w", path, err)}
	}
	return slices.Contains(raw.Skills.Local, name), nil
}

// styleTargets resolves the files to check: the given paths, or docs/ by default.
func styleTargets(env *cli.Env, changed bool, paths []string) ([]string, error) {
	root, err := env.Root()
	if err != nil {
		return nil, err
	}
	if changed {
		return changedMarkdown(env, root)
	}
	if len(paths) == 0 {
		docs, err := collectMarkdownFiles(filepath.Join(root, "docs"))
		if err != nil {
			return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		return docs, nil
	}
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		if !info.IsDir() {
			out = append(out, abs)
			continue
		}
		files, err := collectMarkdownFiles(abs)
		if err != nil {
			return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		out = append(out, files...)
	}
	sort.Strings(out)
	return out, nil
}

func styleRel(env *cli.Env, path string) string {
	if root, err := env.Root(); err == nil {
		if rel, err := filepath.Rel(root, path); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return path
}
