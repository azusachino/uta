package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
)

const testCacheDir = "/home/dev/.cache/uta-runner"

func testPodman(runner sys.Runner) *Podman {
	return &Podman{
		Runner:      runner,
		BaseImage:   "example.com/agent-base:latest",
		CacheDir:    testCacheDir,
		KeyEnv:      "EXAMPLE_GATEWAY_KEY",
		GatewayHost: "gw.example.com",
	}
}

func testLaneSpec() LaneSpec {
	return LaneSpec{
		RunID:      "alpha-42-evt-1",
		Step:       "lane",
		Repo:       "alpha",
		Route:      policy.Route{Harness: "pi", Model: "gateway/opencode-go/deepseek-v4.1-flash", Family: "deepseek", Execution: policy.ExecPodman},
		WorkDir:    "/home/dev/.local/state/uta/runs/alpha-42-evt-1/work",
		Cidfile:    "/home/dev/.local/state/uta/runs/alpha-42-evt-1/lane.cid",
		ModelsJSON: "/home/dev/.local/state/uta/runs/alpha-42-evt-1/models.json",
		GitConfig:  "/home/dev/.local/state/uta/clean/gitconfig",
		GitHooks:   "/home/dev/.local/state/uta/clean/hooks",
		Prompt:     "Fix the failing test.",
		Env:        map[string]string{"TZ": "Asia/Tokyo"},
		Timeout:    time.Hour,
	}
}

func TestLaneArgv(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	args, err := p.LaneArgv(testLaneSpec())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	cache := testCacheDir + "/repos/alpha"
	want := []string{
		"run", "--rm",
		"--userns=keep-id", "--user", "1000:1000",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--init",
		"--memory=6g", "--cpus=4", "--pids-limit=512",
		"--name", "uta-alpha-42-evt-1-lane",
		"--cidfile", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/lane.cid",
		"--network=pasta:--map-gw", "--add-host", "gw.example.com:host-gateway",
		"-v", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/work:/workspace:Z",
		"-v", "/home/dev/.local/state/uta/clean/gitconfig:/workspace/.git/config:ro",
		"-v", "/home/dev/.local/state/uta/clean/hooks:/workspace/.git/hooks:ro",
		"-v", testCacheDir + "/mise:/cache/mise:ro",
		"-v", cache + "/gomod:/home/agent/go/pkg/mod:O",
		"-v", cache + "/m2:/home/agent/.m2:O",
		"-v", cache + "/cargo:/home/agent/.cargo:O",
		"-v", cache + "/bun:/home/agent/.bun/install/cache:O",
		"-v", cache + "/uv:/home/agent/.cache/uv:O",
		"-v", cache + "/uv-data:/home/agent/.local/share/uv:O",
		"-v", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/models.json:/home/agent/.pi/agent/models.json:ro",
		"-e", "EXAMPLE_GATEWAY_KEY",
		"-e", "TZ=Asia/Tokyo",
		"--workdir", "/workspace",
		"example.com/agent-base:latest",
		"pi", "-p", "--no-session", "--mode", "json", "--no-extensions",
		"--model", "gateway/opencode-go/deepseek-v4.1-flash", "Fix the failing test.",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("lane argv =\n%v\nwant\n%v", args, want)
	}
	for _, arg := range args {
		if strings.Contains(arg, "sk-") || strings.Contains(arg, "EXAMPLE_GATEWAY_KEY=") {
			t.Fatalf("argv leaks the gateway key: %q", arg)
		}
	}
}

func TestLaneArgvNoModelsOrGitMounts(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	spec := testLaneSpec()
	spec.ModelsJSON, spec.GitConfig, spec.GitHooks = "", "", ""
	args, err := p.LaneArgv(spec)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	for _, arg := range args {
		if strings.Contains(arg, ".git/") || strings.Contains(arg, "models.json") {
			t.Fatalf("unexpected mount in %v", args)
		}
	}
}

