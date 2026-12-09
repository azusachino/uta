package tui

import (
	"fmt"
	"io"
	"strings"
)

// progressWidth is the number of cells in a one-line progress bar. It is wide
// enough to read and narrow enough to leave the counts beside it.
const progressWidth = 24

// Progress draws one overwritten line on a stream. It writes nothing to a stream
// that is not a terminal, so a redirected run keeps the output it had before a
// bar existed.
type Progress struct {
	w       io.Writer
	width   int
	enabled bool
}

// NewProgress returns a bar for w, live only when w is a terminal.
func NewProgress(w io.Writer) *Progress {
	return newProgress(w, IsTerminal(w))
}

// newProgress is the seam a test uses to drive the rendering without a pty. The
// detector above is the only thing a caller gets.
func newProgress(w io.Writer, enabled bool) *Progress {
	return &Progress{w: w, width: progressWidth, enabled: enabled}
}

// Enabled reports whether frames go anywhere.
func (p *Progress) Enabled() bool { return p.enabled }

// Step draws the frame for done of total.
func (p *Progress) Step(done, total int) {
	if !p.enabled {
		return
	}
	if total <= 0 {
		return
	}
	if done > total {
		done = total
	}
	filled := p.width * done / total
	bar := strings.Repeat("#", filled) + strings.Repeat("-", p.width-filled)
	fmt.Fprintf(p.w, "\r[%s] %d/%d", bar, done, total)
}

// Done ends the line so a later message starts on its own row.
func (p *Progress) Done() {
	if !p.enabled {
		return
	}
	fmt.Fprint(p.w, "\n")
}
