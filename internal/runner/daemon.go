package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/azusachino/uta/internal/gitx"
	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
	"github.com/azusachino/uta/internal/workstation"
)

// Layout of one run directory under the state dir.
const (
	workSubdir   = "work"
	warmupSubdir = "warmup"
	gateSubdir   = "gate"
	gitSubdir    = "git"
	// hostRepoSubdir is the runner's own copy of the repo: the only host checkout
	// of a run, cloned from the bare mirror and never mounted into a container.
	hostRepoSubdir = "host-repo"
	// bundleSubdir holds the bundle the export container writes.
	bundleSubdir  = "bundle"
	laneCidFile   = "step.cid"
	gateCidFile   = "gate.cid"
	bundleCidFile = "bundle.cid"
	warmupCid     = "warmup.cid"
	gateLogFile   = "gate.log"
	// laneReplyFile keeps the reply of a lane that made no commit. It stays on
	// this host, readable by its owner: a stop reason is posted to GitHub, and a
	// lane holds the model key.
	laneReplyFile = "lane-reply.md"
	laneReplyPerm = 0o600
	// laneStagingRef receives the exported bundle. It is never checked out,
	// because git refuses to fetch into the branch that is.
	laneStagingRef = "refs/uta/lane"
	// reviewSubdir is the reviewer's whole world: the snapshot files it may read,
	// mounted read-only, and nothing of the repository.
	reviewSubdir = "review"
	reviewCid    = "review.cid"
	diffFile     = "diff.patch"
	issueFile    = "issue.md"
	verdictFile  = "verdict.json"
	// defaultBase is the base branch when platform.toml names none.
	defaultBase = "main"
	// gitConfigTemplate is mounted read-only over the lane's .git/config: it
	// gives the lane a commit identity and no remote to push to. The identity's
	// email comes from runner.toml's git_email.
	gitConfigTemplate = "[user]\n\tname = uta runner\n\temail = %s\n[commit]\n\tgpgsign = false\n"
	// gateLogTail is how much of the previous gate output a fixer prompt carries.
	gateLogTail = 8000
	dirPerm     = 0o755
	filePerm    = 0o644
)

// ErrRunnerConfig marks a daemon without the configuration a step needs.
var ErrRunnerConfig = errors.New("runner daemon is not configured")

// Daemon is `uta runner`'s deterministic loop: reconcile, poll the queue, claim
// an issue, and advance one run by the state machine. Every decision is a rule
// over recorded state; nothing here asks a model what to do next.
type Daemon struct {
	Config  *policy.Runner
	Catalog *workstation.Catalog

	// StateDir holds runs/<run_id>/, the durable local record.
	StateDir string
	// Root is the workstation root the uta verbs run in; it is also the
	// directory `uta pr merge` resolves its checkout from.
	Root string
	// ConfigPath and PlatformPath are handed to every uta verb, so the runner
	// and the verbs it calls read exactly the same rules.
	ConfigPath   string
	PlatformPath string

	Podman *Podman
	GitHub *GitHub
	Runner sys.Runner

	// UtaBinary is the pinned uta the boundary verbs run as.
	UtaBinary string
	// UtaEnv is appended to each uta verb's environment.
	UtaEnv []string
	// ModelsJSON is the runner-managed read-only route table for the model gateway.
	ModelsJSON string
	// Authors is UTA_RUNNER_AUTHORS: extra GitHub logins whose issues may start
	// a run, comma separated. The configured start_actor is always allowed. It
	// widens who may author a run issue, never who may add the label that starts
	// one.
	Authors string

	Now  func() time.Time
	Logf func(format string, args ...any)

	// Nonce returns the per-review token a reviewer must echo in its verdict, so a
	// verdict quoted in the diff or a tool output on screen never counts. Nil means
	// a random token; a test may return a fixed one, or "" to switch the check off.
	Nonce func() string

	// DryRun reports the plan and writes nothing: no journal line, no claim, no
	// container and no uta verb.
	DryRun bool
}

// NewDaemon builds a daemon around one runner.toml and platform.toml.
func NewDaemon(cfg *policy.Runner, catalog *workstation.Catalog, r sys.Runner, stateDir string) *Daemon {
	d := &Daemon{
		Config:    cfg,
		Catalog:   catalog,
		StateDir:  stateDir,
		Runner:    r,
		GitHub:    &GitHub{Runner: r, StartActor: startActor(cfg)},
		UtaBinary: "uta",
		Now:       time.Now,
		Logf:      func(string, ...any) {},
	}
	if cfg != nil {
		d.Podman = &Podman{
			Runner:      r,
			BaseImage:   cfg.BaseImage,
			CacheDir:    cfg.CacheDir,
			KeyEnv:      cfg.Gateway.KeyEnvName(),
			GatewayHost: cfg.Gateway.Host,
		}
	}
	return d
}

// startActor is the GitHub login runner.toml's start_actor names, or "" when the
// config names none (or there is no config).
func startActor(cfg *policy.Runner) string {
	if cfg == nil {
		return ""
	}
	return cfg.StartActor
}

// RunHandle is one run's replayed state and its on-disk directory. Broken names
// why a journal could not be read; such a run is reported, never acted on.
type RunHandle struct {
	RunID   string   `json:"run_id"`
	Repo    string   `json:"repo,omitempty"`
	Issue   int      `json:"issue,omitempty"`
	Dir     string   `json:"dir"`
	Journal string   `json:"journal"`
	State   RunState `json:"state"`
	Broken  string   `json:"broken,omitempty"`
}

// DailyTotals is one calendar day's spend across every run on this host.
type DailyTotals struct {
	Runs   int   `json:"runs"`
	Tokens int64 `json:"tokens"`
}

// StepOptions parameterizes one StepOnce.
type StepOptions struct {
	// Now is the tick's time; every event of the tick carries it, so replaying
	// one tick at the same time reproduces its decisions.
	Now time.Time
	// DryRun plans the tick and writes nothing.
	DryRun bool
}

// ClaimReport is what the poll did for one repo.
type ClaimReport struct {
	Repo    string `json:"repo"`
	Issue   int    `json:"issue,omitempty"`
	RunID   string `json:"run_id,omitempty"`
	EventID string `json:"event_id,omitempty"`
	Tier    string `json:"tier,omitempty"`
	Title   string `json:"title,omitempty"`
	Claimed bool   `json:"claimed"`
	Reason  string `json:"reason,omitempty"`
}

// RunReport is one run as this tick sees it, with the action it took.
type RunReport struct {
	RunID  string     `json:"run_id"`
	Repo   string     `json:"repo,omitempty"`
	Issue  int        `json:"issue,omitempty"`
	Status Status     `json:"status"`
	Step   Step       `json:"step"`
	Tier   string     `json:"tier,omitempty"`
	Next   ActionKind `json:"next,omitempty"`
	Acted  ActionKind `json:"acted,omitempty"`
	Role   string     `json:"role,omitempty"`
	Reason string     `json:"reason,omitempty"`
}

// StepReport is one StepOnce, printed as JSON by `uta runner once --json`.
type StepReport struct {
	At     string        `json:"at"`
	DryRun bool          `json:"dry_run"`
	Daily  DailyTotals   `json:"daily"`
	Claims []ClaimReport `json:"claims"`
	Runs   []RunReport   `json:"runs"`
	Notes  []string      `json:"notes,omitempty"`
}

