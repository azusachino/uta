package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/azusachino/uta/internal/cli"
)

func confirmPress(m ConfirmModel, key tea.KeyPressMsg) ConfirmModel {
	next, _ := m.Update(key)
	return next.(ConfirmModel)
}

func TestConfirmAcceptsAndDeclines(t *testing.T) {
	for _, tc := range []struct {
		name   string
		key    tea.KeyPressMsg
		answer bool
	}{
		{"y", tea.KeyPressMsg{Code: 'y', Text: "y"}, true},
		{"enter", tea.KeyPressMsg{Code: tea.KeyEnter}, false},
		{"n", tea.KeyPressMsg{Code: 'n', Text: "n"}, false},
		{"esc", tea.KeyPressMsg{Code: tea.KeyEsc}, false},
		{"ctrl+c", tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := confirmPress(NewConfirm(PlainChrome(), "remove it?", nil), tc.key)
			answer, decided := m.Answered()
			if !decided {
				t.Fatal("the key must decide the question")
			}
			if answer != tc.answer {
				t.Fatalf("answer = %v, want %v", answer, tc.answer)
			}
			if m.Declined() == tc.answer {
				t.Fatalf("declined = %v with answer %v", m.Declined(), tc.answer)
			}
		})
	}
}

// A stray key must not decide anything: the safe answer is silence, not yes.
func TestConfirmIgnoresUnrelatedKeys(t *testing.T) {
	m := confirmPress(NewConfirm(PlainChrome(), "remove it?", nil), tea.KeyPressMsg{Code: 'x', Text: "x"})
	if _, decided := m.Answered(); decided {
		t.Fatal("x must not decide the question")
	}
}

func TestConfirmShowsWhatWouldChange(t *testing.T) {
	view := NewConfirm(PlainChrome(), "remove it?", []string{"would clear repo/a: wt-1"}).View().Content
	if !strings.Contains(view, "wt-1") || !strings.Contains(view, "[y/N]") {
		t.Fatalf("view = %q, want the detail and a safe default", view)
	}
}

// A declined question is a domain stop that leaves the caller nothing to do.
func TestRunConfirmDeclinedIsExitStop(t *testing.T) {
	var out strings.Builder
	env := &cli.Env{Stdin: strings.NewReader("n"), Stdout: &out, Stderr: &out}
	err := RunConfirm(env, "remove it?", nil)
	exit, ok := err.(*cli.ExitError)
	if !ok || exit.Code != cli.ExitStop {
		t.Fatalf("err = %v, want exit %d", err, cli.ExitStop)
	}
}