func TestLaneArgvDefaults(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	args, err := p.LaneArgv(testLaneSpec())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !slices.Contains(args, "uta-alpha-42-evt-1-lane") {
		t.Fatalf("step defaulted wrong: %v", args)
	}
	if !slices.Contains(args, "--memory=6g") || !slices.Contains(args, "--cpus=4") {
		t.Fatalf("memory and cpu defaults missing: %v", args)
	}
}

// A runner that configures no gateway key variable passes the neutral default by
// name, so a lane still receives whatever UTA_GATEWAY_KEY holds.
func TestLaneArgvDefaultKeyEnv(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	p.KeyEnv = ""
	args, err := p.LaneArgv(testLaneSpec())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	want := "UTA_GATEWAY_KEY"
	if !slices.Contains(args, want) {
		t.Fatalf("lane argv = %v, want %q passed by name", args, want)
	}
	if slices.Contains(args, "EXAMPLE_GATEWAY_KEY") {
		t.Fatalf("lane argv = %v, want only the default key variable", args)
	}
}

// A runner that configures no gateway host reaches the network through pasta and
// gets no hosts alias at all, rather than one that names somebody's gateway.
func TestNetworkArgsWithoutGatewayHost(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	p.GatewayHost = ""
	args, err := p.LaneArgv(testLaneSpec())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !slices.Contains(args, "--network=pasta:--map-gw") {
		t.Fatalf("lane argv = %v, want pasta", args)
	}
	if slices.Contains(args, "--add-host") {
		t.Fatalf("lane argv = %v, want no --add-host without a configured gateway host", args)
	}
	warm, err := p.WarmupArgv(WarmupSpec{RunID: "r", Repo: "alpha", WorkCopy: "/w", Cidfile: "/c"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(warm, "--add-host") {
		t.Fatalf("warmup argv = %v, want no --add-host without a configured gateway host", warm)
	}
}

func TestLaneArgvRejectsBadSpecs(t *testing.T) {
	cases := map[string]func(*Podman, *LaneSpec){
		"no image":        func(p *Podman, _ *LaneSpec) { p.BaseImage = "" },
		"no cache":        func(p *Podman, _ *LaneSpec) { p.CacheDir = "" },
		"no runner":       func(p *Podman, _ *LaneSpec) { p.Runner = nil },
		"no run id":       func(_ *Podman, s *LaneSpec) { s.RunID = "" },
		"no work dir":     func(_ *Podman, s *LaneSpec) { s.WorkDir = "" },
		"no cidfile":      func(_ *Podman, s *LaneSpec) { s.Cidfile = "" },
		"no prompt":       func(_ *Podman, s *LaneSpec) { s.Prompt = "" },
		"no model":        func(_ *Podman, s *LaneSpec) { s.Route.Model = "" },
		"host harness":    func(_ *Podman, s *LaneSpec) { s.Route.Harness = "claude" },
		"another harness": func(_ *Podman, s *LaneSpec) { s.Route.Harness = "agy" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := testPodman(&sys.FakeRunner{})
			spec := testLaneSpec()
			mutate(p, &spec)
			if _, err := p.LaneArgv(spec); !errors.Is(err, ErrInvalidSpec) {
				t.Fatalf("err = %v, want ErrInvalidSpec", err)
			}
		})
	}
}

func TestWarmupArgv(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	spec := WarmupSpec{
		RunID:    "alpha-42-evt-1",
		Repo:     "alpha",
		WorkCopy: "/home/dev/.local/state/uta/runs/alpha-42-evt-1/warm",
		Cidfile:  "/home/dev/.local/state/uta/runs/alpha-42-evt-1/warm.cid",
	}
	args, err := p.WarmupArgv(spec)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	want := []string{
		"run", "--rm",
		"--userns=keep-id", "--user", "1000:1000",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--init",
		"--memory=6g", "--cpus=4", "--pids-limit=512",
		"--name", "uta-alpha-42-evt-1-warmup",
		"--cidfile", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/warm.cid",
		"--network=pasta:--map-gw", "--add-host", "gw.example.com:host-gateway",
		"-v", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/warm:/workspace:Z",
		"-v", testCacheDir + "/mise:/cache/mise",
		"-v", testCacheDir + "/repos/alpha/gomod:/home/agent/go/pkg/mod",
		"-v", testCacheDir + "/repos/alpha/m2:/home/agent/.m2",
		"-v", testCacheDir + "/repos/alpha/cargo:/home/agent/.cargo",
		"-v", testCacheDir + "/repos/alpha/bun:/home/agent/.bun/install/cache",
		"-v", testCacheDir + "/repos/alpha/uv:/home/agent/.cache/uv",
		"-v", testCacheDir + "/repos/alpha/uv-data:/home/agent/.local/share/uv",
		"-e", "MISE_LOCKFILE=0",
		"--workdir", "/workspace",
		"example.com/agent-base:latest",
		"sh", "-c", "mise install",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("warmup argv =\n%v\nwant\n%v", args, want)
	}
	if slices.Contains(args, "-v") && strings.Contains(strings.Join(args, " "), "EXAMPLE_GATEWAY_KEY") {
		t.Fatal("warmup must not receive the gateway key")
	}
}

func TestGateArgv(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	spec := GateSpec{
		RunID:   "alpha-42-evt-1",
		Repo:    "alpha",
		WorkDir: "/home/dev/.local/state/uta/runs/alpha-42-evt-1/gate",
		Mirror:  "/home/dev/.local/state/uta/mirrors/alpha.git",
		Commit:  "357e9df",
		Cidfile: "/home/dev/.local/state/uta/runs/alpha-42-evt-1/gate.cid",
		GateCmd: "make check",
	}
	args, err := p.GateArgv(spec)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !slices.Contains(args, "--network=none") {
		t.Fatalf("gate argv has no --network=none: %v", args)
	}
	for _, arg := range args {
		if strings.Contains(arg, "pasta") || strings.Contains(arg, "EXAMPLE_GATEWAY_KEY") || strings.Contains(arg, "models.json") {
			t.Fatalf("gate argv leaks a networked or credential mount: %q", arg)
		}
	}
	tail := args[len(args)-3:]
	if !slices.Equal(tail, []string{"sh", "-c", "make check"}) {
		t.Fatalf("gate command tail = %v", tail)
	}
	if !slices.Contains(args, testCacheDir+"/mise:/cache/mise:ro") {
		t.Fatalf("gate must mount the toolchain read-only: %v", args)
	}
	if !strings.Contains(strings.Join(args, " "), "uta-alpha-42-evt-1-gate") {
		t.Fatalf("gate container name missing: %v", args)
	}
}

func TestGateArgvRejectsBadSpecs(t *testing.T) {
	cases := map[string]func(*GateSpec){
		"no run id":  func(s *GateSpec) { s.RunID = "" },
		"no workdir": func(s *GateSpec) { s.WorkDir = "" },
		"no cidfile": func(s *GateSpec) { s.Cidfile = "" },
		"no cmd":     func(s *GateSpec) { s.GateCmd = "  " },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			spec := GateSpec{RunID: "r", Repo: "alpha", WorkDir: "/w", Cidfile: "/c", GateCmd: "make check"}
			mutate(&spec)
			if _, err := testPodman(&sys.FakeRunner{}).GateArgv(spec); !errors.Is(err, ErrInvalidSpec) {
				t.Fatalf("err = %v, want ErrInvalidSpec", err)
			}
		})
	}
}

