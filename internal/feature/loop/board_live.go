package loop

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	looppkg "github.com/azusachino/uta/internal/loop"
)

// defaultBoardInterval is how often a live board re-reads the blocks. A terminal
// view does not need a second-by-second refresh, and every refresh costs one rex
// call per block, so the interval is deliberately coarse.
const defaultBoardInterval = 2 * time.Second

// boardFetcher reads the blocks a board shows.
type boardFetcher func(ctx context.Context) ([]looppkg.Terminal, error)

type boardModel struct {
	fetch    boardFetcher
	interval time.Duration
	rows     []looppkg.Terminal
	err      error
}

func newBoardModel(fetch boardFetcher, interval time.Duration) boardModel {
	if interval <= 0 {
		interval = defaultBoardInterval
	}
	return boardModel{fetch: fetch, interval: interval}
}

func (m boardModel) Init() tea.Cmd { return m.tick() }

func (m boardModel) tick() tea.Cmd {
	return tea.Tick(m.interval, func(time.Time) tea.Msg { return boardTickMsg{} })
}

type boardTickMsg struct{}

// boardRefreshedMsg carries one read of the blocks back to the model.
type boardRefreshedMsg struct {
	rows []looppkg.Terminal
	err  error
}

func (m boardModel) refresh() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		rows, err := m.fetch(ctx)
		return boardRefreshedMsg{rows: rows, err: err}
	}
}

func (m boardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "r":
			return m, m.refresh()
		}
	case boardTickMsg:
		return m, m.refresh()
	case boardRefreshedMsg:
		m.rows, m.err = msg.rows, msg.err
		return m, m.tick()
	}
	return m, nil
}

func (m boardModel) View() tea.View {
	var b strings.Builder
	if m.err != nil {
		fmt.Fprintf(&b, "board: %v\n\n", m.err)
	}
	b.WriteString(looppkg.RenderBoard(m.rows))
	b.WriteString("\n\nq quit · r refresh")
	return tea.NewView(b.String())
}
