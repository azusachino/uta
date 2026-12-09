package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
)

// PodmanBinary is the executable every lane, warmup and gate runs through.
const PodmanBinary = "podman"

// Defaults for a container's resources and the model gateway key. They are
// defaults, not policy: runner.toml pins the image, the cache directory and the
// gateway it talks to.
const (
	DefaultMemory = "6g"
	DefaultCPUs   = "4"
	// DefaultKeyEnv carries the model gateway key when runner.toml names none.
	DefaultKeyEnv = policy.DefaultGatewayKeyEnv

	containerUser   = "1000:1000"
	workspacePath   = "/workspace"
	misePath        = "/cache/mise"
	modelsPath      = "/home/agent/.pi/agent/models.json"
	cleanupTimeout  = 30 * time.Second
	warmupCommand   = "mise install"
	warmupLockfile  = "MISE_LOCKFILE=0"
	defaultLaneStep = "lane"
	bundleStep      = "bundle"

	// bundleOutPath is where the export container writes the lane's commits.
	bundleOutPath = "/out"
	// optionalLocksEnv stops git from refreshing the index of a read-only
	// checkout, which is all the export container may do to the lane tree.
	optionalLocksEnv = "GIT_OPTIONAL_LOCKS=0"
	// dirtyExit is the export container's exit status for a clean export of a
	// dirty worktree: the bundle exists, and the leftovers are named.
	dirtyExit = 3
	// dirtyMarker is how the export container says the same thing on stderr.
	dirtyMarker = "UTA_DIRTY_WORKTREE"
)

// bundleFile is the exported bundle inside a run's bundle directory.
const bundleFile = "lane.bundle"

// bundleScript exports the lane's HEAD without writing into the lane's own
// directory. The worktree is checked first, but the bundle is created either
// way: a lane that committed and then left junk behind keeps its commits, and a
// lane that only left junk is reported by dirtyExit and dirtyMarker. The paths
// and the status are literals, so a test pins them to the constants above.
const bundleScript = `dirty=0
if [ -n "$(git -C /workspace status --porcelain)" ]; then
  dirty=1
  echo UTA_DIRTY_WORKTREE >&2
fi
git -C /workspace bundle create /out/lane.bundle HEAD || exit 1
if [ "$dirty" = 1 ]; then exit 3; fi`

// ErrInvalidSpec marks a podman invocation the runner refuses to build.
var ErrInvalidSpec = errors.New("invalid podman invocation")

// ErrDirtyWorktree means a gate mutated the tree it was checking: an
// independent gate must leave a clean archive byte-identical.
var ErrDirtyWorktree = errors.New("gate left the worktree dirty")

// ErrLaneLeftDirty means the lane's checkout was not clean when its bundle was
// exported, so a run with no commit has nothing to carry forward.
var ErrLaneLeftDirty = errors.New("the lane left the worktree dirty")

// repoCacheMounts are the writable, per-repo dependency caches. Each target is
// the tool's default home in the image, so no environment override is needed.
var repoCacheMounts = []struct{ name, target string }{
	{"gomod", "/home/agent/go/pkg/mod"},
	{"m2", "/home/agent/.m2"},
	{"cargo", "/home/agent/.cargo"},
	{"bun", "/home/agent/.bun/install/cache"},
	{"uv", "/home/agent/.cache/uv"},
	{"uv-data", "/home/agent/.local/share/uv"},
}

// Podman builds and runs the rootless podman invocations of `uta runner`.
// Every argv is assembled by a pure method, so a unit test can assert the exact
// command line without a container runtime.
type Podman struct {
	Runner sys.Runner

	// BaseImage is the pinned agent-base image from runner.toml.
	BaseImage string
	// CacheDir is the host cache root: <cache>/mise and <cache>/repos/<repo>.
	CacheDir string

	// Memory and CPUs default to 6g and 4.
	Memory string
	CPUs   string
	// KeyEnv names the one secret a lane receives, by name only.
	KeyEnv string
	// GatewayHost is the model gateway a networked lane reaches through pasta's
	// host gateway. Empty adds no host alias.
	GatewayHost string
}

