package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/azusachino/uta/internal/cli"
)

// Chrome is the shared look of an interactive surface. It is built once per
// surface from the environment, so `NO_COLOR` or a redirected stream turns every
// style into the plain text the surface would have printed anyway.
type Chrome struct {
	plain bool
}

// NewChrome returns the styling for env. Styling needs a terminal to land on and
// a person who did not ask for plain text, so a redirected stream and NO_COLOR
// both mean the same thing here.
func NewChrome(env *cli.Env) Chrome {
	if env == nil {
		return PlainChrome()
	}
	terminal := IsTerminal
	if env.TerminalFn != nil {
		terminal = env.TerminalFn
	}
	return Chrome{plain: NoColor(env) || !terminal(env.Stdout)}
}

// PlainChrome is the unstyled look, for a caller with no environment and for
// tests that assert text rather than escape sequences.
func PlainChrome() Chrome { return Chrome{plain: true} }

func (c Chrome) render(text string, style lipgloss.Style) string {
	if c.plain {
		return text
	}
	return style.Render(text)
}

// Title is a surface's heading.
func (c Chrome) Title(text string) string {
	return c.render(text, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212")))
}

// Dim is secondary text: counts, key hints, a footer.
func (c Chrome) Dim(text string) string {
	return c.render(text, lipgloss.NewStyle().Foreground(lipgloss.Color("241")))
}

// Key is a key name inside a footer.
func (c Chrome) Key(text string) string {
	return c.render(text, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("111")))
}

// State colors a lane's state word: where a person looks first must be the word
// that carries the meaning.
func (c Chrome) State(state string) string {
	style := lipgloss.NewStyle()
	switch state {
	case "live", "working":
		style = style.Foreground(lipgloss.Color("114"))
	case "finished", "done":
		style = style.Foreground(lipgloss.Color("141"))
	case "failed", "stalled", "error":
		style = style.Foreground(lipgloss.Color("203")).Bold(true)
	default:
		style = style.Foreground(lipgloss.Color("241"))
	}
	return c.render(state, style)
}

// Footer is the one-line key bar a surface ends with.
func (c Chrome) Footer(keys ...string) string {
	styled := make([]string, 0, len(keys))
	for _, key := range keys {
		parts := strings.SplitN(key, " ", 2)
		if len(parts) == 2 {
			styled = append(styled, c.Key(parts[0])+" "+c.Dim(parts[1]))
			continue
		}
		styled = append(styled, c.Dim(key))
	}
	return strings.Join(styled, c.Dim(" · "))
}

// The two halves of a progress bar, styled once rather than per frame.
var (
	progressFull  = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	progressEmpty = lipgloss.NewStyle().Foreground(lipgloss.Color("238"))
)

// Fit cuts a line to width so a narrow terminal does not wrap a table into
// confetti. Width counts screen columns, not runes: a CJK label is two columns
// per character, and counting runes would leave the line too wide to fit. A
// width of zero leaves the line alone.
func Fit(line string, width int) string {
	if width <= 0 {
		return line
	}
	return ansi.Truncate(line, width, "…")
}
