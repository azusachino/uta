// Package policy decides, by rule, whether uta may take an action on a repo.
// It reads runner.toml and the repo class from platform.toml. runner.toml is
// found the way uta.toml is: the user's $XDG_CONFIG_HOME/uta/runner.toml first,
// then the workstation root's .config/uta/runner.toml, decoded into one config
// so a key the root file declares overrides the user's.
package policy

import (
	"encoding"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/config"
	"github.com/bmatcuk/doublestar/v4"
)

// Review tiers, from least to most strict.
const (
	TierGateOnly    = "gate-only"
	TierCrossReview = "cross-review"
	TierOwnerReview = "owner-review"
)

// tierStrictness orders the review tiers; the strictest one wins.
var tierStrictness = map[string]int{
	TierGateOnly:    0,
	TierCrossReview: 1,
	TierOwnerReview: 2,
}

// Route execution modes.
const (
	ExecPodman       = "podman"
	ExecHostReadonly = "host-readonly"
)

// Model families; cross-review excludes the families a run already used.
var families = []string{"deepseek", "glm", "qwen", "anthropic", "gemini"}

// readOnlyRoles may run on the host with execution = "host-readonly". Every
// other role mutates a lane or runs a gate, so it must run in a podman container.
var readOnlyRoles = []string{"slicer", "advisor", "runner-reviewer"}

// Defaults for the values runner.toml may leave out. They are neutral: nothing
// here names one particular setup.
const (
	// DefaultGatewayKeyEnv carries the model gateway key when [gateway] names no
	// key_env.
	DefaultGatewayKeyEnv = "UTA_GATEWAY_KEY"
	// DefaultGitEmail is the commit address a lane commits with when git_email
	// is unset.
	DefaultGitEmail = "uta-runner@localhost"
)

// defaultProtectedPaths are always escalated to owner review. The basename globs
// also match nested copies, which can define gates too.
var defaultProtectedPaths = []string{
	"**/Makefile",
	"**/*mise.toml",
	".github/**",
	".gitmodules",
	"**/AGENTS.md",
	"**/CLAUDE.md",
}

// Duration is a positive time span written as a Go duration string ("30m").
type Duration time.Duration