// LaneSpec is one writer or fixer lane: pi in a container on the lane worktree.
type LaneSpec struct {
	RunID string
	// Step distinguishes containers of one run; "lane" when empty.
	Step string
	Repo string

	Route policy.Route

	// WorkDir is the lane worktree, mounted read-write at /workspace.
	WorkDir string
	// Cidfile records the container ID so a crash can find the orphan.
	Cidfile string
	// ModelsJSON is the runner-managed read-only route table for the model gateway.
	ModelsJSON string
	// GitConfig and GitHooks are clean host copies mounted read-only over the
	// lane's .git, so a lane cannot rewrite remotes, credentials or hooks.
	GitConfig string
	GitHooks  string

	Prompt  string
	Env     map[string]string
	Timeout time.Duration
}

// ReviewSpec is one read-only cross-family review: pi in a container over the
// snapshot directory, with no repository, no cache and no writable mount.
type ReviewSpec struct {
	RunID string

	Route policy.Route

	// Bundle is <run_dir>/review, mounted read-only at /workspace.
	Bundle  string
	Cidfile string
	// ModelsJSON is the runner-managed read-only route table for the model gateway.
	ModelsJSON string

	Prompt  string
	Timeout time.Duration
}

// WarmupSpec runs mise install against a throwaway copy so the lane tree never
// grows a lockfile the clean-tree gate would flag.
type WarmupSpec struct {
	RunID string
	Repo  string
	// WorkCopy is a disposable copy of the repo, never the lane worktree.
	WorkCopy string
	Cidfile  string
	// SetupCmd optionally runs after `mise install` to warm per-repo dependency
	// caches (uv Python/wheels, Maven ~/.m2, etc.) before `--network=none` gates.
	SetupCmd string
	Timeout  time.Duration
}

// BundleSpec is one container-side export of the lane's committed branch. The
// container has no network, no credential and no writable mount of the lane
// checkout, so whatever the lane planted in .git — a rewritten commondir, a
// core.fsmonitor, a pre-push hook — runs there and never on the host.
type BundleSpec struct {
	RunID string
	Repo  string
	// WorkDir is the lane checkout, mounted read-only at /workspace.
	WorkDir string
	// OutDir is <run_dir>/bundle, mounted at /out for the exported bundle.
	OutDir  string
	Cidfile string
	Timeout time.Duration
}

// GateSpec is one independent gate: a clean clone, no network, gate_cmd only.
type GateSpec struct {
	RunID string
	Repo  string
	// WorkDir is an existing empty path for the clean clone.
	WorkDir string
	// Mirror is the bare mirror under runner.toml's mirror_dir.
	Mirror string
	// Commit is the exact head the gate checks.
	Commit  string
	Cidfile string
	GateCmd string
	Timeout time.Duration
}

var containerNameRe = regexp.MustCompile(`[^a-z0-9_.-]+`)

// ContainerName is the podman --name of one run step: uta-<run_id>-<step>.
func ContainerName(runID, step string) string {
	if step == "" {
		step = defaultLaneStep
	}
	return containerNameRe.ReplaceAllString(strings.ToLower("uta-"+runID+"-"+step), "-")
}

func (p *Podman) validate() error {
	if p.Runner == nil {
		return fmt.Errorf("%w: no command runner", ErrInvalidSpec)
	}
	if p.BaseImage == "" {
		return fmt.Errorf("%w: base image is required", ErrInvalidSpec)
	}
	if p.CacheDir == "" {
		return fmt.Errorf("%w: cache directory is required", ErrInvalidSpec)
	}
	return nil
}

func (p *Podman) memory() string {
	if p.Memory == "" {
		return DefaultMemory
	}
	return p.Memory
}

func (p *Podman) cpus() string {
	if p.CPUs == "" {
		return DefaultCPUs
	}
	return p.CPUs
}

