// Package host implements `uta host`: naming the machine this checkout runs
// on, from the [host.*] table in platform.toml.
//
// The checkout is the same on every machine, so nothing in the repository says
// which one an agent is on until it asks. On 2026-12-08 an agent running on
// host-a ran `ssh host-a` and reported a release step as blocked for
// work it could do locally; `hostname` was all it needed and no instruction
// asked for it. This verb is that question with a decisive answer, and
// `uta host is <machine>` gives scripts an exit code.
package host

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

// report is what `uta host` prints, and what `--json` emits.
type report struct {
	Host    string   `json:"host"`
	Machine string   `json:"machine"`
	Known   bool     `json:"known"`
	System  string   `json:"system,omitempty"`
	Role    string   `json:"role,omitempty"`
	Natives []string `json:"natives,omitempty"`
	Root    string   `json:"root,omitempty"`
}

func Command(env *cli.Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "host",
		Short: "Name the machine this checkout runs on",
		Long: `Name the machine this checkout runs on, from the [host.*] table in platform.toml.

The checkout is the same on every machine. Before a step that names a machine —
a deploy, an image build, an ssh — ask this command whether that machine is the
one you are already on.`,
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			rep, err := describe(env)
			if err != nil {
				return err
			}
			if asJSON {
				out, marshalErr := json.Marshal(rep)
				if marshalErr != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: marshalErr}
				}
				fmt.Fprintln(env.Stdout, string(out))
				return nil
			}
			printReport(env, rep)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print one JSON object")
	cmd.AddCommand(isCommand(env))
	return cmd
}

func printReport(env *cli.Env, rep report) {
	fmt.Fprintf(env.Stdout, "host: %s\n", rep.Host)
	if rep.Known {
		fmt.Fprintf(env.Stdout, "machine: %s\n", rep.Machine)
	} else {
		fmt.Fprintln(env.Stdout, "machine: unknown")
		fmt.Fprintf(env.Stderr, "host:unknown-machine: %s is not in platform.toml [host.*]; add it so later runs know what this box is\n", rep.Host)
	}
	if rep.System != "" {
		fmt.Fprintf(env.Stdout, "system: %s\n", rep.System)
	}
	if rep.Role != "" {
		fmt.Fprintf(env.Stdout, "role: %s\n", rep.Role)
	}
	if len(rep.Natives) > 0 {
		fmt.Fprintf(env.Stdout, "natives: %s\n", strings.Join(rep.Natives, ", "))
	}
	fmt.Fprintf(env.Stdout, "root: %s\n", rep.Root)
}

// describe reads the local hostname and the catalog entry that names it.
func describe(env *cli.Env) (report, error) {
	name, err := env.Machine()
	if err != nil {
		return report{}, &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("host:no-hostname: %w", err)}
	}
	root, catalog, err := load(env)
	if err != nil {
		return report{}, err
	}
	rep := report{Host: name, Root: root}
	if entry, ok := lookupHost(catalog.Hosts, name); ok {
		rep.Known = true
		rep.Machine = entry.Name
		rep.System = entry.System
		rep.Role = entry.Role
		rep.Natives = entry.Natives
	}
	return rep, nil
}

// lookupHost finds the catalog entry for a hostname. An exact match wins. A
// hostname that carries a DNS domain, which is what macOS prints when HostName
// is unset, also matches the entry for the label before the first dot.
func lookupHost(hosts map[string]workstation.Host, name string) (workstation.Host, bool) {
	if entry, ok := hosts[name]; ok {
		return entry, true
	}
	short, _, found := strings.Cut(name, ".")
	if !found {
		return workstation.Host{}, false
	}
	entry, ok := hosts[short]
	return entry, ok
}

// load resolves the workstation root and reads the catalog the [host.*] table
// lives in.
func load(env *cli.Env) (string, *workstation.Catalog, error) {
	root, err := env.Root()
	if err != nil {
		return "", nil, err
	}
	catalog, err := workstation.LoadCatalog(filepath.Join(root, "platform.toml"))
	if err != nil {
		return "", nil, &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("host:no-catalog: %w", err)}
	}
	return root, catalog, nil
}

func isCommand(env *cli.Env) *cobra.Command {
	return &cobra.Command{
		Use:   "is <machine>",
		Short: "Exit 0 when this host is that machine, 1 when it is not, 2 when unknown",
		Long: `Answer whether this host is the machine named.

Exit 0 means the step belongs here, 1 means it belongs on that machine, and 2
means the name is not in [host.*] so the question cannot be answered.`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			want := args[0]
			rep, err := describe(env)
			if err != nil {
				return err
			}
			if want == rep.Host || (rep.Known && want == rep.Machine) {
				fmt.Fprintf(env.Stdout, "host: this machine is %s\n", want)
				return nil
			}
			_, catalog, err := load(env)
			if err != nil {
				return err
			}
			if _, ok := catalog.Hosts[want]; !ok {
				return &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("host:unknown-machine: %s is not in platform.toml [host.*]", want)}
			}
			return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("host:not-this-host: this machine is %s, not %s; run the step there, or ssh to it deliberately", rep.Host, want)}
		},
	}
}
