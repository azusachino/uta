package loop

import (
	"fmt"
	"strings"
)

// PruneRow is one block `uta loop prune` reported or closed.
type PruneRow struct {
	ID    string
	Label string
	State string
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

// RenderPrune formats prune rows, then the count line: `nothing to close`,
// `closed <n>` when applied, or `would close <n> (pass --apply to close)` in a dry run.
func RenderPrune(rows []PruneRow, applied bool) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s %s %s\n", r.ID, r.Label, r.State)
	}
	switch {
	case len(rows) == 0:
		b.WriteString("nothing to close\n")
	case applied:
		fmt.Fprintf(&b, "closed %d\n", len(rows))
	default:
		fmt.Fprintf(&b, "would close %d (pass --apply to close)\n", len(rows))
	}
	return b.String()
}
