package sys

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// A command given writers streams into them instead of buffering.
func TestExecRunnerStreams(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := helperCmd("fail")
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	res, err := (ExecRunner{}).Run(context.Background(), cmd)
	if err == nil {
		t.Fatal("expected an error from a failing helper")
	}
	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode != 3 {
		t.Fatalf("error = %v, want exit code 3", err)
	}
	if !strings.Contains(errOut.String(), "boom") {
		t.Fatalf("stderr = %q, want the child's own output", errOut.String())
	}
	if res.Stdout != "" || res.Stderr != "" {
		t.Fatalf("result captured output while streaming: %+v", res)
	}

	out.Reset()
	cmd = helperCmd("echo", "a", "b")
	cmd.Stdout = &out
	if _, err := (ExecRunner{}).Run(context.Background(), cmd); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(out.String(), "cwd=") {
		t.Fatalf("stdout = %q, want the child's output", out.String())
	}
}

func TestFakeRunnerStreams(t *testing.T) {
	fake := &FakeRunner{}
	fake.Add(Stub{
		Match:  OnCommand("git", "status"),
		Result: Result{Stdout: " M a.txt\n"},
	})
	fake.Add(Stub{
		Match:  OnCommand("git", "boom"),
		Result: Result{ExitCode: 1, Stderr: "fatal: boom"},
	})

	var out, errOut bytes.Buffer
	if _, err := fake.Run(context.Background(), Cmd{Name: "git", Args: []string{"status"}, Stdout: &out}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.String() != " M a.txt\n" {
		t.Fatalf("stdout = %q", out.String())
	}

	_, err := fake.Run(context.Background(), Cmd{Name: "git", Args: []string{"boom"}, Stderr: &errOut})
	if err == nil {
		t.Fatal("expected an error")
	}
	if errOut.String() != "fatal: boom" {
		t.Fatalf("stderr = %q", errOut.String())
	}
}
