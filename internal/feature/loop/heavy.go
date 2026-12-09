package loop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

func heavyCommand(env *cli.Env) *cobra.Command {
	return &cobra.Command{
		Use:   "heavy -- <cmd...>",
		Short: "Run a heavy command under an exclusive machine lock",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				fmt.Fprintln(env.Stderr, "heavy needs a command: uta loop heavy -- make check")
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
			lockPath := looppkg.LockPath(home)
			if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if current := looppkg.Holder(lockPath); current != nil {
				sinceISO := time.UnixMilli(current.Since).UTC().Format("2006-01-02T15:04:05.000Z")
				fmt.Fprintf(env.Stderr, "heavy is held by pid %d since %s: %s\n", current.PID, sinceISO, current.Command)
				return &cli.ExitError{Code: cli.ExitStop}
			}

			payload, err := json.Marshal(looppkg.Held{
				PID:     os.Getpid(),
				Since:   env.Clock().UnixMilli(),
				Command: strings.Join(args, " "),
			})
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if err := os.WriteFile(lockPath, payload, 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			release := func() { _ = os.Remove(lockPath) }
			defer release()

			sigCh := make(chan os.Signal, 2)
			signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
			defer signal.Stop(sigCh)
			doneCh := make(chan struct{})
			defer close(doneCh)
			go func() {
				select {
				case <-sigCh:
					release()
					os.Exit(130)
				case <-doneCh:
				}
			}()

			if isRealExecRunner(env.Runner) {
				ec := exec.CommandContext(c.Context(), args[0], args[1:]...)
				ec.Stdin = env.Stdin
				ec.Stdout = env.Stdout
				ec.Stderr = env.Stderr
				err := ec.Run()
				if err == nil {
					return nil
				}
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					return &cli.ExitError{Code: ee.ExitCode()}
				}
				return &cli.ExitError{Code: cli.ExitFail}
			}

			res, err := env.Runner.Run(c.Context(), sys.Cmd{
				Name:  args[0],
				Args:  args[1:],
				Stdin: env.Stdin,
			})
			if res.Stdout != "" {
				_, _ = fmt.Fprint(env.Stdout, res.Stdout)
			}
			if res.Stderr != "" {
				_, _ = fmt.Fprint(env.Stderr, res.Stderr)
			}
			if err == nil {
				return nil
			}
			var ee *sys.ExitError
			if errors.As(err, &ee) {
				return &cli.ExitError{Code: ee.ExitCode}
			}
			return &cli.ExitError{Code: cli.ExitFail}
		},
	}
}

func isRealExecRunner(r sys.Runner) bool {
	if r == nil {
		return true
	}
	switch r.(type) {
	case sys.ExecRunner, *sys.ExecRunner:
		return true
	default:
		return false
	}
}
