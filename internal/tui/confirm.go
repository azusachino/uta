package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/azusachino/uta/internal/cli"
)

// ConfirmModel asks one yes/no question about a mutation. Its default is the
// safe answer: an unrelated key, Escape or ctrl+c all decline, because a
// confirmation that a stray keypress can accept is not a confirmation.
type ConfirmModel struct {
	chrome   Chrome
	prompt   string
	detail   []string
	answer   bool
	decided  bool
	declined bool
}

// NewConfirm builds the question. detail is shown above it, so the person can
// see what would change before answering.
func NewConfirm(chrome Chrome, prompt string, detail []string) ConfirmModel {
	return ConfirmModel{chrome: chrome, prompt: prompt, detail: detail}
}

func (m ConfirmModel) Init() tea.Cmd { return nil }

func (m ConfirmModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}
	// The prompt reads [y/N], so Enter takes the capital: it declines. Enter is
	// also the likeliest stray key, and a confirmation a stray key can accept is
	// not a confirmation.
	switch key.String() {
	case "y", "Y":
		m.answer, m.decided = true, true
	case "enter", "n", "N", "esc", "ctrl+c", "q":
		m.answer, m.decided, m.declined = false, true, true
	}
	if m.decided {
		return m, tea.Quit
	}
	return m, nil
}

func (m ConfirmModel) View() tea.View {
	var b strings.Builder
	for _, line := range m.detail {
		fmt.Fprintln(&b, m.chrome.Dim(line))
	}
	fmt.Fprintf(&b, "%s %s ", m.chrome.Title(m.prompt), m.chrome.Dim("[y/N]"))
	return tea.NewView(b.String())
}

// Answered reports the decision once one was made.
func (m ConfirmModel) Answered() (answer bool, decided bool) { return m.answer, m.decided }

// Declined reports that the question was closed without a yes.
func (m ConfirmModel) Declined() bool { return m.declined }

// RunConfirm asks on the environment's streams. A caller reaches here only after
// Interactive said so. A declined question is a domain stop: exit 3, and the
// caller must not have mutated anything yet.
func RunConfirm(env *cli.Env, prompt string, detail []string) error {
	final, err := tea.NewProgram(
		NewConfirm(NewChrome(env), prompt, detail),
		tea.WithInput(env.Stdin),
		tea.WithOutput(env.Stdout),
	).Run()
	if err != nil {
		return err
	}
	confirm, ok := final.(ConfirmModel)
	if !ok {
		return &cli.ExitError{Code: cli.ExitFail}
	}
	answer, decided := confirm.Answered()
	if !decided || !answer {
		return &cli.ExitError{Code: cli.ExitStop}
	}
	return nil
}
