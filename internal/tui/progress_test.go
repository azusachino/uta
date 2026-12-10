package tui

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/cli"
)

type capture struct{ out bytes.Buffer }

func (c *capture) Read([]byte) (int, error)    { return 0, io.EOF }
func (c *capture) Write(p []byte) (int, error) { return c.out.Write(p) }

// The bar is a terminal surface: a redirected stream must gain nothing.
func TestProgressWritesNothingToABuffer(t *testing.T) {
	var buf bytes.Buffer
	bar := NewProgress(&cli.Env{EnvVar: func(string) string { return "" }}, &buf)
	if bar.Enabled() {
		t.Fatal("a bytes.Buffer is not a terminal")
	}
	bar.Step(1, 2)
	bar.Done()
	if buf.Len() != 0 {
		t.Fatalf("wrote %q to a buffer, want nothing", buf.String())
	}
}

func TestProgressDrawsOneOverwrittenLine(t *testing.T) {
	term := &capture{}
	bar := newProgress(term, true, PlainChrome())
	if !bar.Enabled() {
		t.Fatal("a terminal must get frames")
	}
	bar.Step(1, 2)
	bar.Step(2, 2)
	bar.Done()

	frames := strings.Split(term.out.String(), "\r")
	if len(frames) != 3 { // leading empty piece, then one frame per step
		t.Fatalf("frames = %q, want two frames and a newline", term.out.String())
	}
	if !strings.Contains(frames[1], "1/2") || !strings.Contains(frames[2], "2/2") {
		t.Fatalf("frames = %q, want both counts", term.out.String())
	}
	// A long run says how far along it is, not only how many are done.
	if !strings.Contains(frames[1], "50%") || !strings.Contains(frames[2], "100%") {
		t.Fatalf("frames = %q, want a percentage", term.out.String())
	}
	if !strings.HasSuffix(term.out.String(), "\n") {
		t.Fatalf("output = %q, want a closing newline", term.out.String())
	}
}

// A bad count must not divide by zero or overshoot the bar.
func TestProgressToleratesBadCounts(t *testing.T) {
	term := &capture{}
	bar := newProgress(term, true, PlainChrome())
	bar.Step(0, 0)
	bar.Step(9, 3)
	got := term.out.String()
	if strings.Count(got, "-") != 0 {
		t.Fatalf("output = %q, want a full bar", got)
	}
	if !strings.Contains(got, "3/3") || !strings.Contains(got, "100%") {
		t.Fatalf("output = %q, want the count clamped to the total", got)
	}
}

// Styling is the visible difference from the old bar, so it must survive where
// colours are allowed and vanish where they are not.
func TestProgressStylesWhenColourIsAllowed(t *testing.T) {
	term := &capture{}
	styled := newProgress(term, true, Chrome{})
	styled.Step(1, 2)
	if !strings.Contains(term.out.String(), "\x1b[") {
		t.Fatalf("frame = %q, want styled cells", term.out.String())
	}

	plain := &capture{}
	newProgress(plain, true, PlainChrome()).Step(1, 2)
	if strings.Contains(plain.out.String(), "\x1b[") {
		t.Fatalf("frame = %q, want no escapes with NO_COLOR", plain.out.String())
	}
}
