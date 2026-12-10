package loop

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// TerminalStatus represents OSC 7501 program status for a board row.
type TerminalStatus struct {
	State string `json:"state,omitempty"`
	App   string `json:"app,omitempty"`
	Kind  string `json:"kind,omitempty"`
}

// Terminal represents one child rex block row on the autoloop board.
type Terminal struct {
	Address  string          `json:"address"`
	Name     *string         `json:"name"`
	Agent    *string         `json:"agent"`
	State    string          `json:"state"`
	ExitCode *int            `json:"exit_code"`
	Status   *TerminalStatus `json:"status"`
	Cwd      string          `json:"cwd,omitempty"`
	// PausedOnBg marks a live block whose own background task is still running
	// while its reported status says the turn is over.
	PausedOnBg bool `json:"paused_on_bg,omitempty"`
}

// RexStatus represents one record returned by `rex block call -b <id> program_status`.
type RexStatus struct {
	ID    string `json:"id,omitempty"`
	State string `json:"state,omitempty"`
	App   string `json:"app,omitempty"`
	Kind  string `json:"kind,omitempty"`
}

// RexProgram describes a foreground or child program in `rex block call process`.
type RexProgram struct {
	InvokedPath string `json:"invoked_path,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
}

// RexExit describes the last exit status of a block's program.
type RexExit struct {
	ExitCode int `json:"exit_code"`
}

// RexProcess holds the payload from `rex block call -b <id> process`.
type RexProcess struct {
	LastExit   *RexExit    `json:"last_exit,omitempty"`
	Foreground *RexProgram `json:"foreground,omitempty"`
	Child      *RexProgram `json:"child,omitempty"`
}

func statusState(t Terminal) string {
	if t.Status == nil {
		return ""
	}
	return t.Status.State
}

func statusOf(t Terminal) string {
	if t.Status == nil {
		if t.State == "finished" {
			if t.ExitCode != nil {
				return fmt.Sprintf("exit %d", *t.ExitCode)
			}
			return "exit ?"
		}
		return "-"
	}
	kind := ""
	if t.Status.Kind != "" {
		kind = "/" + t.Status.Kind
	}
	app := ""
	if t.Status.App != "" {
		app = t.Status.App + ":"
	}
	state := t.Status.State
	if state == "" {
		state = "?"
	}
	if t.PausedOnBg {
		state += " (bg task running)"
	}
	return app + state + kind
}

// bgFooter matches the footer an agent draws while its own background task
// still runs. Measured from pi's screen on rex 1.0.1: "bg 1 running · Shift↓".
var bgFooter = regexp.MustCompile(`(?:^|\s)bg [1-9][0-9]* running\b`)

// bgFooterLines is how much of a capture counts as the footer. The agent redraws
// it under the last line of output, and a transcript line can quote the same
// words, so only the tail is evidence.
const bgFooterLines = 3

// PausedOnBackgroundTask reports whether a captured screen shows the agent's own
// background task still running. A pi worker ends its turn when it waits for that
// task, so its reported status says done while the work goes on.
func PausedOnBackgroundTask(screen string) bool {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	if len(lines) > bgFooterLines {
		lines = lines[len(lines)-bgFooterLines:]
	}
	return bgFooter.MatchString(strings.Join(lines, "\n"))
}

// NeedsScreenToDecideLiveness reports whether t is a live block whose status
// already claims the turn is over, so only its screen can tell whether its own
// background task still runs.
func NeedsScreenToDecideLiveness(t Terminal) bool {
	return t.State == "live" && !IsWorking(t)
}

// UnknownTerminal is a block whose process or status could not be read: it is
// reported rather than dropped, and counts as working, because a state nobody
// could read must never end a wait.
func UnknownTerminal(blockID string, label *string) Terminal {
	return Terminal{Address: blockID, Name: label, State: "unknown"}
}

// IsWorking reports whether a live block can still produce news.
// A silent block (booting, or a plain command) counts as working.
func IsWorking(t Terminal) bool {
	if t.State == "unknown" {
		return true
	}
	if t.State != "live" {
		return false
	}
	if t.PausedOnBg {
		return true
	}
	state := statusState(t)
	return state == "" || state == "working" || state == "running"
}

// DiagnoseBoard returns deterministic liveness alerts for blocked dialogs and whole-run stalls.
func DiagnoseBoard(terminals []Terminal) []string {
	var live []Terminal
	for _, t := range terminals {
		if t.State == "live" {
			live = append(live, t)
		}
	}
	if len(live) == 0 {
		return nil
	}
	var alerts []string
	anyWorking := false
	for _, t := range live {
		if IsWorking(t) {
			anyWorking = true
		}
		label := t.Address
		target := t.Address
		if t.Name != nil && *t.Name != "" {
			label = fmt.Sprintf("%s (%s)", *t.Name, t.Address)
			target = *t.Name
		}
		if statusState(t) == "blocked" {
			alerts = append(alerts, fmt.Sprintf("BLOCKED: %s is %s — `uta loop read %s` before any key", label, statusOf(t), target))
		}
	}
	if !anyWorking {
		alerts = append(alerts, "STALL: no live terminal is actively working — read receipts, clear dialogs, or unblock the next lane (do not wait)")
	}
	return alerts
}

// RenderBoard formats terminals as a board table with alerts, or "no child terminals".
func RenderBoard(terminals []Terminal) string {
	if len(terminals) == 0 {
		return "no child terminals"
	}
	rows := make([][]string, len(terminals))
	for i, t := range terminals {
		name := "-"
		if t.Name != nil && *t.Name != "" {
			name = *t.Name
		}
		agent := "-"
		if t.Agent != nil && *t.Agent != "" {
			agent = *t.Agent
		}
		dir := "-"
		if t.Cwd != "" {
			parts := strings.Split(t.Cwd, "/")
			dir = parts[len(parts)-1]
		}
		rows[i] = []string{t.Address, name, agent, t.State, statusOf(t), dir}
	}

	head := []string{"TERMINAL", "NAME", "AGENT", "STATE", "STATUS", "DIR"}
	table := formatTable(head, rows)
	alerts := DiagnoseBoard(terminals)
	if len(alerts) > 0 {
		return table + "\n\n" + strings.Join(alerts, "\n")
	}
	return table
}

// RunName prefixes name with `<run>-` unless it already carries that prefix.
func RunName(run, name string) string {
	prefix := run + "-"
	if strings.HasPrefix(name, prefix) {
		return name
	}
	return prefix + name
}

// RexTerminal converts a rex block, process info, and OSC 7501 status records into a Terminal row.
func RexTerminal(blockID string, label *string, proc RexProcess, records []RexStatus) Terminal {
	var root *RexStatus
	for i := range records {
		if records[i].ID == "" {
			root = &records[i]
			break
		}
	}
	if root == nil && len(records) > 0 {
		root = &records[0]
	}

	program := proc.Foreground
	if program == nil {
		program = proc.Child
	}

	var agent *string
	if program != nil && program.InvokedPath != "" {
		base := filepath.Base(program.InvokedPath)
		agent = &base
	}

	state := "live"
	var exitCode *int
	if proc.LastExit != nil {
		state = "finished"
		code := proc.LastExit.ExitCode
		exitCode = &code
	}

	var status *TerminalStatus
	if root != nil {
		status = &TerminalStatus{
			State: root.State,
			App:   root.App,
			Kind:  root.Kind,
		}
	}

	var cwd string
	if program != nil {
		cwd = program.Cwd
	}

	return Terminal{
		Address:  blockID,
		Name:     label,
		Agent:    agent,
		State:    state,
		ExitCode: exitCode,
		Status:   status,
		Cwd:      cwd,
	}
}

// News represents a state change on a watched block.
type News struct {
	Block  string
	Reason string
}

// NewsEvent represents a parsed rex event for a watched block, preserving raw state for wait's idle grace logic.
type NewsEvent struct {
	Block  string
	Kind   string // "closed", "exit", or "status"
	State  string // for "status": working, running, idle, done, blocked, error, etc.
	Reason string
}

// ParseNewsEvent parses one NDJSON line from `rex events --json` for a watched block.
func ParseNewsEvent(line string, watched map[string]bool) *NewsEvent {
	var raw struct {
		Payload struct {
			Event *struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return nil
	}
	inner := raw.Payload.Event
	if inner == nil {
		return nil
	}

	var common struct {
		BlockID string          `json:"block_id"`
		Name    string          `json:"name"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(inner.Payload, &common); err != nil {
		return nil
	}
	if common.BlockID == "" || !watched[common.BlockID] {
		return nil
	}

	if inner.Type == "block_closed" {
		return &NewsEvent{Block: common.BlockID, Kind: "closed", Reason: "closed"}
	}
	if inner.Type != "block_event" {
		return nil
	}

	switch common.Name {
	case "child_exited":
		var p struct {
			ExitCode int `json:"exit_code"`
		}
		_ = json.Unmarshal(common.Payload, &p)
		return &NewsEvent{Block: common.BlockID, Kind: "exit", Reason: fmt.Sprintf("exit %d", p.ExitCode)}
	case "program_status_changed":
		var p struct {
			ID     string `json:"id"`
			Record struct {
				State string `json:"state"`
				Kind  string `json:"kind"`
			} `json:"record"`
		}
		if err := json.Unmarshal(common.Payload, &p); err != nil {
			return nil
		}
		if p.ID != "" || p.Record.State == "" {
			return nil
		}
		reason := p.Record.State
		if p.Record.Kind != "" {
			reason = p.Record.State + "/" + p.Record.Kind
		}
		return &NewsEvent{
			Block:  common.BlockID,
			Kind:   "status",
			State:  p.Record.State,
			Reason: reason,
		}
	default:
		return nil
	}
}

// RexNews reports a watched block's root status leaving working, an exit, or a close.
func RexNews(line string, watched map[string]bool) *News {
	ev := ParseNewsEvent(line, watched)
	if ev == nil {
		return nil
	}
	if ev.Kind == "status" && (ev.State == "working" || ev.State == "running") {
		return nil
	}
	return &News{Block: ev.Block, Reason: ev.Reason}
}
