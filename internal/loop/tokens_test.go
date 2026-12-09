package loop_test

import (
	"testing"

	"github.com/azusachino/uta/internal/loop"
)

func TestParseTokens(t *testing.T) {
	// agy status line and pi status line formats
	t.Run("parses agy status line tokens", func(t *testing.T) {
		screen := "some output\n  gemini-4-hydrogen-medium · 130,660 in · 44,266 out · $0.42\n"
		in, out, ok := loop.ParseTokens(screen)
		if !ok || in != 130660 || out != 44266 {
			t.Fatalf("got (%d, %d, %v), want (130660, 44266, true)", in, out, ok)
		}
	})

	t.Run("parses pi status line tokens", func(t *testing.T) {
		screen := "done\n↑43k ↓4.6k $0.12 (sub)\n"
		in, out, ok := loop.ParseTokens(screen)
		if !ok || in != 43000 || out != 4600 {
			t.Fatalf("got (%d, %d, %v), want (43000, 4600, true)", in, out, ok)
		}
	})

	t.Run("takes last match when multiple status lines appear", func(t *testing.T) {
		screen := "↑1k ↓200\nmore work\n↑12k ↓1.5k\n"
		in, out, ok := loop.ParseTokens(screen)
		if !ok || in != 12000 || out != 1500 {
			t.Fatalf("got (%d, %d, %v), want (12000, 1500, true)", in, out, ok)
		}
	})

	t.Run("returns false when no token summary is present", func(t *testing.T) {
		if in, out, ok := loop.ParseTokens("just plain output\n"); ok {
			t.Fatalf("expected false, got (%d, %d, true)", in, out)
		}
	})

	t.Run("per-agent parsers handle measured agy, claude, pi screens and return nil when absent", func(t *testing.T) {
		agyReviewer := "51,997 in · 5,010 out\n"
		if in, out, ok := loop.ParseAgyTokens(agyReviewer); !ok || in == nil || *in != 51997 || out == nil || *out != 5010 {
			t.Fatalf("ParseAgyTokens(reviewer) = (%v, %v, %v), want (51997, 5010, true)", in, out, ok)
		}

		agyIdle1 := "2% used · 20.3K used · 1\n"
		agyIdle2 := "idle · Gemini 4 Hydrogen (XHigh) · uta-next-n6 · task/uta-next-n6 · 2% used · 20.3K used · 1\n"
		for _, idle := range []string{agyIdle1, agyIdle2, "no usage line at all\n"} {
			if in, out, ok := loop.ParseAgyTokens(idle); ok || in != nil || out != nil {
				t.Fatalf("ParseAgyTokens(%q) = (%v, %v, %v), want (nil, nil, false)", idle, in, out, ok)
			}
		}

		claudeScreen := "28446 tokens\n✻ Crunched for 1s · done 11:08 AM\n⏵⏵ auto mode on (shift+tab to cycle)\n"
		if in, out, ok := loop.ParseClaudeTokens(claudeScreen); !ok || in == nil || *in != 28446 || out != nil {
			t.Fatalf("ParseClaudeTokens = (%v, %v, %v), want (28446, nil, true)", in, out, ok)
		}
		if in, out, ok := loop.ParseClaudeTokens("We discussed 500 tokens in prose.\n"); ok || in != nil || out != nil {
			t.Fatalf("expected prose mentioning tokens not to match claude, got (%v, %v, %v)", in, out, ok)
		}

		piScreen := "↑32k ↓7.3k R329k CH92.8% 2.4%/1.0M (auto)     opencode-go/glm-5.3-flash • medium\n"
		if in, out, ok := loop.ParsePiTokens(piScreen); !ok || in == nil || *in != 32000 || out == nil || *out != 7300 {
			t.Fatalf("ParsePiTokens = (%v, %v, %v), want (32000, 7300, true)", in, out, ok)
		}
		if in, out, ok := loop.ParsePiTokens("idle\n"); ok || in != nil || out != nil {
			t.Fatalf("ParsePiTokens(idle) = (%v, %v, %v), want (nil, nil, false)", in, out, ok)
		}

		// Per-agent dispatch prevents matching another agent's status fixture quoted on screen.
		mixed := agyReviewer + claudeScreen
		if in, out, ok := loop.ParseAgentTokens("claude", mixed); !ok || in == nil || *in != 28446 || out != nil {
			t.Fatalf("ParseAgentTokens(claude) = (%v, %v, %v), want (28446, nil, true)", in, out, ok)
		}
		if in, out, ok := loop.ParseAgentTokens("agy", mixed); !ok || in == nil || *in != 51997 || out == nil || *out != 5010 {
			t.Fatalf("ParseAgentTokens(agy) = (%v, %v, %v), want (51997, 5010, true)", in, out, ok)
		}
	})
}