// ListRuns reads every journal under stateDir, newest state first. A run with no
// journal yet is skipped, and an unreadable one is returned with Broken set.
func ListRuns(stateDir string) ([]RunHandle, error) {
	runsDir := filepath.Join(stateDir, "runs")
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []RunHandle{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", runsDir, err)
	}
	handles := make([]RunHandle, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		journal := JournalPath(stateDir, entry.Name())
		state, err := Replay(journal)
		if errors.Is(err, ErrNoJournal) {
			continue
		}
		handle := RunHandle{
			RunID:   entry.Name(),
			Dir:     filepath.Join(runsDir, entry.Name()),
			Journal: journal,
			State:   state,
		}
		if err != nil {
			handle.Broken = err.Error()
			handle.State = RunState{}
		} else {
			handle.Repo, handle.Issue = state.Repo, state.Issue
		}
		handles = append(handles, handle)
	}
	sortRuns(handles)
	return handles, nil
}

// sortRuns orders runs by start time, then run id, so two ticks see one order.
func sortRuns(handles []RunHandle) {
	sort.SliceStable(handles, func(i, j int) bool {
		a, b := handles[i].State.StartedAt, handles[j].State.StartedAt
		if !a.Equal(b) {
			return a.Before(b)
		}
		return handles[i].RunID < handles[j].RunID
	})
}

// Reconcile reads every journal and, for a run that is not terminal, removes any
// container left behind by a crash before work/ is read or resumed. A container
// that outlived its daemon keeps writing, so this is always the first step.
func (d *Daemon) Reconcile(ctx context.Context) ([]RunHandle, error) {
	if err := d.validate(); err != nil {
		return nil, err
	}
	runs, err := ListRuns(d.StateDir)
	if err != nil {
		return nil, err
	}
	if d.DryRun {
		return runs, nil
	}
	for i := range runs {
		handle := &runs[i]
		if handle.Broken != "" || handle.State.Status.Terminal() {
			continue
		}
		if err := d.Podman.CleanupOrphan(ctx, handle.State.Cidfile, handle.State.Container); err != nil {
			return runs, fmt.Errorf("clean up %s: %w", handle.RunID, err)
		}
		paths := d.runPaths(*handle)
		for _, extra := range []struct{ cid, step string }{
			{filepath.Join(paths.runDir, warmupCid), "warmup"},
			{paths.bundleCid, bundleStep},
			{paths.gateCid, "gate"},
			{paths.reviewCid, "review"},
		} {
			if _, err := os.Stat(extra.cid); err == nil {
				if err := d.Podman.CleanupOrphan(ctx, extra.cid, ContainerName(handle.RunID, extra.step)); err != nil {
					return runs, fmt.Errorf("clean up %s %s: %w", handle.RunID, extra.step, err)
				}
			}
		}
	}
	return runs, nil
}

// AggregateDaily sums the runs started on day, and their tokens, across every
// run on this host. day carries the calendar the boundary is measured in, so a
// caller passing a JST midnight gets a JST day.
func AggregateDaily(stateDir string, day time.Time) (DailyTotals, error) {
	runs, err := ListRuns(stateDir)
	if err != nil {
		return DailyTotals{}, err
	}
	var totals DailyTotals
	for _, handle := range runs {
		if handle.Broken != "" || handle.State.StartedAt.IsZero() {
			continue
		}
		if !sameDay(handle.State.StartedAt, day) {
			continue
		}
		totals.Runs++
		totals.Tokens += handle.State.TokensUsed
	}
	return totals, nil
}

// sameDay reports whether t falls on day's calendar day, in day's location.
func sameDay(t, day time.Time) bool {
	ty, tm, td := t.In(day.Location()).Date()
	dy, dm, dd := day.In(day.Location()).Date()
	return ty == dy && tm == dm && td == dd
}

// StepOnce is one tick: reconcile, claim what the bounds allow, then advance one
// active run by exactly one action.
func (d *Daemon) StepOnce(ctx context.Context, opts StepOptions) (StepReport, error) {
	if err := d.validate(); err != nil {
		return StepReport{}, err
	}
	now := opts.Now
	if now.IsZero() {
		now = d.Now()
	}
	d.DryRun = opts.DryRun
	report := StepReport{
		At:     FormatTime(now),
		DryRun: opts.DryRun,
		Claims: []ClaimReport{},
		Runs:   []RunReport{},
	}

	runs, err := d.Reconcile(ctx)
	if err != nil {
		return report, err
	}
	for _, handle := range runs {
		if handle.Broken != "" {
			report.Notes = append(report.Notes, fmt.Sprintf("%s: %s", handle.RunID, handle.Broken))
		}
	}
	totals, err := AggregateDaily(d.StateDir, now)
	if err != nil {
		return report, err
	}
	report.Daily = totals

	claims, claimed, err := d.claim(ctx, runs, totals, now, opts.DryRun)
	report.Claims = claims
	if err != nil {
		return report, err
	}
	runs = append(runs, claimed...)
	sortRuns(runs)

	acted := false
	for _, handle := range runs {
		if handle.Broken != "" {
			continue
		}
		handle.State.DailyRuns = totals.Runs
		handle.State.DailyTokens = totals.Tokens
		if handle.State.Status.Terminal() {
			report.Runs = append(report.Runs, d.describe(handle, Action{Kind: ActionDone}, Action{}))
			continue
		}
		action, err := NextAction(handle.State, d.Config, now)
		if err != nil {
			report.Notes = append(report.Notes, fmt.Sprintf("%s: %v", handle.RunID, err))
			continue
		}
		if opts.DryRun || acted {
			report.Runs = append(report.Runs, d.describe(handle, action, Action{}))
			continue
		}
		// A run waiting out a cooldown must not hold the others: report it and
		// keep looking for work this tick can do.
		if action.Kind == ActionPauseCooldown {
			report.Runs = append(report.Runs, d.describe(handle, action, Action{}))
			continue
		}
		done, err := d.act(ctx, handle, action, now)
		if err != nil {
			return report, err
		}
		report.Runs = append(report.Runs, done)
		acted = true
	}
	return report, nil
}

// validate refuses a half-built daemon before it can touch the queue.
func (d *Daemon) validate() error {
	switch {
	case d == nil:
		return ErrRunnerConfig
	case d.Config == nil:
		return fmt.Errorf("%w: no runner.toml was loaded", ErrRunnerConfig)
	case d.Catalog == nil:
		return fmt.Errorf("%w: no platform.toml was loaded", ErrRunnerConfig)
	case d.Runner == nil:
		return fmt.Errorf("%w: no command runner", ErrRunnerConfig)
	case d.Podman == nil:
		return fmt.Errorf("%w: no podman executor", ErrRunnerConfig)
	case d.GitHub == nil:
		return fmt.Errorf("%w: no github client", ErrRunnerConfig)
	case d.StateDir == "":
		return fmt.Errorf("%w: no state directory", ErrRunnerConfig)
	}
	return nil
}