// UnmarshalText parses a duration string.
func (d *Duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

var _ encoding.TextUnmarshaler = (*Duration)(nil)

// Gateway is the [gateway] table: the model endpoint a lane reaches through the
// container network, and the environment variable that carries its key.
type Gateway struct {
	// Host is added to a networked container's hosts file as the host gateway.
	// Empty means no alias is added.
	Host string `toml:"host"`
	// KeyEnv names the environment variable holding the gateway key. The key is
	// passed to a container by name, so its value never appears in an argv.
	KeyEnv string `toml:"key_env"`
}

// KeyEnvName is the environment variable the gateway key is read from.
func (g Gateway) KeyEnvName() string {
	if g.KeyEnv == "" {
		return DefaultGatewayKeyEnv
	}
	return g.KeyEnv
}

// Route is one model route for a role: which harness runs it, on which model.
type Route struct {
	Harness   string `toml:"harness"`
	Model     string `toml:"model"`
	Family    string `toml:"family"`
	Execution string `toml:"execution"`
}

// StrictestTier returns the stricter of two review tiers, so a run label can
// only raise a repo's tier and never lower it. An empty or unknown tier counts
// as gate-only.
func StrictestTier(a, b string) string {
	strictA, knownA := tierStrictness[a]
	strictB, knownB := tierStrictness[b]
	switch {
	case !knownA && !knownB:
		return TierGateOnly
	case !knownA:
		return b
	case !knownB:
		return a
	case strictB > strictA:
		return b
	default:
		return a
	}
}

// Role lists the routes a role may use, in preference order.
type Role struct {
	Routes []Route `toml:"routes"`
}

// RepoPolicy is one [repos.<name>] entry. A repo absent from runner.toml, or
// with enabled = false, is not run.
type RepoPolicy struct {
	Enabled             bool              `toml:"enabled"`
	ReviewTier          string            `toml:"review_tier"`
	SetupCmd            string            `toml:"setup_cmd"`
	GateCmd             string            `toml:"gate_cmd"`
	WaitForCI           bool              `toml:"wait_for_ci"`
	ExtraProtectedPaths []string          `toml:"extra_protected_paths"`
	Env                 map[string]string `toml:"env"`
	// Guard is a reason, written by the owner, that sends every change to this
	// repo to owner review. Empty means the repo has no guard of its own.
	Guard string `toml:"guard"`
}

// Tier returns the repo's configured review tier, gate-only when unset.
func (p RepoPolicy) Tier() string {
	if p.ReviewTier == "" {
		return TierGateOnly
	}
	return p.ReviewTier
}

// Runner is the parsed and validated runner.toml.
type Runner struct {
	BaseImage            string   `toml:"base_image"`
	CacheDir             string   `toml:"cache_dir"`
	MirrorDir            string   `toml:"mirror_dir"`
	MaxConcurrent        int      `toml:"max_concurrent"`
	MaxConcurrentPerRepo int      `toml:"max_concurrent_per_repo"`
	MaxFixRounds         int      `toml:"max_fix_rounds"`
	LaneTimeout          Duration `toml:"lane_timeout"`
	GateTimeout          Duration `toml:"gate_timeout"`
	Cooldown             Duration `toml:"cooldown"`
	DailyRunCap          int      `toml:"daily_run_cap"`
	DailyTokenCap        int64    `toml:"daily_token_cap"`
	ProtectedPaths       []string `toml:"protected_paths"`
	// GitEmail is the commit address a lane commits with; empty falls back to
	// DefaultGitEmail.
	GitEmail string `toml:"git_email"`
	// StartActor is the GitHub login whose run label starts a run. Empty means
	// the runner starts nothing, because anybody could then start a run.
	StartActor string                `toml:"start_actor"`
	Gateway    Gateway               `toml:"gateway"`
	Roles      map[string]Role       `toml:"roles"`
	Repos      map[string]RepoPolicy `toml:"repos"`
}

// GitIdentityEmail is the commit address a lane commits with.
func (r *Runner) GitIdentityEmail() string {
	if r == nil || r.GitEmail == "" {
		return DefaultGitEmail
	}
	return r.GitEmail
}

// RunnerPaths returns the runner.toml files a machine layers, lowest precedence
// first: the user's file under $XDG_CONFIG_HOME/uta (default ~/.config/uta),
// then the workstation root's under .config/uta. It is the same lookup uta.toml
// gets, so one rule answers where uta's own files live.
//
// home and xdgConfigHome are the caller's, so a test points both at temp
// directories and no run reads the machine's real file by accident.
func RunnerPaths(home, xdgConfigHome, root string) []string {
	return config.Paths(config.UserDir(home, xdgConfigHome), root, "runner.toml")
}

// LoadRunner reads and validates one runner.toml at path. Unknown keys are an
// error, so a misspelled bound cannot silently fall back to nothing.
func LoadRunner(path string) (*Runner, error) {
	return LoadRunnerLayers([]string{path})
}

// LoadRunnerLayers reads and validates every runner.toml in paths, lowest
// precedence first, decoding them into one Runner: a key a later file declares
// overrides the same key from an earlier one, and a key only an earlier file
// declares keeps its value. A file that is not there is skipped; each file that
// is there decodes strictly, so an unknown key is an error naming the file that
// carries it. With no file there at all, the error names every path searched.
//
// One table entry is one key: a [repos.<name>] the root file declares replaces
// the user file's entry of that name rather than merging it field by field,
// because that is how a table decodes into a map. The tables a struct holds
// ([gateway]) merge key by key like the top-level keys do.
func LoadRunnerLayers(paths []string) (*Runner, error) {
	present := make([]string, 0, len(paths))
	for _, path := range paths {
		switch _, err := os.Stat(path); {
		case err == nil:
			present = append(present, path)
		case !os.IsNotExist(err):
			return nil, fmt.Errorf("stat %s: %w", path, err)
		}
	}
	if len(present) == 0 {
		return nil, fmt.Errorf("no runner.toml was found; searched %s", strings.Join(paths, " and "))
	}
	var r Runner
	if err := config.Decode(present, &r); err != nil {
		return nil, err
	}
	if err := r.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", strings.Join(present, " and "), err)
	}
	return &r, nil
}

