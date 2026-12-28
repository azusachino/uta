# uta Design

How uta is put together: the layout, the seams that keep it testable, and what each command group does.

## Goal

`uta` is a personal Go CLI toolset for everyday command-line needs, growing feature by feature. A command group is added when the work it does is worth having in one binary.

## Architecture

Go 1.27 pinned in `.mise.toml`, `cmd/` + `internal/`, a `Makefile` with `check`, `fmt`, `fmt-check`, `test`, `build`, and `install`, and mature Go libraries per [ADR 0003](decisions/0003-prefer-mature-libraries.md).

```text
cmd/uta/main.go            os.Exit(app.Run(ctx, os.Args[1:], stdin, stdout, stderr))
internal/app/               root command, global flags, registry.go: single list of features
internal/cli/               Env (stdio, Runner, workstation root, clock), ExitError codes, output helpers
internal/sys/               Runner interface over os/exec (context, timeouts) and FakeRunner for tests
internal/workstation/       root discovery (UTA_ROOT, else walk up to platform.toml), catalog (platform.toml)
internal/gitx/              thin git client over sys.Runner
internal/table/             column-aligned table rendering (text/tabwriter), shared by loop and repo
internal/tui/               the interaction opt-in (UTA_INTERACTIVE), terminal detection, NO_COLOR,
                            and the surfaces themselves: chrome, picker, confirm, pager, progress
internal/rex/               thin rex client over sys.Runner (planned)
internal/feature/<group>/   one package per command group: func Command(env *cli.Env) *cobra.Command
```

### Seams and invariants

- **Feature registry seam:** each command group lives in `internal/feature/<group>/` and is added as one entry in `internal/app/registry.go`. Features import `cli`, `sys`, `workstation`, and shared client packages. A feature never imports `app` or another feature; shared logic moves down into an `internal/` library package.
- **Side effects through `cli.Env`:** commands read stdin, write stdout/stderr, execute processes via `env.Runner`, and read time via `env.Clock()`. Only workstation features call `Env.Root()`; a general feature must work without a workstation. Tests inject `sys.FakeRunner`, buffers, and fixed clocks with no global state.
- **Interaction through `internal/tui`:** a surface that prompts is reached by its own flag and only runs when `UTA_INTERACTIVE` is set and stdin and stdout are terminals; `tui.IsTerminal` is the one terminal probe, `cli.Env.TerminalFn` is its test seam, and the surfaces built on it (board, picker, confirmation, pager, progress) and the rules they follow — decline exits `3` with no mutation, quitting cancels nothing — are [decision 0009](decisions/0009-interactive-surfaces-are-opted-into.md).
- **Exit codes:**
  - `0`: ok
  - `1`: check or command failure
  - `2`: usage or environment error (Cobra parse/arg failures, missing `platform.toml`)
  - `3`: domain stop (held lock, autoloop `STALL`)
