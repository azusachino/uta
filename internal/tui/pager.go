package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"github.com/azusachino/uta/internal/cli"
)

// PagerModel shows long text one screen at a time. It scrolls, searches with "/"
// and quits with q; the text itself is never rewritten, so what a person reads is
// byte-for-byte what the command produced.
type PagerModel struct {
	view     viewport.Model
	input    textinput.Model
	lines    []string
	title    string
	search   string
	searched bool
}

// NewPager builds a pager for text. A size of zero is replaced by a readable
// default, which is what a caller without a window size gets.
func NewPager(title, text string, width, height int) PagerModel {
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 20
	}
	vp := viewport.New(viewport.WithWidth(width), viewport.WithHeight(height-1))
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	vp.SetContentLines(lines)

	input := textinput.New()
	input.Prompt = "/"
	input.CharLimit = 120

	return PagerModel{view: vp, input: input, lines: lines, title: title}
}

func (m PagerModel) Init() tea.Cmd { return nil }

func (m PagerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.view.SetWidth(msg.Width)
		m.view.SetHeight(max(msg.Height-1, 1))
		return m, nil
	case tea.KeyPressMsg:
		if m.input.Focused() {
			switch msg.String() {
			case "enter":
				m.jumpTo(m.input.Value())
				m.input.Blur()
				return m, nil
			case "esc", "ctrl+c":
				m.input.Blur()
				return m, nil
			}
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		}
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "/":
			m.input.Focus()
			return m, textinput.Blink
		case "g":
			m.view.GotoTop()
			return m, nil
		case "G":
			m.view.GotoBottom()
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.view, cmd = m.view.Update(msg)
	return m, cmd
}

// jumpTo scrolls to the first line at or after the current top that contains
// query, and says so when nothing matches.
func (m *PagerModel) jumpTo(query string) {
	query = strings.TrimSpace(query)
	if query == "" {
		return
	}
	m.search = query
	start := m.view.YOffset() + 1
	for i := 0; i < len(m.lines); i++ {
		at := (start + i) % len(m.lines)
		if strings.Contains(strings.ToLower(m.lines[at]), strings.ToLower(query)) {
			m.view.SetYOffset(at)
			m.searched = true
			return
		}
	}
	m.searched = false
}

func (m PagerModel) View() tea.View {
	status := m.title
	if m.input.Focused() {
		status = m.input.View()
	} else if m.search != "" && !m.searched {
		status = fmt.Sprintf("%s · no match for %q", m.title, m.search)
	} else if m.search != "" {
		status = fmt.Sprintf("%s · /%s", m.title, m.search)
	}
	percent := int(m.view.ScrollPercent() * 100)
	return tea.NewView(fmt.Sprintf("%s\n%s  [%d%%]", m.view.View(), status, percent))
}

// RunPager shows text on the environment's streams. A caller reaches here only
// after Interactive said so.
func RunPager(env *cli.Env, title, text string, width, height int) error {
	m := NewPager(title, text, width, height)
	if m.view.Width() == 0 {
		return nil
	}
	_, err := tea.NewProgram(m, tea.WithInput(env.Stdin), tea.WithOutput(env.Stdout)).Run()
	return err
}
