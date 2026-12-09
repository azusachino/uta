package loop

import (
	"context"
	"fmt"
	"os"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/gitx"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

func hostCommand(env *cli.Env) *cobra.Command {
	return &cobra.Command{
		Use:   "host",
		Short: "Report whether this lead runs inside rex, and checkout freshness",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			rexBlock := os.Getenv("REX_BLOCK")
			host := looppkg.DetectHost(map[string]string{"REX_BLOCK": rexBlock})
			hostDetail := "no REX_BLOCK"
			if host != "" {
				hostDetail = "REX_BLOCK=" + rexBlock
			} else {
				host = "none"
			}
			if _, err := fmt.Fprintf(env.Stdout, "%s (%s)\n", host, hostDetail); err != nil {
				return err
			}

			dir := tryRoot(env)
			if dir == "" {
				dir, _ = os.Getwd()
			}
			runner := env.Runner
			if runner == nil {
				runner = sys.ExecRunner{}
			}
			status := gitx.New(runner, dir).CheckoutFreshness(c.Context())
			var checkoutLine string
			switch {
			case !status.Known:
				checkoutLine = fmt.Sprintf("checkout: unknown (branch %s)", status.Branch)
			case status.Behind == 0:
				checkoutLine = fmt.Sprintf("checkout: current (branch %s, 0 behind origin/main)", status.Branch)
			default:
				checkoutLine = fmt.Sprintf("checkout: behind origin/main by %d (branch %s) — git merge --ff-only origin/main", status.Behind, status.Branch)
			}
			if _, err := fmt.Fprintln(env.Stdout, checkoutLine); err != nil {
				return err
			}

			var verdict string
			switch {
			case host == "none":
				verdict = "no — not in rex (run the lead inside a rex block)"
			case status.Known && status.Behind > 0:
				verdict = fmt.Sprintf("stale — behind origin/main by %d; git merge --ff-only origin/main", status.Behind)
			case !status.Known:
				verdict = "ok (checkout unknown)"
			default:
				verdict = "ok"
			}
			if _, err := fmt.Fprintf(env.Stdout, "verdict: %s\n", verdict); err != nil {
				return err
			}

			if host == "none" {
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			return nil
		},
	}
}

func checkStaleCheckout(ctx context.Context, env *cli.Env, runner sys.Runner, dir, label, mergeHint string, allowStale bool) (gitx.CheckoutStatus, error) {
	status := gitx.New(runner, dir).CheckoutFreshness(ctx)
	if status.Known && status.Behind > 0 && !allowStale {
		fmt.Fprintf(env.Stderr, "loop:stale-checkout: %s is behind origin/main by %d — %s (or pass --allow-stale)\n", label, status.Behind, mergeHint)
		return status, &cli.ExitError{Code: cli.ExitStop}
	}
	return status, nil
}
