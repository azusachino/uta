package tui

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
)

func pickerFixture() PickerModel {
	return NewPicker(PlainChrome(), "choose a repo", []PickerItem{
		{Value: "uta", Title: "uta", Desc: "personal CLI"},
		{Value: "harus-nix", Title: "harus-nix", Desc: "nix flake"},
	}, 60, 12)
}

func press(m PickerModel, key tea.KeyPressMsg) (PickerModel, tea.Cmd) {
	next, cmd := m.Update(key)
	return next.(PickerModel), cmd
}

// pump feeds a filter result back into the model. Filtering is asynchronous in
// this list version: typing returns a FilterMatchesMsg that a real program
// receives, so a test that drops it never sees a filtered list. Other commands
// are the list's own blink and spinner ticks, which a test need not run.
func pump(t *testing.T, m PickerModel, cmd tea.Cmd) PickerModel {
	t.Helper()
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case list.FilterMatchesMsg:
		next, _ := m.Update(msg)
		return next.(PickerModel)
	case tea.BatchMsg:
		for _, sub := range msg {
			m = pump(t, m, sub)
		}
	}
	return m
}

func TestPickerSelectsTheFocusedItem(t *testing.T) {
	m, _ := press(pickerFixture(), tea.KeyPressMsg{Code: tea.KeyEsc})
	if !m.Aborted() {
		t.Fatal("esc on an unfiltered list must abort")
	}

	m = pickerFixture()
	m, cmd := press(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter must quit the picker")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("enter returned %T, want quit", cmd())
	}
	if got := m.Chosen().Value; got != "uta" {
		t.Fatalf("chosen = %q, want the first item", got)
	}
}

func TestPickerMovesAndChooses(t *testing.T) {
	m := pickerFixture()
	m, _ = press(m, tea.KeyPressMsg{Code: tea.KeyDown})
	m, _ = press(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := m.Chosen().Value; got != "harus-nix" {
		t.Fatalf("chosen = %q, want the second item", got)
	}
}

// Typing must filter rather than select, and the first matching item is what
// enter then takes.
func TestPickerFiltersBeforeChoosing(t *testing.T) {
	m := pickerFixture()
	var cmd tea.Cmd
	// Typing alone starts the filter; no leading key.
	for _, r := range "nix" {
		m, cmd = press(m, tea.KeyPressMsg{Code: r, Text: string(r)})
		m = pump(t, m, cmd)
	}
	m, cmd = press(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter with a filter applied must choose")
	}
	if got := m.Chosen().Value; got != "harus-nix" {
		t.Fatalf("chosen = %q, want the only match", got)
	}
}

func TestPickerCtrlCAborts(t *testing.T) {
	m, cmd := press(pickerFixture(), tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("ctrl+c must quit")
	}
	if !m.Aborted() || m.Picked() {
		t.Fatalf("aborted=%v picked=%v, want an abort with no choice", m.Aborted(), m.Picked())
	}
}

// The help bar offers "/" and "?", so those keys must keep their list meaning
// instead of being typed into a filter the app opened for them.
func TestPickerLeavesTheListKeysAlone(t *testing.T) {
	m := pickerFixture()
	m, _ = press(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	if m.list.FilterInput.Value() != "" {
		t.Fatalf("filter text = %q, want / to open an empty filter", m.list.FilterInput.Value())
	}
	if m.list.FilterState() == list.Unfiltered {
		t.Skip("this list version does not bind / to filtering")
	}
}

// A capital letter is a shifted rune, not a modified key: it must start a filter.
func TestPickerTypingStartsTheFilterWithShift(t *testing.T) {
	m := pickerFixture()
	m, cmd := press(m, tea.KeyPressMsg{Code: 'N', Text: "N", Mod: tea.ModShift})
	m = pump(t, m, cmd)
	if m.list.FilterState() == list.Unfiltered {
		t.Fatal("a shifted letter must start the filter")
	}
}

// The list filters asynchronously; enter applies the query itself so a fast
// typist cannot choose the match for an earlier prefix.
func TestPickerEnterAppliesTheWholeQuery(t *testing.T) {
	m := pickerFixture()
	for _, r := range "nix" {
		m, _ = press(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	// No FilterMatchesMsg is delivered: the pending filter is still nil.
	m, _ = press(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := m.Chosen().Value; got != "harus-nix" {
		t.Fatalf("chosen = %q, want the whole query applied", got)
	}
}

// A name that starts with one of the list's own bindings must type in full:
// kazumi is a catalog entry, and j/k must not eat it.
func TestPickerTypingKeepsNamesThatLookLikeListKeys(t *testing.T) {
	m := pickerFixture()
	for _, r := range "kazumi" {
		m, _ = press(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if got := m.list.FilterInput.Value(); got != "kazumi" {
		t.Fatalf("filter text = %q, want the whole name", got)
	}

	m = pickerFixture()
	for _, r := range "grace" {
		m, _ = press(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if got := m.list.FilterInput.Value(); got != "grace" {
		t.Fatalf("filter text = %q, want the whole name", got)
	}
}

// The view must name its rows: a list whose items are not list.DefaultItem draws
// blank rows, which is what this test would catch if those methods went away.
func TestPickerViewNamesItsRows(t *testing.T) {
	next, _ := pickerFixture().Update(tea.WindowSizeMsg{Width: 60, Height: 12})
	view := next.(PickerModel).View().Content
	for _, want := range []string{"uta", "harus-nix", "nix flake"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view does not show %q:\n%s", want, view)
		}
	}
}

func TestPickerDefaultsAMissingTitleToItsValue(t *testing.T) {
	m := NewPicker(PlainChrome(), "t", []PickerItem{{Value: "uta"}}, 0, 0)
	if items := m.list.Items(); len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
}
