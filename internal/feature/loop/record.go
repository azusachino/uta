package loop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	looppkg "github.com/azusachino/uta/internal/loop"
	"github.com/azusachino/uta/internal/workstation"
	"github.com/spf13/cobra"
)

func recordCommand(env *cli.Env) *cobra.Command {
	var runSlug string
	cmd := &cobra.Command{
		Use:   "record",
		Short: "Append events to .tmp/<task>/run.jsonl and render run.md",
	}
	cmd.PersistentFlags().StringVar(&runSlug, "run", "", "autoloop run name")
	cmd.AddCommand(
		recordInitCommand(env, &runSlug),
		recordSliceCommand(env, &runSlug),
		recordLaneCommand(env, &runSlug),
		recordDispatchCommand(env, &runSlug),
		recordRoundCommand(env, &runSlug),
		recordNoteCommand(env, &runSlug),
		recordDecisionCommand(env, &runSlug),
		recordDistillCommand(env, &runSlug),
		recordBoundCommand(env, &runSlug),
		recordStopCommand(env, &runSlug),
		recordRenderCommand(env, &runSlug),
	)
	return cmd
}

func tickCommand(env *cli.Env) *cobra.Command {
	var (
		runSlug string
		asJSON  bool
	)
	cmd := &cobra.Command{
		Use:   "tick",
		Short: "Aggregate slices, bounds, and working blocks from .tmp/<task>/run.jsonl",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			_, _, events, err := requireRunLog(env, runSlug)
			if err != nil {
				return err
			}
			state := looppkg.AggregateTick(events)
			if asJSON {
				return cli.WriteJSON(env.Stdout, state)
			}
			_, err = fmt.Fprint(env.Stdout, looppkg.RenderTick(state))
			return err
		},
	}
	cmd.Flags().StringVar(&runSlug, "run", "", "autoloop run name")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output aggregated run state as JSON")
	return cmd
}

func recordInitCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		goal         string
		doneWhen     string
		owningRecord string
		host         string
		clock        string
		id           string
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create .tmp/<task>/run.jsonl and render run.md",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			jsonlPath, mdPath, err := resolveRunFiles(env, *runSlug)
			if err != nil {
				return err
			}
			if _, statErr := os.Stat(jsonlPath); statErr == nil {
				fmt.Fprintf(env.Stderr, "record:exists: %s already exists\n", jsonlPath)
				return &cli.ExitError{Code: cli.ExitFail}
			}
			if _, statErr := os.Stat(mdPath); statErr == nil {
				fmt.Fprintf(env.Stderr, "record:exists: %s already exists\n", mdPath)
				return &cli.ExitError{Code: cli.ExitFail}
			}

			resolvedHost := host
			if resolvedHost == "" {
				if env.Getenv("REX_BLOCK") != "" {
					resolvedHost = "rex"
				} else {
					resolvedHost = "none"
				}
			}
			resolvedClock := clock
			if resolvedClock == "" {
				resolvedClock = "uta loop wait"
			}

			ev := looppkg.RecordEvent{
				V:            looppkg.RecordVersion,
				At:           recordNow(env),
				Kind:         looppkg.KindRun,
				ID:           id,
				Run:          *runSlug,
				Goal:         goal,
				GoalDoneWhen: doneWhen,
				OwningRecord: owningRecord,
				Host:         resolvedHost,
				Clock:        resolvedClock,
			}
			prepared, err := looppkg.PrepareRecordEvent(nil, ev)
			if err != nil {
				return recordUsageErr(env, err)
			}
			line, err := looppkg.MarshalRecordEvent(prepared)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if err := os.MkdirAll(filepath.Dir(jsonlPath), 0o755); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			if err := os.WriteFile(jsonlPath, []byte(line), 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			rendered := looppkg.RenderRecordMarkdown([]looppkg.RecordEvent{prepared})
			if err := os.WriteFile(mdPath, []byte(rendered), 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			_, err = fmt.Fprintf(env.Stdout, "initialized %s\n", jsonlPath)
			return err
		},
	}
	cmd.Flags().StringVar(&goal, "goal", "", "run goal statement")
	cmd.Flags().StringVar(&doneWhen, "done-when", "", "run done-when command")
	cmd.Flags().StringVar(&owningRecord, "record", "", "owning issue, PR URL, or task tracker task id")
	cmd.Flags().StringVar(&host, "host", "", "execution host (defaults to rex when REX_BLOCK is set, else none)")
	cmd.Flags().StringVar(&clock, "clock", "", "tick clock description")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordSliceCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		setSlice  int
		title     string
		doneWhen  string
		lane      string
		dependsOn []string
		status    string
		commit    string
		pr        string
		id        string
	)
	cmd := &cobra.Command{
		Use:   "slice",
		Short: "Add or update a slice in the run record",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if !c.Flags().Changed("set") || setSlice <= 0 {
				return recordUsageMsg(env, "record:usage: slice requires positive --set <n>")
			}
			deps, err := parseIntList(dependsOn)
			if err != nil {
				return recordUsageErr(env, err)
			}
			ev := looppkg.RecordEvent{
				V:         looppkg.RecordVersion,
				At:        recordNow(env),
				Kind:      looppkg.KindSlice,
				ID:        id,
				Slice:     setSlice,
				Title:     title,
				DoneWhen:  doneWhen,
				Lane:      lane,
				DependsOn: deps,
				Status:    status,
				Commit:    commit,
				PR:        pr,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().IntVar(&setSlice, "set", 0, "slice number")
	cmd.Flags().StringVar(&title, "title", "", "slice title")
	cmd.Flags().StringVar(&doneWhen, "done-when", "", "slice done-when command")
	cmd.Flags().StringVar(&lane, "lane", "", "lane assigned to the slice")
	cmd.Flags().StringSliceVar(&dependsOn, "depends-on", nil, "prerequisite slice numbers")
	cmd.Flags().StringVar(&status, "status", "", "slice status (queued, working, done, blocked, stopped)")
	cmd.Flags().StringVar(&commit, "commit", "", "full full commit SHA or none")
	cmd.Flags().StringVar(&pr, "pr", "", "pull request URL or reference")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordLaneCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		name     string
		worktree string
		base     string
		owns     []string
		deny     []string
		status   string
		id       string
	)
	cmd := &cobra.Command{
		Use:   "lane",
		Short: "Add or update a lane and its path ownership",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if strings.TrimSpace(name) == "" {
				return recordUsageMsg(env, "record:usage: lane requires --name <lane>")
			}
			ev := looppkg.RecordEvent{
				V:        looppkg.RecordVersion,
				At:       recordNow(env),
				Kind:     looppkg.KindLane,
				ID:       id,
				Lane:     name,
				Worktree: worktree,
				Base:     base,
				Owns:     owns,
				Deny:     deny,
				Status:   status,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "lane name")
	cmd.Flags().StringVar(&worktree, "worktree", "", "lane worktree path")
	cmd.Flags().StringVar(&base, "base", "", "lane base full commit SHA")
	cmd.Flags().StringSliceVar(&owns, "owns", nil, "owned path globs")
	cmd.Flags().StringSliceVar(&deny, "deny", nil, "denied path globs")
	cmd.Flags().StringVar(&status, "status", "", "lane status (working, done, idle, blocked, stopped, removed, merged, parked)")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordDispatchCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		lane  string
		role  string
		model string
		block string
		cwd   string
		id    string
	)
	cmd := &cobra.Command{
		Use:   "dispatch",
		Short: "Record a worker block dispatch",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			ev := looppkg.RecordEvent{
				V:     looppkg.RecordVersion,
				At:    recordNow(env),
				Kind:  looppkg.KindDispatch,
				ID:    id,
				Lane:  lane,
				Role:  role,
				Model: model,
				Block: block,
				Cwd:   cwd,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().StringVar(&lane, "lane", "", "lane name")
	cmd.Flags().StringVar(&role, "role", "", "dispatched role")
	cmd.Flags().StringVar(&model, "model", "", "model identifier")
	cmd.Flags().StringVar(&block, "block", "", "block id")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordRoundCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		sliceNum int
		roundNum int
		role     string
		model    string
		verdict  string
		commit   string
		checks   []string
		evidence []string
		cost     int
		findings int
		lane     string
		block    string
		id       string
	)
	cmd := &cobra.Command{
		Use:   "round",
		Short: "Record a settled round with checks and verdict",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if !c.Flags().Changed("slice") || sliceNum <= 0 {
				return recordUsageMsg(env, "record:usage: round requires positive --slice <n>")
			}
			if !c.Flags().Changed("round") || roundNum <= 0 {
				return recordUsageMsg(env, "record:usage: round requires positive --round <n>")
			}
			rawChecks := append(append([]string(nil), checks...), evidence...)
			parsedChecks, err := parseRoundChecks(rawChecks)
			if err != nil {
				return recordUsageErr(env, err)
			}
			var costPtr *int
			if c.Flags().Changed("cost") {
				if cost < 0 {
					return recordUsageMsg(env, "record:usage: --cost cannot be negative")
				}
				v := cost
				costPtr = &v
			}
			var findingsPtr *int
			if c.Flags().Changed("findings") {
				if findings < 0 {
					return recordUsageMsg(env, "record:usage: --findings cannot be negative")
				}
				v := findings
				findingsPtr = &v
			}
			ev := looppkg.RecordEvent{
				V:        looppkg.RecordVersion,
				At:       recordNow(env),
				Kind:     looppkg.KindRound,
				ID:       id,
				Slice:    sliceNum,
				Round:    roundNum,
				Role:     role,
				Model:    model,
				Verdict:  verdict,
				Commit:   commit,
				Checks:   parsedChecks,
				Cost:     costPtr,
				Findings: findingsPtr,
				Lane:     lane,
				Block:    block,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().IntVar(&sliceNum, "slice", 0, "slice number")
	cmd.Flags().IntVar(&roundNum, "round", 0, "round number")
	cmd.Flags().StringVar(&role, "role", "", "round role (writer, fixer, verifier, reviewer, advisor)")
	cmd.Flags().StringVar(&model, "model", "", "model identifier")
	cmd.Flags().StringVar(&verdict, "verdict", "", "round verdict")
	cmd.Flags().StringVar(&commit, "commit", "", "full full commit SHA or none")
	cmd.Flags().StringArrayVar(&checks, "check", nil, "check entry '<command> => <exit>' (repeatable or '; '-separated)")
	cmd.Flags().StringArrayVar(&evidence, "evidence", nil, "alias for --check")
	cmd.Flags().IntVar(&cost, "cost", 0, "round token or dollar cost")
	cmd.Flags().IntVar(&findings, "findings", 0, "verifier or reviewer findings count; feeds the slice's no-progress bound")
	cmd.Flags().StringVar(&lane, "lane", "", "lane name (optional)")
	cmd.Flags().StringVar(&block, "block", "", "block id (optional)")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordNoteCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		text string
		by   string
		id   string
	)
	cmd := &cobra.Command{
		Use:   "note",
		Short: "Append a decision or handoff note",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			ev := looppkg.RecordEvent{
				V:    looppkg.RecordVersion,
				At:   recordNow(env),
				Kind: looppkg.KindNote,
				ID:   id,
				Text: text,
				By:   by,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().StringVar(&text, "text", "", "decision or handoff note text")
	cmd.Flags().StringVar(&by, "by", "", "optional lane/role attribution")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordDecisionCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		text     string
		topic    string
		by       string
		evidence string
		id       string
	)
	cmd := &cobra.Command{
		Use:   "decision",
		Short: "Record an active shared-context decision for the run",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			ev := looppkg.RecordEvent{
				V:        looppkg.RecordVersion,
				At:       recordNow(env),
				Kind:     looppkg.KindDecision,
				ID:       id,
				Topic:    topic,
				Text:     text,
				By:       by,
				Evidence: evidence,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().StringVar(&text, "text", "", "decision text")
	cmd.Flags().StringVar(&topic, "topic", "", "optional decision topic (for example workflow, interface, ruling)")
	cmd.Flags().StringVar(&by, "by", "", "who made the decision (owner, lead, advisor)")
	cmd.Flags().StringVar(&evidence, "evidence", "", "fact or evidence backing the decision (command, commit, ruling)")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordDistillCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		target   string
		text     string
		evidence string
		id       string
	)
	cmd := &cobra.Command{
		Use:   "distill",
		Short: "Record an upward distillation candidate for the outer loop",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			ev := looppkg.RecordEvent{
				V:        looppkg.RecordVersion,
				At:       recordNow(env),
				Kind:     looppkg.KindDistill,
				ID:       id,
				Target:   target,
				Text:     text,
				Evidence: evidence,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "promotion target (check|skill|pitfall|memory|adr|follow-up)")
	cmd.Flags().StringVar(&text, "text", "", "candidate lesson, rule, or follow-up")
	cmd.Flags().StringVar(&evidence, "evidence", "", "optional commit, round, or command evidence")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordBoundCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		sliceNum int
		gate     string
		fail     int
		max      int
		id       string
	)
	cmd := &cobra.Command{
		Use:   "bound",
		Short: "Record a gate failure count toward a slice bound",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if !c.Flags().Changed("slice") || sliceNum <= 0 {
				return recordUsageMsg(env, "record:usage: bound requires positive --slice <n>")
			}
			if !c.Flags().Changed("fail") || fail < 0 {
				return recordUsageMsg(env, "record:usage: bound requires non-negative --fail <n>")
			}
			if max <= 0 {
				return recordUsageMsg(env, "record:usage: bound requires positive --max <n>")
			}
			failVal := fail
			maxVal := max
			ev := looppkg.RecordEvent{
				V:     looppkg.RecordVersion,
				At:    recordNow(env),
				Kind:  looppkg.KindBound,
				ID:    id,
				Slice: sliceNum,
				Gate:  gate,
				Fail:  &failVal,
				Max:   &maxVal,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().IntVar(&sliceNum, "slice", 0, "slice number")
	cmd.Flags().StringVar(&gate, "gate", "", "gate command or name")
	cmd.Flags().IntVar(&fail, "fail", 0, "failure count")
	cmd.Flags().IntVar(&max, "max", 3, "maximum allowed failures")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordStopCommand(env *cli.Env, runSlug *string) *cobra.Command {
	var (
		bound  string
		proved string
		id     string
	)
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Record an intentional stop when a bound fired",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			ev := looppkg.RecordEvent{
				V:      looppkg.RecordVersion,
				At:     recordNow(env),
				Kind:   looppkg.KindStop,
				ID:     id,
				Bound:  bound,
				Proved: proved,
			}
			prepared, mdPath, err := appendAndRenderRecord(env, *runSlug, ev)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "recorded %s -> %s\n", prepared.ID, mdPath)
			return err
		},
	}
	cmd.Flags().StringVar(&bound, "bound", "", "bound that fired")
	cmd.Flags().StringVar(&proved, "proved", "", "what the stop proved")
	cmd.Flags().StringVar(&id, "id", "", "explicit event id")
	return cmd
}

func recordRenderCommand(env *cli.Env, runSlug *string) *cobra.Command {
	return &cobra.Command{
		Use:   "render",
		Short: "Render .tmp/<task>/run.md deterministically from run.jsonl",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			_, mdPath, events, err := requireRunLog(env, *runSlug)
			if err != nil {
				return err
			}
			rendered := looppkg.RenderRecordMarkdown(events)
			if err := os.WriteFile(mdPath, []byte(rendered), 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			_, err = fmt.Fprintf(env.Stdout, "rendered %s\n", mdPath)
			return err
		},
	}
}

func resolveRecordBase(env *cli.Env) (string, error) {
	if env != nil && env.RootDir != "" {
		abs, err := filepath.Abs(env.RootDir)
		if err != nil {
			return "", &cli.ExitError{Code: cli.ExitUsage, Err: err}
		}
		return abs, nil
	}
	if utaRoot := env.Getenv("UTA_ROOT"); utaRoot != "" {
		root, err := workstation.ValidateRoot(utaRoot)
		if err != nil {
			return "", &cli.ExitError{Code: cli.ExitUsage, Err: err}
		}
		return root, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	root, err := workstation.FindRootFrom(cwd)
	if err == nil {
		return root, nil
	}
	if errors.Is(err, workstation.ErrRootNotFound) {
		return cwd, nil
	}
	return "", &cli.ExitError{Code: cli.ExitUsage, Err: err}
}

func resolveRunFiles(env *cli.Env, runSlug string) (jsonlPath, mdPath string, err error) {
	if err := looppkg.ValidateRunSlug(runSlug); err != nil {
		return "", "", recordUsageErr(env, err)
	}
	base, err := resolveRecordBase(env)
	if err != nil {
		return "", "", err
	}
	jsonlPath, mdPath = looppkg.RecordPaths(base, runSlug)
	return jsonlPath, mdPath, nil
}

func requireRunLog(env *cli.Env, runSlug string) (jsonlPath, mdPath string, events []looppkg.RecordEvent, err error) {
	jsonlPath, mdPath, err = checkRunLogPresent(env, runSlug)
	if err != nil {
		return "", "", nil, err
	}
	events, err = looppkg.ReadRecordLog(jsonlPath)
	if err != nil {
		return "", "", nil, recordUsageErr(env, err)
	}
	return jsonlPath, mdPath, events, nil
}

func appendAndRenderRecord(env *cli.Env, runSlug string, ev looppkg.RecordEvent) (looppkg.RecordEvent, string, error) {
	jsonlPath, mdPath, err := checkRunLogPresent(env, runSlug)
	if err != nil {
		return looppkg.RecordEvent{}, "", err
	}
	all, prepared, err := looppkg.AppendRecordEvent(jsonlPath, ev)
	if err != nil {
		if errors.Is(err, looppkg.ErrDuplicateRecord) {
			fmt.Fprintf(env.Stderr, "record:duplicate: %v\n", err)
			return looppkg.RecordEvent{}, "", &cli.ExitError{Code: cli.ExitFail}
		}
		if errors.Is(err, looppkg.ErrInvalidRecord) {
			return looppkg.RecordEvent{}, "", recordUsageErr(env, err)
		}
		return looppkg.RecordEvent{}, "", &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	rendered := looppkg.RenderRecordMarkdown(all)
	if err := os.WriteFile(mdPath, []byte(rendered), 0o644); err != nil {
		return looppkg.RecordEvent{}, "", &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	return prepared, mdPath, nil
}

func checkRunLogPresent(env *cli.Env, runSlug string) (jsonlPath, mdPath string, err error) {
	jsonlPath, mdPath, err = resolveRunFiles(env, runSlug)
	if err != nil {
		return "", "", err
	}
	if _, statErr := os.Stat(jsonlPath); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			if _, mdErr := os.Stat(mdPath); mdErr == nil {
				fmt.Fprintf(env.Stderr, "record:no-log: %s exists without %s (hand-written run.md is not parsed; start new runs with `uta loop record init --run %s`)\n", mdPath, jsonlPath, runSlug)
				return "", "", &cli.ExitError{Code: cli.ExitUsage}
			}
			fmt.Fprintf(env.Stderr, "record:not-found: %s does not exist (run `uta loop record init --run %s`)\n", jsonlPath, runSlug)
			return "", "", &cli.ExitError{Code: cli.ExitUsage}
		}
		return "", "", &cli.ExitError{Code: cli.ExitFail, Err: statErr}
	}
	return jsonlPath, mdPath, nil
}

func recordNow(env *cli.Env) string {
	return env.Clock().UTC().Format(time.RFC3339)
}

func recordUsageMsg(env *cli.Env, msg string) error {
	fmt.Fprintln(env.Stderr, msg)
	return &cli.ExitError{Code: cli.ExitUsage}
}

func recordUsageErr(env *cli.Env, err error) error {
	return recordUsageMsg(env, fmt.Sprintf("record:invalid: %v", err))
}

func parseIntList(items []string) ([]int, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]int, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		v, err := strconv.Atoi(trimmed)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("depends-on value %q must be a positive integer", item)
		}
		out = append(out, v)
	}
	return out, nil
}

func parseRoundChecks(rawList []string) ([]looppkg.RecordCheck, error) {
	if len(rawList) == 0 {
		return nil, nil
	}
	out := []looppkg.RecordCheck{}
	sawNone := false
	for _, raw := range rawList {
		entries, errMsg := looppkg.ParseChecks(strings.TrimSpace(raw))
		if errMsg != "" {
			return nil, errors.New(errMsg)
		}
		if len(entries) == 0 {
			sawNone = true
			continue
		}
		for _, e := range entries {
			out = append(out, looppkg.RecordCheck{Cmd: e.Command, Exit: e.ExitCode})
		}
	}
	if sawNone && len(out) > 0 {
		return nil, errors.New("cannot mix 'none' with check entries")
	}
	return out, nil
}
