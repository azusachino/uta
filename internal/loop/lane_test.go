package loop_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

func TestLanePlanningD16(t *testing.T) {
	// TS: autoloop-lead.test.ts :: "isRootGitCheckout accepts workstation root and rejects worktrees, subdirs, vendor checkouts, or non-repos"
	t.Run("isRootGitCheckout accepts workstation root and rejects worktrees, subdirs, vendor checkouts, or non-repos", func(t *testing.T) {
		if !loop.IsRootGitCheckout("/ws", "/ws", ".git", ".git", true) {
			t.Fatal("expected workstation root to be accepted")
		}
		if loop.IsRootGitCheckout("/ws/.worktrees/a", "/ws/.worktrees/a", "/ws/.git/worktrees/a", "/ws/.git", true) {
			t.Fatal("expected worktree to be rejected")
		}
		if loop.IsRootGitCheckout("/ws/tools", "/ws", ".git", ".git", true) {
			t.Fatal("expected subdir to be rejected")
		}
		if loop.IsRootGitCheckout("/ws/vendor/beta", "/ws/vendor/beta", ".git", ".git", false) {
			t.Fatal("expected vendor checkout to be rejected")
		}
		if loop.IsRootGitCheckout("/tmp", "", "", "", false) {
			t.Fatal("expected non-repo to be rejected")
		}
	})

	// TS: autoloop-lead.test.ts :: "planLane builds worktree path, branch, baseRef, links, and .tmp from root"
	t.Run("planLane builds worktree path, branch, baseRef, links, and .tmp from root", func(t *testing.T) {
		plan, code, _ := loop.PlanLane(loop.PlanLaneOptions{Task: "autoloop-1", Lane: "b", Cwd: "/ws", IsRoot: true})
		if code != "" {
			t.Fatalf("unexpected error code %q", code)
		}
		if plan.WorktreePath != "/ws/.worktrees/autoloop-1-b" || plan.Branch != "task/autoloop-1-b" || plan.BaseRef != "main" || plan.TmpDir != "/ws/.worktrees/autoloop-1-b/.tmp" {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		wantLinks := []loop.LaneLink{
			{Target: "../../vendor", Link: "/ws/.worktrees/autoloop-1-b/vendor"},
			{Target: "../../node_modules", Link: "/ws/.worktrees/autoloop-1-b/node_modules"},
		}
		if !slices.Equal(plan.Links, wantLinks) {
			t.Fatalf("links = %+v, want %+v", plan.Links, wantLinks)
		}
	})

	// TS: autoloop-lead.test.ts :: "planLane honors --from, refuses non-root with lane:not-root, and refuses invalid slugs"
	t.Run("planLane honors --from, refuses non-root with lane:not-root, and refuses invalid slugs", func(t *testing.T) {
		plan, code, _ := loop.PlanLane(loop.PlanLaneOptions{Task: "beta-1", Lane: "a", From: "origin/main", Cwd: "/ws", IsRoot: true})
		if code != "" || plan.BaseRef != "origin/main" {
			t.Fatalf("code=%q plan=%+v", code, plan)
		}
		_, codeNotRoot, _ := loop.PlanLane(loop.PlanLaneOptions{Task: "beta-1", Lane: "a", Cwd: "/ws/.worktrees/x", IsRoot: false})
		if codeNotRoot != "lane:not-root" {
			t.Fatalf("code=%q, want lane:not-root", codeNotRoot)
		}
		_, codeBadSlug, _ := loop.PlanLane(loop.PlanLaneOptions{Task: "../x", Lane: "a", Cwd: "/ws", IsRoot: true})
		if codeBadSlug != "lane:usage" {
			t.Fatalf("code=%q, want lane:usage", codeBadSlug)
		}
	})

	t.Run("records and reads .tmp/<task>/lanes without duplicates", func(t *testing.T) {
		ws := t.TempDir()
		p1 := filepath.Join(ws, ".worktrees", "t1-s1")
		p2 := filepath.Join(ws, ".worktrees", "t1-s2")
		if err := loop.RecordLanePath(ws, "t1", p1); err != nil {
			t.Fatal(err)
		}
		if err := loop.RecordLanePath(ws, "t1", p1); err != nil {
			t.Fatal(err)
		}
		if err := loop.RecordLane(ws, "t1", p2, "vendor/uta"); err != nil {
			t.Fatal(err)
		}
		got := loop.ReadLanes(ws, "t1")
		if !slices.Equal(got, []string{p1, p2}) {
			t.Fatalf("ReadLanes = %v, want [%s %s]", got, p1, p2)
		}
		recs := loop.ReadLaneRecords(ws, "t1")
		wantRecs := []loop.LaneRecord{
			{Path: p1, Repo: "."},
			{Path: p2, Repo: "vendor/uta"},
		}
		if !slices.Equal(recs, wantRecs) {
			t.Fatalf("ReadLaneRecords = %+v, want %+v", recs, wantRecs)
		}
		if _, err := os.Stat(filepath.Join(ws, ".tmp", "t1", "lanes")); err != nil {
			t.Fatalf("expected lanes file to exist: %v", err)
		}
	})

	t.Run("reads legacy single-path lane lines as root lanes", func(t *testing.T) {
		ws := t.TempDir()
		legacy := filepath.Join(ws, ".worktrees", "t2-s1")
		lanesPath := filepath.Join(ws, ".tmp", "t2", "lanes")
		if err := os.MkdirAll(filepath.Dir(lanesPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lanesPath, []byte(legacy+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		recs := loop.ReadLaneRecords(ws, "t2")
		want := []loop.LaneRecord{{Path: legacy, Repo: "."}}
		if !slices.Equal(recs, want) {
			t.Fatalf("ReadLaneRecords = %+v, want %+v", recs, want)
		}
	})
}
