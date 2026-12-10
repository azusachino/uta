package tui

import (
	"fmt"
	"io"
	"strings"

	"github.com/azusachino/uta/internal/cli"
)

// progressWidth is the number of cells in a one-line progress bar. It is wide
// enough to read and narrow enough to leave the counts beside it.
const progressWidth = 24

// Progress draws one overwritten line on a stream. It writes nothing to a stream
// that is not a terminal, so a redirected run keeps the output it had before a
// bar existed.
type Progress struct {
	chrome  Chrome
	w       io.Writer
	width   int
	enabled bool
}

// NewProgress returns a bar for w, live only when w is a terminal. Styling is
// off when NO_COLOR is set, and irrelevant when no frame is drawn at all.
func NewProgress(env *cli.Env, w io.Writer) *Progress {
	return newProgress(w, IsTerminal(w), Chrome{plain: NoColor(env)})
}

// newProgress is the seam a test uses to drive the rendering without a pty. The
// detector above is the only thing a caller gets.
func newProgress(w io.Writer, enabled bool, chrome Chrome) *Progress {
	return &Progress{w: w, width: progressWidth, enabled: enabled, chrome: chrome}
}

// Enabled reports whether frames go anywhere.
func (p *Progress) Enabled() bool { return p.enabled }

// Step draws the frame for done of total: a bar, the count and the percentage, so
// a long run says how far along it is without arithmetic.
func (p *Progress) Step(done, total int) {
	if !p.enabled || total <= 0 {
		return
	}
	if done > total {
		done = total
	}
	if done < 0 {
		done = 0
	}

	filled := p.width * done / total
	full, empty := strings.Repeat("#", filled), strings.Repeat("-", p.width-filled)
	if !p.chrome.plain {
		full = p.chrome.render(full, progressFull)
		empty = p.chrome.render(empty, progressEmpty)
	}
	percent := 100 * done / total
	fmt.Fprintf(p.w, "\r[%s%s] %s", full, empty,
		p.chrome.Dim(fmt.Sprintf("%d/%d · %d%%", done, total, percent)))
}

// Done ends the line so a later message starts on its own row.
func (p *Progress) Done() {
	if !p.enabled {
		return
	}
	fmt.Fprint(p.w, "\n")
}
