# `uta loop` Strict Blocks

Reference for workers, verifiers, and reviewers writing fenced blocks checked by `uta loop check` and `uta loop capture`.

## `checks:` and `gates:` syntax

Entries are `; `-separated on a single line (no `#` comments — an unquoted `#` at entry start or preceded by whitespace — and no trailing `;`; literal `#` inside commands or quotes is allowed):

- **Preferred:** `<command> => <exit>` where `<exit>` is an integer `0`–`3` (for example, `./bin/uta --help => 0; make check => 0`).
- **Legacy:** `<command> <exit>` (still accepted, except commands ending in `--flag <int>` such as `./bin/uta --help 0` are rejected by the flag-argument guard).
- **Empty:** `none` (valid only when the block's verdict does not require checks).

See [ADR 0004](decisions/0004-checks-entry-syntax.md) for why ` => ` is used.

## Writer `receipt` block

```receipt
changed: <paths, one line, or none>
checks: <command> => <exit code>; <command> => <exit code>
commit: <full commit sha or none>
verdict: done | progress | waiting | blocked
next: <the next round's goal, or none>
ask: <the one decision only a person can make, or none>
```

- When `verdict: done`, `commit` must exist and equal `HEAD`, and `checks` must be non-empty with all exit codes `0`.

## Verifier `report` block

```report
verdict: PASS | FAIL | UNPROVEN
checked-at: <full commit sha>
findings: <non-negative integer>
not-checked: <what was not checked, or none>
checks: <command> => <exit code>; <command> => <exit code>
finding: <path>:<line> — <what> — <fix>
```

- `checks:` is required when `verdict: PASS` (with at least one entry; `none` or omitted fails `uta loop check --report` with `check:pass-no-checks`).
- `checks:` is optional for `FAIL` and `UNPROVEN`, though validated with the same syntax when present.
- Repeat `finding:` once per finding (`0` times when `findings: 0`).

## Reviewer `review` block

```review
decision: APPROVE | REQUEST_CHANGES
head: <full commit sha>
gates: <command> => <exit code>; <command> => <exit code>
merged: yes | no
comment-url: <url or none>
```

## JSON files

A file whose whole content is one JSON object with `"kind": "receipt" | "report" | "review"` is read as the block of that kind, with the same keys, rules and error codes. It is meant for agents writing their result to a file rather than to a screen; nothing else may be in the file. Lists are arrays:

- `changed`: `["a.go", "b.go"]`; `checks` and `gates`: `["make check => 0"]` or `[{"command": "make check", "exit": 0}]`; an empty array is `none`.
- `findings` (report): an array of `{"path", "line", "what", "fix"}`; its length is the count, so omit `finding`.

```json
{"kind": "report", "verdict": "FAIL", "checked-at": "<sha>", "not-checked": "none",
 "checks": [{"command": "make check", "exit": 1}],
 "findings": [{"path": "a.go", "line": 12, "what": "nil map write", "fix": "init the map"}]}
```

A `RECEIPT: <path>` pointer to a JSON file works the same way in `capture`. On a screen, use the fenced block.

## Capture

`uta loop capture <target>` extracts fenced `receipt`, `report`, and `review` blocks. Resolution order:

1. If the terminal prints `RECEIPT: <path>`, `capture` reads that file first (failing with `capture:pointer-not-file` or missing-file if the pointer target is not a regular file).
2. Otherwise, `capture` extracts the last closed fenced block on screen.
3. If neither a `RECEIPT:` pointer nor a fenced block is on screen (for example when the opening fence scrolled off an alternate-screen TUI), `capture` looks up the run in play from `.tmp/<task>/blocks`, reads the newest `round-*.md` under `.tmp/<task>/loop/`, and prints `read <path>` before the block. If no run or `round-*.md` exists, it keeps the missing-block error.

## Opening checks: `host`, `lane`, and `dispatch`

- `uta loop host` reports the host (`rex` or `none`), the current checkout branch and commits behind `origin/main` (from `git rev-list --count HEAD..origin/main` against the local `origin/main` ref, never fetching implicitly), and a one-line `verdict:`.
- **What `unknown` means:** when offline, when `origin/main` does not exist locally, or when the checkout is a shallow clone, staleness cannot be measured; `host` prints `checkout: unknown` and `lane`/`dispatch` proceed without failing.
- **Refusal (`loop:stale-checkout`, exit `3`):** `uta loop lane` and `uta loop dispatch` refuse with `loop:stale-checkout` and exit `3` when the workstation root (or, for `lane --repo`, the vendor repository) is behind its local `origin/main`, printing `git merge --ff-only origin/main`.
- **Escape hatch (`--allow-stale`):** pass `--allow-stale` to `lane` or `dispatch` to proceed deliberately on a pinned or stale checkout; `uta` records an `allow-stale` event naming `--allow-stale` and the checkout commit in `.tmp/<task>/events`.
- **Dual-write on `dispatch`:** `uta loop dispatch --run <task>` always appends the started block to `.tmp/<task>/blocks`. When `.tmp/<task>/run.jsonl` already exists, `dispatch` also appends the `dispatch` event (block, lane, role, model, cwd, timestamp) to `run.jsonl` and re-renders `run.md` so `uta loop tick` sees the working block immediately. Runs without `run.jsonl` only write `blocks` without creating a store. If appending to `run.jsonl` fails while the block is already running, `dispatch` warns on stderr (`loop:dispatch-record-failed`) and still exits `0`.
- **Folder trust (`loop:trust-dialog`, exit `3`):** `claude` and `agy` open a per-directory folder-trust dialog before they report any status. `dispatch` accepts it on a recorded lane's cwd (`auto-trust`), and for any other cwd watches the first screen for `trustTimeout` (10 s). If the window ends with a dialog still on screen that nobody answered, `dispatch` prints the started line on stdout as usual, then `loop:trust-dialog <block-id>: <cli> asks to trust <cwd>; read it (uta loop read <block-id>), then answer with uta loop keys <block-id> down enter (claude) or enter (agy)` on stderr, and exits `3`. The block stays open and the dispatch stays recorded, because the agent did start. The window also ends early once the block reports a program status, since an agent reports one only after it is past the dialog. The launcher behind this (`rex run`, the trust window, waiting for the status to leave working, `rex capture`) lives in `internal/agent`, which the runner's host reviewers share.

## One heavy command at a time (`uta loop heavy -- <cmd>`)

`uta loop heavy -- make check` runs a command under an exclusive machine lock (`~/.local/state/uta/heavy.lock`), so two memory-hungry gates never run at once on one machine. The lock is a kernel write lock on the file, taken before the payload is written: a process that dies releases it, so a payload left by a dead holder never blocks anyone, and an empty payload is not a free lock.

- **Waiting (`--wait-timeout`, default `45m`):** when another live process holds the lock, `heavy` prints `heavy: waiting for pid <pid> (<command>, held since <iso>)` once on stderr, then retries every `500ms` and runs its command as soon as the lock frees. Lanes running gates therefore queue instead of failing, and no worker needs a retry loop of its own that would also retry a real failure.
- **Timeout (exit `3`):** when the wait passes `--wait-timeout`, `heavy` prints `heavy is held by pid <pid> since <iso>: <command>` and exits `3` (`ExitStop`) without running the command, so a wedged holder is reported rather than waited on forever.
- **Refusal (exit `3`, `--no-wait`):** `--no-wait` keeps the immediate refusal for a caller that would rather fail than queue.
- **Interrupt (exit `130`):** `ctrl-c` or `SIGTERM` while waiting exits `130` without taking the lock, so the holder keeps it and the gate did not start; while its command runs the same signal releases the lock and exits `130`.

## Waiting (`uta loop wait`)

`uta loop wait [--run <task>] [--timeout <seconds>]` subscribes to `rex events`, snapshots the watched working blocks, and returns when a turn ends, a block exits or closes, the board stalls, or `--timeout` fires.

- **Status grace (`5s`):** Any `program_status_changed` event into a non-working state (such as `idle`, `done`, `blocked`, or `error`) starts a `5s` grace timer on that block rather than returning immediately. Returning to `working` or `running` inside the grace cancels that block's timer; only a block still not working when its grace expires ends the wait (`<label>: <reason>`, exit `0`).
- **Immediate facts:** `block_closed` (`<label>: closed`) and `child_exited` (`<label>: exit <code>`) end the wait immediately without waiting the grace, because they are process or block facts rather than status flaps.
- **`STALL` (exit `3`):** When nothing is working at subscription time, `wait` waits one `5s` grace and snapshots the board again. Only a board with nothing working after that grace returns `STALL: nothing is working — settle the board instead of waiting` (exit `3`), so a restart gap after `uta loop send` does not trigger a false stall.
- **Paused on its own background task (`5s`):** An agent can end its turn while a task it started keeps running, so its status reads `done` while the work continues and the footer reads `bg 1 running · Shift↓` (measured from pi, 2026-12-08). A live block whose status is not working is therefore not finished evidence: `wait` and `board` capture its last lines, and one that shows that footer keeps counting as working — it is in the watcher set at snapshot, and a status grace that expires only buys another look instead of ending the wait. The board shows it as `pi:done (bg task running)`. Only the last three lines of a capture can prove this, because a transcript line can quote the same words.
- **Check-in timeout:** `--timeout` (default `180` seconds) prints `timeout: a check-in — read the board, then wait again` and exits `0`.
- **Folder trust (`loop:trust-dialog`, exit `3`):** A watched block that has no program status yet is an agent sitting on its folder-trust dialog, which it never reports. Before waiting, `wait` captures the screen of each such block once; if one shows a claude or agy trust dialog, `wait` returns at once with the same `loop:trust-dialog` line as `dispatch` (on stdout, where `wait` reports its result) and exits `3`, instead of waiting out `--timeout` on a block that cannot move.

### Waiting on one block (`uta loop wait <block-id>`, `uta loop bg --wait`)

`uta loop wait <block-id>` waits for that block's command to exit instead of watching a run. It prints the last 20 lines of the block's screen, then closes the block, so no window is left behind on any exit. A passing block prints `<id> exited 0; block closed`. A failing one writes its **full** screen to `<workstation root>/.tmp/loop/gates/<block-id>.log`, closes the block, and prints `<id> exited <n>; block closed; screen saved to <path>` on stderr; the caller already has the exit code and the tail, so the file holds the rest without a finished window on the owner's screen. Either way the exit code is the command's own, as `uta loop heavy` does. When the screen cannot be captured or the file cannot be written, the block stays open and stderr says why (`block kept open: <reason>`), because the file is then the only copy of the evidence. It takes neither `--run` nor `--timeout` (exit `2`). `uta loop bg --wait -- <cmd>` starts the block and does the same, so a gate is one command: `uta loop bg --wait --name check -- make check`.

The gate log lives under the workstation root (`--root`/`UTA_ROOT`, else the nearest root found from the working directory), never under a home directory or `/tmp`, so a run's evidence sits beside its other records and `prune` never has to reason about it.

When the block runs an interactive agent, its command never exits, so `uta loop wait <block-id>` also polls the block's program status every `5s` and ends once the agent's turn is over (not `working` or `running`, and no background task of its own in the footer). It then prints `<id>: <app>:<state>`, exits `0` and leaves the block open, because the session can still take a `send`. To watch several lanes, use `uta loop wait --run <task>`.

The exit code comes from the block's process record, not from `rex wait`'s own status: in rex 1.0.1, `rex wait` also returns the child's status, but uses `1` for a block that closed before reporting and `3` for a target it cannot find, which a caller cannot tell from a real exit code.

## Closing a run

A block's program exits, but an interactive agent never exits by itself, and a `--keep-open` block stays after its program exits so its exit code can still be read. So closing is the lead's job, and these verbs do it from the run's own records instead of an id or an absolute path read off the board.

### `uta loop kill <block> [--run <task>]`

Closes one block by name on the rex board (`uta loop kill r2-w1`). With `--run <task>` it then resolves the block against `.tmp/<task>/blocks` and appends a `close` event to `.tmp/<task>/run.jsonl`, so `uta loop tick` stops listing it as a working block instead of trusting a board the lead has already emptied. The event names the resolved block id (`block:1`), not the label typed on the command line.

With `--run`, a block rex no longer has (`rex block close` exits `3`, not found) is already closed: `kill` says so on stderr, appends the `close` event and exits `0`, so a block closed some other way stops being listed as working. Without `--run` it only closes the block, exactly as before, and a missing block is still an error. It appends nothing when the task has no `run.jsonl` (no store is created), and if the append fails it warns on stderr (`loop:kill-record-failed`) and still exits `0`, because the block is already closed. A malformed `--run` slug exits `2` before the block is touched.

### `uta loop prune --run <task> | --session [--apply]`

Closes the blocks this run started that are no longer working. It reads `.tmp/<task>/blocks` and the rex board, and closes only recorded blocks whose program has exited or whose status is `done`, `idle` or `finished`.

`uta loop bg` without `--run` first looks for a run that dispatched the calling block (a `.tmp/<run>/blocks` line for `REX_BLOCK` with a role other than `bg`) and joins it, so a worker's gate is on the lead's `board --run` and `prune --run` without the worker passing `--run`. Otherwise it records its block under the session of the calling block, in `.tmp/session-<REX_BLOCK>/blocks`. `--session` prunes that ledger instead of a run's, so a session can close every finished gate block it started. Pass exactly one of `--run` and `--session` (otherwise exit `2`).

It prints one line per block, `<id> <label> <state>`, then the count: `would close <n> (pass --apply to close)` in the default dry run, or `closed <n>` with `--apply`. A run with no records or nothing settled prints `nothing to close`. It exits 0 when it closed something or had nothing to close, and 2 on a usage error or a rex failure.

With `--run`, a live block whose run-log `dispatch` event is younger than **2 minutes** is listed as `skipped (dispatched <n>s ago)` and left open. A fresh block reports no program status until its agent's first one, so it reads as settled while it is only starting; the age comes from the block's `dispatch` event in `.tmp/<task>/run.jsonl`, and a block whose status is already `finished` is not held back. A skipped row is printed but never counted in the `closed`/`would close` line. `--session` has no run log, so it holds nothing back.

With `--run`, every block `prune --apply` closes also appends a `close` event to `.tmp/<task>/run.jsonl`, through the same helper `kill --run` uses, so `uta loop tick` stops listing the block instead of trusting a board prune has already emptied. The event is written as each close succeeds, so a close that fails part-way leaves the log naming exactly what was closed.

It never closes:

- the lead's own block (`REX_BLOCK`),
- a block recorded with role `lead`,
- a block in a working state: `working`, `running`, `blocked`, `error`, or a block with no status yet,
- with `--run`, a live block the run dispatched less than 2 minutes ago (`skipped (dispatched <n>s ago)`),
- a window this run did not open: a block whose id is not in `.tmp/<task>/blocks`, or that is not a rex terminal block.

### `uta loop lane --remove <task> <lane> [--force]`

`uta loop lane` records every worktree it creates—both workstation-root lanes (recorded with repo `.`) and `--repo` vendor lanes (recorded with the vendor repo path)—in `.tmp/<task>/lanes` (`<worktree>\t<repo>`), so both `dispatch` folder-trust handling and `lane --remove` work uniformly. `lane --remove` reads `.tmp/<task>/lanes` (keeping support for legacy single-path lines, treated as root lanes) so no path is typed by hand, and checks the lane's branch before removing anything.

It refuses with a `lane:` code and exit 1 when the path is not the recorded one (`lane:not-recorded`), the worktree is gone (`lane:missing`), the lane's branch `task/<task>-<lane>` is not merged into `main` or `origin/main` (`lane:unmerged`), or git will not remove a worktree with uncommitted changes (`lane:remove-failed`). `--force` overrides the merge check, and says so on the line it prints: `removed: <path> (forced, not merged into main, branch <branch> kept)`. It also passes `--force` to git, so uncommitted changes in that worktree are discarded.

The branch is kept; deleting it is the owner's or the lead's call.

## Verification

Run `make check`, which executes `go test -race ./...`; the loop's table and CLI tests live in `internal/loop` and `internal/feature/loop`.
