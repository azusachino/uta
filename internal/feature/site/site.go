// Package site implements `uta site`: thin wrappers over each site's Makefile
// targets (`check`, `e2e`, `e2e-install`) and local Tailscale preview server
// management (`preview`, `preview-stop`). The sites themselves are [site.*]
// tables in uta.toml, so this package carries no site of its own.
package site

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/config"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

const siteCommandTimeout = 30 * time.Minute

type siteConfig struct {
	ID         string
	Label      string
	Aliases    []string
	PreviewCwd string
	DistDir    string
	Port       int
	Slot       int
	BuildCmd   []string
	Env        []string
	MakeDir    string
	Verbs      map[string][]string
}

// settingsSites resolves the settings' [site.*] entries against root: the
// site's own directory serves as both the make directory and the preview working
// directory, so one declared path answers both. An entry that names a catalog
// repo resolves its paths against that checkout instead of the root.
func settingsSites(root string, cfg config.Settings) ([]siteConfig, error) {
	sites := make([]siteConfig, 0, len(cfg.SiteOrder))
	for _, site := range cfg.SiteList() {
		base, err := config.CheckoutBase(root, "site."+site.ID+".repo", site.Repo)
		if err != nil {
			return nil, err
		}
		dir := site.DirPath(base)
		sites = append(sites, siteConfig{
			ID:         site.ID,
			Label:      site.Label,
			Aliases:    site.Aliases,
			PreviewCwd: dir,
			DistDir:    site.DistPath(base),
			Port:       site.Port,
			Slot:       site.Slot,
			BuildCmd:   site.Build,
			Env:        site.Env,
			MakeDir:    dir,
			Verbs:      site.Verbs,
		})
	}
	return sites, nil
}

// Command builds `uta site`.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "site",
		Short: "Run site build/test verbs and manage local Astro previews",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return c.Help()
			}
			return badArgs(c, env, "unknown verb %q; available verbs: check, e2e, e2e-install, preview, preview-stop", args[0])
		},
	}
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return badArgs(c, env, "%v", err)
	})
	cmd.AddCommand(verbCommand(env, "check", "Run a site's check/build gate"))
	cmd.AddCommand(verbCommand(env, "e2e", "Run a site's browser e2e suite"))
	cmd.AddCommand(verbCommand(env, "e2e-install", "Install Playwright browser dependencies for a site"))
	cmd.AddCommand(previewCommand(env))
	cmd.AddCommand(previewStopCommand(env))
	return cmd
}

func verbCommand(env *cli.Env, verb, short string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   verb + " [target] [args...]",
		Short: short,
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			root, err := env.Root()
			if err != nil {
				return err
			}
			var targetArg string
			var rest []string
			if len(args) > 0 {
				targetArg = args[0]
				rest = args[1:]
			}
			return runVerb(c.Context(), env, root, verb, targetArg, rest)
		},
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func previewCommand(env *cli.Env) *cobra.Command {
	var (
		forceRebuild bool
		devMode      bool
	)
	cmd := &cobra.Command{
		Use:   "preview [target]",
		Short: "Serve production build or dev server via Tailscale slot",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			root, err := env.Root()
			if err != nil {
				return err
			}
			var targetArg string
			if len(args) > 0 {
				targetArg = args[0]
			}
			return runPreview(c.Context(), env, root, targetArg, forceRebuild, devMode)
		},
	}
	cmd.Flags().BoolVarP(&forceRebuild, "rebuild", "r", false, "force a rebuild even when dist exists")
	cmd.Flags().BoolVarP(&devMode, "dev", "d", false, "start hot-reloading astro dev server instead of preview")
	return cmd
}

func previewStopCommand(env *cli.Env) *cobra.Command {
	return &cobra.Command{
		Use:   "preview-stop [target]",
		Short: "Stop active preview/dev servers and release Tailscale slots",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			root, err := env.Root()
			if err != nil {
				return err
			}
			var targetArg string
			if len(args) > 0 {
				targetArg = args[0]
			}
			return runPreviewStop(c.Context(), env, root, targetArg)
		},
	}
}

// loadSites reads uta.toml's layers and refuses a root that declares no site at
// all: there is nothing this command could build without one.
func loadSites(env *cli.Env, root string) ([]siteConfig, error) {
	home, err := env.Home()
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(home, env.Getenv("XDG_CONFIG_HOME"), root)
	if err != nil {
		return nil, err
	}
	sites, err := settingsSites(root, cfg)
	if err != nil {
		return nil, err
	}
	if len(sites) == 0 {
		return nil, errors.New("no [site.*] tables are configured in uta.toml; add one with `dir`, `port`, `slot`, `build` and [site.<id>.verbs]")
	}
	return sites, nil
}

