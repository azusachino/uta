package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/workstation"
)

const platformText = `
[repo.alpha]
url = "git@github.com:azusachino/alpha.git"
branch = "main"
class = "personal"

[repo.cross]
url = "git@github.com:azusachino/cross.git"
branch = "main"
class = "personal"

[repo.owned]
url = "git@github.com:azusachino/owned.git"
branch = "main"
class = "personal"

[repo.off]
url = "git@github.com:azusachino/off.git"
branch = "main"
class = "personal"

[repo.unlisted]
url = "git@github.com:azusachino/unlisted.git"
branch = "main"
class = "personal"

[repo.extra]
url = "git@github.com:azusachino/extra.git"
branch = "main"
class = "personal"

[repo.notes]
url = "git@github.com:azusachino/notes.git"
branch = "main"
class = "personal"

[repo.blog]
url = "git@github.com:azusachino/blog.git"
branch = "main"
class = "personal"

[repo.ext]
url = "git@github.com:azusachino/ext.git"
branch = "main"
class = "external"

[repo.live]
url = "git@github.com:azusachino/live.git"
branch = "main"
`

const policyRunnerText = runnerBounds + `
[[roles.writer.routes]]
harness = "pi"
model = "deepseek-v4-pro"
family = "deepseek"
execution = "podman"

[repos.alpha]
enabled = true
review_tier = "gate-only"

[repos.cross]
enabled = true
review_tier = "cross-review"

[repos.owned]
enabled = true
review_tier = "owner-review"

[repos.off]
enabled = false

[repos.extra]
enabled = true
extra_protected_paths = ["scripts/**"]

[repos.notes]
enabled = true
guard = "notes changes always go to owner review"

[repos.blog]
enabled = true
guard = "blog publishes to the web; its changes go to owner review"

[repos.ext]
enabled = true

[repos.live]
enabled = true
`

