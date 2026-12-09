package loop

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// LaneLink describes a symlink created inside a workstation lane worktree.
type LaneLink struct {
	Target string
	Link   string
}

// LanePlan describes the resolved paths and refs for creating a lane worktree.
type LanePlan struct {
	WorktreePath string
	Branch       string
	BaseRef      string
	TmpDir       string
	Links        []LaneLink
}

// PlanLaneOptions supplies inputs to PlanLane.
type PlanLaneOptions struct {
	Task   string
	Lane   string
	From   string
	Cwd    string
	IsRoot bool
}

var badSlugRe = regexp.MustCompile(`[/\\\s]`)

// ValidateLaneSlugs checks that task and lane are non-empty simple slugs.
func ValidateLaneSlugs(task, lane string) (code, msg string) {
	if task == "" || lane == "" {
		return "lane:usage", "lane needs <task> and <lane>: uta loop lane <task> <lane> [--from <ref>] [--repo <vendor-repo>]"
	}
	if badSlugRe.MatchString(task) || badSlugRe.MatchString(lane) || strings.Contains(task, "..") || strings.Contains(lane, "..") {
		return "lane:usage", fmt.Sprintf("lane:invalid: task and lane must be simple slugs (got %s, %s)", task, lane)
	}
	return "", ""
}

// IsRootGitCheckout reports whether cwd is the main workstation git checkout root.
func IsRootGitCheckout(cwd, toplevel, gitDir, gitCommonDir string, hasWorkstationMarker bool) bool {
	if toplevel == "" || gitDir == "" || gitCommonDir == "" || !hasWorkstationMarker {
		return false
	}
	absCwd, err1 := filepath.Abs(cwd)
	absTop, err2 := filepath.Abs(toplevel)
	if err1 != nil || err2 != nil {
		return false
	}
	if absCwd != absTop {
		evalCwd, e1 := filepath.EvalSymlinks(absCwd)
		evalTop, e2 := filepath.EvalSymlinks(absTop)
		if e1 != nil || e2 != nil || evalCwd != evalTop {
			return false
		}
	}
	resolveRel := func(p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Clean(filepath.Join(cwd, p))
	}
	return resolveRel(gitDir) == resolveRel(gitCommonDir)
}

// PlanLane plans a workstation-root lane worktree, branch, and symlinks.
func PlanLane(opts PlanLaneOptions) (plan LanePlan, code, message string) {
	if opts.Task == "" || opts.Lane == "" {
		return LanePlan{}, "lane:usage", "lane needs <task> and <lane>: uta loop lane <task> <lane> [--from <ref>]"
	}
	if !opts.IsRoot {
		return LanePlan{}, "lane:not-root", fmt.Sprintf("lane:not-root: cwd (%s) is not the workstation root checkout", opts.Cwd)
	}
	if code, msg := ValidateLaneSlugs(opts.Task, opts.Lane); code != "" {
		return LanePlan{}, code, msg
	}
	slug := opts.Task + "-" + opts.Lane
	worktreePath := filepath.Join(opts.Cwd, ".worktrees", slug)
	baseRef := opts.From
	if baseRef == "" {
		baseRef = "main"
	}
	return LanePlan{
		WorktreePath: worktreePath,
		Branch:       "task/" + slug,
		BaseRef:      baseRef,
		TmpDir:       filepath.Join(worktreePath, ".tmp"),
		Links: []LaneLink{
			{Target: "../../vendor", Link: filepath.Join(worktreePath, "vendor")},
			{Target: "../../node_modules", Link: filepath.Join(worktreePath, "node_modules")},
		},
	}, "", ""
}

func lanesFilePath(wsRoot, task string) string {
	return filepath.Join(wsRoot, ".tmp", task, "lanes")
}

// LaneRecord represents one lane entry recorded in `<wsRoot>/.tmp/<task>/lanes`.
type LaneRecord struct {
	Path string
	Repo string
}

// ReadLaneRecords returns recorded lane records from `<wsRoot>/.tmp/<task>/lanes`.
// Legacy single-path lines are treated as root lanes (Repo: ".").
func ReadLaneRecords(wsRoot, task string) []LaneRecord {
	data, err := os.ReadFile(lanesFilePath(wsRoot, task))
	if err != nil {
		return nil
	}
	var out []LaneRecord
	for _, line := range splitLines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		path := trimmed
		repo := "."
		if before, after, ok := strings.Cut(trimmed, "\t"); ok {
			path = strings.TrimSpace(before)
			repo = strings.TrimSpace(after)
			if repo == "" {
				repo = "."
			}
		}
		if path != "" {
			out = append(out, LaneRecord{Path: filepath.Clean(path), Repo: repo})
		}
	}
	return out
}

// ReadLanes returns recorded lane paths from `<wsRoot>/.tmp/<task>/lanes`.
func ReadLanes(wsRoot, task string) []string {
	records := ReadLaneRecords(wsRoot, task)
	if len(records) == 0 {
		return nil
	}
	out := make([]string, len(records))
	for i, rec := range records {
		out[i] = rec.Path
	}
	return out
}

// RecordLane appends worktreePath and repo to `<wsRoot>/.tmp/<task>/lanes` if not already present.
func RecordLane(wsRoot, task, worktreePath, repo string) error {
	clean := filepath.Clean(worktreePath)
	if strings.TrimSpace(repo) == "" {
		repo = "."
	}
	for _, rec := range ReadLaneRecords(wsRoot, task) {
		if rec.Path == clean {
			return nil
		}
	}
	path := lanesFilePath(wsRoot, task)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(clean + "\t" + repo + "\n")
	return err
}

// RecordLanePath appends worktreePath as a root lane to `<wsRoot>/.tmp/<task>/lanes` if not already present.
func RecordLanePath(wsRoot, task, worktreePath string) error {
	return RecordLane(wsRoot, task, worktreePath, ".")
}