func resolveTargets(env *cli.Env, root, arg string) ([]siteConfig, error) {
	sites, err := loadSites(env, root)
	if err != nil {
		return nil, err
	}
	if arg == "" || arg == "all" {
		return sites, nil
	}
	query := strings.ToLower(arg)
	for _, s := range sites {
		if s.ID == query || slices.Contains(s.Aliases, query) {
			return []siteConfig{s}, nil
		}
	}
	ids := make([]string, 0, len(sites))
	for _, s := range sites {
		ids = append(ids, s.ID)
	}
	return nil, fmt.Errorf("unknown target %q; available targets: %s, all", arg, strings.Join(ids, ", "))
}

func runVerb(ctx context.Context, env *cli.Env, root, verb, targetArg string, rest []string) error {
	targets, err := resolveTargets(env, root, targetArg)
	if err != nil {
		return badArgs(nil, env, "%v", err)
	}

	for _, s := range targets {
		goals, ok := s.Verbs[verb]
		if !ok {
			// A site declares its own verbs now, so this names the site that does
			// not have the one asked for, in a stable order.
			available := make([]string, 0, len(s.Verbs))
			for k := range s.Verbs {
				available = append(available, k)
			}
			slices.Sort(available)
			list := "none declared"
			if len(available) > 0 {
				list = strings.Join(available, ", ")
			}
			return badArgs(nil, env, "unknown verb %q for site %q; available verbs: %s", verb, s.ID, list)
		}

		fmt.Fprintf(env.Stdout, "==> %s: make %s\n", s.Label, strings.Join(goals, " "))
		makeArgs := make([]string, 0, 2+len(goals)+len(rest))
		makeArgs = append(makeArgs, "-C", s.MakeDir)
		makeArgs = append(makeArgs, goals...)
		makeArgs = append(makeArgs, rest...)

		res, runErr := env.Runner.Run(ctx, sys.Cmd{
			Name:    "make",
			Args:    makeArgs,
			Stdin:   env.Stdin,
			Stdout:  env.Stdout,
			Stderr:  env.Stderr,
			Timeout: siteCommandTimeout,
		})
		if runErr != nil || res.ExitCode != 0 {
			return propagateExit(res, runErr)
		}
	}
	return nil
}

func runPreview(ctx context.Context, env *cli.Env, root, targetArg string, forceRebuild, devMode bool) error {
	targets, err := resolveTargets(env, root, targetArg)
	if err != nil {
		return badArgs(nil, env, "%v", err)
	}

	command := "preview"
	modeDesc := "production preview"
	if devMode {
		command = "dev"
		modeDesc = "dev mode with hot-reload"
	}

	// A site may declare only verbs: check and e2e still run, and preview still
	// serves an existing dist. Building is the one thing preview cannot do
	// without a build command, so refuse it here, before any server is touched.
	if !devMode {
		for _, s := range targets {
			if len(s.BuildCmd) > 0 || (!forceRebuild && pathExists(s.DistDir)) {
				continue
			}
			return badArgs(nil, env, "site %q declares no build command; add `build` to [site.%s] in uta.toml, or build it yourself and point `dist` at the output", s.ID, s.ID)
		}
	}

	for _, s := range targets {
		fmt.Fprintf(env.Stdout, "==> Preparing %s (%s, port %d, tailnet slot %d)...\n", s.Label, modeDesc, s.Port, s.Slot)

		owner := serverOwner(s, command)
		if owner != "" && owner != s.ID && serverRunning(ctx, env, s, command) {
			return &cli.ExitError{
				Code: cli.ExitFail,
				Err:  fmt.Errorf("The %s %s server is running in the same root. Stop it first: make preview-stop TARGET=%s", owner, command, owner),
			}
		}

		for _, previous := range []string{"dev", "preview"} {
			prevOwner := serverOwner(s, previous)
			if prevOwner == "" || prevOwner == s.ID {
				_, _ = env.Runner.Run(ctx, sys.Cmd{
					Name: "bunx",
					Args: []string{"--bun", "astro", previous, "stop"},
					Dir:  s.PreviewCwd,
					Env:  s.Env,
				})
				releaseServer(s, previous)
			}
		}

		if devMode {
			fmt.Fprintf(env.Stdout, "    Starting hot-reloading dev server for %s...\n", s.Label)
			res, runErr := env.Runner.Run(ctx, sys.Cmd{
				Name:   "bunx",
				Args:   []string{"--bun", "astro", "dev", "--host", "127.0.0.1", "--port", strconv.Itoa(s.Port), "--background"},
				Dir:    s.PreviewCwd,
				Env:    s.Env,
				Stdin:  env.Stdin,
				Stdout: env.Stdout,
				Stderr: env.Stderr,
			})
			if runErr != nil || res.ExitCode != 0 {
				return propagateExit(res, runErr)
			}
		} else {
			if forceRebuild || !pathExists(s.DistDir) {
				fmt.Fprintf(env.Stdout, "    Running build for %s...\n", s.Label)
				res, runErr := env.Runner.Run(ctx, sys.Cmd{
					Name:   s.BuildCmd[0],
					Args:   s.BuildCmd[1:],
					Dir:    s.PreviewCwd,
					Stdin:  env.Stdin,
					Stdout: env.Stdout,
					Stderr: env.Stderr,
				})
				if runErr != nil || res.ExitCode != 0 {
					return propagateExit(res, runErr)
				}
			}
			res, runErr := env.Runner.Run(ctx, sys.Cmd{
				Name:   "bunx",
				Args:   []string{"--bun", "astro", "preview", "--host", "127.0.0.1", "--port", strconv.Itoa(s.Port), "--background"},
				Dir:    s.PreviewCwd,
				Env:    s.Env,
				Stdin:  env.Stdin,
				Stdout: env.Stdout,
				Stderr: env.Stderr,
			})
			if runErr != nil || res.ExitCode != 0 {
				return propagateExit(res, runErr)
			}
		}

		if err := claimServer(s, command); err != nil {
			return &cli.ExitError{Code: cli.ExitFail, Err: err}
		}

		_, _ = env.Runner.Run(ctx, sys.Cmd{
			Name: "tailscale",
			Args: []string{"serve", "--bg", fmt.Sprintf("--https=%d", s.Slot), fmt.Sprintf("http://127.0.0.1:%d", s.Port)},
		})
	}

	res, statusErr := env.Runner.Run(ctx, sys.Cmd{
		Name: "tailscale",
		Args: []string{"status", "--json"},
	})
	if statusErr == nil && res.ExitCode == 0 {
		var status struct {
			Self struct {
				DNSName string `json:"DNSName"`
			} `json:"Self"`
		}
		if json.Unmarshal([]byte(res.Stdout), &status) == nil {
			dnsName := strings.TrimSuffix(status.Self.DNSName, ".")
			if dnsName != "" {
				modeTitle := "Previews"
				if devMode {
					modeTitle = "Dev (Hot-Reload)"
				}
				fmt.Fprintln(env.Stdout, "\n======================================================")
				fmt.Fprintf(env.Stdout, "  Tailnet %s Active\n", modeTitle)
				fmt.Fprintln(env.Stdout, "======================================================")
				for _, s := range targets {
					fmt.Fprintf(env.Stdout, "  %-16s : https://%s:%d/\n", s.Label, dnsName, s.Slot)
				}
				fmt.Fprint(env.Stdout, "======================================================\n\n")
			}
		}
	}

	return nil
}