- **Output:** human tables/lines by default; `--json` wherever the TS tool had it, preserving JSON shape.
- **Configuration:** uta reads two files of its own, `uta.toml` (sites, the shared toolchain, skill owners) and `runner.toml` (the runner), from `$XDG_CONFIG_HOME/uta/` (default `~/.config/uta/`) and then `<root>/.config/uta/`, decoding both layers into one value so the root file overrides per key; each file is strict about unknown keys ([configuration](../README.md#configuration), [decision 0006](decisions/0006-configuration-files.md)). The workspace catalog stays in `platform.toml` and the agent skills in `.agents/`. uta writes no configuration; its own state lives in `~/.local/state/uta`.

### Network commands

Every command that waits on another machine carries a ceiling, because a stalled ssh handshake, a DNS hole or a credential prompt prints nothing and never returns.

| Kind | Default | Verbs |
| --- | --- | --- |
| request | 2m | one `gh` call, a fetch, a pull, one boundary verb under the runner |
| transfer | 10m | a clone, a push, a source clone from `uta skills` |

- `UTA_NET_TIMEOUT` overrides both, as a Go duration (`90s`, `20m`); `0` leaves them unbounded, and an unreadable value is a usage error rather than a silent return to the default.
- `sys.NetworkCeiling` is the one resolver; `gate.Request`/`gate.Transfer`, the repo git runner and the runner's `gh` client are its callers, so a new network seam has one place to reach for.
- Local commands stay unbounded: a slow tree is still work in progress, and only the other end of a socket can wait forever.
- A timeout is reported as one (`failed: pull: timed out`, `timed out after 2m0s`), and a killed clone's wreckage is removed when it holds `.git`.
- Killing the command is not enough: `git` hands its pipes to `ssh`, so the kill can leave a child writing to them and block `sys.ExecRunner` past the deadline. A bounded command therefore also carries `WaitDelay`, which closes those pipes and returns.

## Command groups

| Group | Verbs |
| --- | --- |
| `uta version` | build version, commit, Go version (`--json`) |
| `uta host` | which machine this checkout runs on, from the `[host.*]` table (`--json`); `uta host is <machine>` exits 0/1/2 |
| `uta completion` | shell completion scripts (via Cobra) |
| `uta loop` | autoloop checks, board (`--live`), packet, run record and rex verbs ([block spec](loop.md)) |
| `uta policy` | `check <action> --repo <name>`: allow, ask or deny, by rule |
| `uta git` | non-destructive git verbs only: `status`, `push` (policy- and secret-gated) |
| `uta pr` | `open`, `merge` (policy-gated, SHA-pinned, cross-review verdict) |
| `uta runner` | `once`, `start`, `status`: the GitHub-labelled run loop |
| `uta repo` | `ls`, `status`, `sync`, `forall`, `context` (`--pick` on the selectors), `worktrees`, `refs` |
| `uta kb` | `check`, `fix`, `sync-indexes`, `index`, `style` |
| `uta skills` | skill sync: pins from `platform.toml`, owners from `uta.toml` |
| `uta toolchain` | toolchain pin checks |
| `uta site` | `check`, `e2e`, `e2e-install`, `preview`, `preview-stop` |
| `uta trilium` | `search`, `note get|create|update|append`, `day append`, `import`, `export` over ETAPI; stored HTML is explicit with `--html` and `--markdown` renders; content writes read back for verification |
| `uta scratch` | move `.tmp/` entries idle for `--days` to the OS Trash (`--dry-run`) |

`uta kb style [paths...]` is the one verb that also runs outside this workstation:

- Checks that prose never wraps a sentence onto the next line.
- `--fix` joins wrapped sentences in place.
- `--changed` limits the check to the Markdown git reports as changed, so a repo
  can ratchet new writing without reformatting its history.
- Paths resolve against the workstation root; by default it checks `docs/`.

The rule behind it: one statement per line, and a sentence never wraps onto the next one.

## Runner

`uta runner` polls the issue queue, claims a run, and carries it through lane, gate
and landing. Every decision is a rule over `runner.jsonl`; the model only writes code
inside a container.

```text
<state-dir>/runs/<repo>-<issue>-<event>/runner.jsonl   the record; replay is the state
<state-dir>/runs/<...>/work/<repo>/                   lane checkout (origin -> mirror, lane-writable)
<state-dir>/runs/<...>/host-repo/<repo>/              the runner's own copy: every host git step, never mounted
<state-dir>/runs/<...>/bundle/lane.bundle              the lane's commits, exported in a container
<state-dir>/runs/<...>/{warmup,gate}/                  throwaway warmup copy, clean gate clone
<state-dir>/runs/<...>/git/{config,hooks}/            clean read-only mounts over the lane .git
<state-dir>/runs/<...>/{step,bundle,gate}.cid, gate.log  orphan cleanup and the previous gate output
<state-dir>/runs/<...>/review/                         the reviewer's snapshot: diff.patch, issue.md, gate.log
<state-dir>/runs/<...>/verdict.json                    the cross-family verdict `uta pr merge` re-reads
<state-dir>/mirrors/<repo>.git                        bare mirror the lane and gate clone from
```

- **Queue.** An issue starts a run only when its newest unpaired `run*` label was
  added by the login `runner.toml`'s `start_actor` names, the author is on the
  allowlist, and no `running`, `done` or `blocked` label is present. The tier is
  the strictest of `run`, `run:review`, `run:pr-only` and the repo's
  `review_tier`; the title and body are snapshotted at claim time, so a later edit
  cannot reach the lane.
- **Lane.** One `podman` container runs `pi -p --no-session --mode json
  --no-extensions`, mounted the lane checkout, a read-only `models.json`, the
  read-only `mise` cache, per-repo dependency caches, and a clean read-only
  `.git/config` with no remote. The lane may only commit. A fixer round starts
  from a fresh clone of the runner's own copy, so the lane never inherits a tree
  an earlier lane wrote.
- **Export.** The lane's commits leave the lane checkout in a second container:
  no network, no credential, `work/` read-only at `/workspace`, and
  `git bundle create /out/lane.bundle HEAD`. A `.git/commondir`, a
  `core.fsmonitor` or a `pre-push` hook the lane planted therefore executes there
  and never on the host. The host then fetches that bundle into its own copy and
  never runs `git` inside `work/` again.
- **Gate.** A fresh clone of the runner's own copy at the lane's exact commit runs
  `gate_cmd` with `--network=none`, and must leave the tree clean. The verdict is
  recorded with the run's resolved tier.
- **Review.** A cross-review run picks the first `runner-reviewer` route outside the
  families the run already used, snapshots the diff against the base ref the mirror
  gave the runner's own copy, the claimed issue and the gate log into `review/`,
  and runs the reviewer read-only: `pi` in a container mounting only that snapshot
  with `--tools read`, or `claude`/`agy` on the host as an interactive reviewer in a
  rex block (never `-p`): `claude` keeps only `Read,Grep,Glob`, runs
  `--strict-mcp-config` and `--permission-mode auto`, and `agy` runs `--mode plan`.
  The runner starts it with the launcher `uta loop dispatch` uses
  (`internal/agent`): `rex run` labelled `<run>-review` in `review/`, the first
  screen watched for a folder-trust dialog, the turn over when the block's program
  status leaves working. The runner accepts the trust dialog only because `review/`
  is a directory it created under its own state dir; a dialog on any other directory
  stops the step with `loop:trust-dialog`. At `lane_timeout` it sends Escape, closes
  the block and records `timed out after <duration>`. Host reviewers run on
  subscriptions and record no tokens, so `daily_token_cap` bounds gateway spend only.
  The reviewer must answer a JSON verdict as its final message, which the runner
  reads with `rex capture` before it closes the block, and the last verdict object
  on screen is the answer, so a quoted
  `{"verdict":"pass"}` in the diff cannot approve; anything unparseable is a
  rejection, never a pass. `verdict.json` and a `verdict` event record the answer.
- **Landing.** `uta git push`, `uta pr open` and `uta pr merge` run against the
  runner's own copy — uta's own verbs, so the policy is read in one place and a
  refusal is the owner's packet. A push that touches `.github/**` is refused and
  waits for the owner, because a workflow file decides what every check runs. A
  cross-review run hands `--verdict-file` to the merge guard, which re-reads the
  reviewer's family and the exact head SHA; the runner also hands its tier as a
  run label, and the merge guard unions the pull request's own paths and the
  issue's own labels with whatever the caller passed, so a caller can add
  strictness and never remove it.
- **Bounds.** `max_concurrent`, `max_concurrent_per_repo`, `max_fix_rounds`, and the
  daily run and token caps are enforced before any work starts, plus route
  cooldowns on a 429.
- **Knobs.** Everything the runner is told about this machine is a key in
  `runner.toml` ([configuration](../README.md#configuration)): its image, cache and
  mirror roots, the bounds, `start_actor`, `git_email`, `[gateway]` and the per-repo
  policy. `--state-dir` (default `~/.local/state/uta`) moves the run records and
  `--config` names one `runner.toml` instead of the two layers. `UTA_RUNNER_MODELS`
  is the read-only `models.json` a lane mounts, and `UTA_RUNNER_AUTHORS` adds issue
  authors beyond `start_actor`, comma separated. The landing verbs run as the pinned
  uta binary with `UTA_ROOT` set to the workstation root.

## Behaviour notes

- `uta scratch` sweeps the scratch area of the workstation in scope: `--root`/`UTA_ROOT`, else the nearest `platform.toml` above the working directory, else the enclosing git checkout's `.tmp/`.
- `uta repo worktrees` reads the root's directory tree (`vendor/`, `refs/`, `.worktrees/`), not `platform.toml`: a worktree can exist for a checkout the catalog has not listed yet, and a prune must see it.
