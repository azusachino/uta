package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/rex"
	"github.com/azusachino/uta/internal/sys"
)

func statusJSON(state string) string {
	if state == "" {
		return `{"records":[]}`
	}
	return `{"records":[{"id":"a","state":"` + state + `"}]}`
}

func statusClient(states ...string) (*rex.Client, *int) {
	fake := &sys.FakeRunner{}
	n := 0
	fake.Handler = func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		i := n
		if i >= len(states) {
			i = len(states) - 1
		}
		n++
		return sys.Result{Stdout: statusJSON(states[i])}, nil
	}
	return rex.New(fake), &n
}

func TestWaitSettledWaitsForWorkingToEnd(t *testing.T) {
	c, n := statusClient("", "working", "working", "done")
	if err := WaitSettled(context.Background(), c, "b1", time.Millisecond); err != nil {
		t.Fatalf("err = %v", err)
	}
	if *n != 4 {
		t.Fatalf("polls = %d, want 4: it must not return while the block works", *n)
	}
}

func TestWaitSettledIdleWithoutWorkingNeedsSeveralPolls(t *testing.T) {
	c, n := statusClient("idle")
	if err := WaitSettled(context.Background(), c, "b1", time.Millisecond); err != nil {
		t.Fatalf("err = %v", err)
	}
	if *n != settledPolls {
		t.Fatalf("polls = %d, want %d", *n, settledPolls)
	}
}

func TestWaitSettledStopsAtDeadline(t *testing.T) {
	c, _ := statusClient("working")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := WaitSettled(ctx, c, "b1", time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}