func (p *Podman) keyEnv() string {
	if p.KeyEnv == "" {
		return DefaultKeyEnv
	}
	return p.KeyEnv
}

// networkArgs is pasta with the model gateway's host-gateway alias for a lane or
// warmup, or no network at all for a gate. A runner that configures no gateway
// host gets pasta alone.
func (p *Podman) networkArgs(networked bool) []string {
	if !networked {
		return []string{"--network=none"}
	}
	args := []string{"--network=pasta:--map-gw"}
	if p.GatewayHost != "" {
		args = append(args, "--add-host", p.GatewayHost+":host-gateway")
	}
	return args
}

// baseArgs is the container isolation every invocation shares.
func (p *Podman) baseArgs(name, cidfile string, networked bool) []string {
	args := []string{
		"run", "--rm",
		"--userns=keep-id", "--user", containerUser,
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--init",
		"--memory=" + p.memory(), "--cpus=" + p.cpus(), "--pids-limit=512",
		"--name", name,
		"--cidfile", cidfile,
	}
	return append(args, p.networkArgs(networked)...)
}

func appendMount(args []string, host, target, mode string) []string {
	return append(args, "-v", host+":"+target+mode)
}

// appendRepoCaches mounts the per-repo dependency caches. Warmup mounts them
// read-write from trusted origin/<base>; lanes and gates mount them with ":O"
// (ephemeral overlay) so tools can write lockfiles without poisoning host caches.
func (p *Podman) appendRepoCaches(args []string, repo, mode string) []string {
	root := filepath.Join(p.CacheDir, "repos", repo)
	for _, cache := range repoCacheMounts {
		args = appendMount(args, filepath.Join(root, cache.name), cache.target, mode)
	}
	return args
}

func appendEnv(args []string, env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "-e", key+"="+env[key])
	}
	return args
}

// LaneArgv is the exact `podman run` argv for one pi lane.
func (p *Podman) LaneArgv(spec LaneSpec) ([]string, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if spec.RunID == "" {
		return nil, fmt.Errorf("%w: lane run id is required", ErrInvalidSpec)
	}
	if spec.WorkDir == "" || spec.Cidfile == "" {
		return nil, fmt.Errorf("%w: lane work dir and cidfile are required", ErrInvalidSpec)
	}
	if strings.TrimSpace(spec.Prompt) == "" {
		return nil, fmt.Errorf("%w: lane prompt is required", ErrInvalidSpec)
	}
	if spec.Route.Harness != "pi" {
		return nil, fmt.Errorf("%w: a podman lane runs harness \"pi\", not %q", ErrInvalidSpec, spec.Route.Harness)
	}
	if spec.Route.Model == "" {
		return nil, fmt.Errorf("%w: lane route needs a model", ErrInvalidSpec)
	}

	args := p.baseArgs(ContainerName(spec.RunID, spec.Step), spec.Cidfile, true)
	args = appendMount(args, spec.WorkDir, workspacePath, ":Z")
	if spec.GitConfig != "" {
		args = appendMount(args, spec.GitConfig, workspacePath+"/.git/config", ":ro")
	}
	if spec.GitHooks != "" {
		args = appendMount(args, spec.GitHooks, workspacePath+"/.git/hooks", ":ro")
	}
	args = appendMount(args, filepath.Join(p.CacheDir, "mise"), misePath, ":ro")
	args = p.appendRepoCaches(args, spec.Repo, ":O")
	if spec.ModelsJSON != "" {
		args = appendMount(args, spec.ModelsJSON, modelsPath, ":ro")
	}
	// The key is passed by name; podman copies the host value, so it never
	// appears in argv or in the journal.
	args = append(args, "-e", p.keyEnv())
	args = appendEnv(args, spec.Env)
	args = append(args, "--workdir", workspacePath, p.BaseImage)
	return append(args,
		"pi", "-p", "--no-session", "--mode", "json", "--no-extensions",
		"--model", spec.Route.Model, spec.Prompt,
	), nil
}

