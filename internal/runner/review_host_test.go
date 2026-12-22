package runner

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/policy"
	"github.com/azusachino/uta/internal/sys"
)

func fastReviewTiming(t *testing.T) {
	t.Helper()
	w, i, p, c := reviewTrustWindow, reviewTrustInterval, reviewPollInterval, reviewCloseTimeout
	reviewTrustWindow, reviewTrustInterval, reviewPollInterval = 50*time.Millisecond, time.Millisecond, time.Millisecond
	t.Cleanup(func() { reviewTrustWindow, reviewTrustInterval, reviewPollInterval, reviewCloseTimeout = w, i, p, c })
}

// rexFake answers the rex verbs one reviewer block uses and records every call.
type rexFake struct {
	mu     sync.Mutex
	calls  []string
	status string // program_status state
	screen string
}

func (f *rexFake) runner() *sys.FakeRunner {
	r := &sys.FakeRunner{}
	r.Handler = func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		key := cmd.Name + " " + strings.Join(cmd.Args, " ")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, key)
		switch {
		case strings.HasPrefix(key, "rex run"):
			return sys.Result{Stdout: `{"block_ids":["blk1"]}`}, nil
		case strings.Contains(key, "program_status"):
			if f.status == "" {
				return sys.Result{Stdout: `{"records":[]}`}, nil
			}
			return sys.Result{Stdout: `{"records":[{"id":"a","state":"` + f.status + `"}]}`}, nil
		case strings.HasPrefix(key, "rex capture"):
			return sys.Result{Stdout: f.screen}, nil
		case strings.HasPrefix(key, "rex send-key"), strings.HasPrefix(key, "rex block close"):
			return sys.Result{}, nil
		}
		return sys.Result{}, nil
	}
	return r
}

func (f *rexFake) ran(fragment string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, fragment) {
			n++
		}
	}
	return n
}

func hostDaemon(t *testing.T, f *rexFake) (*Daemon, runPaths) {
	t.Helper()
	fastReviewTiming(t)
	state := t.TempDir()
	d := &Daemon{StateDir: state, Runner: f.runner(), Nonce: func() string { return "" }}
	return d, runPaths{review: state + "/runs/r1/review"}
}

var claudeRoute = policy.Route{Harness: "claude", Model: "claude-sonnet-4-5", Execution: policy.ExecHostReadonly}

const claudeTrustScreen = "Do you trust the files in this folder?\n 1. Yes, proceed\n 2. No, exit\nEnter to confirm"

func TestHostReviewerRunsAsAnInteractiveRexBlock(t *testing.T) {
	f := &rexFake{status: "done", screen: `noise {"verdict":"fail","summary":"x"} {"verdict":"pass","summary":"ok"}`}
	d, paths := hostDaemon(t, f)
	run := d.runHostReviewer(context.Background(), d.rexClient(), paths, claudeRoute, "judge", time.Minute)
	if run.Err != nil || run.Tokens != 0 || !strings.Contains(run.Text, `"pass"`) {
		t.Fatalf("run = %+v", run)
	}
	if f.ran("rex run") != 1 || f.ran("-c "+paths.review) != 1 || f.ran("--label r1-review") != 1 {
		t.Fatalf("calls = %v, want one rex run labelled r1-review in the snapshot", f.calls)
	}
	last := f.calls[len(f.calls)-1]
	if !strings.HasPrefix(last, "rex block close") {
		t.Fatalf("last call = %q, want the block closed after the verdict was read", last)
	}
	capture := -1
	for i, c := range f.calls {
		if strings.HasPrefix(c, "rex capture") {
			capture = i
		}
	}
	if capture < 0 || capture > len(f.calls)-2 {
		t.Fatalf("calls = %v, want the screen read before the close", f.calls)
	}
}

func TestHostReviewerAcceptsTrustOnlyInsideTheStateDir(t *testing.T) {
	f := &rexFake{screen: claudeTrustScreen}
	d, paths := hostDaemon(t, f)
	run := d.runHostReviewer(context.Background(), d.rexClient(), paths, claudeRoute, "judge", 50*time.Millisecond)
	if f.ran("rex send-key -b blk1 down enter") != 1 {
		t.Fatalf("calls = %v, want the dialog accepted in a directory the runner made", f.calls)
	}
	if run.Err != nil && strings.Contains(run.Err.Error(), "trust-dialog") {
		t.Fatalf("err = %v, want no trust stop", run.Err)
	}

	f = &rexFake{screen: claudeTrustScreen}
	d, _ = hostDaemon(t, f)
	outside := t.TempDir() + "/review"
	run = d.runHostReviewer(context.Background(), d.rexClient(), runPaths{review: outside}, claudeRoute, "judge", time.Minute)
	if run.Err == nil || !strings.Contains(run.Err.Error(), "loop:trust-dialog blk1") {
		t.Fatalf("err = %v, want the loop:trust-dialog stop", run.Err)
	}
	if f.ran("rex send-key") != 0 {
		t.Fatalf("calls = %v, want no key sent into a directory the runner does not own", f.calls)
	}
	if f.ran("rex block close") != 1 {
		t.Fatalf("calls = %v, want the stuck block closed", f.calls)
	}
}

