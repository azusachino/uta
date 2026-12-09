package rex_test

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/rex"
	"github.com/azusachino/uta/internal/sys"
)

type fakeStreamRunner struct {
	*sys.FakeRunner
	streamData string
}

func (f *fakeStreamRunner) Stream(_ context.Context, cmd sys.Cmd) (io.ReadCloser, func() error, error) {
	_, _ = f.FakeRunner.Run(context.Background(), cmd)
	return io.NopCloser(strings.NewReader(f.streamData)), func() error { return nil }, nil
}

func TestClient(t *testing.T) {
	t.Run("RunBlock inserts --keep-open when requested and -- before argv", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Result: sys.Result{Stdout: `{"block_ids":["block:42"]}`},
		})
		client := rex.New(fake)
		id, err := client.RunBlock(context.Background(), rex.RunBlockOptions{
			Label:    "r1-check",
			Cwd:      "/ws",
			KeepOpen: true,
			Args:     []string{"bun", "test", "--bail"},
		})
		if err != nil {
			t.Fatalf("RunBlock failed: %v", err)
		}
		if id != "block:42" {
			t.Fatalf("id = %q, want block:42", id)
		}
		calls := fake.Calls()
		want := []string{"run", "--focus=false", "--keep-open", "--label", "r1-check", "-c", "/ws", "--json", "--", "bun", "test", "--bail"}
		if len(calls) != 1 || calls[0].Name != "rex" || !slices.Equal(calls[0].Args, want) {
			t.Fatalf("calls = %+v, want args %v", calls, want)
		}
	})

	t.Run("ListBlocks, ListWindows, BlockProcess, BlockProgramStatus parse rex JSON", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "ls", "--json"),
			Result: sys.Result{Stdout: `{"blocks":[{"block_id":"b1","label":"r-w1","creator_name":"com.superlogical.terminal","window_id":"w1"}]}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "window", "ls", "--json"),
			Result: sys.Result{Stdout: `{"windows":[{"window_id":"w1","label":"Window 0123abcd"}]}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "call", "-b", "b1", "process"),
			Result: sys.Result{Stdout: `{"last_exit":null,"foreground":{"invoked_path":"/bin/agy","cwd":"/ws/lane"}}`},
		})
		fake.Add(sys.Stub{
			Match:  sys.OnCommand("rex", "block", "call", "-b", "b1", "program_status"),
			Result: sys.Result{Stdout: `{"records":[{"state":"working","app":"antigravity"}]}`},
		})
		client := rex.New(fake)
		ctx := context.Background()

		blocks, err := client.ListBlocks(ctx)
		if err != nil || len(blocks) != 1 || blocks[0].BlockID != "b1" || blocks[0].WindowID != "w1" {
			t.Fatalf("blocks = %+v, err=%v", blocks, err)
		}
		windows, err := client.ListWindows(ctx)
		if err != nil || len(windows) != 1 || windows[0].WindowID != "w1" || windows[0].Label == nil || *windows[0].Label != "Window 0123abcd" {
			t.Fatalf("windows = %+v, err=%v", windows, err)
		}
		proc, err := client.BlockProcess(ctx, "b1")
		if err != nil || proc.Foreground == nil || proc.Foreground.Cwd != "/ws/lane" {
			t.Fatalf("proc = %+v, err=%v", proc, err)
		}
		recs, err := client.BlockProgramStatus(ctx, "b1")
		if err != nil || len(recs) != 1 || recs[0].State != "working" || recs[0].App != "antigravity" {
			t.Fatalf("recs = %+v, err=%v", recs, err)
		}
	})

	t.Run("Capture, SendText, SendKeys, RenameWindow, CloseBlock, and Events invoke expected commands", func(t *testing.T) {
		fake := &sys.FakeRunner{}
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "capture", "-b", "b1", "--trim", "--unwrap"), Result: sys.Result{Stdout: "screen\n"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "send", "-b", "b1", "hi there"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "send-key", "-b", "b1", "down", "enter"), Result: sys.Result{Stdout: "ok"}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "window", "rename", "w1", "lead: r"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "block", "close", "b1"), Result: sys.Result{}})
		fake.Add(sys.Stub{Match: sys.OnCommand("rex", "events", "-s", "lead", "--json"), Result: sys.Result{}})

		sr := &fakeStreamRunner{FakeRunner: fake, streamData: "{\"type\":\"client_connected\"}\n"}
		client := rex.New(sr)
		ctx := context.Background()

		out, err := client.Capture(ctx, "b1")
		if err != nil || out != "screen\n" {
			t.Fatalf("Capture = %q, err=%v", out, err)
		}
		if err := client.SendText(ctx, "b1", "hi there"); err != nil {
			t.Fatalf("SendText: %v", err)
		}
		kOut, err := client.SendKeys(ctx, "b1", "down", "enter")
		if err != nil || kOut != "ok" {
			t.Fatalf("SendKeys = %q, err=%v", kOut, err)
		}
		if err := client.RenameWindow(ctx, "w1", "lead: r"); err != nil {
			t.Fatalf("RenameWindow: %v", err)
		}
		if err := client.CloseBlock(ctx, "b1"); err != nil {
			t.Fatalf("CloseBlock: %v", err)
		}
		rc, waitFn, err := client.Events(ctx, "lead")
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		_ = waitFn()
		if !strings.Contains(string(b), "client_connected") {
			t.Fatalf("Events stream = %q", string(b))
		}
	})
}