// claim polls the enabled repos and claims one issue per repo while the
// concurrency bounds allow it. Local intent is written before GitHub is touched.
//
// The day's caps are checked before the queue is read and again before each
// repo is polled, so a claim is never made for a run that could only stop at
// once, and one tick can never start more runs than the day allows whatever the
// number of enabled repos.
func (d *Daemon) claim(ctx context.Context, runs []RunHandle, daily DailyTotals, now time.Time, dryRun bool) ([]ClaimReport, []RunHandle, error) {
	reports := []ClaimReport{}
	claimed := []RunHandle{}

	if reason := dailyCapReason(d.Config, daily); reason != "" {
		for _, name := range d.repoNames() {
			if !d.Config.Repos[name].Enabled {
				continue
			}
			reports = append(reports, ClaimReport{Repo: name, Reason: reason})
		}
		return reports, claimed, nil
	}

	maxRuns := d.Config.MaxConcurrent
	if maxRuns <= 0 {
		maxRuns = 1
	}
	perRepoLimit := d.Config.MaxConcurrentPerRepo
	if perRepoLimit <= 0 {
		perRepoLimit = 1
	}
	total := 0
	active := map[string]int{}
	for _, handle := range runs {
		if handle.Broken != "" || handle.State.Status.Terminal() {
			continue
		}
		total++
		active[handle.State.Repo]++
	}

	authors := d.allowedAuthors()
	for _, name := range d.repoNames() {
		rp := d.Config.Repos[name]
		if !rp.Enabled {
			continue
		}
		entry, ok := d.Catalog.Repos[name]
		if !ok {
			reports = append(reports, ClaimReport{Repo: name, Reason: "not in platform.toml"})
			continue
		}
		if total >= maxRuns {
			reports = append(reports, ClaimReport{Repo: name, Reason: fmt.Sprintf("max_concurrent %d reached", maxRuns)})
			continue
		}
		if active[name] >= perRepoLimit {
			reports = append(reports, ClaimReport{Repo: name, Reason: fmt.Sprintf("max_concurrent_per_repo %d reached", perRepoLimit)})
			continue
		}
		// A claim made earlier in this loop already spent one of the day's runs,
		// so the cap is re-read here, before GitHub is polled for this repo.
		if reason := dailyCapReason(d.Config, daily); reason != "" {
			reports = append(reports, ClaimReport{Repo: name, Reason: reason})
			continue
		}
		slug, err := RepoSlug(entry.URL)
		if err != nil {
			reports = append(reports, ClaimReport{Repo: name, Reason: err.Error()})
			continue
		}
		issues, err := d.GitHub.FindEligibleIssues(ctx, slug, authors)
		if err != nil {
			return reports, claimed, err
		}
		for _, issue := range issues {
			runID := RunID(name, issue.Number, issue.EventID)
			journal := JournalPath(d.StateDir, runID)
			if _, err := os.Stat(journal); err == nil {
				reports = append(reports, ClaimReport{
					Repo: name, Issue: issue.Number, RunID: runID, EventID: issue.EventID,
					Reason: "this start event is already claimed",
				})
				continue
			} else if !errors.Is(err, os.ErrNotExist) {
				return reports, claimed, fmt.Errorf("stat %s: %w", journal, err)
			}

			entry := ClaimReport{
				Repo:    name,
				Issue:   issue.Number,
				RunID:   runID,
				EventID: issue.EventID,
				Tier:    policy.StrictestTier(issue.EffectiveTier, rp.Tier()),
				Title:   issue.Title,
			}
			if dryRun {
				entry.Reason = "dry run: nothing claimed"
				reports = append(reports, entry)
				break
			}

			event := NewEvent(KindClaimed, now)
			event.RunID, event.Repo, event.Issue = runID, name, issue.Number
			event.EventID = issue.EventID
			event.Tier = entry.Tier
			event.IssueTitle, event.IssueBody = issue.Title, issue.Body
			if err := os.MkdirAll(filepath.Dir(journal), dirPerm); err != nil {
				return reports, claimed, fmt.Errorf("create run directory: %w", err)
			}
			// The local intent is durable before GitHub is written to.
			if err := Append(journal, event); err != nil {
				return reports, claimed, err
			}
			if err := d.GitHub.ClaimIssue(ctx, slug, issue.Number); err != nil {
				d.stopUnclaimed(journal, runID, name, issue.Number, now, fmt.Sprintf("the claim label could not be set: %v", err))
				return reports, claimed, err
			}
			entry.Claimed = true
			reports = append(reports, entry)

			state, err := Replay(journal)
			if err != nil {
				return reports, claimed, err
			}
			claimed = append(claimed, RunHandle{RunID: runID, Repo: name, Issue: issue.Number, Dir: filepath.Dir(journal), Journal: journal, State: state})
			total++
			active[name]++
			daily.Runs++
			break
		}
	}
	return reports, claimed, nil
}

// stopUnclaimed records that a local claim never reached GitHub, so the run can
// never advance on an issue the runner does not actually hold.
func (d *Daemon) stopUnclaimed(journal, runID, repo string, issue int, now time.Time, reason string) {
	event := NewEvent(KindStopped, now)
	event.RunID, event.Repo, event.Issue = runID, repo, issue
	event.Status = StatusStopped
	event.Reason = reason
	if err := Append(journal, event); err != nil {
		d.Logf("%s: record the failed claim: %v", runID, err)
	}
}

// allowedAuthors is the author allowlist: the start actor from runner.toml, plus
// any extra login the workstation names in UTA_RUNNER_AUTHORS (comma separated).
func (d *Daemon) allowedAuthors() []string {
	authors := []string{}
	if actor := d.Config.StartActor; actor != "" {
		authors = append(authors, actor)
	}
	for _, name := range strings.Split(d.Authors, ",") {
		if name = strings.TrimSpace(name); name != "" {
			authors = append(authors, name)
		}
	}
	return authors
}

