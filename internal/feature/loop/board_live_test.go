package loop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	looppkg "github.com/azusachino/uta/internal/loop"
)

// The live board must (a) never invent rows before its first read, (b) show an
// error instead of dying on a failed read, and (c) keep refreshing so a stalled
// lane becomes visible without a key.
func TestBoardModelRefreshesAndReportsErrors(t *testing.T) {
	reads := 0
	fetch := func(context.Context) ([]looppkg.Terminal, error) {
		reads++
		if reads == 1 {
			return nil, errors.New("rex is down")
		}
		name, status := "run-w1", looppkg.TerminalStatus{State: "working"}
		return []looppkg.Terminal{{Address: "block:w1", Name: &name, State: "live", Status: &status}}, nil
	}
	m := newBoardModel(fetch, time.Second)

	next, cmd := m.Update(boardTickMsg{})
	if cmd == nil {
		t.Fatal("a tick must schedule a read")
	}
	msg, ok := cmd().(boardRefreshedMsg)
	if !ok {
		t.Fatalf("tick read returned %T, want boardRefreshedMsg", cmd())
	}
	if msg.err == nil {
		t.Fatal("a failed read must carry its error")
	}
	next, cmd = next.Update(msg)
	board := next.(boardModel)
	if !strings.Contains(board.View().Content, "rex is down") {
		t.Fatalf("view does not show the error:\n%s", board.View().Content)
	}
	if cmd == nil {
		t.Fatal("a failed read must keep the board refreshing")
	}

	next, cmd = board.Update(boardTickMsg{})
	msg, ok = cmd().(boardRefreshedMsg)
	if !ok || msg.err != nil {
		t.Fatalf("second read = %+v, want rows", msg)
	}
	next, _ = next.Update(msg)
	board = next.(boardModel)
	if !strings.Contains(board.View().Content, "run-w1") {
		t.Fatalf("view does not show the row:\n%s", board.View().Content)
	}
}

func TestBoardModelQuitsAndRefreshesOnKeys(t *testing.T) {
	fetch := func(context.Context) ([]looppkg.Terminal, error) { return nil, nil }
	m := newBoardModel(fetch, time.Second)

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
	if cmd == nil {
		t.Fatal("r must trigger a read")
	}
	if _, ok := cmd().(boardRefreshedMsg); !ok {
		t.Fatalf("r returned %T, want boardRefreshedMsg", cmd())
	}
}

func TestBoardModelIgnoresUnrelatedMessages(t *testing.T) {
	m := newBoardModel(func(context.Context) ([]looppkg.Terminal, error) { return nil, nil }, time.Second)
	if _, cmd := m.Update(struct{}{}); cmd != nil {
		t.Fatal("an unrelated message must not schedule work")
	}
}
