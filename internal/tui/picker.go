package tui

import (
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"

	"github.com/azusachino/uta/internal/cli"
)

// PickerItem is one choice: the value a verb acts on, with the text a person
// reads to tell it apart.
type PickerItem struct {
	Value string
	Title string
	Desc  string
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
	list    list.Model
	chosen  string
	aborted bool
}

// NewPicker builds a picker of the given width and height. A size of zero is
// replaced by a readable default, which is what a caller without a window size
// gets.
func NewPicker(title string, items []PickerItem, width, height int) PickerModel {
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
	l := list.New(rows, list.NewDefaultDelegate(), width, height)
	l.Title = title
	l.SetShowStatusBar(false)
	l.SetShowHelp(true)
	l.DisableQuitKeybindings() // abort is this model's decision, not the list's
	l.Styles.Title = l.Styles.Title.Padding(0, 0, 1, 0)
	return PickerModel{list: l}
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
			// typed: the list only applies its filter once it leaves the Filtering
			// state, so leaving it here is what makes one keypress enough.
			if m.list.FilterState() == list.Filtering {
				m.list.SetFilterState(list.FilterApplied)
			}
			if item, ok := m.list.SelectedItem().(pickerItem); ok {
				m.chosen = item.Value
				return m, tea.Quit
			}
		case "esc", "q":
			if m.list.FilterState() == list.Unfiltered {
				m.aborted = true
				return m, tea.Quit
			}
		default:
			// Typing starts the filter: a person should not have to know that this
			// list wants a key first.
			if m.list.FilterState() == list.Unfiltered && msg.Text != "" && msg.Mod == 0 {
				m.list.SetFilterState(list.Filtering)
			}
		}
	}
	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	return m, cmd
}

func (m PickerModel) View() tea.View {
	return tea.NewView(m.list.View())
}

// Chosen reports the value the person picked.
func (m PickerModel) Chosen() string { return m.chosen }

// Aborted reports that the picker was closed without a choice.
func (m PickerModel) Aborted() bool { return m.aborted }

// RunPicker opens the picker on the environment's streams. A caller reaches here
// only after Interactive said so; a closed picker is a domain stop (exit 3) and
// leaves the caller's verb with nothing to do.
func RunPicker(env *cli.Env, title string, items []PickerItem, width, height int) (string, error) {
	final, err := tea.NewProgram(
		NewPicker(title, items, width, height),
		tea.WithInput(env.Stdin),
		tea.WithOutput(env.Stdout),
	).Run()
	if err != nil {
		return "", err
	}
	picker, ok := final.(PickerModel)
	if !ok {
		return "", &cli.ExitError{Code: cli.ExitFail}
	}
	if picker.Aborted() || picker.Chosen() == "" {
		return "", &cli.ExitError{Code: cli.ExitStop}
	}
	return picker.Chosen(), nil
}