// repoNames lists the configured repos in a stable order.
func (d *Daemon) repoNames() []string {
	names := make([]string, 0, len(d.Config.Repos))
	for name := range d.Config.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// describe renders a run as this tick sees it.
func (d *Daemon) describe(handle RunHandle, next, acted Action) RunReport {
	return RunReport{
		RunID:  handle.RunID,
		Repo:   handle.State.Repo,
		Issue:  handle.State.Issue,
		Status: handle.State.Status,
		Step:   handle.State.Step,
		Tier:   d.tierFor(handle.State),
		Next:   next.Kind,
		Acted:  acted.Kind,
		Role:   acted.Role,
		Reason: acted.Reason,
	}
}

// tierFor resolves a run's effective tier: the recorded one, raised to the repo's
// configured tier so a config change can only add strictness.
func (d *Daemon) tierFor(state RunState) string {
	tier := state.Tier
	if rp, ok := d.Config.Repos[state.Repo]; ok {
		tier = policy.StrictestTier(tier, rp.Tier())
	}
	if tier == "" {
		return policy.TierGateOnly
	}
	return tier
}

// tierLabel is the run label that restates a review tier to `uta pr merge`. Only
// the labels that raise a tier are ever passed, because a label adds strictness
// and never removes it; gate-only has no label.
func tierLabel(tier string) string {
	switch tier {
	case policy.TierCrossReview:
		return policy.LabelReview
	case policy.TierOwnerReview:
		return policy.LabelPROnly
	default:
		return ""
	}
}

// act performs one action and records its outcome.
func (d *Daemon) act(ctx context.Context, handle RunHandle, action Action, now time.Time) (RunReport, error) {
	switch action.Kind {
	case ActionRunLane, ActionFixLane:
		return d.lane(ctx, handle, action, now)
	case ActionRunGate:
		return d.gate(ctx, handle, action, now)
	case ActionRunReview:
		return d.review(ctx, handle, action, now)
	case ActionLand:
		return d.land(ctx, handle, action, now)
	case ActionPauseCooldown:
		retry := now.Add(time.Duration(d.Config.Cooldown))
		if action.RetryAfter != nil {
			retry = *action.RetryAfter
		}
		return d.pause(handle, action, retry, action.Reason, now)
	case ActionStop:
		return d.stop(ctx, handle, action, action.Reason, now)
	default:
		return d.describe(handle, action, Action{}), nil
	}
}

// runPaths is the on-disk layout of one run.
type runPaths struct {
	runDir    string
	work      string
	hostRepo  string
	warmup    string
	gate      string
	gitDir    string
	gitConf   string
	gitHooks  string
	laneCid   string
	bundle    string
	bundleCid string
	gateCid   string
	gateLog   string
	review    string
	reviewCid string
	verdict   string
}

// runPaths derives the run layout. The lane checkout is named after its repo, so
// `uta git push --repo <dir>` resolves the same repo name it does for
// vendor/<name>; the runner's own copy is named after it for the same reason.
func (d *Daemon) runPaths(handle RunHandle) runPaths {
	runDir := handle.Dir
	if runDir == "" {
		runDir = filepath.Dir(JournalPath(d.StateDir, handle.RunID))
	}
	gitDir := filepath.Join(runDir, gitSubdir)
	return runPaths{
		runDir:    runDir,
		work:      filepath.Join(runDir, workSubdir, handle.State.Repo),
		hostRepo:  filepath.Join(runDir, hostRepoSubdir, handle.State.Repo),
		warmup:    filepath.Join(runDir, warmupSubdir),
		gate:      filepath.Join(runDir, gateSubdir),
		gitDir:    gitDir,
		gitConf:   filepath.Join(gitDir, "config"),
		gitHooks:  filepath.Join(gitDir, "hooks"),
		laneCid:   filepath.Join(runDir, laneCidFile),
		bundle:    filepath.Join(runDir, bundleSubdir),
		bundleCid: filepath.Join(runDir, bundleCidFile),
		gateCid:   filepath.Join(runDir, gateCidFile),
		gateLog:   filepath.Join(runDir, gateLogFile),
		review:    filepath.Join(runDir, reviewSubdir),
		reviewCid: filepath.Join(runDir, reviewCid),
		verdict:   filepath.Join(runDir, verdictFile),
	}
}

// lane runs the writer or fixer: bring the runner's own copy and the lane
// checkout up to date, warm the toolchain, then one pi container. The lane may
// only commit; its commits leave the lane checkout through a bundle exported in
// a container, and every later host step runs in the runner's own copy.
func (d *Daemon) lane(ctx context.Context, handle RunHandle, action Action, now time.Time) (RunReport, error) {
	repo, ok := d.Catalog.Repos[handle.State.Repo]
	if !ok {
		return d.stop(ctx, handle, action, fmt.Sprintf("repo %q is not in platform.toml", handle.State.Repo), now)
	}
	rp := d.Config.Repos[handle.State.Repo]
	base := baseBranch(repo)
	branch, err := autoBranch(handle.State)
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}
	routes := d.Config.Roles[action.Role].Routes
	route, err := SelectRoute(action.Role, routes, handle.State.Cooldowns, handle.State.FamiliesUsed, now)
	if err != nil {
		if errors.Is(err, ErrAllRoutesCooling) {
			var cooling *CoolingError
			retry := now.Add(time.Duration(d.Config.Cooldown))
			if errors.As(err, &cooling) {
				retry = cooling.RetryAfter
			}
			return d.pause(handle, action, retry, err.Error(), now)
		}
		return d.stop(ctx, handle, action, err.Error(), now)
	}

	paths := d.runPaths(handle)
	mirror, err := d.ensureMirror(ctx, handle, repo)
	if err != nil {
		return d.stop(ctx, handle, action, "prepare the trusted mirror: "+err.Error(), now)
	}
	if err := d.ensureHostRepo(ctx, handle, repo, paths, mirror, base); err != nil {
		return d.stop(ctx, handle, action, "prepare the runner's own copy: "+err.Error(), now)
	}
	if err := d.prepareLane(ctx, paths, mirror, base, branch); err != nil {
		return d.stop(ctx, handle, action, "prepare the lane: "+err.Error(), now)
	}
	if err := d.warm(ctx, handle, paths, base); err != nil {
		return d.stop(ctx, handle, action, "warm the toolchain: "+err.Error(), now)
	}

	round := handle.State.Round
	if action.Role == RoleFixer {
		round++
	}
	started := NewEvent(KindLaneStarted, now)
	started.RunID, started.Repo, started.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	started.Role = action.Role
	started.Attempt = handle.State.Attempt + 1
	started.Round = round
	started.Route = routePtr(RouteFromPolicy(route))
	started.Container = ContainerName(handle.RunID, action.Role)
	started.Cidfile = paths.laneCid
	if err := Append(handle.Journal, started); err != nil {
		return d.describe(handle, action, action), err
	}

	result, laneErr := d.Podman.RunLane(ctx, LaneSpec{
		RunID:      handle.RunID,
		Step:       action.Role,
		Repo:       handle.State.Repo,
		Route:      route,
		WorkDir:    paths.work,
		Cidfile:    paths.laneCid,
		ModelsJSON: d.ModelsJSON,
		GitConfig:  paths.gitConf,
		GitHooks:   paths.gitHooks,
		Prompt:     lanePrompt(handle.State, action.Role, readTail(paths.gateLog, gateLogTail)),
		Env:        rp.Env,
		Timeout:    time.Duration(d.Config.LaneTimeout),
	})
	parsed := ParsePiEvents([]byte(result.Stdout))

	// The lane's commits leave the lane checkout here, in a container that can
	// execute whatever the lane planted in .git without touching the host.
	dirty, exportErr := d.exportLane(ctx, handle, paths, branch)

	if parsed.IsRateLimited {
		// A rate-limited lane may still have committed, and what it committed now
		// lives in the runner's own copy, so the retry resumes from there instead
		// of discarding it.
		if exportErr != nil {
			d.Logf("%s: export the lane bundle: %v", handle.RunID, exportErr)
		}
		return d.cool(handle, action, route, parsed.TotalTokens, now)
	}

	done := NewEvent(KindLaneDone, now)
	done.RunID, done.Repo, done.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	done.Role = action.Role
	done.Attempt = started.Attempt
	done.Round = round
	done.Route = started.Route
	done.Tokens = parsed.TotalTokens
	exit := result.ExitCode
	if laneErr != nil && exit == 0 {
		exit = -1
	}
	done.ExitCode = &exit
	if err := Append(handle.Journal, done); err != nil {
		return d.describe(handle, action, action), err
	}
	if laneErr != nil {
		if result.TimedOut {
			return d.stop(ctx, handle, action, fmt.Sprintf("the %s lane timed out after %s", action.Role, time.Duration(d.Config.LaneTimeout)), now)
		}
		return d.stop(ctx, handle, action, fmt.Sprintf("the %s lane failed: %v", action.Role, laneFailure(parsed, laneErr)), now)
	}
	if exportErr != nil {
		return d.stop(ctx, handle, action, exportErr.Error(), now)
	}

	ahead, err := d.commitsAhead(ctx, paths.hostRepo, base)
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}
	if ahead == 0 {
		reason := "the lane produced no commit"
		if dirty {
			reason = ErrLaneLeftDirty.Error() + " without a commit"
		}
		if parsed.StopReason != "" && parsed.StopReason != "stop" {
			reason += fmt.Sprintf(" (pi stop reason %q)", parsed.StopReason)
		}
		if reply := strings.TrimSpace(parsed.FinalText); reply != "" {
			replyPath := filepath.Join(filepath.Dir(paths.gateLog), laneReplyFile)
			if err := os.WriteFile(replyPath, []byte(reply+"\n"), laneReplyPerm); err != nil {
				d.Logf("%s: save the lane's reply: %v", handle.RunID, err)
			} else {
				d.Logf("%s: the lane made no commit; its reply is in %s", handle.RunID, replyPath)
			}
		}
		return d.stop(ctx, handle, action, reason, now)
	}
	report := d.describe(handle, action, action)
	report.Reason = fmt.Sprintf("%s lane committed %d commit(s) on %s", action.Role, ahead, base)
	return report, nil
}

