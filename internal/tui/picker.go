package tui

import (
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/azusachino/uta/internal/cli"
)

// PickerItem is one choice: the value a verb acts on, with the text a person
// reads to tell it apart. Kind names what the value is, so a caller never has to
// infer it from a prefix the value itself could contain.
type PickerItem struct {
	Value string
	Title string
	Desc  string
	Kind  string
}

type pickerItem struct{ PickerItem }

// Title and Description are what list.DefaultDelegate renders. Without them the
// delegate draws blank rows: it silently skips an item that is not a
// list.DefaultItem.
func (i pickerItem) Title() string       { return i.PickerItem.Title }
func (i pickerItem) Description() string { return i.PickerItem.Desc }
func (i pickerItem) FilterValue() string { return i.PickerItem.Title + " " + i.PickerItem.Desc }

// PickerModel is a single-choice filterable list. It owns no command: a caller
// opens it, reads Chosen, and continues on the plain path it already had.
type PickerModel struct {
	chrome  Chrome
	list    list.Model
	chosen  PickerItem
	chose   bool
	aborted bool
}

// NewPicker builds a picker of the given width and height. A size of zero is
// replaced by a readable default, which is what a caller without a window size
// gets.
func NewPicker(chrome Chrome, title string, items []PickerItem, width, height int) PickerModel {
	if width <= 0 {
		width = 60
	}
	if height <= 0 {
		height = 18
	}
	rows := make([]list.Item, len(items))
	for i, item := range items {
		if item.Title == "" {
			item.Title = item.Value
		}
		rows[i] = pickerItem{item}
	}
	delegate := list.NewDefaultDelegate()
	if !chrome.plain {
		delegate.Styles = list.NewDefaultItemStyles(true)
	}
	l := list.New(rows, delegate, width, height)
	l.Title = title
	l.SetShowStatusBar(false)
	l.SetShowHelp(true)
	l.DisableQuitKeybindings() // abort is this model's decision, not the list's
	l.Styles.Title = l.Styles.Title.Padding(0, 0, 1, 0)
	if !chrome.plain {
		l.Styles.Title = l.Styles.Title.Foreground(lipgloss.Color("212"))
		l.Styles.DefaultFilterCharacterMatch = l.Styles.DefaultFilterCharacterMatch.Foreground(lipgloss.Color("114")).Bold(true)
	}
	return PickerModel{list: l, chrome: chrome}
}

func (m PickerModel) Init() tea.Cmd { return nil }

func (m PickerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c":
			m.aborted = true
			return m, tea.Quit
		case "enter":
			// Enter accepts the highlighted match even while the filter is being
			// typed. The list filters asynchronously, so apply the query
			// synchronously first: otherwise a pasted query followed by enter
			// chooses the match for an earlier prefix.
			if m.list.FilterState() == list.Filtering {
				m.list.SetFilterText(m.list.FilterInput.Value())
				m.list.SetFilterState(list.FilterApplied)
			}
			if item, ok := m.list.SelectedItem().(pickerItem); ok {
				m.chosen, m.chose = item.PickerItem, true
				return m, tea.Quit
			}
		case "esc", "q":
			if m.list.FilterState() == list.Unfiltered {
				m.aborted = true
				return m, tea.Quit
			}
		}
		if m.list.FilterState() == list.Unfiltered && startsFilter(msg) {
			// Typing starts the filter: a person should not have to know that this
			// list wants a key first. Keys the list binds itself keep their
			// meaning, so the help bar's "/" still opens an empty filter.
			m.list.SetFilterState(list.Filtering)
		}
	}
	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	return m, cmd
}

func (m PickerModel) View() tea.View {
	return tea.NewView(m.list.View() + "\n" + m.chrome.Footer("enter choose", "/ filter", "esc cancel"))
}

// Chosen reports the item the person picked.
func (m PickerModel) Chosen() PickerItem { return m.chosen }

// Picked reports whether a choice was made at all.
func (m PickerModel) Picked() bool { return m.chose }

// Aborted reports that the picker was closed without a choice.
func (m PickerModel) Aborted() bool { return m.aborted }

// RunPicker opens the picker on the environment's streams. A caller reaches here
// only after Interactive said so; a closed picker is a domain stop (exit 3) and
// leaves the caller's verb with nothing to do.
func RunPicker(env *cli.Env, title string, items []PickerItem, width, height int) (PickerItem, error) {
	final, err := tea.NewProgram(
		NewPicker(NewChrome(env), title, items, width, height),
		tea.WithInput(env.Stdin),
		tea.WithOutput(env.Stdout),
	).Run()
	if err != nil {
		return PickerItem{}, err
	}
	picker, ok := final.(PickerModel)
	if !ok {
		return PickerItem{}, &cli.ExitError{Code: cli.ExitFail}
	}
	if picker.Aborted() || !picker.Picked() {
		return PickerItem{}, &cli.ExitError{Code: cli.ExitStop}
	}
	return picker.Chosen(), nil
}

// startsFilter reports whether a keypress should open the filter. A bare or
// shifted printable rune qualifies; keys the list binds itself ("/" and "?" in
// its help bar) and modified keys go through untouched.
func startsFilter(msg tea.KeyPressMsg) bool {
	if msg.Text == "" || msg.Mod&^(tea.ModShift) != 0 {
		return false
	}
	// Only the two keys the list's own help bar advertises keep their list
	// meaning. Everything else, including the list's j/k and g/G bindings, types
	// a filter: an entry named kazumi must not lose its first letter.
	switch msg.String() {
	case "/", "?", " ":
		return false
	}
	return true
}