func (r *Runner) validate() error {
	for name, value := range map[string]string{
		"base_image": r.BaseImage,
		"cache_dir":  r.CacheDir,
		"mirror_dir": r.MirrorDir,
	} {
		if value == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	for name, value := range map[string]int64{
		"max_concurrent":          int64(r.MaxConcurrent),
		"max_concurrent_per_repo": int64(r.MaxConcurrentPerRepo),
		"max_fix_rounds":          int64(r.MaxFixRounds),
		"daily_run_cap":           int64(r.DailyRunCap),
		"daily_token_cap":         r.DailyTokenCap,
	} {
		if value <= 0 {
			return fmt.Errorf("%s must be positive, got %d", name, value)
		}
	}
	for name, value := range map[string]Duration{
		"lane_timeout": r.LaneTimeout,
		"gate_timeout": r.GateTimeout,
		"cooldown":     r.Cooldown,
	} {
		if value <= 0 {
			return fmt.Errorf("%s must be a positive duration", name)
		}
	}
	if err := checkGlobs("protected_paths", r.ProtectedPaths); err != nil {
		return err
	}
	for name, role := range r.Roles {
		for i, route := range role.Routes {
			if err := checkRoute(name, route); err != nil {
				return fmt.Errorf("roles.%s.routes[%d]: %w", name, i, err)
			}
		}
	}
	for name, repo := range r.Repos {
		if repo.ReviewTier != "" {
			if _, ok := tierStrictness[repo.ReviewTier]; !ok {
				return fmt.Errorf("repos.%s: review_tier %q (want gate-only, cross-review or owner-review)", name, repo.ReviewTier)
			}
		}
		if err := checkGlobs("repos."+name+".extra_protected_paths", repo.ExtraProtectedPaths); err != nil {
			return err
		}
	}
	return nil
}

func checkRoute(role string, route Route) error {
	if route.Harness == "" {
		return fmt.Errorf("harness is required")
	}
	if route.Model == "" {
		return fmt.Errorf("model is required")
	}
	if isOpaqueGroup(route.Model) {
		return fmt.Errorf("model %q is an opaque routing group; pin a concrete model ID", route.Model)
	}
	if !slices.Contains(families, route.Family) {
		return fmt.Errorf("family %q (want one of %v)", route.Family, families)
	}
	switch route.Execution {
	case ExecPodman:
		return nil
	case ExecHostReadonly:
		if !slices.Contains(readOnlyRoles, role) {
			return fmt.Errorf("host-readonly execution for role %q, which may mutate; only %v run on the host", role, readOnlyRoles)
		}
		return nil
	default:
		return fmt.Errorf("execution %q (want %q or %q)", route.Execution, ExecPodman, ExecHostReadonly)
	}
}

// isOpaqueGroup reports whether model is a routing group rather than a concrete
// model ID: the second `/<segment>/` is "group", as in "any/group/x". Routes pin
// concrete IDs so cross-family exclusion stays exact.
func isOpaqueGroup(model string) bool {
	segments := strings.Split(model, "/")
	return len(segments) >= 3 && segments[1] == "group"
}

func checkGlobs(field string, globs []string) error {
	for _, g := range globs {
		if !doublestar.ValidatePattern(g) {
			return fmt.Errorf("%s: invalid glob %q", field, g)
		}
	}
	return nil
}