func TestRunLaneUsesPodman(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{Match: func(c sys.Cmd) bool { return c.Name == PodmanBinary }, Result: sys.Result{Stdout: "events\n"}})
	p := testPodman(fake)
	p.CacheDir = t.TempDir()
	res, err := p.RunLane(context.Background(), testLaneSpec())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Stdout != "events\n" {
		t.Fatalf("stdout = %q", res.Stdout)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Name != PodmanBinary || calls[0].Args[0] != "run" {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].Timeout != time.Hour {
		t.Fatalf("timeout = %s, want the spec's", calls[0].Timeout)
	}
}

func TestRunWarmupUsesPodman(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{Match: func(c sys.Cmd) bool { return c.Name == PodmanBinary }, Result: sys.Result{Stdout: "warmed\n"}})
	spec := WarmupSpec{RunID: "alpha-42-evt-1", Repo: "alpha", WorkCopy: "/runs/warm", Cidfile: "/runs/warm.cid", Timeout: 30 * time.Minute}
	p := testPodman(fake)
	p.CacheDir = t.TempDir()
	res, err := p.RunWarmup(context.Background(), spec)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.CacheDir, "repos", "alpha", "bun")); err != nil {
		t.Fatalf("expected repo cache dir to be created: %v", err)
	}
	if res.Stdout != "warmed\n" {
		t.Fatalf("stdout = %q", res.Stdout)
	}
	if calls := fake.Calls(); len(calls) != 1 || calls[0].Timeout != 30*time.Minute {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestRunWarmupRejectsBadSpec(t *testing.T) {
	if _, err := testPodman(&sys.FakeRunner{}).RunWarmup(context.Background(), WarmupSpec{RunID: "r"}); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("err = %v, want ErrInvalidSpec", err)
	}
}

