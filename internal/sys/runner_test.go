package sys

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("UTA_TEST_HELPER") != "1" {
		return
	}
	mode := os.Getenv("UTA_TEST_MODE")
	switch mode {
	case "echo":
		cwd, _ := os.Getwd()
		fmt.Printf("cwd=%s;env=%s;args=%s\n", filepath.Base(cwd), os.Getenv("UTA_EXTRA"), strings.Join(os.Args[1:], ","))
		os.Exit(0)
	case "stdin":
		buf := make([]byte, 64)
		n, _ := os.Stdin.Read(buf)
		fmt.Print(string(buf[:n]))
		os.Exit(0)
	case "fail":
		fmt.Fprintln(os.Stderr, "boom")
		os.Exit(3)
	case "sleep":
		time.Sleep(2 * time.Second)
		os.Exit(0)
	case "leak":
		// Start a child on the same pipes and then keep running, as git does with
		// ssh: killing the parent leaves the child holding stdout open.
		child := exec.Command("sleep", "2")
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		_ = child.Start()
		time.Sleep(2 * time.Second)
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func helperCmd(mode string, args ...string) Cmd {
	return Cmd{
		Name: os.Args[0],
		Args: append([]string{"-test.run=^TestHelperProcess$", "--"}, args...),
		Env:  []string{"UTA_TEST_HELPER=1", "UTA_TEST_MODE=" + mode},
	}
}

func TestExecRunner(t *testing.T) {
	t.Run("captures stdout dir env and args", func(t *testing.T) {
		dir := t.TempDir()
		cmd := helperCmd("echo", "a", "b")
		cmd.Dir = dir
		cmd.Env = append(cmd.Env, "UTA_EXTRA=val")

		res, err := (ExecRunner{}).Run(context.Background(), cmd)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("exit code = %d, want 0", res.ExitCode)
		}
		want := fmt.Sprintf("cwd=%s;env=val;args=-test.run=^TestHelperProcess$,--,a,b\n", filepath.Base(dir))
		if res.Stdout != want {
			t.Fatalf("stdout = %q, want %q", res.Stdout, want)
		}
	})

	t.Run("passes stdin", func(t *testing.T) {
		cmd := helperCmd("stdin")
		cmd.Stdin = strings.NewReader("hello stdin")

		res, err := (ExecRunner{}).Run(context.Background(), cmd)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Stdout != "hello stdin" {
			t.Fatalf("stdout = %q, want %q", res.Stdout, "hello stdin")
		}
	})

	t.Run("non-zero exit returns ExitError and captures stderr", func(t *testing.T) {
		cmd := helperCmd("fail")

		res, err := (ExecRunner{}).Run(context.Background(), cmd)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		var ee *ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("expected *ExitError, got %T: %v", err, err)
		}
		if ee.ExitCode != 3 || res.ExitCode != 3 {
			t.Fatalf("exit codes = (%d, %d), want (3, 3)", ee.ExitCode, res.ExitCode)
		}
		if strings.TrimSpace(res.Stderr) != "boom" {
			t.Fatalf("stderr = %q, want %q", res.Stderr, "boom")
		}
		if res.TimedOut {
			t.Fatal("a plain failure was reported as a timeout")
		}
	})

	t.Run("timeout cancels command", func(t *testing.T) {
		cmd := helperCmd("sleep")
		cmd.Timeout = 50 * time.Millisecond

		res, err := (ExecRunner{}).Run(context.Background(), cmd)
		if err == nil {
			t.Fatal("expected timeout error, got nil")
		}
		if res.ExitCode == 0 {
			t.Fatalf("expected non-zero exit code on timeout, got 0")
		}
		if !res.TimedOut {
			t.Fatal("a killed command was not reported as timed out")
		}
	})

	t.Run("a killed command's orphan child cannot hold the call open", func(t *testing.T) {
		// git hands ssh its pipes; a kill that leaves ssh running would otherwise
		// block Wait until ssh gave up, which is the hang a ceiling must end.
		previous := waitDelay
		waitDelay = 50 * time.Millisecond
		t.Cleanup(func() { waitDelay = previous })

		cmd := helperCmd("leak")
		cmd.Timeout = 100 * time.Millisecond

		start := time.Now()
		res, err := (ExecRunner{}).Run(context.Background(), cmd)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected an error, got nil")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("Run blocked %s; the ceiling did not end the call", elapsed)
		}
		if !res.TimedOut {
			t.Fatal("a command killed at its ceiling was not reported as timed out")
		}
	})

	t.Run("a context deadline is not a timeout of the command's own", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		res, err := (ExecRunner{}).Run(ctx, helperCmd("sleep"))
		if err == nil {
			t.Fatal("expected timeout error, got nil")
		}
		if res.TimedOut {
			t.Fatal("TimedOut describes Cmd.Timeout; the caller's own deadline is not one")
		}
	})

	t.Run("missing binary returns error", func(t *testing.T) {
		res, err := (ExecRunner{}).Run(context.Background(), Cmd{Name: "uta-definitely-missing-binary"})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if res.ExitCode != -1 {
			t.Fatalf("exit code = %d, want -1", res.ExitCode)
		}
	})
}

func TestFakeRunner(t *testing.T) {
	t.Run("records calls and replays stubs", func(t *testing.T) {
		fake := &FakeRunner{}
		fake.Add(Stub{
			Match:  OnCommand("git", "status"),
			Result: Result{Stdout: "clean\n"},
			Once:   true,
		})
		fake.Add(Stub{
			Match:  OnCommand("git", "status"),
			Result: Result{ExitCode: 2, Stderr: "bad flag"},
		})

		res1, err1 := fake.Run(context.Background(), Cmd{Name: "git", Args: []string{"status"}})
		if err1 != nil || res1.Stdout != "clean\n" {
			t.Fatalf("first call = (%+v, %v), want clean stdout and nil err", res1, err1)
		}

		res2, err2 := fake.Run(context.Background(), Cmd{Name: "git", Args: []string{"status"}})
		var ee *ExitError
		if !errors.As(err2, &ee) || ee.ExitCode != 2 || res2.ExitCode != 2 {
			t.Fatalf("second call = (%+v, %v), want ExitError code 2", res2, err2)
		}

		if _, err3 := fake.Run(context.Background(), Cmd{Name: "other"}); err3 == nil {
			t.Fatal("expected error for unexpected command")
		}

		calls := fake.Calls()
		if len(calls) != 3 {
			t.Fatalf("recorded %d calls, want 3", len(calls))
		}
		if calls[0].Name != "git" || calls[2].Name != "other" {
			t.Fatalf("unexpected recorded calls: %+v", calls)
		}
	})

	t.Run("concurrent calls are race-free", func(t *testing.T) {
		fake := &FakeRunner{
			Handler: func(_ context.Context, cmd Cmd) (Result, error) {
				return Result{Stdout: cmd.Name}, nil
			},
		}
		var wg sync.WaitGroup
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := fake.Run(context.Background(), Cmd{Name: "ping"}); err != nil {
					t.Errorf("unexpected error: %v", err)
				}
			}()
		}
		wg.Wait()
		if got := len(fake.Calls()); got != 10 {
			t.Fatalf("recorded %d calls, want 10", got)
		}
	})
}