// ReviewArgv is the exact argv of one read-only pi reviewer: one read-only mount
// of the snapshot directory, the route table read-only, and the gateway key by
// name. Nothing else of the host is visible.
func (p *Podman) ReviewArgv(spec ReviewSpec) ([]string, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if spec.RunID == "" || spec.Bundle == "" || spec.Cidfile == "" {
		return nil, fmt.Errorf("%w: review needs run id, bundle and cidfile", ErrInvalidSpec)
	}
	if strings.TrimSpace(spec.Prompt) == "" {
		return nil, fmt.Errorf("%w: review prompt is required", ErrInvalidSpec)
	}
	if spec.Route.Harness != "pi" {
		return nil, fmt.Errorf("%w: a podman review runs harness \"pi\", not %q", ErrInvalidSpec, spec.Route.Harness)
	}
	if spec.Route.Model == "" {
		return nil, fmt.Errorf("%w: review route needs a model", ErrInvalidSpec)
	}

	args := p.baseArgs(ContainerName(spec.RunID, "review"), spec.Cidfile, true)
	// Read-only and unlabelled: the reviewer may read the snapshot and cannot
	// write to it, and no :Z relabel touches the run directory.
	args = appendMount(args, spec.Bundle, workspacePath, ":ro")
	if spec.ModelsJSON != "" {
		args = appendMount(args, spec.ModelsJSON, modelsPath, ":ro")
	}
	args = append(args, "-e", p.keyEnv(), "--workdir", workspacePath, p.BaseImage)
	// `--tools read` is the reviewer's whole toolset: even inside :ro, bash could
	// run a container-reachable command and edit/write could try the mount.
	return append(args,
		"pi", "-p", "--no-session", "--mode", "json", "--no-extensions",
		"--tools", "read",
		"--model", spec.Route.Model, spec.Prompt,
	), nil
}

// WarmupArgv is the exact argv that warms the shared mise cache.
func (p *Podman) WarmupArgv(spec WarmupSpec) ([]string, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if spec.RunID == "" || spec.WorkCopy == "" || spec.Cidfile == "" {
		return nil, fmt.Errorf("%w: warmup needs run id, work copy and cidfile", ErrInvalidSpec)
	}
	args := p.baseArgs(ContainerName(spec.RunID, "warmup"), spec.Cidfile, true)
	args = appendMount(args, spec.WorkCopy, workspacePath, ":Z")
	args = appendMount(args, filepath.Join(p.CacheDir, "mise"), misePath, "")
	args = p.appendRepoCaches(args, spec.Repo, "")
	args = append(args, "-e", warmupLockfile, "--workdir", workspacePath, p.BaseImage)
	cmd := warmupCommand
	if setup := strings.TrimSpace(spec.SetupCmd); setup != "" && setup != warmupCommand {
		cmd = warmupCommand + " && " + setup
	}
	return append(args, "sh", "-c", cmd), nil
}

// GateArgv is the exact argv of an independent gate: no network, the toolchain
// read-only, only the per-repo dependency caches writable.
func (p *Podman) GateArgv(spec GateSpec) ([]string, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if spec.RunID == "" || spec.WorkDir == "" || spec.Cidfile == "" {
		return nil, fmt.Errorf("%w: gate needs run id, work dir and cidfile", ErrInvalidSpec)
	}
	if strings.TrimSpace(spec.GateCmd) == "" {
		return nil, fmt.Errorf("%w: gate command is required", ErrInvalidSpec)
	}
	args := p.baseArgs(ContainerName(spec.RunID, "gate"), spec.Cidfile, false)
	args = appendMount(args, spec.WorkDir, workspacePath, ":Z")
	args = appendMount(args, filepath.Join(p.CacheDir, "mise"), misePath, ":ro")
	args = p.appendRepoCaches(args, spec.Repo, ":O")
	args = append(args, "--workdir", workspacePath, p.BaseImage, "sh", "-c", spec.GateCmd)
	return args, nil
}

