package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/azusachino/uta/internal/cli"
)

// NO_COLOR means no escape sequences at all: a person who asked for plain text
// must not get a title styled in magenta.
func TestChromeHonoursNoColor(t *testing.T) {
	env := &cli.Env{
		TerminalFn: func(any) bool { return true },
		EnvVar: func(key string) string {
			if key == "NO_COLOR" {
				return "1"
			}
			return ""
		},
	}
	chrome := NewChrome(env)
	for _, got := range []string{chrome.Title("t"), chrome.Dim("d"), chrome.State("live"), chrome.Footer("q quit")} {
		if strings.Contains(got, "\x1b[") {
			t.Fatalf("%q carries an escape sequence with NO_COLOR set", got)
		}
	}
	if got := chrome.Title("t"); got != "t" {
		t.Fatalf("title = %q, want the text unchanged", got)
	}
}

func TestChromeStylesWhenColourIsAllowed(t *testing.T) {
	chrome := NewChrome(&cli.Env{
		TerminalFn: func(any) bool { return true },
		EnvVar:     func(string) string { return "" },
	})
	if got := chrome.Title("board"); !strings.Contains(got, "\x1b[") {
		t.Fatalf("title = %q, want styling", got)
	}
	if got := chrome.Footer("q quit", "r refresh"); !strings.Contains(got, "·") || strings.Contains(got, "\x1b[") == false {
		t.Fatalf("footer = %q, want a styled key bar", got)
	}
}

// Styling without a terminal would put escape sequences into a log file.
func TestChromeIsPlainOnARedirectedStream(t *testing.T) {
	chrome := NewChrome(&cli.Env{EnvVar: func(string) string { return "" }})
	if got := chrome.Title("board"); got != "board" {
		t.Fatalf("title = %q, want plain text off a terminal", got)
	}
}

// Width is screen columns: a CJK label must not overflow the line it is fitted to.
func TestFitCountsColumns(t *testing.T) {
	got := Fit("看板看板看板看板", 5)
	if width := ansi.StringWidth(got); width > 5 {
		t.Fatalf("Fit = %q, %d columns wide, want at most 5", got, width)
	}
	if got == "…" || got == "" {
		t.Fatalf("Fit = %q, want the line cut rather than emptied", got)
	}
}

func TestFitCutsOnRunes(t *testing.T) {
	if got := Fit("abcdef", 4); got != "abc…" {
		t.Fatalf("Fit = %q, want a cut line with an ellipsis", got)
	}
	if got := Fit("abc", 10); got != "abc" {
		t.Fatalf("Fit = %q, want a short line untouched", got)
	}
	if got := Fit("board · run", 0); got != "board · run" {
		t.Fatalf("Fit = %q, want no cut without a width", got)
	}
}
