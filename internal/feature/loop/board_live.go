package loop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/tui"
)

// defaultBoardInterval is how often a live board re-reads the blocks. A terminal
// view does not need a second-by-second refresh, and every refresh costs one rex
// call per block, so the interval is deliberately coarse.
const defaultBoardInterval = 2 * time.Second

// boardReadTimeout bounds one refresh. It is deliberately longer than the
// interval: a slow read must finish, not pile up behind the next one.
const boardReadTimeout = 20 * time.Second

// boardFetcher reads the blocks a board shows, plus how many it could not read.
type boardFetcher func(ctx context.Context) ([]looppkg.Terminal, int, error)

type boardModel struct {
	fetch    boardFetcher
	chrome   tui.Chrome
	runSlug  string
	width    int
	interval time.Duration
	rows     []looppkg.Terminal
	unread   int
	err      error
	// gen numbers the one refresh chain that may arm the next tick. A manual
	// read replaces the pending chain by bumping it, so pressing r cannot double
	// the refresh rate.
	gen int
}

// newBoardModel starts from rows the caller already read, so the first frame is
// the board rather than an empty screen.
func newBoardModel(fetch boardFetcher, interval time.Duration, rows []looppkg.Terminal, unread int, chrome tui.Chrome, runSlug string) boardModel {
	if interval <= 0 {
		interval = defaultBoardInterval
	}
	return boardModel{
		fetch:    fetch,
		interval: interval,
		rows:     rows,
		unread:   unread,
		chrome:   chrome,
		runSlug:  runSlug,
	}
}

func (m boardModel) Init() tea.Cmd { return m.tick() }

func (m boardModel) tick() tea.Cmd {
	gen := m.gen
	return tea.Tick(m.interval, func(time.Time) tea.Msg { return boardTickMsg{gen: gen} })
}

type boardTickMsg struct{ gen int }

// boardRefreshedMsg carries one read of the blocks back to the model.
type boardRefreshedMsg struct {
	gen    int
	rows   []looppkg.Terminal
	unread int
	err    error
}

func (m boardModel) refresh() tea.Cmd {
	gen := m.gen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), boardReadTimeout)
		defer cancel()
		rows, unread, err := m.fetch(ctx)
		return boardRefreshedMsg{gen: gen, rows: rows, unread: unread, err: err}
	}
}

func (m boardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "r":
			m.gen++
			return m, m.refresh()
		}
	case boardTickMsg:
		if msg.gen != m.gen {
			return m, nil // a chain replaced by a manual read
		}
		return m, m.refresh()
	case boardRefreshedMsg:
		// Only the current chain may change the screen or arm the next tick: a
		// read that started before a manual refresh is older than the rows the
		// current read is about to bring back.
		if msg.gen != m.gen {
			return m, nil
		}
		if msg.err != nil {
			// Keep the last good rows: a board that blanks its own rows on a
			// failed read reports every lane as gone.
			m.err = msg.err
		} else {
			m.rows, m.unread, m.err = msg.rows, msg.unread, nil
		}
		return m, m.tick()
	}
	return m, nil
}

func (m boardModel) View() tea.View {
	var b strings.Builder
	b.WriteString(m.chrome.Title(m.heading()))
	b.WriteString("\n\n")
	if m.err != nil {
		fmt.Fprintf(&b, "%s\n\n", m.chrome.State("failed")+" "+m.err.Error())
	}
	if m.unread > 0 {
		fmt.Fprintf(&b, "%s\n\n", m.chrome.Dim(fmt.Sprintf("%d block(s) unreadable this pass", m.unread)))
	}

	// The rows are the table the printed board draws, cut to the window so a
	// narrow terminal wraps nothing.
	for _, line := range strings.Split(looppkg.RenderBoard(m.rows), "\n") {
		b.WriteString(tui.Fit(line, m.width))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(m.chrome.Footer("q quit", "r refresh"))
	return tea.NewView(b.String())
}

// heading says what the table below is, and how much of it there is.
func (m boardModel) heading() string {
	scope := "every block"
	if m.runSlug != "" {
		scope = "run " + m.runSlug
	}
	return fmt.Sprintf("board · %s · %d lane(s)", scope, len(m.rows))
}

// errText turns a read failure into something a view can show. rex verbs report
// a dead server by writing the detail to stderr and returning a bare exit code;
// a view that discards stderr would otherwise print "board: " and nothing else.
func errText(err error, notes *bytes.Buffer) error {
	if text := strings.TrimSpace(notes.String()); text != "" {
		return errors.New(text)
	}
	var ee *cli.ExitError
	if errors.As(err, &ee) && ee.Err == nil {
		return errors.New("rex is unreachable")
	}
	return err
}
