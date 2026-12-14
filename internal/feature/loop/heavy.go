package loop

import (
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

const (
	// heavyWaitTimeout bounds how long a caller queues behind another heavy
	// command: long enough for the slowest gate in a run, short enough that a
	// wedged holder is reported inside one round.
	heavyWaitTimeout = 45 * time.Minute
	// heavyWaitInterval is how often a waiting caller retries the lock. The wait
	// is a timer, never a spin, so a held lock costs one wake-up per interval.
	heavyWaitInterval = 500 * time.Millisecond
)

// heavyWait carries the flags that shape the wait for the lock.
type heavyWait struct {
	timeout  time.Duration
	interval time.Duration
	noWait   bool
}

func heavyCommand(env *cli.Env) *cobra.Command {
	wait := heavyWait{timeout: heavyWaitTimeout, interval: heavyWaitInterval}
	cmd := &cobra.Command{
		Use:   "heavy -- <cmd...>",
		Short: "Run a heavy command under an exclusive machine lock",
		Long: `Run a command under the machine's exclusive heavy lock, waiting its turn.

When another live process holds the lock, heavy prints
"heavy: waiting for pid <pid> (<command>, held since <iso>)" once on stderr and
runs the command as soon as the lock frees, so a worker's gate queues instead of
failing with exit 3. --wait-timeout bounds the wait and then exits 3 with the
holder named; --no-wait exits 3 at once. Ctrl-C or SIGTERM while waiting exits
130 without taking the lock.`,
		Args: cobra.ArbitraryArgs,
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

			// Signals are armed before the wait, so an interrupted wait exits
			// without ever taking the lock.
			sigCh := make(chan os.Signal, 2)
			signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
			defer signal.Stop(sigCh)

			// One exclusive kernel lock decides the race: a check followed by a
			// write lets two callers both see a free lock and both run, and a
			// holder that dies releases it, so a stale payload never blocks.
			unlock, err := takeLock(env, lockPath, looppkg.Held{
				PID:     os.Getpid(),
				Since:   env.Clock().UnixMilli(),
				Command: strings.Join(args, " "),
			}, wait, sigCh)
			if err != nil {
				return err
			}
			defer unlock()
			release := unlock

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
	cmd.Flags().DurationVar(&wait.timeout, "wait-timeout", heavyWaitTimeout, "how long to wait for a held lock before exiting 3")
	cmd.Flags().BoolVar(&wait.noWait, "no-wait", false, "exit 3 at once when the lock is held instead of waiting")
	return cmd
}

// takeLock takes the heavy lock for wanted, waiting while a live holder keeps
// it. It returns the release call once this process holds the lock, and the
// exit the caller reports when it gives up: exit 3 with the holder named after
// the timeout, or 130 when a signal arrives first. A caller that gives up never
// holds the lock.
func takeLock(env *cli.Env, lockPath string, wanted looppkg.Held, wait heavyWait, sigCh <-chan os.Signal) (func(), error) {
	start := time.Now()
	announced := false
	for {
		release, holder, err := looppkg.Acquire(lockPath, wanted)
		if err != nil {
			return nil, &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		if holder == nil {
			return release, nil
		}
		release() // a refused acquire holds nothing but its own handle

		if wait.noWait {
			reportHeld(env, holder)
			return nil, &cli.ExitError{Code: cli.ExitStop}
		}
		if !announced {
			announceWait(env, holder)
			announced = true
		}
		remaining := wait.timeout - time.Since(start)
		if remaining <= 0 {
			reportHeld(env, holder)
			return nil, &cli.ExitError{Code: cli.ExitStop}
		}
		pause := wait.interval
		if remaining < pause {
			pause = remaining
		}
		timer := time.NewTimer(pause)
		select {
		case <-sigCh:
			timer.Stop()
			fmt.Fprintln(env.Stderr, "heavy: interrupted while waiting; no command run")
			return nil, &cli.ExitError{Code: 130}
		case <-timer.C:
		}
	}
}

// reportHeld prints the refusal line for a lock another live process holds.
func reportHeld(env *cli.Env, holder *looppkg.Held) {
	fmt.Fprintf(env.Stderr, "heavy is held by pid %d since %s: %s\n", holder.PID, heldSince(holder), holder.Command)
}

// announceWait prints, once, who a queueing caller is waiting behind.
func announceWait(env *cli.Env, holder *looppkg.Held) {
	if holder.PID <= 0 {
		fmt.Fprintf(env.Stderr, "heavy: waiting for the holder to write its payload (%s)\n", holder.Command)
		return
	}
	fmt.Fprintf(env.Stderr, "heavy: waiting for pid %d (%s, held since %s)\n", holder.PID, holder.Command, heldSince(holder))
}

func heldSince(holder *looppkg.Held) string {
	return time.UnixMilli(holder.Since).UTC().Format("2006-01-02T15:04:05.000Z")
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
