package loop_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

func TestRunLedger(t *testing.T) {
	t.Run("block lines carry role, model and start time; old two-field lines still parse", func(t *testing.T) {
		blocks := loop.ParseBlocks("block:1 r-w1 writer gemini-4 2026-12-01T09:50:00.000Z\nblock:2 r-w2\n")
		if len(blocks) != 2 {
			t.Fatalf("expected 2 blocks, got %d", len(blocks))
		}
		if blocks[0] != (loop.BlockRecord{ID: "block:1", Label: "r-w1", Role: "writer", Model: "gemini-4", At: "2026-12-01T09:50:00.000Z"}) {
			t.Fatalf("unexpected block[0]: %+v", blocks[0])
		}
		if blocks[1] != (loop.BlockRecord{ID: "block:2", Label: "r-w2"}) {
			t.Fatalf("unexpected block[1]: %+v", blocks[1])
		}
		if got := loop.ModelOf(`fish -c "pi --model gateway/opencode-go/glm-5.3-flash"`); got != "gateway/opencode-go/glm-5.3-flash" {
			t.Fatalf("unexpected modelOf: %q", got)
		}
		if got := loop.ModelOf("claude --permission-mode auto"); got != "default" {
			t.Fatalf("expected default, got %q", got)
		}
	})

	t.Run("ResolveBlock disambiguates duplicate lane dispatches by ID and flags ambiguous labels", func(t *testing.T) {
		blocks := loop.ParseBlocks(stringsJoin(
			"block:1 r-w1 writer-pi gateway/opencode-go/glm-5.3-flash 2026-12-01T09:00:00.000Z",
			"block:2 r-w1 writer gemini-4-hydrogen-high 2026-12-01T09:10:00.000Z",
			"block:3 r-v1 verifier deepseek 2026-12-01T09:20:00.000Z",
		))
		b1, amb, ok := loop.ResolveBlock(blocks, "block:1")
		if !ok || len(amb) != 0 || b1.Role != "writer-pi" {
			t.Fatalf("expected block:1 writer-pi, got %+v amb=%v ok=%v", b1, amb, ok)
		}
		b2, amb, ok := loop.ResolveBlock(blocks, "block:2")
		if !ok || len(amb) != 0 || b2.Role != "writer" {
			t.Fatalf("expected block:2 writer, got %+v amb=%v ok=%v", b2, amb, ok)
		}
		b3, amb, ok := loop.ResolveBlock(blocks, "r-v1")
		if !ok || len(amb) != 0 || b3.ID != "block:3" {
			t.Fatalf("expected unique label r-v1 -> block:3, got %+v amb=%v ok=%v", b3, amb, ok)
		}
		_, amb, ok = loop.ResolveBlock(blocks, "r-w1")
		if ok || len(amb) != 2 {
			t.Fatalf("expected ambiguous r-w1 with 2 matches, got ok=%v amb=%+v", ok, amb)
		}
		_, amb, ok = loop.ResolveBlock(blocks, "block:99")
		if ok || len(amb) != 0 {
			t.Fatalf("expected missing block:99, got ok=%v amb=%+v", ok, amb)
		}
		if got := loop.LaneFromLabel("r", "r-w1", "block:1"); got != "w1" {
			t.Fatalf("LaneFromLabel = %q, want w1", got)
		}
		if got := loop.LaneFromLabel("r", "block:1", "block:1"); got != "" {
			t.Fatalf("expected empty lane for unlabelled block, got %q", got)
		}
	})

	t.Run("interventions are counted per block of the run that started it", func(t *testing.T) {
		root := t.TempDir()
		runDir := filepath.Join(root, ".tmp", "r")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:1 r-w1 writer m 2026-12-01T09:50:00.000Z\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "events"), []byte("2026-12-01T09:52:00.000Z send block:1\n2026-12-01T09:53:00.000Z keys block:1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := loop.Interventions(root, "r", "block:1"); got != 2 {
			t.Fatalf("expected 2 interventions, got %d", got)
		}
		if got := loop.Interventions(root, "r", "block:9"); got != 0 {
			t.Fatalf("expected 0 interventions, got %d", got)
		}
	})

	// TS: autoloop-rating.test.ts :: "tabs are named run, lane, role, CLI and short model; only rex's default window labels are replaced"
	t.Run("tabs are named run, lane, role, CLI and short model; only rex's default window labels are replaced", func(t *testing.T) {
		if got := loop.TabLabel("uta-go", "uta-go-v2b", "verifier", `fish -c "pi --tools read,grep --model gateway/opencode-go/glm-5.3-flash"`); got != "uta-go v2b: verifier pi glm-5.3-flash" {
			t.Fatalf("got %q", got)
		}
		if got := loop.TabLabel("uta-go", "uta-go-s2b", "writer", "agy --mode auto --model gemini-4-hydrogen-medium"); got != "uta-go s2b: writer agy hydrogen-medium" {
			t.Fatalf("got %q", got)
		}
		if got := loop.TabLabel("uta-go", "uta-go-check", "bg", "make"); got != "uta-go check: bg make" {
			t.Fatalf("got %q", got)
		}
		if got := loop.TabLabel("r", "other", "reader", "claude --permission-mode auto"); got != "r other: reader claude" {
			t.Fatalf("got %q", got)
		}
		if got := loop.CliOf("/usr/local/bin/agy --mode plan"); got != "agy" {
			t.Fatalf("CliOf = %q", got)
		}
		if got := loop.ShortModel("gemini-4-hydrogen-high"); got != "hydrogen-high" {
			t.Fatalf("ShortModel = %q", got)
		}
		if !loop.IsDefaultWindowLabel("Window 843650ce") || !loop.IsDefaultWindowLabel("") {
			t.Fatal("expected default window labels to be detected")
		}
		if loop.IsDefaultWindowLabel("lead: uta-go") || loop.IsDefaultWindowLabel("my notes") {
			t.Fatal("expected custom window labels not to be treated as default")
		}
	})

	// auto-trust and tokens events are excluded from interventions; RecordTokens / LatestTokens round-trip
	t.Run("auto-trust and tokens events do not count as interventions and tokens round-trip", func(t *testing.T) {
		root := t.TempDir()
		if err := loop.RecordBlock(root, "r", loop.BlockRecord{ID: "block:1", Label: "r-w1", Role: "writer", Model: "m", At: "2026-12-01T09:00:00.000Z"}); err != nil {
			t.Fatal(err)
		}
		if err := loop.LogEventAt(root, "r-w1", "auto-trust", "2026-12-01T09:00:05.000Z"); err != nil {
			t.Fatal(err)
		}
		if err := loop.LogAllowStaleAt(root, "r", "block:1", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "2026-12-01T09:00:10.000Z"); err != nil {
			t.Fatal(err)
		}
		if err := loop.LogEventAt(root, "block:1", "keys", "2026-12-01T09:02:00.000Z"); err != nil {
			t.Fatal(err)
		}
		if err := loop.RecordTokensAt(root, "block:1", 130660, 44266, "2026-12-01T09:05:00.000Z"); err != nil {
			t.Fatal(err)
		}
		if got := loop.Interventions(root, "r", "block:1"); got != 1 {
			t.Fatalf("Interventions = %d, want 1", got)
		}
		_, count := loop.RoundWindow(root, "r", "block:1", "2026-12-01T09:00:00.000Z", "2026-12-01T09:10:00.000Z")
		if count != 1 {
			t.Fatalf("RoundWindow count = %d, want 1", count)
		}
		in, out, ok := loop.LatestTokens(root, "r", "block:1")
		if !ok || in != 130660 || out != 44266 {
			t.Fatalf("LatestTokens = (%d, %d, %v), want (130660, 44266, true)", in, out, ok)
		}
		// Partial token count (e.g., claude single total) preserves nil out without inventing 0.
		single := 28446
		if err := loop.RecordTokenCountsAt(root, "block:1", &single, nil, "2026-12-01T09:06:00.000Z"); err != nil {
			t.Fatal(err)
		}
		pIn, pOut, ok := loop.LatestTokenCounts(root, "r", "block:1")
		if !ok || pIn == nil || *pIn != 28446 || pOut != nil {
			t.Fatalf("LatestTokenCounts = (%v, %v, %v), want (28446, nil, true)", pIn, pOut, ok)
		}
	})

	t.Run("round_start uses latest send before ended_at and excludes opening send from interventions", func(t *testing.T) {
		root := t.TempDir()
		runDir := filepath.Join(root, ".tmp", "r")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "blocks"), []byte("block:1 r-w1 writer m 2026-12-01T09:00:00.000Z\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		events := stringsJoin(
			"2026-12-01T09:05:00.000Z send block:1",
			"2026-12-01T09:08:00.000Z keys block:1",
			"2026-12-01T09:10:00.000Z send block:1",
			"2026-12-01T09:12:00.000Z keys block:1",
			"2026-12-01T09:25:00.000Z send block:1", // after ended_at
		)
		if err := os.WriteFile(filepath.Join(runDir, "events"), []byte(events), 0o644); err != nil {
			t.Fatal(err)
		}

		start, count := loop.RoundWindow(root, "r", "block:1", "2026-12-01T09:00:00.000Z", "2026-12-01T09:20:00.000Z")
		if start != "2026-12-01T09:10:00.000Z" {
			t.Fatalf("expected round_start 2026-12-01T09:10:00.000Z, got %q", start)
		}
		if count != 1 {
			t.Fatalf("expected 1 intervention after opening send, got %d", count)
		}
	})

	t.Run("round_start falls back to dispatched_at when no send before ended_at", func(t *testing.T) {
		root := t.TempDir()
		runDir := filepath.Join(root, ".tmp", "r")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "events"), []byte("2026-12-01T09:05:00.000Z keys block:1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		start, count := loop.RoundWindow(root, "r", "block:1", "2026-12-01T09:00:00.000Z", "2026-12-01T09:20:00.000Z")
		if start != "2026-12-01T09:00:00.000Z" {
			t.Fatalf("expected round_start 2026-12-01T09:00:00.000Z, got %q", start)
		}
		if count != 1 {
			t.Fatalf("expected 1 intervention, got %d", count)
		}
	})
}

func stringsJoin(lines ...string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}
