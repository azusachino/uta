// Package toolchain implements `uta toolchain check`: verifying mise pins
// across the workstation root and vendored catalog entries against the shared
// mise config named by [toolchain] shared in uta.toml and GitHub Actions CI
// workflows.
package toolchain

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/config"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

var (
	versionPrefixRegex = regexp.MustCompile(`^([a-z]+-)?\d+(\.\d+)?`)
	varAssignRegex     = regexp.MustCompile(`^([A-Z][A-Z0-9_]*)\s*[:?+]?=\s*(.*)`)
	targetRegex        = regexp.MustCompile(`^([A-Za-z0-9_./-]+)\s*:([^=].*)?$`)
	leadSigilRegex     = regexp.MustCompile(`^[@+-]+\s*`)
	leadRunnerRegex    = regexp.MustCompile(`^(mise exec --|nix develop --command)\s*`)
	leadVarRegex       = regexp.MustCompile(`^\$\((\w+)\)\s*`)
	leadWordRegex      = regexp.MustCompile(`^([\w.+-]+)`)
	makeCallRegex      = regexp.MustCompile(`\bmake\s+(?:-[A-Za-z]+\s+\S+\s+)*([A-Za-z0-9_-]+)`)
)

// providers lists CI actions that supply mise-managed tools on their own.
// Generic: an action that installs a toolchain does so in any repository.
var providers = map[string][]string{
	"setup-uv":           {"uv", "uvx", "ruff"},
	"setup-bun":          {"bun", "bunx"},
	"setup-node":         {"node", "npm", "npx"},
	"setup-java":         {"java"},
	"oven-sh/setup-bun":  {"bun", "bunx"},
	"astral-sh/setup-uv": {"uv", "uvx", "ruff"},
	"actions/setup-node": {"node", "npm", "npx"},
	"actions/setup-java": {"java"},
}

type misePin struct {
	raw        string
	hasVersion bool
}

type toolEntry struct {
	key string
	pin misePin
}

type targetConfig struct {
	name string
	file string
}

type makefile struct {
	deps   map[string][]string
	recipe map[string][]string
	vars   map[string]string
}

type ciInfo struct {
	targets  []string
	provided map[string]bool
}

type reachedTool struct {
	tool   string
	target string
}

// Command builds `uta toolchain`.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "toolchain",
		Short: "Check mise toolchain pins against the shared config",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return c.Help()
			}
			return &cli.ExitError{
				Code: cli.ExitUsage,
				Err:  fmt.Errorf("unknown command %q for %q", args[0], c.CommandPath()),
			}
		},
	}
	cmd.AddCommand(checkCommand(env))
	return cmd
}

func checkCommand(env *cli.Env) *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: "Fail when a pin or CI-used tool departs from the shared mise config",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			root, err := env.Root()
			if err != nil {
				return err
			}
			return runCheck(env, root)
		},
	}
}