func TestIsTrustDialog(t *testing.T) {
	// agy and claude folder-trust dialogs for directories listed in lanes
	t.Run("matches claude folder-trust dialog for a listed directory", func(t *testing.T) {
		screen := "Quick safety check: Is this a project you created or one you trust?\n/ws/.worktrees/t-s1\n❯ 1. Yes, I trust this folder\n  2. No, exit\n"
		if !loop.IsTrustDialog("claude", screen, "/ws/.worktrees/t-s1", []string{"/ws/.worktrees/t-s1"}) {
			t.Fatal("expected claude trust dialog to match")
		}
	})

	t.Run("matches agy folder-trust dialog for a listed directory", func(t *testing.T) {
		screen := "Do you trust the files in this folder?\n/ws/.worktrees/t-s1\n[Yes]  No\n"
		if !loop.IsTrustDialog("agy", screen, "/ws/.worktrees/t-s1", []string{"/ws/.worktrees/t-s1"}) {
			t.Fatal("expected agy trust dialog to match")
		}
	})

	t.Run("ignores non-listed directories and non-dialog screens", func(t *testing.T) {
		screen := "Do you trust the files in this folder?\n/ws/.worktrees/other\n❯ 1. Yes, proceed\n  2. No, exit\n"
		if loop.IsTrustDialog("claude", screen, "/ws/.worktrees/other", []string{"/ws/.worktrees/t-s1"}) {
			t.Fatal("expected unlisted cwd to be rejected")
		}
		if loop.IsTrustDialog("pi", screen, "/ws/.worktrees/t-s1", []string{"/ws/.worktrees/t-s1"}) {
			t.Fatal("expected pi not to trigger trust dialog")
		}
		if loop.IsTrustDialog("claude", "Normal prompt > working on trust logic", "/ws/.worktrees/t-s1", []string{"/ws/.worktrees/t-s1"}) {
			t.Fatal("expected normal prompt mentioning trust not to trigger")
		}
	})
}

func TestIsFolderTrustDialog(t *testing.T) {
	// The dialog is recognised whatever directories are trusted: a fresh agent shows it
	// before it reports any status, and dispatch and wait need it for an unlisted cwd.
	t.Run("matches claude and agy dialogs without a trusted-dir list", func(t *testing.T) {
		claude := "Quick safety check: Is this a project you created or one you trust?\n❯ 1. Yes, I trust this folder\n  2. No, exit\n"
		agy := "Do you trust the files in this folder?\n[Yes]  No\n"
		if !loop.IsFolderTrustDialog("claude", claude) {
			t.Fatal("expected claude trust dialog to match")
		}
		if !loop.IsFolderTrustDialog("agy", agy) {
			t.Fatal("expected agy trust dialog to match")
		}
	})

	t.Run("ignores other clis and non-dialog screens", func(t *testing.T) {
		agy := "Do you trust the files in this folder?\n[Yes]  No\n"
		if loop.IsFolderTrustDialog("pi", agy) {
			t.Fatal("expected pi not to trigger trust dialog")
		}
		if loop.IsFolderTrustDialog("claude", "Normal prompt > working on trust logic") {
			t.Fatal("expected normal prompt mentioning trust not to trigger")
		}
	})
}