func TestRunLaneRejectsBadSpec(t *testing.T) {
	if _, err := testPodman(&sys.FakeRunner{}).RunLane(context.Background(), LaneSpec{}); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("err = %v, want ErrInvalidSpec", err)
	}
}

func TestRunIndependentGate(t *testing.T) {
	fake := &sys.FakeRunner{}
	gate := GateSpec{
		RunID:   "alpha-42-evt-1",
		Repo:    "alpha",
		WorkDir: "/runs/gate",
		Mirror:  "/mirrors/alpha.git",
		Commit:  "357e9df",
		Cidfile: "/runs/gate.cid",
		GateCmd: "make check",
	}
	fake.Add(sys.Stub{Match: sys.OnCommand("git", "clone", "--no-hardlinks", gate.Mirror, gate.WorkDir), Result: sys.Result{}})
	fake.Add(sys.Stub{Match: sys.OnCommand("git", "-C", gate.WorkDir, "checkout", "--detach", gate.Commit), Result: sys.Result{}})
	fake.Add(sys.Stub{Match: func(c sys.Cmd) bool { return c.Name == PodmanBinary }, Result: sys.Result{Stdout: "ok\n"}})
	fake.Add(sys.Stub{Match: sys.OnCommand("git", "-C", gate.WorkDir, "status", "--porcelain"), Result: sys.Result{Stdout: "\n"}})

	p := testPodman(fake)
	p.CacheDir = t.TempDir()
	res, err := p.RunIndependentGate(context.Background(), gate)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Stdout != "ok\n" {
		t.Fatalf("stdout = %q", res.Stdout)
	}
	if got := len(fake.Calls()); got != 4 {
		t.Fatalf("calls = %d, want clone, checkout, gate, status", got)
	}
}

func TestRunIndependentGateRejectsDirtyTree(t *testing.T) {
	fake := &sys.FakeRunner{}
	gate := GateSpec{RunID: "r", Repo: "alpha", WorkDir: "/runs/gate", Mirror: "/m", Commit: "abc", Cidfile: "/c", GateCmd: "make check"}
	fake.Add(sys.Stub{Match: sys.OnCommand("git", "clone", "--no-hardlinks", gate.Mirror, gate.WorkDir), Result: sys.Result{}})
	fake.Add(sys.Stub{Match: sys.OnCommand("git", "-C", gate.WorkDir, "checkout", "--detach", gate.Commit), Result: sys.Result{}})
	fake.Add(sys.Stub{Match: func(c sys.Cmd) bool { return c.Name == PodmanBinary }, Result: sys.Result{}})
	fake.Add(sys.Stub{Match: sys.OnCommand("git", "-C", gate.WorkDir, "status", "--porcelain"), Result: sys.Result{Stdout: " M Makefile\n?? junk.txt\n"}})

	p := testPodman(fake)
	p.CacheDir = t.TempDir()
	_, err := p.RunIndependentGate(context.Background(), gate)
	if !errors.Is(err, ErrDirtyWorktree) {
		t.Fatalf("err = %v, want ErrDirtyWorktree", err)
	}
}

