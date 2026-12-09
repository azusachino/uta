package repo

import (
	"fmt"
	"io"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

func lsCommand(env *cli.Env) *cobra.Command {
	var (
		group  string
		refs   bool
		domain string
	)
	cmd := &cobra.Command{
		Use:   "ls [names ...]",
		Short: "Print the catalog: what each entry is, and what it's built with",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			cat, root, err := catalog(env)
			if err != nil {
				return err
			}
			if refs {
				return printRefs(env.Stdout, cat, root, domain)
			}
			entries, err := selectEntries(cat, workstation.Selection{Names: args, Group: group})
			if err != nil {
				return err
			}
			for _, entry := range entries {
				printEntry(env.Stdout, entry, root)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&group, "group", "g", "", "a group from platform.toml")
	cmd.Flags().BoolVar(&refs, "refs", false, "list [ref.*] entries by domain")
	cmd.Flags().StringVarP(&domain, "domain", "d", "", "with --refs: only this subject area")
	return cmd
}

// printEntry writes one catalog row: the vendored mark, the name and branch, the
// gist, and the stack when the entry declares one.
func printEntry(w io.Writer, entry workstation.Repo, root string) {
	fmt.Fprintf(w, "%s %s  [%s]\n", mark(entry.Vendored(root)), entry.Name, entry.Branch)
	fmt.Fprintf(w, "    %s\n", entry.Gist)
	if len(entry.Stack) > 0 {
		fmt.Fprintf(w, "    stack: %s\n", strings.Join(entry.Stack, " | "))
	}
}

// printRefs writes the read-only reference shelf grouped by domain, one blank
// line after each domain.
func printRefs(w io.Writer, cat *workstation.Catalog, root string, only string) error {
	grouped := cat.RefsByDomain()
	if only != "" {
		found := false
		for _, group := range grouped {
			if group.Domain == only {
				grouped = []workstation.DomainRefs{group}
				found = true
				break
			}
		}
		if !found {
			known := make([]string, 0, len(grouped))
			for _, group := range grouped {
				known = append(known, group.Domain)
			}
			return &cli.ExitError{
				Code: cli.ExitFail,
				Err:  fmt.Errorf("unknown domain '%s'. known: %s", only, strings.Join(known, ", ")),
			}
		}
	}

	for _, group := range grouped {
		fmt.Fprintf(w, "%s  (%d)\n", group.Domain, len(group.Refs))
		for _, ref := range group.Refs {
			fmt.Fprintf(w, "  %s %s\n", mark(ref.Cloned(root)), ref.Name)
			fmt.Fprintf(w, "      %s\n", ref.Gist)
		}
		fmt.Fprintln(w)
	}
	return nil
}

// mark is the clone's presence marker: a space once it is there, a dash before.
func mark(present bool) string {
	if present {
		return " "
	}
	return "-"
}