// loadPolicy returns the runner and catalog the evaluator tests share.
func loadPolicy(t *testing.T) (*Runner, *workstation.Catalog) {
	t.Helper()
	dir := t.TempDir()
	runnerPath := filepath.Join(dir, "runner.toml")
	platformPath := filepath.Join(dir, "platform.toml")
	if err := os.WriteFile(runnerPath, []byte(policyRunnerText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(platformPath, []byte(platformText), 0o644); err != nil {
		t.Fatal(err)
	}
	runner, err := LoadRunner(runnerPath)
	if err != nil {
		t.Fatalf("LoadRunner: %v", err)
	}
	catalog, err := workstation.LoadCatalog(platformPath)
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	return runner, catalog
}

func TestEvaluate(t *testing.T) {
	src := []string{"src/a.go"}
	cases := []struct {
		name     string
		in       Input
		wantVerd string
		wantRule string
		wantTier string
	}{
		{
			name:     "personal gate-only merge is allowed",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: src},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierGateOnly,
		},
		{
			name:     "personal gate-only push is allowed",
			in:       Input{Action: ActionPush, Repo: "alpha", Paths: src},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierGateOnly,
		},
		{
			name:     "personal gate-only pr-open is allowed",
			in:       Input{Action: ActionPROpen, Repo: "alpha", Paths: src},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierGateOnly,
		},
		{
			name:     "cross-review merge is allowed with the review tier",
			in:       Input{Action: ActionMerge, Repo: "cross", Paths: src},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierCrossReview,
		},
		{
			name:     "owner-review merge asks the owner",
			in:       Input{Action: ActionMerge, Repo: "owned", Paths: src},
			wantVerd: VerdictAsk, wantRule: "runner-review-tier", wantTier: TierOwnerReview,
		},
		{
			name:     "owner-review push is allowed",
			in:       Input{Action: ActionPush, Repo: "owned", Paths: src},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierOwnerReview,
		},
		{
			name:     "run:review raises gate-only to cross-review",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: src, Labels: []string{LabelRun, LabelReview}},
			wantVerd: VerdictAllow, wantRule: "label-run-review", wantTier: TierCrossReview,
		},
		{
			name:     "run:pr-only raises gate-only to owner-review and asks merge",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: src, Labels: []string{LabelPROnly}},
			wantVerd: VerdictAsk, wantRule: "label-run-pr-only", wantTier: TierOwnerReview,
		},
		{
			name:     "strictest label wins over run:review",
			in:       Input{Action: ActionMerge, Repo: "cross", Paths: src, Labels: []string{LabelReview, LabelPROnly}},
			wantVerd: VerdictAsk, wantRule: "label-run-pr-only", wantTier: TierOwnerReview,
		},
		{
			name:     "labels never lower an owner-review repo",
			in:       Input{Action: ActionMerge, Repo: "owned", Paths: src, Labels: []string{LabelRun}},
			wantVerd: VerdictAsk, wantRule: "runner-review-tier", wantTier: TierOwnerReview,
		},
		{
			name:     "unrecognised labels are ignored",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: src, Labels: []string{"running", "run:typo"}},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierGateOnly,
		},
		{
			name:     "protected Makefile escalates merge",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"Makefile"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "nested Makefile is protected",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"tools/x/Makefile"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "nested mise.toml is protected",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"tools/x/mise.toml"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "suffixed mise name is not protected",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"mise.tomlx", "src/Makefile.bak"}},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierGateOnly,
		},
		{
			name:     "a workflow file is refused at push",
			in:       Input{Action: ActionPush, Repo: "alpha", Paths: []string{".github/workflows/ci.yml"}},
			wantVerd: VerdictAsk, wantRule: "protected-workflow-push", wantTier: TierOwnerReview,
		},
		{
			name:     "a nested workflow file is refused at push",
			in:       Input{Action: ActionPush, Repo: "alpha", Paths: []string{"src/a.go", ".github/actions/build/action.yml"}},
			wantVerd: VerdictAsk, wantRule: "protected-workflow-push", wantTier: TierOwnerReview,
		},
		{
			name:     "workflow files travel with a pull request instead",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{".github/workflows/ci.yml"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "protected AGENTS.md and CLAUDE.md escalate",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"docs/AGENTS.md"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "gitmodules is protected",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{".gitmodules"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "runner global protected_paths apply",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"docs/a.md"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "repo extra_protected_paths apply",
			in:       Input{Action: ActionMerge, Repo: "extra", Paths: []string{"scripts/run.sh"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "extra_protected_paths belong to their repo only",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"scripts/run.sh"}},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierGateOnly,
		},
		{
			name:     "relative path prefix is cleaned before matching",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"./Makefile"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "unknown changed paths are treated as protected",
			in:       Input{Action: ActionMerge, Repo: "alpha"},
			wantVerd: VerdictAsk, wantRule: "paths-unknown", wantTier: TierOwnerReview,
		},
		{
			name:     "no changed paths is known and allowed",
			in:       Input{Action: ActionMerge, Repo: "alpha", Paths: []string{}},
			wantVerd: VerdictAllow, wantRule: "runner-review-tier", wantTier: TierGateOnly,
		},
		{
			name:     "a guarded repo push is owner-reviewed and allowed",
			in:       Input{Action: ActionPush, Repo: "notes", Paths: src},
			wantVerd: VerdictAllow, wantRule: "repo-guard-notes", wantTier: TierOwnerReview,
		},
		{
			name:     "a guarded repo merge asks even with a gate-only config",
			in:       Input{Action: ActionMerge, Repo: "notes", Paths: src},
			wantVerd: VerdictAsk, wantRule: "repo-guard-notes", wantTier: TierOwnerReview,
		},
		{
			name:     "the second guarded repo is guarded by its own entry",
			in:       Input{Action: ActionMerge, Repo: "blog", Paths: src},
			wantVerd: VerdictAsk, wantRule: "repo-guard-blog", wantTier: TierOwnerReview,
		},
		{
			name:     "live push is allowed owner-reviewed",
			in:       Input{Action: ActionPush, Repo: "live", Paths: src},
			wantVerd: VerdictAllow, wantRule: "live-owner-review", wantTier: TierOwnerReview,
		},
		{
			name:     "live pr-open is allowed owner-reviewed",
			in:       Input{Action: ActionPROpen, Repo: "live", Paths: src},
			wantVerd: VerdictAllow, wantRule: "live-owner-review", wantTier: TierOwnerReview,
		},
		{
			name:     "live merge asks the owner",
			in:       Input{Action: ActionMerge, Repo: "live", Paths: src},
			wantVerd: VerdictAsk, wantRule: "live-owner-review", wantTier: TierOwnerReview,
		},
		{
			name:     "protected path names the rule ahead of the live class",
			in:       Input{Action: ActionMerge, Repo: "live", Paths: []string{"Makefile"}},
			wantVerd: VerdictAsk, wantRule: "protected-path", wantTier: TierOwnerReview,
		},
		{
			name:     "external repo is denied",
			in:       Input{Action: ActionPush, Repo: "ext", Paths: src},
			wantVerd: VerdictDeny, wantRule: "external-deny", wantTier: "",
		},
		{
			name:     "repo disabled in runner.toml is denied",
			in:       Input{Action: ActionPush, Repo: "off", Paths: src},
			wantVerd: VerdictDeny, wantRule: "repo-disabled", wantTier: "",
		},
		{
			name:     "repo absent from runner.toml is denied",
			in:       Input{Action: ActionPush, Repo: "unlisted", Paths: src},
			wantVerd: VerdictDeny, wantRule: "repo-disabled", wantTier: "",
		},
		{
			name:     "unmatched action is denied by default",
			in:       Input{Action: "force-push", Repo: "alpha", Paths: src},
			wantVerd: VerdictDeny, wantRule: "default-deny", wantTier: "",
		},
	}

	runner, catalog := loadPolicy(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Evaluate(tc.in, runner, catalog)
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if got.Verdict != tc.wantVerd || got.Rule != tc.wantRule || got.ReviewTier != tc.wantTier {
				t.Fatalf("got %+v, want verdict=%s rule=%s review_tier=%s", got, tc.wantVerd, tc.wantRule, tc.wantTier)
			}
			if got.Reason == "" {
				t.Errorf("reason is empty for %+v", got)
			}
		})
	}
}