func TestVerifyClean(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{Match: sys.OnCommand("git", "-C", "/w", "status", "--porcelain"), Result: sys.Result{Stdout: " \n"}})
	if err := testPodman(fake).VerifyClean(context.Background(), "/w"); err != nil {
		t.Fatalf("clean tree reported dirty: %v", err)
	}
	if err := testPodman(fake).VerifyClean(context.Background(), ""); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("err = %v, want ErrInvalidSpec", err)
	}
}

func TestCloneCleanRejectsIncompleteSpec(t *testing.T) {
	if err := testPodman(&sys.FakeRunner{}).CloneClean(context.Background(), "", "abc", "/w"); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("err = %v, want ErrInvalidSpec", err)
	}
}

func TestCleanupOrphan(t *testing.T) {
	dir := t.TempDir()
	cidfile := filepath.Join(dir, "lane.cid")
	if err := os.WriteFile(cidfile, []byte("c0ffee\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  sys.OnCommand(PodmanBinary, "rm", "-f", "--ignore", "uta-alpha-42-evt-1-lane", "c0ffee"),
		Result: sys.Result{},
	})
	p := testPodman(fake)
	if err := p.CleanupOrphan(context.Background(), cidfile, "uta-alpha-42-evt-1-lane"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(cidfile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cidfile must be removed: %v", err)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Args[0] != "rm" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestCleanupOrphanWithoutRecord(t *testing.T) {
	fake := &sys.FakeRunner{}
	if err := testPodman(fake).CleanupOrphan(context.Background(), "", ""); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got := len(fake.Calls()); got != 0 {
		t.Fatalf("calls = %d, want none", got)
	}

	// A missing cidfile with a name still removes the container by name.
	fake2 := &sys.FakeRunner{}
	fake2.Add(sys.Stub{Match: sys.OnCommand(PodmanBinary, "rm", "-f", "--ignore", "uta-x-lane"), Result: sys.Result{}})
	if err := testPodman(fake2).CleanupOrphan(context.Background(), "/no/such.cid", "uta-x-lane"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got := len(fake2.Calls()); got != 1 {
		t.Fatalf("calls = %d, want one by name", got)
	}
}

func TestCleanupOrphanPropagatesFailure(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{
		Match:  func(c sys.Cmd) bool { return c.Name == PodmanBinary },
		Result: sys.Result{ExitCode: 125, Stderr: "cannot connect to podman"},
	})
	err := testPodman(fake).CleanupOrphan(context.Background(), "", "uta-x-lane")
	if err == nil {
		t.Fatal("a broken podman must fail the startup cleanup")
	}
}

func TestCleanupOrphanRequiresRunner(t *testing.T) {
	p := &Podman{BaseImage: "image", CacheDir: "/cache"}
	if err := p.CleanupOrphan(context.Background(), "", "name"); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("err = %v, want ErrInvalidSpec", err)
	}
}

func TestExportBundleArgv(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	spec := BundleSpec{
		RunID:   "alpha-42-evt-1",
		Repo:    "alpha",
		WorkDir: "/home/dev/.local/state/uta/runs/alpha-42-evt-1/work/alpha",
		OutDir:  "/home/dev/.local/state/uta/runs/alpha-42-evt-1/bundle",
		Cidfile: "/home/dev/.local/state/uta/runs/alpha-42-evt-1/bundle.cid",
	}
	args, err := p.ExportBundleArgv(spec)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	want := []string{
		"run", "--rm",
		"--userns=keep-id", "--user", "1000:1000",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--init",
		"--memory=6g", "--cpus=4", "--pids-limit=512",
		"--name", "uta-alpha-42-evt-1-bundle",
		"--cidfile", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/bundle.cid",
		"--network=none",
		"-v", spec.WorkDir + ":/workspace:ro",
		"-v", spec.OutDir + ":/out:Z",
		"-e", "GIT_OPTIONAL_LOCKS=0",
		"--workdir", "/out",
		"example.com/agent-base:latest",
		"sh", "-c", bundleScript,
	}
	if !slices.Equal(args, want) {
		t.Fatalf("bundle argv =\n%v\nwant\n%v", args, want)
	}
	// The export container reaches no network, holds no credential and cannot
	// write to the lane checkout: a .git the lane rewrote runs here and nowhere.
	for _, arg := range args {
		if strings.Contains(arg, "EXAMPLE_GATEWAY_KEY") || strings.Contains(arg, "models.json") {
			t.Fatalf("bundle argv leaks a credential: %q", arg)
		}
		if strings.Contains(arg, ":Z") && !strings.Contains(arg, spec.OutDir) {
			t.Fatalf("bundle argv relabels something outside the output dir: %q", arg)
		}
		if strings.Contains(arg, "/cache/mise") || strings.Contains(arg, "repos/alpha") {
			t.Fatalf("bundle argv mounts a toolchain cache: %q", arg)
		}
	}
	if !strings.Contains(bundleScript, dirtyMarker) || !strings.Contains(bundleScript, "exit 3") {
		t.Fatalf("bundle script and its status drifted: %q", bundleScript)
	}
	if dirtyExit != 3 {
		t.Fatalf("dirtyExit = %d, but the script exits 3", dirtyExit)
	}
}

func TestExportBundleRejectsBadSpecs(t *testing.T) {
	cases := map[string]func(*BundleSpec){
		"no run id":  func(s *BundleSpec) { s.RunID = "" },
		"no workdir": func(s *BundleSpec) { s.WorkDir = "" },
		"no outdir":  func(s *BundleSpec) { s.OutDir = "" },
		"no cidfile": func(s *BundleSpec) { s.Cidfile = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			spec := BundleSpec{RunID: "r", Repo: "alpha", WorkDir: "/w", OutDir: "/o", Cidfile: "/c"}
			mutate(&spec)
			if _, err := testPodman(&sys.FakeRunner{}).ExportBundleArgv(spec); !errors.Is(err, ErrInvalidSpec) {
				t.Fatalf("err = %v, want ErrInvalidSpec", err)
			}
		})
	}
}