// ensureMirror keeps the bare mirror of one repo current and returns its path.
// It is the one trusted source of the base ref: nothing a lane writes can reach it.
func (d *Daemon) ensureMirror(ctx context.Context, handle RunHandle, repo workstation.Repo) (string, error) {
	url, err := workstation.CloneURL(repo.URL)
	if err != nil {
		return "", err
	}
	mirror := d.mirrorPath(handle.State.Repo)
	switch _, err := os.Stat(mirror); {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(mirror), dirPerm); err != nil {
			return "", err
		}
		if err := d.git(ctx, "", "clone", "--mirror", url, mirror); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	}
	if err := d.git(ctx, "", "-C", mirror, "fetch", "--prune"); err != nil {
		return "", err
	}
	return mirror, nil
}

// ensureHostRepo keeps the runner's own copy of one repo: cloned from the bare
// mirror with --no-hardlinks, on the real remote for the push a landing needs,
// and with the base ref fetched from the mirror by path. That base ref is what
// every diff, scan and gate of the run measures against, so a lane that advances
// its own origin/<base> past a commit cannot hide it.
func (d *Daemon) ensureHostRepo(ctx context.Context, handle RunHandle, repo workstation.Repo, paths runPaths, mirror, base string) error {
	url, err := workstation.CloneURL(repo.URL)
	if err != nil {
		return err
	}
	switch _, err := os.Stat(paths.hostRepo); {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(paths.hostRepo), dirPerm); err != nil {
			return err
		}
		if err := d.git(ctx, "", "clone", "--no-hardlinks", mirror, paths.hostRepo); err != nil {
			return err
		}
		if err := d.git(ctx, "", "-C", paths.hostRepo, "remote", "set-url", "origin", url); err != nil {
			return err
		}
	case err != nil:
		return err
	}
	return d.git(ctx, "", "-C", paths.hostRepo, "fetch", "--prune", mirror,
		"+refs/heads/"+base+":refs/remotes/origin/"+base)
}

// prepareLane gives the lane a checkout to work in, and never runs host git inside
// a tree a lane has already written. The directory is deleted and rebuilt every
// round: from the runner's own copy at the lane branch when the lane has already
// committed, and otherwise from the trusted mirror at origin/<base>.
func (d *Daemon) prepareLane(ctx context.Context, paths runPaths, mirror, base, branch string) error {
	if err := os.RemoveAll(paths.work); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(paths.work), dirPerm); err != nil {
		return err
	}
	committed, err := d.refExists(ctx, paths.hostRepo, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if committed {
		// The commits a resumed or fixer lane already made are in the runner's own
		// copy, so the lane starts from them rather than from origin/<base>.
		if err := d.git(ctx, "", "clone", "--no-hardlinks", "--branch", branch, paths.hostRepo, paths.work); err != nil {
			return err
		}
	} else {
		if err := d.git(ctx, "", "clone", "--no-hardlinks", mirror, paths.work); err != nil {
			return err
		}
		if err := d.git(ctx, "", "-C", paths.work, "checkout", "-B", branch, "origin/"+base); err != nil {
			return err
		}
	}
	// The lane never needs a remote: the host pushes from its own copy, and the
	// lane's real .git/config is a read-only clean copy with no remote at all.
	if err := d.git(ctx, "", "-C", paths.work, "remote", "set-url", "origin", mirror); err != nil {
		return err
	}
	if err := os.MkdirAll(paths.gitHooks, dirPerm); err != nil {
		return err
	}
	return os.WriteFile(paths.gitConf, []byte(d.gitConfigText()), filePerm)
}

// gitEmail is the commit address a lane commits with: runner.toml's git_email,
// or the neutral default when it is unset.
func (d *Daemon) gitEmail() string {
	return d.Config.GitIdentityEmail()
}

// gitConfigText is the .git/config mounted read-only over every lane's own, so a
// lane commits as the runner and has no remote to push to.
func (d *Daemon) gitConfigText() string {
	return fmt.Sprintf(gitConfigTemplate, d.gitEmail())
}

// exportLane moves the lane's commits out of the lane-writable checkout. A
// container with no network, no credential and work/ mounted read-only creates
// the bundle, so a .git/commondir, a core.fsmonitor or a pre-push hook the lane
// planted executes there and never on the host. The host then fetches that bundle
// into its own copy, which no container ever mounts. It reports whether the lane
// left the checkout dirty.
func (d *Daemon) exportLane(ctx context.Context, handle RunHandle, paths runPaths, branch string) (bool, error) {
	if err := os.RemoveAll(paths.bundle); err != nil {
		return false, err
	}
	result, err := d.Podman.ExportBundle(ctx, BundleSpec{
		RunID:   handle.RunID,
		Repo:    handle.State.Repo,
		WorkDir: paths.work,
		OutDir:  paths.bundle,
		Cidfile: paths.bundleCid,
		Timeout: time.Duration(d.Config.LaneTimeout),
	})
	if err != nil {
		if exitCode(err) != dirtyExit && !strings.Contains(result.Stderr, dirtyMarker) {
			return false, fmt.Errorf("export the lane bundle: %s", firstLine(result.Stderr))
		}
		// The commits, when there are any, still cross the boundary; only the
		// leftovers are lost when the checkout is rebuilt.
		return true, d.fetchLaneBundle(ctx, paths, branch)
	}
	return false, d.fetchLaneBundle(ctx, paths, branch)
}

// fetchLaneBundle imports the exported bundle into the runner's own copy. The
// bundle is fetched into a staging ref and only then checked out, because git
// refuses to fetch into the branch that is checked out; the branch itself is
// replaced wholesale, so a fixer that amended its history still lands its own
// commits and never a base the lane rewrote.
func (d *Daemon) fetchLaneBundle(ctx context.Context, paths runPaths, branch string) error {
	bundle := filepath.Join(paths.bundle, bundleFile)
	if err := d.git(ctx, "", "-C", paths.hostRepo, "fetch", bundle, "+HEAD:"+laneStagingRef); err != nil {
		return fmt.Errorf("fetch %s into the runner's own copy: %w", bundleFile, err)
	}
	if err := d.git(ctx, "", "-C", paths.hostRepo, "checkout", "-B", branch, laneStagingRef); err != nil {
		return fmt.Errorf("check out %s in the runner's own copy: %w", branch, err)
	}
	return nil
}