func TestHostReviewerTimeoutSendsEscapeAndClosesTheBlock(t *testing.T) {
	f := &rexFake{status: "working", screen: "still reading"}
	d, paths := hostDaemon(t, f)
	run := d.runHostReviewer(context.Background(), d.rexClient(), paths, claudeRoute, "judge", 30*time.Millisecond)
	if run.Err == nil || !strings.Contains(run.Err.Error(), "timed out after 30ms") {
		t.Fatalf("err = %v, want a timeout reason", run.Err)
	}
	if !run.TimedOut {
		t.Fatalf("run = %+v, want TimedOut set", run)
	}
	if f.ran("rex send-key -b blk1 escape") != 1 || f.ran("rex block close") != 1 {
		t.Fatalf("calls = %v, want Escape then close", f.calls)
	}
}

func TestHostReviewerRateLimitComesFromTheScreen(t *testing.T) {
	f := &rexFake{status: "error", screen: "429 rate limit exceeded, try again later"}
	d, paths := hostDaemon(t, f)
	run := d.runHostReviewer(context.Background(), d.rexClient(), paths, claudeRoute, "judge", time.Minute)
	if !run.RateLimit {
		t.Fatalf("run = %+v, want a rate limit", run)
	}
}

func TestOwnsDir(t *testing.T) {
	d := &Daemon{StateDir: "/state"}
	for dir, want := range map[string]bool{
		"/state/runs/r/review": true,
		"/state":               false,
		"/state/../etc":        false,
		"/elsewhere/review":    false,
	} {
		if got := d.ownsDir(dir); got != want {
			t.Errorf("ownsDir(%q) = %v, want %v", dir, got, want)
		}
	}
	if (&Daemon{}).ownsDir("/x") {
		t.Error("a daemon with no state dir owns nothing")
	}
}

// TestHostAgentArgvNeverPrints guards the owner's rule: an agent the runner starts on the
// host runs interactively in a rex block, never headless with -p or --print.
func TestHostAgentArgvNeverPrints(t *testing.T) {
	for _, harness := range []string{harnessClaude, harnessAgy} {
		command, err := hostReviewCommand(policy.Route{Harness: harness, Model: "m", Execution: policy.ExecHostReadonly})
		if err != nil {
			t.Fatalf("%s: %v", harness, err)
		}
		argv, err := looppkg.LaunchArgv(command, "judge")
		if err != nil {
			t.Fatalf("%s: %v", harness, err)
		}
		for _, a := range argv {
			if a == "-p" || a == "--print" {
				t.Fatalf("%s argv %v holds %q", harness, argv, a)
			}
		}
	}
	claude, _ := hostReviewCommand(claudeRoute)
	for _, want := range []string{"--tools Read,Grep,Glob", "--strict-mcp-config", "--permission-mode auto"} {
		if !strings.Contains(claude, want) {
			t.Fatalf("claude command %q lacks %q", claude, want)
		}
	}
	agy, _ := hostReviewCommand(policy.Route{Harness: harnessAgy, Model: "m"})
	if !strings.Contains(agy, "--mode plan") {
		t.Fatalf("agy command %q lacks --mode plan", agy)
	}
	if _, err := hostReviewCommand(policy.Route{Harness: "codex"}); err == nil {
		t.Fatal("an unknown harness must have no command")
	}
}

// A review may talk about rate limits. Only a screen without a real answer is one:
// the echoed prompt example does not count, even though it carries the nonce.
func TestHostReviewThatMentionsAQuotaIsNotARateLimit(t *testing.T) {
	const nonce = "n1"
	echo := reviewPrompt(RunState{}, nonce)
	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"answer":    {echo + `{"verdict":"pass","summary":"the 429 quota path is handled","nonce":"n1"}`, false},
		"echo only": {echo + "429 rate limit exceeded", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &rexFake{status: "done", screen: tc.screen}
			d, paths := hostDaemon(t, f)
			d.Nonce = func() string { return nonce }
			d.Config = &policy.Runner{LaneTimeout: policy.Duration(time.Minute)}
			run := d.runReviewer(context.Background(), RunHandle{}, paths, claudeRoute)
			if run.Err != nil || run.RateLimit != tc.want {
				t.Fatalf("run = %+v, want RateLimit %v", run, tc.want)
			}
		})
	}
}
