// Package gate holds what the uta verbs that cross a boundary share: loading the
// policy inputs, running external commands, and reporting a refusal. Feature
// groups import it instead of each other (AGENTS.md).
package gate

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/workstation"
)

// Inputs loads the runner config and platform.toml. A path left empty defaults
// to where uta finds its own files: the runner config layers the user's
// $XDG_CONFIG_HOME/uta/runner.toml (default ~/.config/uta) and then the
// workstation root's .config/uta/runner.toml, and platform.toml comes from the
// root. A file that cannot be read or validated is a usage error.
func Inputs(env *cli.Env, configPath, platformPath string) (*policy.Runner, *workstation.Catalog, error) {
	runner, err := runnerConfig(env, configPath)
	if err != nil {
		return nil, nil, err
	}
	catalog, err := catalogAt(env, platformPath)
	if err != nil {
		return nil, nil, err
	}
	return runner, catalog, nil
}

// runnerConfig reads the one file --config names, or else the layers
// policy.RunnerPaths resolves for this machine.
func runnerConfig(env *cli.Env, configPath string) (*policy.Runner, error) {
	paths := []string{configPath}
	if configPath == "" {
		root, err := env.Root()
		if err != nil {
			return nil, err
		}
		home, err := env.Home()
		if err != nil {
			return nil, &cli.ExitError{Code: cli.ExitUsage, Err: err}
		}
		paths = policy.RunnerPaths(home, env.Getenv("XDG_CONFIG_HOME"), root)
	}
	runner, err := policy.LoadRunnerLayers(paths)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	return runner, nil
}

// catalogAt reads the one file --platform names, or else the root's catalog.
func catalogAt(env *cli.Env, platformPath string) (*workstation.Catalog, error) {
	if platformPath == "" {
		root, err := env.Root()
		if err != nil {
			return nil, err
		}
		platformPath = filepath.Join(root, workstation.CatalogFile)
	}
	catalog, err := workstation.LoadCatalog(platformPath)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	return catalog, nil
}

// Output runs name with args in dir and returns its stdout. A non-zero exit is an
// error that carries the command's stderr. This is the local form: a command that
// reads only this machine is bounded by the disk, so it is left unbounded, and a
// slow tree is still work in progress.
func Output(env *cli.Env, dir, name string, args ...string) (string, error) {
	return run(env, dir, 0, name, args...)
}

// Request runs one command that makes a single request to another machine (one
// `gh` call), under the request ceiling. A stalled request must fail and be
// reported, never wedge the caller.
func Request(env *cli.Env, dir, name string, args ...string) (string, error) {
	return runNetwork(env, dir, sys.NetworkRequest, name, args...)
}

// Transfer runs one command that carries repository data or a chain of requests
// to another machine (a push), under the transfer ceiling.
func Transfer(env *cli.Env, dir, name string, args ...string) (string, error) {
	return runNetwork(env, dir, sys.NetworkTransfer, name, args...)
}

func runNetwork(env *cli.Env, dir string, kind sys.NetworkKind, name string, args ...string) (string, error) {
	ceiling, err := sys.NetworkCeiling(env.Getenv, kind)
	if err != nil {
		return "", &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	return run(env, dir, ceiling, name, args...)
}

// run executes one command, and names a timeout as one: a killed process exits
// non-zero with no message of its own.
func run(env *cli.Env, dir string, ceiling time.Duration, name string, args ...string) (string, error) {
	res, err := env.Runner.Run(context.Background(), sys.Cmd{Name: name, Args: args, Dir: dir, Timeout: ceiling})
	if res.TimedOut {
		return "", fmt.Errorf("%s %s: timed out after %s", name, strings.Join(args, " "), ceiling)
	}
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return res.Stdout, nil
}

// SplitCSV splits a comma-separated flag value, dropping blank items. It never
// returns nil, so an explicit empty value still means "none".
func SplitCSV(s string) []string {
	out := []string{}
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// Report prints v as JSON when asJSON is set, and otherwise the summary line.
func Report(env *cli.Env, asJSON bool, v any, summary string) error {
	if asJSON {
		return cli.WriteJSON(env.Stdout, v)
	}
	_, err := fmt.Fprintln(env.Stdout, summary)
	return err
}

// Refuse reports an action that a rule or a check stopped, then returns the
// domain-stop error (exit 3). The report carries the reason, so the caller sees
// why without reading stderr.
func Refuse(env *cli.Env, asJSON bool, v any, reason string) error {
	if err := Report(env, asJSON, v, reason); err != nil {
		return err
	}
	return &cli.ExitError{Code: cli.ExitStop, Err: errors.New(reason)}
}