// warmupHashFiles are the toolchain and dependency manifests whose contents
// determine whether a repo's cached warmup is still fresh.
var warmupHashFiles = []string{
	"mise.toml",
	".mise.toml",
	"mise.lock",
	"uv.lock",
	"pyproject.toml",
	"pom.xml",
	"go.mod",
	"go.sum",
	"Cargo.lock",
	"bun.lock",
	"package-lock.json",
}

func warmupFingerprint(workDir, setupCmd string) string {
	h := sha256.New()
	_, _ = h.Write([]byte("setup:" + strings.TrimSpace(setupCmd) + "\n"))
	for _, name := range warmupHashFiles {
		data, err := os.ReadFile(filepath.Join(workDir, name))
		if err != nil {
			continue
		}
		_, _ = h.Write([]byte("file:" + name + "\n"))
		_, _ = h.Write(data)
		_, _ = h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// warm installs the toolchain and dependency caches from a throwaway clone of
// the trusted bare mirror at base (never from the lane's worktree), so untrusted
// lane edits never execute with network access or read-write shared caches.
func (d *Daemon) warm(ctx context.Context, handle RunHandle, paths runPaths, base string) error {
	setupCmd := d.Config.Repos[handle.State.Repo].SetupCmd
	if err := os.RemoveAll(paths.warmup); err != nil {
		return err
	}
	if err := d.git(ctx, "", "clone", "--no-hardlinks", "--branch", base, d.mirrorPath(handle.State.Repo), paths.warmup); err != nil {
		return err
	}
	stampPath := filepath.Join(d.Config.CacheDir, "repos", handle.State.Repo, ".warmed-hash")
	fingerprint := warmupFingerprint(paths.warmup, setupCmd)
	if prev, err := os.ReadFile(stampPath); err == nil && strings.TrimSpace(string(prev)) == fingerprint {
		return nil
	}
	_, err := d.Podman.RunWarmup(ctx, WarmupSpec{
		RunID:    handle.RunID,
		Repo:     handle.State.Repo,
		WorkCopy: paths.warmup,
		Cidfile:  filepath.Join(paths.runDir, warmupCid),
		SetupCmd: setupCmd,
		Timeout:  time.Duration(d.Config.LaneTimeout),
	})
	if err != nil {
		return err
	}
	_ = os.MkdirAll(filepath.Dir(stampPath), 0o755)
	_ = os.WriteFile(stampPath, []byte(fingerprint+"\n"), 0o644)
	return nil
}

// gate runs gate_cmd on the lane's exact commit in a fresh, network-less
// container and records the verdict with its resolved tier.
func (d *Daemon) gate(ctx context.Context, handle RunHandle, action Action, now time.Time) (RunReport, error) {
	rp, ok := d.Config.Repos[handle.State.Repo]
	if !ok {
		return d.stop(ctx, handle, action, fmt.Sprintf("%s is not in runner.toml", handle.State.Repo), now)
	}
	if strings.TrimSpace(rp.GateCmd) == "" {
		return d.stop(ctx, handle, action, fmt.Sprintf("runner.toml has no gate_cmd for %s, so nothing can pass", handle.State.Repo), now)
	}
	paths := d.runPaths(handle)
	head, err := d.gitOutput(ctx, "", "-C", paths.hostRepo, "rev-parse", "HEAD")
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}
	if err := os.RemoveAll(paths.gate); err != nil {
		return d.describe(handle, action, action), err
	}
	// The gate clones the runner's own copy at the commit the bundle carried, so
	// it checks exactly what the lane produced and never reads a lane-writable
	// directory.
	result, gateErr := d.Podman.RunIndependentGate(ctx, GateSpec{
		RunID:   handle.RunID,
		Repo:    handle.State.Repo,
		WorkDir: paths.gate,
		Mirror:  paths.hostRepo,
		Commit:  head,
		Cidfile: paths.gateCid,
		GateCmd: rp.GateCmd,
		Timeout: time.Duration(d.Config.GateTimeout),
	})
	logText := fmt.Sprintf("$ %s\n%s%s", rp.GateCmd, result.Stdout, result.Stderr)
	if err := os.WriteFile(paths.gateLog, []byte(logText), filePerm); err != nil {
		return d.describe(handle, action, action), err
	}

	verdict := GatePass
	if gateErr != nil {
		verdict = GateFail
	}
	exit := result.ExitCode
	if gateErr != nil && exit == 0 {
		exit = -1
	}
	event := NewEvent(KindGateResult, now)
	event.RunID, event.Repo, event.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	event.Verdict = verdict
	// The tier is what turns a green gate into a landing or a review, so it is
	// always resolved here rather than left to the journal's default.
	event.Tier = d.tierFor(handle.State)
	event.ExitCode = &exit
	if err := Append(handle.Journal, event); err != nil {
		return d.describe(handle, action, action), err
	}

	state, err := Replay(handle.Journal)
	if err != nil {
		return d.describe(handle, action, action), err
	}
	report := d.describe(handle, action, action)
	report.Step, report.Status = state.Step, state.Status
	if verdict == GateFail {
		report.Reason = "the gate failed: " + firstLine(strings.TrimSpace(result.Stderr+result.Stdout))
	} else {
		report.Reason = fmt.Sprintf("the gate passed at %s", shortSHA(head))
	}
	return report, nil
}

// land pushes the lane branch, opens the pull request, and merges it when the
// policy allows that. A refusal is the owner's packet, not a failure.
func (d *Daemon) land(ctx context.Context, handle RunHandle, action Action, now time.Time) (RunReport, error) {
	repo, ok := d.Catalog.Repos[handle.State.Repo]
	if !ok {
		return d.stop(ctx, handle, action, fmt.Sprintf("repo %q is not in platform.toml", handle.State.Repo), now)
	}
	slug, err := RepoSlug(repo.URL)
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}
	branch, err := autoBranch(handle.State)
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}
	base := baseBranch(repo)
	paths := d.runPaths(handle)
	tier := d.tierFor(handle.State)

	// A crash between the merge and the merged journal line leaves a pull request
	// that already landed and a run that looks unfinished. The pull request is the
	// authority on whether that happened, and it is read before the claim: an
	// already-merged issue is normally closed, so the claim check would report a
	// lost claim and block work that is in fact done.
	if handle.State.PRNumber > 0 {
		state, url, err := d.GitHub.PRState(ctx, slug, handle.State.PRNumber)
		if err != nil {
			return d.stop(ctx, handle, action, "re-read the pull request: "+err.Error(), now)
		}
		if state == PRStateMerged {
			return d.recordMerged(ctx, handle, action,
				fmt.Sprintf("uta runner merged #%d from this issue; it was already merged when the run resumed.", handle.State.PRNumber),
				handle.State.PRNumber, url, now)
		}
	}

	// Nothing reaches a remote until the claim is re-read and still holds.
	if err := d.GitHub.VerifyClaim(ctx, slug, handle.State.Issue); err != nil {
		return d.stop(ctx, handle, action, "the claim is gone: "+err.Error(), now)
	}
	ahead, err := d.commitsAhead(ctx, paths.hostRepo, base)
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}
	if ahead == 0 {
		return d.stop(ctx, handle, action, "there is nothing to land: no commit is ahead of origin/"+base, now)
	}
	head, err := d.gitOutput(ctx, "", "-C", paths.hostRepo, "rev-parse", "HEAD")
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}
	changed, err := gitx.New(d.Runner, paths.hostRepo).DiffNames(ctx, "origin/"+base, head)
	if err != nil {
		return d.stop(ctx, handle, action, err.Error(), now)
	}

	out, err := d.uta(ctx, "git", "push", "--repo", paths.hostRepo, "--branch", branch, "--base", base, "--json")
	if err != nil {
		return d.stop(ctx, handle, action, "uta git push refused: "+refusalReason(out, err), now)
	}

	title := handle.State.IssueTitle
	if strings.TrimSpace(title) == "" {
		title = fmt.Sprintf("Issue #%d", handle.State.Issue)
	}
	out, err = d.uta(ctx, "pr", "open", "--repo", handle.State.Repo, "--dir", paths.hostRepo,
		"--head", branch, "--base", base, "--title", title,
		"--body", fmt.Sprintf("Closes #%d\n\nOpened by uta runner from run `%s`.", handle.State.Issue, handle.RunID),
		"--json")
	if err != nil {
		return d.stop(ctx, handle, action, "uta pr open: "+refusalReason(out, err), now)
	}
	var opened verbReport
	if err := jsonUnmarshal(out, &opened); err != nil || opened.Number <= 0 {
		return d.stop(ctx, handle, action, fmt.Sprintf("uta pr open printed no pull request number: %v", err), now)
	}
	pull := NewEvent(KindPROpened, now)
	pull.RunID, pull.Repo, pull.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	pull.PRNumber, pull.PRURL = opened.Number, opened.URL
	if err := Append(handle.Journal, pull); err != nil {
		return d.describe(handle, action, action), err
	}

	if action.NeedsOwner {
		return d.packet(ctx, handle, action, fmt.Sprintf("owner-review: %s#%d is ready for you", handle.State.Repo, opened.Number), now)
	}

	mergeArgs := []string{"pr", "merge", "--repo", handle.State.Repo,
		"--pr", strconv.Itoa(opened.Number), "--expect-sha", head,
		"--issue", strconv.Itoa(handle.State.Issue), "--json"}
	// The run's own tier restates itself as a run label, so the merge guard sees
	// the same strictness the runner resolved and cannot lose it on the way.
	if label := tierLabel(tier); label != "" {
		mergeArgs = append(mergeArgs, "--labels", label)
	}
	// The merge guard re-reads the verdict against this exact head SHA, so a
	// cross-review run hands it the reviewer's file and nothing else.
	if tier == policy.TierCrossReview || fileExists(paths.verdict) {
		mergeArgs = append(mergeArgs, "--verdict-file", paths.verdict)
	}
	if len(changed) > 0 {
		mergeArgs = append(mergeArgs, "--paths", strings.Join(changed, ","))
	}
	out, err = d.uta(ctx, mergeArgs...)
	if err != nil {
		if exitCode(err) == 3 {
			return d.packet(ctx, handle, action, "the merge needs you: "+refusalReason(out, err), now)
		}
		return d.stop(ctx, handle, action, "uta pr merge: "+err.Error(), now)
	}

	return d.recordMerged(ctx, handle, action, fmt.Sprintf(
		"uta runner merged #%d from this issue at %s.", opened.Number, shortSHA(head)),
		opened.Number, opened.URL, now)
}

