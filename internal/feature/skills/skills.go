// Package skills implements `uta skills`: reconciling .agents/skills/ with
// platform.toml's [[skills.source]] and [skills] local declarations.
package skills

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/config"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

const (
	cooldownDays    = 3
	cooldownSeconds = cooldownDays * 86400
)

var (
	githubRepoRegex = regexp.MustCompile(`^https://github\.com/([^/]+)/([^/]+?)(?:\.git)?/?$`)
	commitSHARegex  = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	skillsCLIBase   = []string{"exec", "--", "bun", "x", "--bun", "skills@1.7.0"}
)

// Source represents one [[skills.source]] entry in platform.toml.
type Source struct {
	URL    string
	Select []string
	Subdir string
	Ref    string
}

// GitHub returns owner and repo when URL is a GitHub HTTPS repository URL.
func (s Source) GitHub() (owner, repo string, ok bool) {
	m := githubRepoRegex.FindStringSubmatch(s.URL)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// Spec returns the source argument passed to `skills add`: owner/repo[/subdir] or a path.
func (s Source) Spec(root string) string {
	var base string
	if owner, repo, ok := s.GitHub(); ok {
		base = owner + "/" + repo
	} else if strings.Contains(s.URL, ":") {
		base = s.URL
	} else {
		base = resolvePath(root, s.URL)
	}
	if s.Subdir != "" {
		return base + "/" + s.Subdir
	}
	return base
}

// IsOwned reports whether the source is a local path or a GitHub repository
// whose owner the catalog lists in [skills] owners: the workstation maintains
// those itself, so their HEAD needs no cooldown.
func (s Source) IsOwned(owners []string) bool {
	if !strings.Contains(s.URL, ":") {
		return true
	}
	owner, _, ok := s.GitHub()
	return ok && slices.Contains(owners, owner)
}

type resolvedRecord struct {
	URL      string
	Commit   string
	Resolved string
}

// Command builds `uta skills`.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skills",
		Short: "Reconcile .agents/skills/ with platform.toml",
		Long: `Reconcile .agents/skills/ with platform.toml's [[skills.source]] entries.

Delegates skill installation to the skills CLI, enforces full commit-SHA pins or
a 3-day cooldown for third-party remote sources, writes .agents/skills.resolved.toml,
deletes skills-lock.json, and removes undeclared skill directories.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			root, err := env.Root()
			if err != nil {
				return err
			}
			return run(c.Context(), env, root)
		},
	}
	return cmd
}

func run(ctx context.Context, env *cli.Env, root string) error {
	sources, local, err := load(filepath.Join(root, workstation.CatalogFile))
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	owners, err := ownedLogins(env, root)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}

	records := make([]resolvedRecord, 0, len(sources))
	for _, s := range sources {
		picks := make([]string, 0, len(s.Select)*2)
		for _, name := range s.Select {
			picks = append(picks, "--skill", name)
		}

		if s.Ref == "" && !strings.Contains(s.URL, ":") {
			spec := s.Spec(root)
			fmt.Fprintf(env.Stdout, "==> %s: %s\n", spec, strings.Join(s.Select, ", "))
			args := append([]string{"add", spec}, picks...)
			args = append(args, "--agent", "universal", "-y")
			if err := runSkillsCLI(ctx, env, root, args...); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			records = append(records, resolvedRecord{
				URL:      s.URL,
				Commit:   "",
				Resolved: "local path",
			})
			continue
		}

		rec, err := installStaged(ctx, env, root, s, picks, owners)
		if err != nil {
			return &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		records = append(records, rec)
	}

	lockPath := filepath.Join(root, "skills-lock.json")
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}

	resolvedPath := filepath.Join(root, ".agents", "skills.resolved.toml")
	if err := writeResolved(records, resolvedPath); err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}

	skillsDir := filepath.Join(root, ".agents", "skills")
	installed, err := installedNames(skillsDir)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	extra := undeclared(sources, local, installed)
	if len(extra) > 0 {
		fmt.Fprintf(env.Stdout, "==> removing undeclared: %s\n", strings.Join(extra, ", "))
		for _, name := range extra {
			if err := os.RemoveAll(filepath.Join(skillsDir, name)); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
		}
	}

	return nil
}

func installStaged(ctx context.Context, env *cli.Env, root string, s Source, picks, owners []string) (resolvedRecord, error) {
	scratch := filepath.Join(root, ".tmp")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return resolvedRecord{}, err
	}
	tmp, err := os.MkdirTemp(scratch, "skills-src-")
	if err != nil {
		return resolvedRecord{}, err
	}
	defer os.RemoveAll(tmp)

	staged, label, sha, err := pinnedCheckout(ctx, env, root, s, tmp, owners)
	if err != nil {
		return resolvedRecord{}, err
	}
	fmt.Fprintf(env.Stdout, "==> %s (%s): %s\n", s.Spec(root), label, strings.Join(s.Select, ", "))
	args := append([]string{"add", staged}, picks...)
	args = append(args, "--agent", "universal", "-y")
	if err := runSkillsCLI(ctx, env, root, args...); err != nil {
		return resolvedRecord{}, err
	}
	return resolvedRecord{
		URL:      s.URL,
		Commit:   sha,
		Resolved: label,
	}, nil
}

func runSkillsCLI(ctx context.Context, env *cli.Env, root string, args ...string) error {
	cliArgs := append(slices.Clone(skillsCLIBase), args...)
	res, err := env.Runner.Run(ctx, sys.Cmd{
		Name:   "mise",
		Args:   cliArgs,
		Dir:    root,
		Env:    []string{"DISABLE_TELEMETRY=1"},
		Stdin:  env.Stdin,
		Stdout: env.Stdout,
		Stderr: env.Stderr,
	})
	if err != nil {
		code := res.ExitCode
		var ee *sys.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode
		}
		return fmt.Errorf("skills CLI exited with status %d", code)
	}
	return nil
}

// ownedLogins reads the GitHub owners the workstation maintains itself from the
// [skills] table of uta.toml.
func ownedLogins(env *cli.Env, root string) ([]string, error) {
	home, err := env.Home()
	if err != nil {
		return nil, err
	}
	settings, err := config.Load(home, env.Getenv("XDG_CONFIG_HOME"), root)
	if err != nil {
		return nil, err
	}
	return settings.Skills.Owners, nil
}

func load(catalogPath string) ([]Source, map[string]bool, error) {
	var raw struct {
		Skills struct {
			Source []struct {
				URL    string   `toml:"url"`
				Select []string `toml:"select"`
				Subdir string   `toml:"subdir"`
				Ref    string   `toml:"ref"`
			} `toml:"source"`
			Local []string `toml:"local"`
		} `toml:"skills"`
	}
	if _, err := toml.DecodeFile(catalogPath, &raw); err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", catalogPath, err)
	}

	local := make(map[string]bool, len(raw.Skills.Local))
	for _, name := range raw.Skills.Local {
		local[name] = true
	}

	sources := make([]Source, 0, len(raw.Skills.Source))
	for _, s := range raw.Skills.Source {
		sources = append(sources, Source{
			URL:    s.URL,
			Select: slices.Clone(s.Select),
			Subdir: s.Subdir,
			Ref:    s.Ref,
		})
	}

	for _, s := range sources {
		if s.Ref != "" && !commitSHARegex.MatchString(s.Ref) {
			return nil, nil, fmt.Errorf("%s: `ref` must be a full 40-character commit SHA", s.URL)
		}
	}

	seen := make(map[string]string)
	for _, s := range sources {
		if len(s.Select) == 0 {
			return nil, nil, fmt.Errorf("%s: `select` must name at least one skill", s.URL)
		}
		for _, name := range s.Select {
			if prev, ok := seen[name]; ok {
				return nil, nil, fmt.Errorf("skill '%s' is selected by both %s and %s", name, prev, s.URL)
			}
			seen[name] = s.URL
		}
	}

	both := make([]string, 0)
	for name := range local {
		if _, ok := seen[name]; ok {
			both = append(both, name)
		}
	}
	sort.Strings(both)
	if len(both) > 0 {
		return nil, nil, fmt.Errorf("listed as local and selected from a source: %s", strings.Join(both, ", "))
	}

	return sources, local, nil
}

func pinnedCheckout(ctx context.Context, env *cli.Env, root string, s Source, into string, owners []string) (staged, label, targetSHA string, err error) {
	var url string
	if strings.Contains(s.URL, ":") {
		url, err = workstation.CloneURL(s.URL)
		if err != nil {
			return "", "", "", err
		}
	} else {
		url = resolvePath(root, s.URL)
	}

	checkout := filepath.Join(into, "src")
	ceiling, err := sys.NetworkCeiling(env.Getenv, sys.NetworkTransfer)
	if err != nil {
		return "", "", "", &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	cloneRes, cloneErr := env.Runner.Run(ctx, sys.Cmd{
		Name:    "git",
		Args:    []string{"clone", "-q", "--filter=blob:none", "--no-checkout", url, checkout},
		Env:     []string{"GIT_ALLOW_PROTOCOL=ssh:file"},
		Timeout: ceiling,
	})
	if cloneRes.TimedOut {
		return "", "", "", fmt.Errorf("git clone %s: timed out after %s", url, ceiling)
	}
	if cloneErr != nil || cloneRes.ExitCode != 0 {
		detail := strings.TrimSpace(cloneRes.Stderr)
		if detail == "" {
			code := cloneRes.ExitCode
			var ee *sys.ExitError
			if errors.As(cloneErr, &ee) {
				code = ee.ExitCode
			}
			detail = fmt.Sprintf("exit %d", code)
		}
		return "", "", "", fmt.Errorf("git clone failed: %s", detail)
	}

	targetSHA, label, err = resolveTarget(ctx, env, checkout, s, owners)
	if err != nil {
		return "", "", "", err
	}
	if _, err := runGit(ctx, env, "-C", checkout, "checkout", "-q", "--detach", targetSHA); err != nil {
		return "", "", "", err
	}
	if err := os.RemoveAll(filepath.Join(checkout, ".git")); err != nil {
		return "", "", "", err
	}
	staged = checkout
	if s.Subdir != "" {
		staged = filepath.Join(checkout, s.Subdir)
	}
	return staged, label, targetSHA, nil
}

func resolveTarget(ctx context.Context, env *cli.Env, checkout string, s Source, owners []string) (sha, label string, err error) {
	if s.Ref != "" {
		return s.Ref, "pin @ " + shortSHA(s.Ref), nil
	}
	if s.IsOwned(owners) {
		out, err := runGit(ctx, env, "-C", checkout, "rev-parse", "HEAD")
		if err != nil {
			return "", "", err
		}
		sha = strings.TrimSpace(out)
		return sha, "HEAD @ " + shortSHA(sha), nil
	}

	nowTS := env.Clock().Unix()
	cutoff := nowTS - cooldownSeconds

	tagOut, err := runGit(
		ctx, env,
		"-C", checkout,
		"tag",
		"--merged", "HEAD",
		"--sort=-creatordate",
		"--format=%(creatordate:unix) %(refname:strip=2) %(*objectname) %(objectname)",
	)
	if err != nil {
		return "", "", err
	}
	for _, line := range strings.Split(strings.TrimSpace(tagOut), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 3 {
			continue
		}
		ts, parseErr := strconv.ParseInt(parts[0], 10, 64)
		if parseErr != nil || strconv.FormatInt(ts, 10) != parts[0] {
			continue
		}
		tagName := parts[1]
		commitSHA := parts[2]
		if ts <= cutoff {
			return commitSHA, "tag " + tagName, nil
		}
	}

	out, err := runGit(
		ctx, env,
		"-C", checkout,
		"log", "-1",
		fmt.Sprintf("--before=%d", cutoff),
		"--format=%H",
		"HEAD",
	)
	if err != nil {
		return "", "", err
	}
	sha = strings.TrimSpace(out)
	if sha != "" {
		return sha, "HEAD @ " + shortSHA(sha), nil
	}

	return "", "", fmt.Errorf("%s: no release tag or commit satisfies the %d-day cooldown (cutoff %d)", s.URL, cooldownDays, cutoff)
}

func runGit(ctx context.Context, env *cli.Env, args ...string) (string, error) {
	res, err := env.Runner.Run(ctx, sys.Cmd{
		Name: "git",
		Args: args,
	})
	if err != nil || res.ExitCode != 0 {
		return "", fmt.Errorf("git %s failed: %s", strings.Join(args, " "), strings.TrimSpace(res.Stderr))
	}
	return res.Stdout, nil
}

func writeResolved(records []resolvedRecord, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	lines := []string{
		"# Written by `make skills`: the commit each source last resolved to.",
		"# An audit record only. platform.toml declares what is installed.",
	}
	for _, r := range records {
		lines = append(
			lines,
			"",
			"[[source]]",
			"url = "+quoteTOML(r.URL),
			"commit = "+quoteTOML(r.Commit),
			"resolved = "+quoteTOML(r.Resolved),
		)
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func quoteTOML(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

func installedNames(skillsDir string) (map[string]bool, error) {
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]bool{}, nil
		}
		return nil, err
	}
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			names[entry.Name()] = true
		}
	}
	return names, nil
}

func undeclared(sources []Source, local, installed map[string]bool) []string {
	declared := make(map[string]bool)
	for _, s := range sources {
		for _, name := range s.Select {
			declared[name] = true
		}
	}
	extra := make([]string, 0)
	for name := range installed {
		if !declared[name] && !local[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	return extra
}

func resolvePath(root, target string) string {
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	return filepath.Join(root, target)
}

func shortSHA(sha string) string {
	if len(sha) <= 12 {
		return sha
	}
	return sha[:12]
}
