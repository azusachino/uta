package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/spf13/cobra"
)

const (
	defaultVersion = "dev"
	defaultCommit  = "unknown"
)

// Stamped at build time via -ldflags.
var (
	Version = defaultVersion
	Commit  = defaultCommit
)

// Info describes the running uta build.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
}

// Current returns the build version metadata.
func Current() Info {
	bi, _ := debug.ReadBuildInfo()
	return resolve(Version, Commit, bi)
}

func resolve(stampedVersion, stampedCommit string, bi *debug.BuildInfo) Info {
	v := stampedVersion
	if v == "" || v == defaultVersion {
		v = defaultVersion
		if bi != nil && isUsableBuildVersion(bi.Main.Version) {
			v = bi.Main.Version
		}
	}

	c := stampedCommit
	if c == "" || c == defaultCommit {
		c = defaultCommit
		if bi != nil {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" && s.Value != "" {
					c = s.Value
					if len(c) > 7 {
						c = c[:7]
					}
					break
				}
			}
		}
	}

	return Info{
		Version:   v,
		Commit:    c,
		GoVersion: runtime.Version(),
	}
}

func isUsableBuildVersion(v string) bool {
	return v != "" && v != "(devel)" && !strings.HasSuffix(v, "+dirty")
}

// Command builds the `uta version` command.
func Command(env *cli.Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			info := Current()
			if asJSON {
				return cli.WriteJSON(env.Stdout, info)
			}
			_, err := fmt.Fprintf(env.Stdout, "uta %s (%s, %s)\n", info.Version, info.Commit, info.GoVersion)
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output version information as JSON")
	return cmd
}
