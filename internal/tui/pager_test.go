package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func pagerPress(m PagerModel, key tea.KeyPressMsg) (PagerModel, tea.Cmd) {
	next, cmd := m.Update(key)
	return next.(PagerModel), cmd
}

func pagerFixture() PagerModel {
	lines := make([]string, 60)
	for i := range lines {
		lines[i] = "line"
	}
	lines[41] = "needle here"
	return NewPager(PlainChrome(), "block:w1", strings.Join(lines, "\n"), 80, 10)
}

func TestPagerScrollsAndQuits(t *testing.T) {
	m := pagerFixture()
	if m.view.AtTop() == false {
		t.Fatal("a pager starts at the top")
	}
	m, _ = pagerPress(m, tea.KeyPressMsg{Code: 'G', Text: "G"})
	if !m.view.AtBottom() {
		t.Fatal("G must go to the end")
	}
	m, _ = pagerPress(m, tea.KeyPressMsg{Code: 'g', Text: "g"})
	if !m.view.AtTop() {
		t.Fatal("g must go to the start")
	}
	for _, key := range []string{"q", "esc"} {
		code := tea.KeyEsc
		if key == "q" {
			code = 'q'
		}
		_, cmd := pagerPress(m, tea.KeyPressMsg{Code: code, Text: key})
		if cmd == nil {
			t.Fatalf("%q must quit", key)
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%q returned %T, want quit", key, cmd())
		}
	}
}

// "/" searches: the pager scrolls to the first later line that matches, and says
// so when nothing does.
func TestPagerSearches(t *testing.T) {
	m := pagerFixture()
	m, _ = pagerPress(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.input.Focused() {
		t.Fatal("/ must focus the search input")
	}
	var cmd tea.Cmd
	for _, r := range "needle" {
		m, cmd = pagerPress(m, tea.KeyPressMsg{Code: r, Text: string(r)})
		_ = cmd
	}
	m, _ = pagerPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.view.YOffset() != 41 {
		t.Fatalf("offset = %d, want the matching line", m.view.YOffset())
	}
	if !m.searched {
		t.Fatal("a successful search must be recorded")
	}

	m, _ = pagerPress(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "absent" {
		m, _ = pagerPress(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m, _ = pagerPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := m.View().Content; !strings.Contains(view, "no match") {
		t.Fatalf("view = %q, want the miss reported", view)
	}
}

// A window size decides how much text fits; the default is for a caller without
// one.
func TestPagerResizes(t *testing.T) {
	m := pagerFixture()
	next, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 6})
	m = next.(PagerModel)
	if m.view.Width() != 40 || m.view.Height() != 5 {
		t.Fatalf("viewport = %dx%d, want 40x5 (one row for the status line)", m.view.Width(), m.view.Height())
	}
}

func TestPagerKeepsTheTextVerbatim(t *testing.T) {
	text := "a\tb\n\n  c  \n"
	m := NewPager(PlainChrome(), "t", text, 80, 10)
	if got := m.view.GetContent(); got != strings.TrimRight(text, "\n") {
		t.Fatalf("content = %q, want the text unchanged", got)
	}
}