func TestGuardReasonIsTheConfiguredOne(t *testing.T) {
	runner, catalog := loadPolicy(t)
	for _, repo := range []string{"notes", "blog"} {
		want := runner.Repos[repo].Guard
		if want == "" {
			t.Fatalf("%s has no guard in the fixture", repo)
		}
		got, err := Evaluate(Input{Action: ActionMerge, Repo: repo, Paths: []string{"src/a.go"}}, runner, catalog)
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		if got.Reason != want {
			t.Errorf("%s reason = %q, want the configured guard %q", repo, got.Reason, want)
		}
	}
}

func TestEvaluateErrors(t *testing.T) {
	runner, catalog := loadPolicy(t)
	cases := []struct {
		name string
		in   Input
	}{
		{name: "unknown repo", in: Input{Action: ActionPush, Repo: "nope", Paths: []string{"a"}}},
		{name: "absolute path", in: Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"/etc/passwd"}}},
		{name: "path escaping the repo", in: Input{Action: ActionMerge, Repo: "alpha", Paths: []string{"../other/Makefile"}}},
		{name: "bare parent path", in: Input{Action: ActionMerge, Repo: "alpha", Paths: []string{".."}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Evaluate(tc.in, runner, catalog); err == nil {
				t.Fatal("Evaluate succeeded, want an input error")
			}
		})
	}
}

func TestUnknownClassIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "platform.toml")
	text := strings.Replace(platformText, `class = "external"`, `class = "shared"`, 1)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := workstation.LoadCatalog(path); err == nil || !strings.Contains(err.Error(), `invalid class "shared"`) {
		t.Fatalf("LoadCatalog error = %v, want invalid class", err)
	}
}

func TestMatchProtectedDefaults(t *testing.T) {
	for _, p := range []string{"Makefile", "mise.toml", "tool-mise.toml", ".github/workflows/x.yml", ".gitmodules", "AGENTS.md", "CLAUDE.md"} {
		got, err := matchProtected([]string{p}, defaultProtectedPaths)
		if err != nil || got == "" {
			t.Errorf("%s: matched %q, err %v; want protected", p, got, err)
		}
	}
	if len(defaultProtectedPaths) != 6 {
		t.Errorf("default protected paths = %d, want 6", len(defaultProtectedPaths))
	}
}
