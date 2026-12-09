package version

import (
	"bytes"
	"encoding/json"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

func TestResolve(t *testing.T) {
	// Unversioned builds must resolve to defaultVersion ("dev"), which make uta-ready
	// rejects when comparing against UTA_MIN (vN.N.N).
	cases := []struct {
		name           string
		stampedVersion string
		stampedCommit  string
		bi             *debug.BuildInfo
		wantVersion    string
		wantCommit     string
	}{
		{
			name:           "stamped wins over build info",
			stampedVersion: "v0.2.0",
			stampedCommit:  "1111111",
			bi: &debug.BuildInfo{
				Main: debug.Module{Version: "v0.1.1"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "9999999abcdef"},
				},
			},
			wantVersion: "v0.2.0",
			wantCommit:  "1111111",
		},
		{
			name:           "build info version when not stamped",
			stampedVersion: defaultVersion,
			stampedCommit:  defaultCommit,
			bi: &debug.BuildInfo{
				Main: debug.Module{Version: "v0.1.1"},
			},
			wantVersion: "v0.1.1",
			wantCommit:  defaultCommit,
		},
		{
			name:           "build info version and vcs revision when not stamped",
			stampedVersion: defaultVersion,
			stampedCommit:  defaultCommit,
			bi: &debug.BuildInfo{
				Main: debug.Module{Version: "v0.1.1"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "40986ee4e68f971a45265809098a49731326c5be"},
				},
			},
			wantVersion: "v0.1.1",
			wantCommit:  "40986ee",
		},
		{
			name:           "devel build info falls back to unversioned form",
			stampedVersion: defaultVersion,
			stampedCommit:  defaultCommit,
			bi: &debug.BuildInfo{
				Main: debug.Module{Version: "(devel)"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "40986ee4e68f971a45265809098a49731326c5be"},
				},
			},
			wantVersion: defaultVersion,
			wantCommit:  "40986ee",
		},
		{
			name:           "dirty build info falls back to unversioned form",
			stampedVersion: defaultVersion,
			stampedCommit:  defaultCommit,
			bi: &debug.BuildInfo{
				Main: debug.Module{Version: "v0.1.2-0.20261202014449-40986ee4e68f+dirty"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "40986ee4e68f971a45265809098a49731326c5be"},
				},
			},
			wantVersion: defaultVersion,
			wantCommit:  "40986ee",
		},
		{
			name:           "nil build info uses unversioned fallback",
			stampedVersion: defaultVersion,
			stampedCommit:  defaultCommit,
			bi:             nil,
			wantVersion:    defaultVersion,
			wantCommit:     defaultCommit,
		},
		{
			name:           "empty stamped and empty build info uses unversioned fallback",
			stampedVersion: "",
			stampedCommit:  "",
			bi:             &debug.BuildInfo{},
			wantVersion:    defaultVersion,
			wantCommit:     defaultCommit,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolve(tc.stampedVersion, tc.stampedCommit, tc.bi)
			if got.Version != tc.wantVersion {
				t.Fatalf("Version = %q, want %q", got.Version, tc.wantVersion)
			}
			if got.Commit != tc.wantCommit {
				t.Fatalf("Commit = %q, want %q", got.Commit, tc.wantCommit)
			}
			if got.GoVersion != runtime.Version() {
				t.Fatalf("GoVersion = %q, want %q", got.GoVersion, runtime.Version())
			}
		})
	}
}

func TestCommand(t *testing.T) {
	origVersion, origCommit := Version, Commit
	Version, Commit = "v0.1.0", "abc1234"
	t.Cleanup(func() {
		Version, Commit = origVersion, origCommit
	})

	cases := []struct {
		name string
		args []string
		want string
		json bool
	}{
		{
			name: "text output",
			args: nil,
			want: "uta v0.1.0 (abc1234, " + runtime.Version() + ")\n",
		},
		{
			name: "json output",
			args: []string{"--json"},
			json: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			cmd := Command(&cli.Env{Stdout: &out, Stderr: &errOut})
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs(tc.args)

			if err := cmd.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.json {
				if out.String() != tc.want {
					t.Fatalf("stdout = %q, want %q", out.String(), tc.want)
				}
				return
			}

			var got Info
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("invalid json %q: %v", out.String(), err)
			}
			if got.Version != "v0.1.0" || got.Commit != "abc1234" || !strings.HasPrefix(got.GoVersion, "go") {
				t.Fatalf("unexpected json payload: %+v", got)
			}
		})
	}
}
