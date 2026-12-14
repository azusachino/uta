package loop

import (
	"fmt"
	"strings"
	"time"
)

// PruneRow is one block `uta loop prune` reported or closed. A skipped row is listed
// and never closed, so the count line counts only the rows prune acted on.
type PruneRow struct {
	ID      string
	Label   string
	State   string
	Skipped bool
}

// PruneDispatchGrace is how long a live block a run has just dispatched stays out of
// `prune --apply`. A fresh block reports nothing until its agent's first status, so it looks
// settled while it is only starting, and closing it loses the round (measured 2026-12-14: a
// pi block still idle before pi reported status was closed seconds after its dispatch).
const PruneDispatchGrace = 2 * time.Minute

// PruneCount counts the rows prune would close, which is every row it did not skip.
func PruneCount(rows []PruneRow) int {
	n := 0
	for _, r := range rows {
		if !r.Skipped {
			n++
		}
	}
	return n
}

// settledStates are the root statuses of a live block that has stopped working.
var settledStates = map[string]bool{"done": true, "idle": true, "finished": true}

// PruneState returns a block's display state and whether it is settled: finished, not working.
// A block whose program exited is settled, as is a live block whose root status is done, idle
// or finished. A live block that is silent, working, running, blocked or in error is not.
func PruneState(t Terminal) (state string, settled bool) {
	state = statusOf(t)
	if t.State == "finished" {
		return state, true
	}
	if t.State != "live" {
		return state, false
	}
	return state, settledStates[statusState(t)]
}

// DispatchAge reports how long ago a run dispatched t, when t is a live block that has not
// finished and its dispatch is younger than grace. A finished block is never held back, and
// neither is a block the run log has no dispatch for. The age is clamped at zero, so a
// dispatch stamped ahead of now still reads as just now.
func DispatchAge(t Terminal, dispatchedAt, now time.Time, grace time.Duration) (time.Duration, bool) {
	if t.State != "live" || statusState(t) == "finished" {
		return 0, false
	}
	if dispatchedAt.IsZero() {
		return 0, false
	}
	age := now.Sub(dispatchedAt)
	if age < 0 {
		age = 0
	}
	if age >= grace {
		return 0, false
	}
	return age, true
}

// LatestDispatchTimes returns each block's most recent run-log dispatch time, and false when
// the run has no readable run log. A prune that cannot read it skips nothing rather than
// trusting a partial answer.
func LatestDispatchTimes(root, run string) (map[string]time.Time, bool) {
	jsonlPath, _ := RecordPaths(root, run)
	events, err := ReadRecordLog(jsonlPath)
	if err != nil {
		return nil, false
	}
	out := make(map[string]time.Time, len(events))
	for _, ev := range events {
		if ev.Kind != KindDispatch || ev.Block == "" {
			continue
		}
		at, parseErr := time.Parse(time.RFC3339Nano, ev.At)
		if parseErr != nil {
			continue
		}
		out[ev.Block] = at
	}
	return out, true
}

// RenderPrune formats prune rows, then the count line: `nothing to close`,
// `closed <n>` when applied, or `would close <n> (pass --apply to close)` in a dry run. A
// skipped row is printed but never counted, because prune did not act on it.
func RenderPrune(rows []PruneRow, applied bool) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s %s %s\n", r.ID, r.Label, r.State)
	}
	switch closable := PruneCount(rows); {
	case closable == 0:
		b.WriteString("nothing to close\n")
	case applied:
		fmt.Fprintf(&b, "closed %d\n", closable)
	default:
		fmt.Fprintf(&b, "would close %d (pass --apply to close)\n", closable)
	}
	return b.String()
}
