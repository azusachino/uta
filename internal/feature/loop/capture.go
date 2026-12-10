package loop

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/spf13/cobra"
)

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func captureCommand(env *cli.Env) *cobra.Command {
	var outFile string
	cmd := &cobra.Command{
		Use:   "capture <target>",
		Short: "Capture a block's receipt, report, or review (file-first pointer or screen fallback)",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				fmt.Fprintln(env.Stderr, "capture needs a terminal: uta loop capture <name> [--out <file>]")
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			if _, err := needRex(env); err != nil {
				return err
			}
			target := args[0]
			client := newRexClient(env)
			ctx := c.Context()

			text, err := client.Capture(ctx, target)
			if err != nil {
				return mustRex(env, err)
			}

			cwd, agent, _ := terminalInfo(ctx, client, target)
			pointer := looppkg.ResolveReceipt(text, cwd, isRegularFile)
			if pointer != nil && pointer.Unresolved {
				fmt.Fprintf(env.Stderr, "capture:cwd-unknown: %s is relative and the cwd of %s could not be read; `uta loop read %s` shows the screen, and an absolute pointer resolves without it\n", pointer.Path, target, target)
				return &cli.ExitError{Code: cli.ExitFail}
			}
			if pointer != nil && pointer.Missing {
				if _, statErr := os.Stat(pointer.Path); statErr == nil {
					fmt.Fprintf(env.Stderr, "capture:pointer-not-file: %s is not a regular file (the pointer on %s's screen may be line-wrapped); `uta loop read %s` shows what is there\n", pointer.Path, target, target)
				} else {
					fmt.Fprintf(env.Stderr, "receipt file %s does not exist — the pointer on %s's screen is stale (it may be line-wrapped); `uta loop read %s` shows what is there\n", pointer.Path, target, target)
				}
				return &cli.ExitError{Code: cli.ExitFail}
			}

			var (
				block        string
				ok           bool
				fallbackFile string
			)
			if pointer != nil {
				data, readErr := os.ReadFile(pointer.Path)
				if readErr != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: readErr}
				}
				block, ok = looppkg.ExtractBlockFromFile(string(data))
			} else {
				block, ok = looppkg.ExtractReceipt(text)
				if !ok {
					if wsRoot := tryRoot(env); wsRoot != "" {
						if runSlug, blk, found := looppkg.RunOf(wsRoot, target); found {
							since, _ := time.Parse("2006-01-02T15:04:05.000Z", blk.At)
							roots := []string{wsRoot}
							if cwd != "" && filepath.Clean(cwd) != filepath.Clean(wsRoot) {
								roots = append(roots, cwd)
							}
							if path, foundFile := looppkg.NewestRoundFile(roots, runSlug, since); foundFile {
								fallbackFile = path
								data, readErr := os.ReadFile(path)
								if readErr != nil {
									return &cli.ExitError{Code: cli.ExitFail, Err: readErr}
								}
								block, ok = looppkg.ExtractBlockFromFile(string(data))
							}
						}
					}
				}
			}
			if !ok {
				if pointer != nil {
					fmt.Fprintf(env.Stderr, "receipt file %s does not contain exactly one ```receipt, ```report, or ```review block\n", pointer.Path)
				} else if fallbackFile != "" {
					fmt.Fprintf(env.Stderr, "receipt file %s does not contain exactly one ```receipt, ```report, or ```review block\n", fallbackFile)
				} else {
					fmt.Fprintf(env.Stderr, "no ```receipt, ```report, or ```review block on %s's screen: read it with `uta loop read %s`\n", target, target)
				}
				return &cli.ExitError{Code: cli.ExitFail}
			}

			if inTok, outTok, hasTok := looppkg.ParseAgentTokens(agent, text); hasTok {
				if wsRoot := tryRoot(env); wsRoot != "" {
					at := env.Clock().UTC().Format("2006-01-02T15:04:05.000Z")
					_ = looppkg.RecordTokenCountsAt(wsRoot, target, inTok, outTok, at)
				}
			}

			if fallbackFile != "" {
				if _, err := fmt.Fprintf(env.Stdout, "read %s\n", fallbackFile); err != nil {
					return err
				}
			}
			if outFile != "" && (pointer == nil || outFile != pointer.Path) && (fallbackFile == "" || filepath.Clean(outFile) != filepath.Clean(fallbackFile)) {
				if err := os.MkdirAll(filepath.Dir(outFile), 0o755); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				if err := os.WriteFile(outFile, []byte(block), 0o644); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				if _, err := fmt.Fprintf(env.Stdout, "saved %s\n", outFile); err != nil {
					return err
				}
			}
			_, err = fmt.Fprint(env.Stdout, block)
			return err
		},
	}
	cmd.Flags().StringVar(&outFile, "out", "", "save the captured block to a file")
	return cmd
}