// recordMerged writes the merged journal line and finishes the issue `done`. Both
// the merge this tick performed and the merge a resumed run finds already made
// end here, so an issue is labelled done exactly once per landing.
func (d *Daemon) recordMerged(ctx context.Context, handle RunHandle, action Action, summary string, number int, url string, now time.Time) (RunReport, error) {
	merged := NewEvent(KindMerged, now)
	merged.RunID, merged.Repo, merged.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	merged.PRNumber, merged.PRURL = number, url
	if err := Append(handle.Journal, merged); err != nil {
		return d.describe(handle, action, action), err
	}
	d.finishIssue(ctx, handle, StatusMerged, summary)
	report := d.describe(handle, action, action)
	report.Status, report.Step = StatusMerged, StepDone
	report.Reason = fmt.Sprintf("merged %s#%d", handle.State.Repo, number)
	return report, nil
}

// packet ends a run that only the owner can finish, leaving the claim as blocked
// and the reason on the issue.
func (d *Daemon) packet(ctx context.Context, handle RunHandle, action Action, reason string, now time.Time) (RunReport, error) {
	return d.end(ctx, handle, action, StatusStopped, reason, now)
}

// pause records a wait: the route cooldown is durable, so a restart resumes the
// same step instead of restarting the run.
func (d *Daemon) pause(handle RunHandle, action Action, retry time.Time, reason string, now time.Time) (RunReport, error) {
	report := d.describe(handle, action, action)
	report.Reason = reason
	report.Status, report.Step = StatusPaused, StepPauseCooldown
	if handle.State.Status == StatusPaused {
		return report, nil
	}
	event := NewEvent(KindPaused, now)
	event.RunID, event.Repo, event.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	event.Step = handle.State.Step
	event.Tier = d.tierFor(handle.State)
	event.RetryAfter = FormatTime(retry)
	event.Reason = reason
	if err := Append(handle.Journal, event); err != nil {
		return report, err
	}
	return report, nil
}

// cool records a rate-limited route and pauses the run only when no other route
// for the role is left to try. The tokens the failed attempt spent are recorded
// too: a rate limit still costs money, so the daily token cap has to see it.
func (d *Daemon) cool(handle RunHandle, action Action, route policy.Route, tokens int64, now time.Time) (RunReport, error) {
	retry := now.Add(time.Duration(d.Config.Cooldown))
	event := NewEvent(KindCooldown, now)
	event.RunID, event.Repo, event.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	event.Route = routePtr(RouteFromPolicy(route))
	event.RetryAfter = FormatTime(retry)
	event.Tokens = tokens
	event.Reason = "the route reported a rate limit"
	if err := Append(handle.Journal, event); err != nil {
		return d.describe(handle, action, action), err
	}

	cooldowns := map[string]time.Time{}
	for key, value := range handle.State.Cooldowns {
		cooldowns[key] = value
	}
	cooldowns[RouteFromPolicy(route).Key()] = retry
	if _, err := SelectRoute(action.Role, d.Config.Roles[action.Role].Routes, cooldowns, handle.State.FamiliesUsed, now); !errors.Is(err, ErrAllRoutesCooling) {
		report := d.describe(handle, action, action)
		report.Reason = fmt.Sprintf("route %s is cooling down; the next route takes over", route.Model)
		return report, nil
	}
	return d.pause(handle, action, retry, fmt.Sprintf("every route for %s is cooling down", action.Role), now)
}

// stop ends a run with a blocked packet: the journal records why, and the issue
// says so for the owner reading GitHub.
func (d *Daemon) stop(ctx context.Context, handle RunHandle, action Action, reason string, now time.Time) (RunReport, error) {
	return d.end(ctx, handle, action, StatusBlocked, reason, now)
}