func runPreviewStop(ctx context.Context, env *cli.Env, root, targetArg string) error {
	targets, err := resolveTargets(env, root, targetArg)
	if err != nil {
		return badArgs(nil, env, "%v", err)
	}

	for _, s := range targets {
		fmt.Fprintf(env.Stdout, "==> Stopping %s server...\n", s.Label)
		for _, command := range []string{"dev", "preview"} {
			owner := serverOwner(s, command)
			if owner != "" && owner != s.ID {
				continue
			}
			_, _ = env.Runner.Run(ctx, sys.Cmd{
				Name: "bunx",
				Args: []string{"--bun", "astro", command, "stop"},
				Dir:  s.PreviewCwd,
			})
			releaseServer(s, command)
		}

		res, tsErr := env.Runner.Run(ctx, sys.Cmd{
			Name: "tailscale",
			Args: []string{"serve", fmt.Sprintf("--https=%d", s.Slot), "off"},
		})
		if tsErr == nil && res.ExitCode == 0 {
			fmt.Fprintf(env.Stdout, "  Tailscale slot %d released.\n", s.Slot)
		}
	}

	fmt.Fprint(env.Stdout, "\nServers stopped.\n\n")
	return nil
}

func ownerFile(s siteConfig, command string) string {
	return filepath.Join(s.PreviewCwd, ".astro", command+"-server.site")
}

func serverOwner(s siteConfig, command string) string {
	data, err := os.ReadFile(ownerFile(s, command))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func claimServer(s siteConfig, command string) error {
	file := ownerFile(s, command)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(s.ID), 0o644)
}

func releaseServer(s siteConfig, command string) {
	_ = os.Remove(ownerFile(s, command))
}

func serverRunning(ctx context.Context, env *cli.Env, s siteConfig, command string) bool {
	res, _ := env.Runner.Run(ctx, sys.Cmd{
		Name: "bunx",
		Args: []string{"--bun", "astro", command, "status"},
		Dir:  s.PreviewCwd,
		Env:  s.Env,
	})
	return !strings.Contains(res.Stdout, "No ")
}

func propagateExit(res sys.Result, err error) error {
	var ee *sys.ExitError
	if errors.As(err, &ee) && ee.ExitCode > 0 {
		return &cli.ExitError{Code: ee.ExitCode}
	}
	if res.ExitCode > 0 {
		return &cli.ExitError{Code: res.ExitCode}
	}
	return &cli.ExitError{Code: cli.ExitFail, Err: err}
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func badArgs(c *cobra.Command, env *cli.Env, format string, args ...any) error {
	var errOut io.Writer = io.Discard
	if env != nil && env.Stderr != nil {
		errOut = env.Stderr
	} else if c != nil {
		errOut = c.ErrOrStderr()
	}
	fmt.Fprintf(errOut, "cli:bad-args: "+format+"\n", args...)
	return &cli.ExitError{Code: cli.ExitUsage}
}
