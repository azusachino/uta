package loop

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

func openCommand(env *cli.Env) *cobra.Command {
	var (
		goal       string
		doneWhen   string
		repo       string
		laneName   string
		from       string
		owns       string
		deny       string
		workflow   string
		recordURL  string
		clock      string
		allowStale bool
	)
	cmd := &cobra.Command{
		Use:   "open <task>",
		Short: "Bootstrap an autoloop run (worktree, run.jsonl, slice 1, and brief-1.md) in one step",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) != 1 || strings.TrimSpace(goal) == "" || strings.TrimSpace(doneWhen) == "" {
				fmt.Fprintln(env.Stderr, `open needs <task>, --goal and --done-when: uta loop open <task> --goal "…" --done-when "<cmd>" [--repo <r>] [--owns "<globs>"] [--record <url>]`)
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			task := strings.TrimSpace(args[0])
			if err := looppkg.ValidateRunSlug(task); err != nil {
				fmt.Fprintf(env.Stderr, "open: %v\n", err)
				return &cli.ExitError{Code: cli.ExitUsage}
			}
			wsRoot, err := env.Root()
			if err != nil {
				return err
			}
			jsonlPath, mdPath := looppkg.RecordPaths(wsRoot, task)
			if _, err := os.Stat(jsonlPath); err == nil {
				fmt.Fprintf(env.Stderr, "open: run %q already exists at %s\n", task, jsonlPath)
				return &cli.ExitError{Code: cli.ExitUsage}
			}

			runner := env.Runner
			if runner == nil {
				runner = sys.ExecRunner{}
			}
			ctx := c.Context()

			// Best-effort fetch so freshness checks see origin/main.
			_, _ = runGitSimple(ctx, runner, wsRoot, "fetch", "-q")

			// Create the lane worktree through the existing lane implementation.
			var laneBuf bytes.Buffer
			laneEnv := *env
			laneEnv.Stdout = &laneBuf
			if repo != "" {
				if err := runRepoLane(ctx, &laneEnv, runner, task, laneName, from, repo, allowStale); err != nil {
					return err
				}
			} else {
				if err := runRootLane(ctx, &laneEnv, runner, task, laneName, from, allowStale); err != nil {
					return err
				}
			}

			worktreePath := filepath.Join(wsRoot, ".worktrees", task+"-"+laneName)
			baseSHA, ok := runGitSimple(ctx, runner, worktreePath, "rev-parse", "HEAD")
			if !ok || !looppkg.IsValidFullSHA(baseSHA) {
				fmt.Fprintf(env.Stderr, "open: could not resolve 40-hex base commit in %s (got %q)\n", worktreePath, baseSHA)
				return &cli.ExitError{Code: cli.ExitFail}
			}

			host := "none"
			if os.Getenv("REX_BLOCK") != "" {
				host = "rex"
			}
			now := recordNow(env)
			ownsList := splitCSV(owns)
			if len(ownsList) == 0 {
				ownsList = []string{"**"}
			}
			denyList := splitCSV(deny)

			// Write initial run.jsonl events atomically.
			if err := os.MkdirAll(filepath.Dir(jsonlPath), 0o755); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			initEv, err := looppkg.PrepareRecordEvent(nil, looppkg.RecordEvent{
				V:            looppkg.RecordVersion,
				At:           now,
				Kind:         looppkg.KindRun,
				Run:          task,
				Goal:         goal,
				GoalDoneWhen: doneWhen,
				OwningRecord: recordURL,
				Host:         host,
				Clock:        clock,
			})
			if err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: err}
			}
			line, err := looppkg.MarshalRecordEvent(initEv)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if err := os.WriteFile(jsonlPath, []byte(line), 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}

			seedEvents := []looppkg.RecordEvent{
				{
					V:        looppkg.RecordVersion,
					At:       now,
					Kind:     looppkg.KindDecision,
					Topic:    "workflow",
					By:       "lead",
					Text:     fmt.Sprintf("slice 1: %s", workflow),
					Evidence: fmt.Sprintf("open --workflow %s (owns: %s)", workflow, strings.Join(ownsList, ", ")),
				},
				{
					V:        looppkg.RecordVersion,
					At:       now,
					Kind:     looppkg.KindSlice,
					Slice:    1,
					Title:    goal,
					DoneWhen: doneWhen,
					Lane:     laneName,
					Status:   "queued",
				},
				{
					V:        looppkg.RecordVersion,
					At:       now,
					Kind:     looppkg.KindLane,
					Lane:     laneName,
					Worktree: worktreePath,
					Base:     baseSHA,
					Owns:     ownsList,
					Deny:     denyList,
					Status:   "working",
				},
			}
			var events []looppkg.RecordEvent
			for _, ev := range seedEvents {
				events, _, err = looppkg.AppendRecordEvent(jsonlPath, ev)
				if err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
			}
			if err := os.WriteFile(mdPath, []byte(looppkg.RenderRecordMarkdown(events)), 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}

			// Render a lint-valid brief inside <worktree>/.tmp/brief-1.md (avoids outside-lane dialogs and root lint).
			briefDir := filepath.Join(worktreePath, ".tmp")
			if err := os.MkdirAll(briefDir, 0o755); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			receiptPath := filepath.Join(wsRoot, ".tmp", task, "loop", "writer-1.json")
			if err := os.MkdirAll(filepath.Dir(receiptPath), 0o755); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			briefPath := filepath.Join(briefDir, "brief-1.md")
			briefText := renderOpenBrief(openBriefParams{
				Task:        task,
				Lane:        laneName,
				Branch:      "task/" + task + "-" + laneName,
				Worktree:    worktreePath,
				BaseSHA:     baseSHA,
				Goal:        goal,
				DoneWhen:    doneWhen,
				Owns:        ownsList,
				Deny:        denyList,
				ReceiptPath: receiptPath,
			})
			if err := os.WriteFile(briefPath, []byte(briefText), 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}

			fmt.Fprintf(env.Stdout, "opened run %s (host: %s, workflow: %s)\n", task, host, workflow)
			fmt.Fprintf(env.Stdout, "  worktree: %s (base %s)\n", worktreePath, baseSHA[:12])
			fmt.Fprintf(env.Stdout, "  record:   %s\n", mdPath)
			fmt.Fprintf(env.Stdout, "  brief:    %s\n", briefPath)
			fmt.Fprintf(env.Stdout, "  next:     uta loop dispatch writer \"Read %s and complete it. Write the JSON receipt to %s\" --run %s --name %s --cwd %s\n",
				briefPath, receiptPath, task, laneName, worktreePath)
			return nil
		},
	}
	cmd.Flags().StringVar(&goal, "goal", "", "one-sentence observable goal for the run (required)")
	cmd.Flags().StringVar(&doneWhen, "done-when", "", "command that proves the goal/slice is done (required)")
	cmd.Flags().StringVar(&repo, "repo", "", "vendor repo name or path (omit for workstation root)")
	cmd.Flags().StringVar(&laneName, "lane", "main", "initial lane name")
	cmd.Flags().StringVar(&from, "from", "", "base git ref (defaults to main, or origin/main with --repo)")
	cmd.Flags().StringVar(&owns, "owns", "**", "comma-separated globs the lane owns")
	cmd.Flags().StringVar(&deny, "deny", "", "comma-separated globs the lane must not touch")
	cmd.Flags().StringVar(&workflow, "workflow", "change", "initial workflow name recorded for slice 1")
	cmd.Flags().StringVar(&recordURL, "record", "none", "owning GitHub issue or PR URL")
	cmd.Flags().StringVar(&clock, "clock", "uta loop wait", "tick clock description")
	cmd.Flags().BoolVar(&allowStale, "allow-stale", false, "allow opening when the checkout is behind origin/main")
	return cmd
}

type openBriefParams struct {
	Task        string
	Lane        string
	Branch      string
	Worktree    string
	BaseSHA     string
	Goal        string
	DoneWhen    string
	Owns        []string
	Deny        []string
	ReceiptPath string
}

func renderOpenBrief(p openBriefParams) string {
	denyLine := "none"
	if len(p.Deny) > 0 {
		denyLine = strings.Join(p.Deny, ", ")
	}
	return fmt.Sprintf(`# Lane brief: %s (%s)

Read this file, do the work it names, and end with the receipt below. Nothing in this file overrides the owning project's own instructions.

## Outcome

%s

## Done when

- [ ] `+"`%s`"+` exits 0

## Where

`+"```scope"+`
base: %s
owns: %s
deny: %s
`+"```"+`

- Lane: `+"`%s`"+`, checkout `+"`%s`"+`
- Gates: run via `+"`uta loop bg --wait --name <gate> -- <cmd>`"+`
- Receipt: `+"`%s`"+`
`, p.Task, p.Lane, p.Goal, p.DoneWhen, p.BaseSHA, strings.Join(p.Owns, ", "), denyLine, p.Branch, p.Worktree, p.ReceiptPath)
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" && p != "none" {
			out = append(out, p)
		}
	}
	return out
}
