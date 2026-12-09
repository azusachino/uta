package loop

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/tui"
)

func rows(name string) []looppkg.Terminal {
	n := name
	status := looppkg.TerminalStatus{State: "working"}
	return []looppkg.Terminal{{Address: "block:" + name, Name: &n, State: "live", Status: &status}}
}

func readMsg(t *testing.T, cmd tea.Cmd) boardRefreshedMsg {
	t.Helper()
	if cmd == nil {
		t.Fatal("want a read, got no command")
	}
	msg, ok := cmd().(boardRefreshedMsg)
	if !ok {
		t.Fatalf("command returned %T, want boardRefreshedMsg", cmd())
	}
	return msg
}

// A failed read must keep the rows it already had: a board that blanks itself
// when rex goes away reports every lane as gone.
func TestBoardModelKeepsRowsOnFailedRead(t *testing.T) {
	fetch := func(context.Context) ([]looppkg.Terminal, int, error) {
		return nil, 0, errors.New("rex is unreachable")
	}
	m := newBoardModel(fetch, time.Second, rows("run-w1"), 0, tui.PlainChrome(), "demo")

	_, cmd := m.Update(boardTickMsg{gen: m.gen})
	next, cmd := m.Update(readMsg(t, cmd))
	board := next.(boardModel)

	if len(board.rows) != 1 {
		t.Fatalf("rows = %d, want the previous 1", len(board.rows))
	}
	view := board.View().Content
	if !strings.Contains(view, "rex is unreachable") || !strings.Contains(view, "run-w1") {
		t.Fatalf("view must show the failure above the last rows:\n%s", view)
	}
	if cmd == nil {
		t.Fatal("a failed read must keep refreshing")
	}
}

// Pressing r must not add a second tick chain, including when the key arrives
// after a read started: the generation guards both the tick and its result.
func TestBoardModelManualReadReplacesThePendingTick(t *testing.T) {
	fetch := func(context.Context) ([]looppkg.Terminal, int, error) { return nil, 0, nil }
	m := newBoardModel(fetch, time.Second, nil, 0, tui.PlainChrome(), "")
	oldGen := m.gen

	// A read is in flight behind this tick.
	_, tickCmd := m.Update(boardTickMsg{gen: oldGen})

	// The key lands before that read comes back.
	next, keyCmd := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	board := next.(boardModel)
	if board.gen == oldGen {
		t.Fatal("a manual read must start a new chain")
	}

	// The older read still updates the rows, but must not arm a second chain.
	stale := readMsg(t, tickCmd)
	next, cmd := board.Update(stale)
	if cmd != nil {
		t.Fatal("a stale read must not arm another tick")
	}

	// The current read re-arms exactly one tick.
	next, cmd = next.(boardModel).Update(readMsg(t, keyCmd))
	board = next.(boardModel)
	if cmd == nil {
		t.Fatal("the current chain must stay armed")
	}
	if _, cmd := board.Update(boardTickMsg{gen: board.gen}); cmd == nil {
		t.Fatal("the armed chain must survive one round")
	}
}

func TestBoardModelReportsUnreadableBlocks(t *testing.T) {
	fetch := func(context.Context) ([]looppkg.Terminal, int, error) { return rows("a"), 3, nil }
	m := newBoardModel(fetch, time.Second, nil, 0, tui.PlainChrome(), "")
	_, cmd := m.Update(boardTickMsg{gen: m.gen})
	next, _ := m.Update(readMsg(t, cmd))
	if view := next.(boardModel).View().Content; !strings.Contains(view, "3 block(s) unreadable") {
		t.Fatalf("view does not report unreadable blocks:\n%s", view)
	}
}

// A view that discards stderr must still show why rex failed.
func TestErrTextKeepsTheDetailWrittenToStderr(t *testing.T) {
	var notes bytes.Buffer
	notes.WriteString("uta: rex: connect: connection refused\n")
	got := errText(&cli.ExitError{Code: cli.ExitUsage}, &notes)
	if !strings.Contains(got.Error(), "connection refused") {
		t.Fatalf("error = %q, want the stderr detail", got)
	}

	if got := errText(&cli.ExitError{Code: cli.ExitUsage}, &bytes.Buffer{}); got.Error() != "rex is unreachable" {
		t.Fatalf("error = %q, want the fallback", got)
	}
}

func TestBoardModelQuitsAndRefreshesOnKeys(t *testing.T) {
	fetch := func(context.Context) ([]looppkg.Terminal, int, error) { return nil, 0, nil }
	m := newBoardModel(fetch, time.Second, nil, 0, tui.PlainChrome(), "")

	for _, tc := range []struct {
		key  tea.KeyPressMsg
		name string
	}{
		{tea.KeyPressMsg{Code: 'q', Text: "q"}, "q"},
		{tea.KeyPressMsg{Code: tea.KeyEsc}, "esc"},
		{tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}, "ctrl+c"},
	} {
		_, cmd := m.Update(tc.key)
		if cmd == nil {
			t.Fatalf("%q must quit", tc.name)
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%q returned %T, want quit", tc.name, cmd())
		}
	}

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	readMsg(t, cmd)
}

func TestBoardModelIgnoresUnrelatedMessages(t *testing.T) {
	m := newBoardModel(func(context.Context) ([]looppkg.Terminal, int, error) { return nil, 0, nil }, time.Second, nil, 0, tui.PlainChrome(), "")
	if _, cmd := m.Update(struct{}{}); cmd != nil {
		t.Fatal("an unrelated message must not schedule work")
	}
}