// ExportBundleArgv is the exact argv that exports the lane's commits. It mounts
// nothing but the lane checkout read-only and the output directory, and it never
// receives the gateway key, the toolchain or a repository cache.
func (p *Podman) ExportBundleArgv(spec BundleSpec) ([]string, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if spec.RunID == "" || spec.WorkDir == "" || spec.OutDir == "" || spec.Cidfile == "" {
		return nil, fmt.Errorf("%w: bundle export needs run id, work dir, out dir and cidfile", ErrInvalidSpec)
	}
	args := p.baseArgs(ContainerName(spec.RunID, bundleStep), spec.Cidfile, false)
	args = appendMount(args, spec.WorkDir, workspacePath, ":ro")
	args = appendMount(args, spec.OutDir, bundleOutPath, ":Z")
	args = append(args, "-e", optionalLocksEnv, "--workdir", bundleOutPath, p.BaseImage, "sh", "-c", bundleScript)
	return args, nil
}

func (p *Podman) run(ctx context.Context, args []string, timeout time.Duration) (sys.Result, error) {
	return p.Runner.Run(ctx, sys.Cmd{Name: PodmanBinary, Args: args, Timeout: timeout})
}

// ensureCacheDirs creates the host bind-mount directories podman expects.
// podman does not auto-create missing host mount sources (exits 125 with statfs).
func (p *Podman) ensureCacheDirs(repo string) error {
	if err := os.MkdirAll(filepath.Join(p.CacheDir, "mise"), 0o755); err != nil {
		return fmt.Errorf("create mise cache dir: %w", err)
	}
	root := filepath.Join(p.CacheDir, "repos", repo)
	for _, cache := range repoCacheMounts {
		if err := os.MkdirAll(filepath.Join(root, cache.name), 0o755); err != nil {
			return fmt.Errorf("create %s cache dir: %w", cache.name, err)
		}
	}
	return nil
}

// RunLane starts one pi lane and returns podman's captured output.
func (p *Podman) RunLane(ctx context.Context, spec LaneSpec) (sys.Result, error) {
	args, err := p.LaneArgv(spec)
	if err != nil {
		return sys.Result{}, err
	}
	if err := p.ensureCacheDirs(spec.Repo); err != nil {
		return sys.Result{}, err
	}
	return p.run(ctx, args, spec.Timeout)
}

// RunReview starts one read-only pi reviewer and returns its captured output.
func (p *Podman) RunReview(ctx context.Context, spec ReviewSpec) (sys.Result, error) {
	args, err := p.ReviewArgv(spec)
	if err != nil {
		return sys.Result{}, err
	}
	return p.run(ctx, args, spec.Timeout)
}

// RunWarmup warms the shared toolchain cache.
func (p *Podman) RunWarmup(ctx context.Context, spec WarmupSpec) (sys.Result, error) {
	args, err := p.WarmupArgv(spec)
	if err != nil {
		return sys.Result{}, err
	}
	if err := p.ensureCacheDirs(spec.Repo); err != nil {
		return sys.Result{}, err
	}
	return p.run(ctx, args, spec.Timeout)
}

// RunGate runs the gate command in its isolated container.
func (p *Podman) RunGate(ctx context.Context, spec GateSpec) (sys.Result, error) {
	args, err := p.GateArgv(spec)
	if err != nil {
		return sys.Result{}, err
	}
	if err := p.ensureCacheDirs(spec.Repo); err != nil {
		return sys.Result{}, err
	}
	return p.run(ctx, args, spec.Timeout)
}

// ExportBundle runs the export container and returns its output, so the caller
// can tell a dirty worktree (dirtyExit, dirtyMarker) from a failed export.
func (p *Podman) ExportBundle(ctx context.Context, spec BundleSpec) (sys.Result, error) {
	args, err := p.ExportBundleArgv(spec)
	if err != nil {
		return sys.Result{}, err
	}
	if err := os.MkdirAll(spec.OutDir, 0o755); err != nil {
		return sys.Result{}, fmt.Errorf("create bundle dir: %w", err)
	}
	return p.run(ctx, args, spec.Timeout)
}