// end writes the terminal event. A failed or bounded run stops as blocked; a run
// that only the owner can finish stops as stopped, and its report keeps the action
// it attempted so the tick says what it tried.
func (d *Daemon) end(ctx context.Context, handle RunHandle, action Action, status Status, reason string, now time.Time) (RunReport, error) {
	report := d.describe(handle, action, Action{Kind: ActionStop, Step: StepStopBlocked, Role: action.Role, Reason: reason, Tier: action.Tier})
	event := NewEvent(KindStopped, now)
	event.RunID, event.Repo, event.Issue = handle.RunID, handle.State.Repo, handle.State.Issue
	event.Status = status
	event.Tier = d.tierFor(handle.State)
	event.Reason = reason
	if err := Append(handle.Journal, event); err != nil {
		return report, err
	}
	report.Status, report.Step, report.Reason = status, StepStopBlocked, reason
	if status == StatusStopped {
		report.Acted, report.Role = action.Kind, action.Role
		d.finishIssue(ctx, handle, status, "uta runner needs you: "+reason)
		return report, nil
	}
	d.finishIssue(ctx, handle, status, "uta runner stopped: "+reason)
	return report, nil
}

// finishIssue closes the GitHub claim. A failure is logged, not fatal: the local
// journal stays the record of what happened.
func (d *Daemon) finishIssue(ctx context.Context, handle RunHandle, status Status, summary string) {
	repo, ok := d.Catalog.Repos[handle.State.Repo]
	if !ok {
		d.Logf("%s: finish issue: %s is not in platform.toml", handle.RunID, handle.State.Repo)
		return
	}
	slug, err := RepoSlug(repo.URL)
	if err != nil {
		d.Logf("%s: finish issue: %v", handle.RunID, err)
		return
	}
	if err := d.GitHub.FinishIssue(ctx, slug, handle.State.Issue, status, summary); err != nil {
		d.Logf("%s: finish issue #%d: %v", handle.RunID, handle.State.Issue, err)
	}
}

// uta runs one boundary verb of the pinned binary and returns its stdout, which
// stays readable when the verb refused.
func (d *Daemon) uta(ctx context.Context, args ...string) (string, error) {
	binary := d.UtaBinary
	if binary == "" {
		binary = "uta"
	}
	full := append([]string{}, args...)
	if d.ConfigPath != "" {
		full = append(full, "--config", d.ConfigPath)
	}
	if d.PlatformPath != "" {
		full = append(full, "--platform", d.PlatformPath)
	}
	ceiling, err := sys.NetworkCeiling(os.Getenv, sys.NetworkTransfer)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", binary, strings.Join(args, " "), err)
	}
	result, err := d.Runner.Run(ctx, sys.Cmd{Name: binary, Args: full, Dir: d.Root, Env: d.UtaEnv, Timeout: ceiling})
	if result.TimedOut {
		return result.Stdout, fmt.Errorf("%s %s: timed out after %s", binary, strings.Join(args, " "), ceiling)
	}
	if err != nil {
		return result.Stdout, fmt.Errorf("%s %s: %w", binary, strings.Join(args, " "), err)
	}
	return result.Stdout, nil
}

// git runs one git command that needs no output.
func (d *Daemon) git(ctx context.Context, dir string, args ...string) error {
	_, err := d.gitOutput(ctx, dir, args...)
	return err
}

// gitOutput runs git and returns its trimmed stdout.
func (d *Daemon) gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	result, err := d.Runner.Run(ctx, sys.Cmd{Name: "git", Args: args, Dir: dir})
	if err != nil {
		return result.Stdout, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(result.Stdout), nil
}

// commitsAhead counts the commits on the lane branch that are not on origin/base.
func (d *Daemon) commitsAhead(ctx context.Context, hostRepo, base string) (int, error) {
	out, err := d.gitOutput(ctx, "", "-C", hostRepo, "rev-list", "--count", "origin/"+base+"..HEAD")
	if err != nil {
		return 0, err
	}
	count, err := strconv.Atoi(out)
	if err != nil {
		return 0, fmt.Errorf("git rev-list printed %q: %w", out, err)
	}
	return count, nil
}

// refExists reports whether a checkout holds a ref, which is how a resumed lane
// finds the commits it already made in the runner's own copy.
func (d *Daemon) refExists(ctx context.Context, dir, ref string) (bool, error) {
	_, err := d.gitOutput(ctx, "", "-C", dir, "rev-parse", "--verify", "--quiet", ref)
	if err == nil {
		return true, nil
	}
	var exit *sys.ExitError
	if errors.As(err, &exit) {
		return false, nil
	}
	return false, err
}

// mirrorPath is the bare mirror of one repo.
func (d *Daemon) mirrorPath(repo string) string {
	return filepath.Join(d.Config.MirrorDir, repo+".git")
}

// verbReport is the JSON a uta boundary verb prints, whether it acted or
// refused. One struct covers push, pr open and pr merge.
type verbReport struct {
	Verdict string `json:"verdict"`
	Rule    string `json:"rule"`
	Reason  string `json:"reason"`
	Pushed  bool   `json:"pushed"`
	Merged  bool   `json:"merged"`
	Number  int    `json:"number"`
	URL     string `json:"url"`
}

// refusalReason prefers the verb's own JSON reason, then its rule, then the
// process error.
func refusalReason(out string, err error) string {
	var report verbReport
	if jsonUnmarshal(out, &report) == nil {
		switch {
		case report.Reason != "" && report.Rule != "":
			return report.Reason + " (" + report.Rule + ")"
		case report.Reason != "":
			return report.Reason
		}
	}
	return err.Error()
}

// jsonUnmarshal parses stdout that a verb printed. Empty output is an error the
// caller reports, never a silent zero value.
func jsonUnmarshal(out string, v any) error {
	if strings.TrimSpace(out) == "" {
		return errors.New("no output")
	}
	return json.Unmarshal([]byte(out), v)
}

// exitCode is the process exit code an error carries, or -1.
func exitCode(err error) int {
	var exit *sys.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode
	}
	return -1
}

// laneFailure prefers what pi reported over podman's exit status.
func laneFailure(parsed PiResult, err error) string {
	if message := parsed.ErrorMessage; message != "" {
		return message
	}
	return err.Error()
}

// baseBranch is the target branch from platform.toml, main when the catalog
// names none.
func baseBranch(repo workstation.Repo) string {
	if strings.TrimSpace(repo.Branch) == "" {
		return defaultBase
	}
	return repo.Branch
}

// autoBranch is the lane branch: auto/issue-<n>-<event_id>, so a retry after
// blocked never collides with an earlier push.
func autoBranch(state RunState) (string, error) {
	if state.Issue <= 0 || state.EventID == "" {
		return "", fmt.Errorf("%w: the run records no issue or start event", ErrInvalidEvent)
	}
	return fmt.Sprintf("auto/issue-%d-%s", state.Issue, branchSafe(state.EventID)), nil
}

// branchSafe folds the event id to branch-name characters.
func branchSafe(id string) string {
	return strings.Trim(runIDRe.ReplaceAllString(strings.ToLower(id), "-"), "-")
}

// routePtr is the journal form of a selected route.
func routePtr(route Route) *Route { return &route }

// readTail returns at most n trailing bytes of a file, or "" when it is absent.
// A cut that lands inside a UTF-8 rune moves forward to the next rune start, and
// a truncated tail says how many bytes it dropped.
func readTail(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(data) <= n {
		return string(data)
	}
	cut := len(data) - n
	for cut < len(data) && !utf8.RuneStart(data[cut]) {
		cut++
	}
	return fmt.Sprintf("[%d earlier bytes omitted]\n", cut) + string(data[cut:])
}

// firstLine is the first non-empty line of a gate log, for a report.
func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return "no output"
}

// shortSHA abbreviates a commit for a report.
func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