func runCheck(env *cli.Env, root string) error {
	home, err := env.Home()
	if err != nil {
		return &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	settings, err := config.Load(home, env.Getenv("XDG_CONFIG_HOME"), root)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}

	// The shared config is the comparison every pin is held to, so a run that
	// names none has nothing this check could compare against.
	if settings.Toolchain.Shared == "" {
		return &cli.ExitError{
			Code: cli.ExitUsage,
			Err:  errors.New("no [toolchain] shared configured in uta.toml: set it to the shared mise config path, relative to the root or to `repo`"),
		}
	}
	// A repo declared here makes `shared` relative to that catalog checkout, so a
	// settings file never writes the workspace's vendor layout down.
	base, err := config.CheckoutBase(root, "toolchain.repo", settings.Toolchain.Repo)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	shared := settings.Toolchain.Shared
	if !filepath.IsAbs(shared) {
		shared = filepath.Join(base, shared)
	}
	if !pathExists(shared) {
		return &cli.ExitError{
			Code: cli.ExitUsage,
			Err:  fmt.Errorf("missing shared mise config: %s", shared),
		}
	}
	exceptions := settings.Toolchain.Exceptions

	sharedEntries, err := parseTools(shared)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	sharedPins := make(map[string]misePin, len(sharedEntries))
	for _, entry := range sharedEntries {
		sharedPins[toolName(entry.key)] = entry.pin
	}

	cat, err := workstation.LoadCatalog(filepath.Join(root, workstation.CatalogFile))
	if err != nil {
		return &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}

	targets := []targetConfig{{name: "root", file: miseFile(root)}}
	for _, name := range cat.RepoOrder {
		repoDir := filepath.Join(root, workstation.RepoDir, name)
		if pathExists(repoDir) {
			targets = append(targets, targetConfig{name: name, file: miseFile(repoDir)})
		}
	}

	var problems []string
	for _, t := range targets {
		var entries []toolEntry
		if t.file != "" {
			entries, err = parseTools(t.file)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
		}

		pinned := make(map[string]bool, len(entries))
		for _, entry := range entries {
			tool := toolName(entry.key)
			pinned[tool] = true
			if tool == "rust" {
				problems = append(problems, fmt.Sprintf("%s: rust is pinned in mise; rustup owns Rust", t.name))
				continue
			}
			sharedPin, ok := sharedPins[tool]
			if !ok {
				continue
			}
			want, hasWant := versionOf(sharedPin)
			got, hasGot := versionOf(entry.pin)
			if want != got || hasWant != hasGot {
				if _, exempted := exceptions[t.name+":"+tool]; !exempted {
					gotStr := "?"
					if hasGot {
						gotStr = got
					}
					wantStr := "(unset)"
					if hasWant {
						wantStr = want
					}
					problems = append(problems, fmt.Sprintf("%s: %s %s differs from shared %s", t.name, tool, gotStr, wantStr))
				}
			}
		}

		if t.name == "root" {
			continue
		}
		makefilePath := filepath.Join(root, workstation.RepoDir, t.name, "Makefile")
		if !pathExists(makefilePath) {
			continue
		}
		ci, err := ciTargets(filepath.Join(root, workstation.RepoDir, t.name))
		if err != nil {
			return &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		if ci.provided["*"] {
			continue
		}
		mf, err := parseMakefile(makefilePath)
		if err != nil {
			return &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		for _, item := range reachedTools(mf, ci.targets) {
			sharedPin, ok := sharedPins[item.tool]
			if !ok || pinned[item.tool] || ci.provided[item.tool] {
				continue
			}
			wantStr := "?"
			if want, hasWant := versionOf(sharedPin); hasWant {
				wantStr = want
			}
			problems = append(problems, fmt.Sprintf(
				"%s: CI runs %q which needs %s, but %s does not pin it (shared %s)",
				t.name, item.target, item.tool, t.name, wantStr,
			))
		}
	}

	if len(problems) == 0 {
		fmt.Fprintf(env.Stdout, "toolchain: %d mise config(s) match the shared pins and what CI runs\n", len(targets))
		return nil
	}

	fmt.Fprintln(env.Stdout, strings.Join(problems, "\n"))
	fmt.Fprintf(env.Stdout, "toolchain: %d problem(s); pin the shared version or change the shared config\n", len(problems))
	return &cli.ExitError{Code: cli.ExitFail}
}

func toolName(key string) string {
	if i := strings.LastIndex(key, "/"); i >= 0 {
		key = key[i+1:]
	}
	if i := strings.LastIndex(key, ":"); i >= 0 {
		key = key[i+1:]
	}
	return key
}

func versionOf(pin misePin) (string, bool) {
	if !pin.hasVersion {
		return "", false
	}
	if m := versionPrefixRegex.FindString(pin.raw); m != "" {
		return m, true
	}
	return pin.raw, true
}

func parseTools(file string) ([]toolEntry, error) {
	var raw struct {
		Tools map[string]any `toml:"tools"`
	}
	md, err := toml.DecodeFile(file, &raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	if len(raw.Tools) == 0 {
		return nil, nil
	}

	entries := make([]toolEntry, 0, len(raw.Tools))
	seen := make(map[string]bool, len(raw.Tools))
	for _, key := range md.Keys() {
		if len(key) < 2 || key[0] != "tools" || seen[key[1]] {
			continue
		}
		seen[key[1]] = true
		val := raw.Tools[key[1]]
		var pin misePin
		switch v := val.(type) {
		case string:
			pin = misePin{raw: v, hasVersion: true}
		case map[string]any:
			if ver, ok := v["version"].(string); ok {
				pin = misePin{raw: ver, hasVersion: true}
			}
		}
		entries = append(entries, toolEntry{key: key[1], pin: pin})
	}
	return entries, nil
}

func miseFile(dir string) string {
	for _, name := range []string{".mise.toml", "mise.toml"} {
		candidate := filepath.Join(dir, name)
		if pathExists(candidate) {
			return candidate
		}
	}
	return ""
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func parseMakefile(file string) (makefile, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return makefile{}, err
	}
	mf := makefile{
		deps:   make(map[string][]string),
		recipe: make(map[string][]string),
		vars:   make(map[string]string),
	}
	current := ""
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "\t") {
			if current != "" {
				mf.recipe[current] = append(mf.recipe[current], strings.TrimSpace(line[1:]))
			}
			continue
		}
		if m := varAssignRegex.FindStringSubmatch(line); m != nil {
			mf.vars[m[1]] = strings.TrimSpace(stripComment(m[2]))
			continue
		}
		if m := targetRegex.FindStringSubmatch(line); m != nil {
			current = m[1]
			mf.deps[current] = strings.Fields(stripComment(m[2]))
		}
	}
	return mf, nil
}

func stripComment(s string) string {
	if i := strings.IndexByte(s, '#'); i >= 0 {
		return s[:i]
	}
	return s
}

func leadingTool(line string, vars map[string]string) string {
	text := line
	for range 4 {
		before := text
		text = leadSigilRegex.ReplaceAllString(text, "")
		text = leadRunnerRegex.ReplaceAllString(text, "")
		if m := leadVarRegex.FindStringSubmatch(text); m != nil {
			if val, ok := vars[m[1]]; ok {
				text = val + " " + text[len(m[0]):]
			}
		}
		if text == before {
			break
		}
	}
	if m := leadWordRegex.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

func ciTargets(dir string) (ciInfo, error) {
	workflows := filepath.Join(dir, ".github", "workflows")
	entries, err := os.ReadDir(workflows)
	if err != nil {
		if os.IsNotExist(err) {
			return ciInfo{provided: map[string]bool{}}, nil
		}
		return ciInfo{}, err
	}
	provided := make(map[string]bool)
	var targets []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(workflows, name))
		if err != nil {
			return ciInfo{}, err
		}
		text := string(raw)
		if strings.Contains(text, "nix develop") {
			return ciInfo{provided: map[string]bool{"*": true}}, nil
		}
		for action, tools := range providers {
			if strings.Contains(text, action) {
				for _, tool := range tools {
					provided[tool] = true
				}
			}
		}
		for _, m := range makeCallRegex.FindAllStringSubmatch(text, -1) {
			targets = append(targets, m[1])
		}
	}
	return ciInfo{targets: targets, provided: provided}, nil
}

func reachedTools(mf makefile, targets []string) []reachedTool {
	var found []reachedTool
	indexByTool := make(map[string]int)
	seen := make(map[string]bool)

	var walk func(target string)
	walk = func(target string) {
		if seen[target] {
			return
		}
		seen[target] = true
		for _, line := range mf.recipe[target] {
			tool := leadingTool(line, mf.vars)
			if tool == "" {
				continue
			}
			if idx, ok := indexByTool[tool]; ok {
				found[idx].target = target
			} else {
				indexByTool[tool] = len(found)
				found = append(found, reachedTool{tool: tool, target: target})
			}
		}
		for _, dep := range mf.deps[target] {
			walk(dep)
		}
	}

	for _, t := range targets {
		walk(t)
	}
	return found
}