// RunIndependentGate is the whole gate contract: clone the mirror with
// --no-hardlinks, run gate_cmd with no network, and require the clone to stay
// clean afterwards. Code the lane wrote never runs on the host.
func (p *Podman) RunIndependentGate(ctx context.Context, spec GateSpec) (sys.Result, error) {
	if err := p.CloneClean(ctx, spec.Mirror, spec.Commit, spec.WorkDir); err != nil {
		return sys.Result{}, err
	}
	result, err := p.RunGate(ctx, spec)
	if err != nil {
		return result, err
	}
	if err := p.VerifyClean(ctx, spec.WorkDir); err != nil {
		return result, err
	}
	return result, nil
}

// CloneClean clones a bare mirror into dir with --no-hardlinks and checks out
// commit detached. dir must not exist yet.
func (p *Podman) CloneClean(ctx context.Context, mirror, commit, dir string) error {
	if p.Runner == nil {
		return fmt.Errorf("%w: no command runner", ErrInvalidSpec)
	}
	if mirror == "" || commit == "" || dir == "" {
		return fmt.Errorf("%w: clone needs mirror, commit and directory", ErrInvalidSpec)
	}
	if _, err := p.Runner.Run(ctx, sys.Cmd{Name: "git", Args: []string{"clone", "--no-hardlinks", mirror, dir}}); err != nil {
		return fmt.Errorf("clone %s: %w", mirror, err)
	}
	if _, err := p.Runner.Run(ctx, sys.Cmd{Name: "git", Args: []string{"-C", dir, "checkout", "--detach", commit}}); err != nil {
		return fmt.Errorf("check out %s in %s: %w", commit, dir, err)
	}
	return nil
}

// VerifyClean fails when a gate left the worktree dirty.
func (p *Podman) VerifyClean(ctx context.Context, dir string) error {
	if p.Runner == nil {
		return fmt.Errorf("%w: no command runner", ErrInvalidSpec)
	}
	if dir == "" {
		return fmt.Errorf("%w: verify needs a directory", ErrInvalidSpec)
	}
	result, err := p.Runner.Run(ctx, sys.Cmd{Name: "git", Args: []string{"-C", dir, "status", "--porcelain"}})
	if err != nil {
		return fmt.Errorf("status %s: %w", dir, err)
	}
	if dirty := strings.TrimSpace(result.Stdout); dirty != "" {
		return fmt.Errorf("%w: %s: %s", ErrDirtyWorktree, dir, dirty)
	}
	return nil
}

// CleanupOrphan force-removes a recorded container before the runner touches
// work/, then drops its stale cidfile. A missing container is not an error:
// `--ignore` covers a host reboot that already removed it.
func (p *Podman) CleanupOrphan(ctx context.Context, cidfile, name string) error {
	if p.Runner == nil {
		return fmt.Errorf("%w: no command runner", ErrInvalidSpec)
	}
	args := []string{"rm", "-f", "--ignore"}
	named := false
	if name != "" {
		args = append(args, name)
		named = true
	}
	id := ""
	if cidfile != "" {
		data, err := os.ReadFile(cidfile)
		switch {
		case err == nil:
			id = strings.TrimSpace(string(data))
		case errors.Is(err, os.ErrNotExist):
		default:
			return fmt.Errorf("read cidfile %s: %w", cidfile, err)
		}
		if id != "" {
			args = append(args, id)
			named = true
		}
	}
	if named {
		if _, err := p.run(ctx, args, cleanupTimeout); err != nil {
			return fmt.Errorf("remove container: %w", err)
		}
	}
	if cidfile != "" {
		if err := os.Remove(cidfile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove cidfile %s: %w", cidfile, err)
		}
	}
	return nil
}