func TestExportBundleCreatesTheOutputDir(t *testing.T) {
	fake := &sys.FakeRunner{}
	fake.Add(sys.Stub{Match: func(c sys.Cmd) bool { return c.Name == PodmanBinary }, Result: sys.Result{Stdout: "exported\n"}})
	p := testPodman(fake)
	out := filepath.Join(t.TempDir(), "bundle")
	res, err := p.ExportBundle(context.Background(), BundleSpec{
		RunID: "alpha-42-evt-1", Repo: "alpha", WorkDir: "/runs/work", OutDir: out, Cidfile: "/runs/bundle.cid",
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Stdout != "exported\n" {
		t.Fatalf("stdout = %q", res.Stdout)
	}
	if info, err := os.Stat(out); err != nil || !info.IsDir() {
		t.Fatalf("output dir = %v, want it created", err)
	}
}

func TestContainerName(t *testing.T) {
	cases := []struct {
		runID string
		step  string
		want  string
	}{
		{"alpha-42-evt-1", "lane", "uta-alpha-42-evt-1-lane"},
		{"Alpha 42 EVT", "gate", "uta-alpha-42-evt-gate"},
		{"alpha/42", "fix", "uta-alpha-42-fix"},
		{"alpha-42", "", "uta-alpha-42-lane"},
	}
	for _, tc := range cases {
		if got := ContainerName(tc.runID, tc.step); got != tc.want {
			t.Errorf("ContainerName(%q, %q) = %q, want %q", tc.runID, tc.step, got, tc.want)
		}
	}
}

func testReviewSpec() ReviewSpec {
	return ReviewSpec{
		RunID:      "alpha-42-evt-1",
		Route:      policy.Route{Harness: "pi", Model: "gateway/opencode-go/qwen3-coder", Family: "qwen", Execution: policy.ExecPodman},
		Bundle:     "/home/dev/.local/state/uta/runs/alpha-42-evt-1/review",
		Cidfile:    "/home/dev/.local/state/uta/runs/alpha-42-evt-1/review.cid",
		ModelsJSON: "/home/dev/.local/state/uta/runs/alpha-42-evt-1/models.json",
		Prompt:     "Judge this diff.",
		Timeout:    time.Hour,
	}
}

func TestReviewArgvIsReadOnlyAndSnapshotOnly(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	args, err := p.ReviewArgv(testReviewSpec())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	want := []string{
		"run", "--rm",
		"--userns=keep-id", "--user", "1000:1000",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--init",
		"--memory=6g", "--cpus=4", "--pids-limit=512",
		"--name", "uta-alpha-42-evt-1-review",
		"--cidfile", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/review.cid",
		"--network=pasta:--map-gw", "--add-host", "gw.example.com:host-gateway",
		"-v", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/review:/workspace:ro",
		"-v", "/home/dev/.local/state/uta/runs/alpha-42-evt-1/models.json:/home/agent/.pi/agent/models.json:ro",
		"-e", "EXAMPLE_GATEWAY_KEY",
		"--workdir", "/workspace",
		"example.com/agent-base:latest",
		"pi", "-p", "--no-session", "--mode", "json", "--no-extensions",
		"--tools", "read",
		"--model", "gateway/opencode-go/qwen3-coder", "Judge this diff.",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("review argv =\n%v\nwant\n%v", args, want)
	}
	// A review mounts the snapshot read-only and nothing of the toolchain,
	// the repository caches or a writable path.
	for _, arg := range args {
		if strings.Contains(arg, ":Z") || strings.Contains(arg, ":rw") {
			t.Fatalf("review argv holds a writable mount: %q", arg)
		}
		if strings.Contains(arg, "/cache/mise") || strings.Contains(arg, "repos/alpha") {
			t.Fatalf("review argv mounts a toolchain cache: %q", arg)
		}
		if strings.Contains(arg, "EXAMPLE_GATEWAY_KEY=") {
			t.Fatalf("review argv leaks the gateway key: %q", arg)
		}
	}
}

func TestReviewArgvWithoutModelsJSON(t *testing.T) {
	p := testPodman(&sys.FakeRunner{})
	spec := testReviewSpec()
	spec.ModelsJSON = ""
	args, err := p.ReviewArgv(spec)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	for _, arg := range args {
		if strings.Contains(arg, "models.json") {
			t.Fatalf("unexpected route-table mount in %v", args)
		}
	}
}

func TestReviewArgvRejectsBadSpecs(t *testing.T) {
	cases := map[string]func(*Podman, *ReviewSpec){
		"no image":        func(p *Podman, _ *ReviewSpec) { p.BaseImage = "" },
		"no cache":        func(p *Podman, _ *ReviewSpec) { p.CacheDir = "" },
		"no runner":       func(p *Podman, _ *ReviewSpec) { p.Runner = nil },
		"no run id":       func(_ *Podman, s *ReviewSpec) { s.RunID = "" },
		"no bundle":       func(_ *Podman, s *ReviewSpec) { s.Bundle = "" },
		"no cidfile":      func(_ *Podman, s *ReviewSpec) { s.Cidfile = "" },
		"no prompt":       func(_ *Podman, s *ReviewSpec) { s.Prompt = "" },
		"no model":        func(_ *Podman, s *ReviewSpec) { s.Route.Model = "" },
		"host harness":    func(_ *Podman, s *ReviewSpec) { s.Route.Harness = "claude" },
		"another harness": func(_ *Podman, s *ReviewSpec) { s.Route.Harness = "agy" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := testPodman(&sys.FakeRunner{})
			spec := testReviewSpec()
			mutate(p, &spec)
			if _, err := p.ReviewArgv(spec); !errors.Is(err, ErrInvalidSpec) {
				t.Fatalf("err = %v, want ErrInvalidSpec", err)
			}
		})
	}
}
