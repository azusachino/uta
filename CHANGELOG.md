# Changelog

Notable changes to uta, newest first. The shape follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and versions follow [SemVer](https://semver.org/); each entry says what changed and why.

## [Unreleased]

### Added

- **`uta trilium` treats stored HTML as an explicit content mode.** Trilium stores text notes as HTML, so `note get` now accepts `--html` as the clear alias for `--raw`, `day append` accepts `--html` to append an HTML fragment instead of rendering Markdown, and `note create`, `note update` and `note append` accept `--html` to state that their input is stored HTML exactly as given. On the note write verbs HTML remains the default and `--html` and `--markdown` cannot be combined; `day append` still renders Markdown by default. Every write keeps the existing read-back verification.

### Fixed

- **`uta loop wait <block-id>` ends when an agent's turn ends.** It waited only for the block's command to exit, and an interactive agent never exits, so a lead waiting on a finished `pi` lane hung until the owner stepped in (measured 2026-12-28). When the block reports a program status, the wait now also ends once that turn is over and no background task of its own still runs: it prints `<id>: <app>:<state>`, exits `0` and leaves the block open. A block without a status, such as a gate, is waited on as before.

## 0.6.1 — 2026-12-28

### Added

- **`uta trilium` reads and writes TriliumNext notes through ETAPI.** `search` runs Trilium's query language with `--limit` and `--parent` (`--json`); `note get` prints a note's metadata and readable text (`--raw`, `--json`); `note create` adds a text note under a parent; `note update` replaces stored content, refusing empty input unless `--allow-empty`; and `note append` adds content without replacing it. `day append` gets or creates a date-addressed day note and appends a timestamped entry; `import` sends a ZIP archive into a parent note; `export` pulls a subtree ZIP in `html`, `markdown` (default) or `share`, to stdout or `-o`. Every content write is verified by reading the note back. Content input comes from `--file` or stdin, sent as stored content unless `--markdown` renders it to the HTML Trilium stores. The instance comes from `[trilium] url` in `uta.toml`; the token is read from the environment variable named by `[trilium] token_env` (default `TRILIUM_API_TOKEN`), and an unset variable sends no `Authorization` header so an authentication-disabled instance works. ETAPI calls carry the shared network ceiling (`UTA_NET_TIMEOUT`). Markdown rendering uses `github.com/yuin/goldmark`; HTML-to-text uses `golang.org/x/net/html` ([decision 0003](docs/decisions/0003-prefer-mature-libraries.md)).

### Changed

- **`uta loop heavy` waits its turn instead of failing a gate.** When another live process held the lock, `heavy` printed `heavy is held by pid …` and exited `3` at once, so four lanes running gates collected exit `3` again and again, one verifier spent twenty minutes hand-polling another worker's pid, and one writer wrapped its gate in its own retry loop that also retried a real failure for forty minutes (measured 2026-12-14 in run `iroha-improve`). `heavy` now prints `heavy: waiting for pid <pid> (<command>, held since <iso>)` once on stderr, retries every `500ms`, and runs as soon as the lock frees — one queue replaces every worker's retry loop. `--wait-timeout` (default `45m`) bounds the wait and then exits `3` with the holder named, `--no-wait` keeps the immediate exit `3` for a caller that wants it, and `ctrl-c`/`SIGTERM` while waiting exits `130` without taking the lock. A holder that dies still releases the kernel lock, so a stale payload never makes a caller wait.

### Fixed

- **`uta host` recognises a machine whose hostname carries a DNS domain.** macOS prints the tailnet FQDN (`harus-macbookpro.talpidae-beta.ts.net`) when `HostName` is unset, and the catalog keys on the short label, so the box answered `machine: unknown` on itself. `uta host` now falls back to the label before the first dot when the exact hostname is not in `[host.*]`, and `uta host is <machine>` accepts either the full hostname or the catalog name. An exact match still wins, and a dotted name with no catalog entry still warns `host:unknown-machine`.

- **A host review that mentions a rate limit keeps its verdict.** The runner searched the reviewer's whole screen for words such as `quota` and `429`, so a review about either was dropped and its route cooled. A real answer from a turn that ended cleanly now wins.
- **A lane that makes no commit no longer loses its explanation.** The reply is kept in `<run_dir>/lane-reply.md` (mode `0600`, never posted to GitHub), the stop reason names pi's stop reason when it is not `stop`, and the lane prompt asks for a report when the issue or environment is broken.
- **The runner's log lines reach stderr.** `uta runner` never set the daemon's logger, so failures such as an unfinished GitHub claim were silent.
- **A failing gate closes its block and keeps its screen as a file.** `uta loop bg --wait` and `uta loop wait <block-id>` closed a passing block but left a failing one open with `block kept open: uta loop read …`, so every red gate in a run left a finished window on the owner's screen until the lead pruned it (one run tick closed nine). A non-zero exit now writes the block's full screen to `<workstation root>/.tmp/loop/gates/<block-id>.log`, closes the block, prints `<id> exited <n>; block closed; screen saved to <path>` on stderr, and still returns the command's own exit code; the caller already had the tail, so the file holds the rest. A capture or write that fails keeps the block open and says why, because the file would have been the only copy.
- **`prune --apply` no longer closes a worker that has just started.** A run that dispatched a block and pruned seconds later closed it while it was still idle, before its agent reported any status (measured 2026-12-14: the lead's `prune --run … --apply` closed the fresh pi block of the first round): an idle fresh block looks settled although it is only starting. With `--run`, a live block whose run-log `dispatch` event is younger than 2 minutes is now listed as `skipped (dispatched <n>s ago)` and left open; a block whose status is already `finished` is not held back.
- **`prune --run --apply` records what it closed.** Each closed block now appends a `close` event to `.tmp/<task>/run.jsonl`, through the same helper `kill --run` uses, so `tick` stops listing a block the prune emptied from the board and the log names exactly what was closed when a close fails part-way.

## 0.6.0 — 2026-12-11

### Changed

- **A slice stops when it stops improving, not after six writer rounds** ([#29](https://github.com/azusachino/uta/issues/29), [decision 0010](docs/decisions/0010-progress-bound-replaces-the-round-cap.md)). `uta loop record round --findings <n>` records the verifier's findings count, and `tick` reports a per-slice `no progress k/2` bound: a round that does not beat the slice's best findings count adds one, a new best resets it. The derived `writer rounds used/6` bound is gone, because a fixed count cannot tell a converging slice from one going in circles. `tick --json` keeps its shape; its `bounds` carry `no progress` entries instead of `writer rounds` ones.

### Fixed

- **A worker's gate block joins the lead's run** ([#29](https://github.com/azusachino/uta/issues/29)). `uta loop bg` without `--run`, called from a block a run dispatched, records the block under that run, so `board --run` and `prune --run` see it. Before, it went to the worker's session ledger, and a run's failing gates stayed open after the run stopped.
- **`kill --run` settles a block rex already closed** ([#29](https://github.com/azusachino/uta/issues/29)). When `rex block close` answers not found (exit `3`), `kill --run` records the `close` event and exits `0` instead of failing before the record, so `tick` stops listing the block as working. Without `--run` a missing block is still an error.

- **A dispatch to a signed-out CLI is refused before a block starts** ([#4](https://github.com/azusachino/uta/issues/4)). `uta loop dispatch` probes the template's CLI first — `claude auth status`, `pi auth check --model … --no-refresh`, or agy's token file confirmed by `agy usage` — and refuses with `loop:signed-out <cli>` and exit `3` only on the measured signed-out answer, so an unsigned CLI is reported at dispatch instead of on a screen nobody is watching. A probe that fails any other way never blocks a dispatch.
- **A reviewer from the writer's own family is refused** ([#7](https://github.com/azusachino/uta/issues/7)). A role template may declare `reviews: <role>,…`; dispatch then refuses the reviewer when it and an already-dispatched reviewed role resolve to the same family (via `FamilyForModel`, then the CLI's fixed family), instead of recording a same-family verdict. Unknown families never refuse.

## 0.5.2 — 2026-12-10

### Fixed

- **One failed rex call no longer makes a working lane vanish** ([#9](https://github.com/azusachino/uta/issues/9)). `board` and `wait` retry a `block process` or `program_status` call once, and if it fails again the block stays on the board with state `unknown` instead of being dropped. Unknown counts as working, so a transient error cannot end a wait or report a running lane as gone.
- **The heavy lock is a kernel lock, taken before the payload is written** ([#10](https://github.com/azusachino/uta/issues/10)). `uta loop heavy` created the lock by checking and then writing, so two callers could both see a free lock and both run their command, and a second caller could read the file while it was still empty and treat that as free. The lock is now a non-blocking kernel write lock on the file, taken before anything is written, so a dead process leaves no lock to parse or clear and an empty payload still excludes; a holder that never wrote a payload is reported as `unknown holder` rather than as free. The payload is replaced only while the lock is held, release is idempotent so a second unlock cannot hit a reused file descriptor, and exclusion is proved with a second process, which is how the command runs.
- **A dispatch the template cannot run is refused** ([#3](https://github.com/azusachino/uta/issues/3), [#6](https://github.com/azusachino/uta/issues/6)). `--model` swaps a value, not a CLI, so a model from another family is refused with the reason instead of failing later inside a rex block (`claude` is the only CLI with a fixed family; `agy` and `pi` route to several vendors, so they are left alone). A `claude` template whose command ends in a list option (`--allowedTools`/`--disallowedTools` and their kebab-case aliases, `--tools`, `--mcp-config`, `--betas`, `--add-dir`) is refused, because the prompt appended after its values becomes another value; `agy` and `pi` are unaffected, their first-message flag ends the list itself.
- **A relative receipt pointer no longer resolves in the lead's checkout** ([#8](https://github.com/azusachino/uta/issues/8)). When the pane's directory cannot be read, `uta loop capture` reports `capture:cwd-unknown` and exits `1` instead of reading a same-named file from the caller's own directory; an absolute pointer still resolves without it.
- **`uta kb style --changed` leaves an installed skill's prose to its upstream** ([#18](https://github.com/azusachino/uta/issues/18)). Files under `.agents/skills/<name>/` are skipped for every skill `platform.toml` does not list in `[skills] local`, so a refresh of an upstream skill no longer fails the changed-only gate, and `--fix` cannot rewrite the next refresh away. Local skills are still checked.

### Changed

- **The dispatch test pins the launched argv** ([#11](https://github.com/azusachino/uta/issues/11)). It asserts the expanded role body, the task and the first-message flag are in the command rex starts, so dropping the expansion or the separator now fails the test.

## 0.5.1 — 2026-12-10

### Changed

- **The progress bar shows a percentage, and it is the shared surface it claimed to be.** `uta repo sync` and `uta repo refs` now read `[####----] 9/37 · 24%` with the filled cells and the counts styled from `internal/tui`'s chrome, so the 0.5.0 note about moving progress behind one seam finally has something to look at. `NO_COLOR` and a redirected stderr keep the plain frame, and a redirected stream still draws nothing at all.

## 0.5.0 — 2026-12-10

### Added

- **`--pick` chooses a catalog entry from a filterable list.** `uta repo context`, `forall` and `sync` accept `--pick` when `UTA_INTERACTIVE=1` and both streams are terminals: typing starts the filter, `enter` takes the highlighted row (an entry, or a group, which scopes the verb as `-g` would), and `esc` closes with exit `3` and no work done. Without the opt-in the flag is a usage error naming what it needs, so an agent's block is refused rather than left waiting on a prompt. The flag is never implied: a missing name still means the whole catalog, which is why the picker needed a flag of its own.
- **`uta loop read --page` scrolls a capture.** With `UTA_INTERACTIVE=1` and both streams on a terminal, a block's captured screen opens in a pager: arrows, page keys, `g`/`G` for the ends, `/` to jump to the next matching line, `q` to quit. Without the flag the capture is printed exactly as before, so receipts and scripts keep their byte-for-byte output.
- **Destructive applies ask first.** `uta repo worktrees --prune --apply` lists what would go and `uta loop prune --apply` lists the blocks, then ask `y/N`, where only `y` accepts: `enter`, `n`, `esc`, `ctrl+c` and any unrelated key all decline, and a decline exits `3` having changed nothing. The question appears only when `UTA_INTERACTIVE=1` and both streams are terminals, so a script or an agent's block keeps today's non-interactive run ([decision 0009](docs/decisions/0009-interactive-surfaces-are-opted-into.md)).
- **`uta loop board --live` keeps the board on screen.** With `UTA_INTERACTIVE=1` and both streams on a terminal, the board refreshes every `--interval` (2s) until `q`, with `r` to read now; the frame is `RenderBoard`'s own output, so the live view and the printed table cannot drift apart. A stray diagnostic is discarded in this mode rather than printed through the redraw, and `REX_BLOCK` is now read through `cli.Env` so a test can pin which block the board excludes. Without the opt-in or a terminal — including an agent's rex block once the variable is exported — `--live` prints the board once and exits.
- **An interactive layer is opted into, and one rule decides it.** `internal/tui` reads `UTA_INTERACTIVE` through `cli.Env`, requires stdin and stdout to be terminals, and owns the single terminal probe the repo progress bar now uses; the probe asks the terminal layer rather than reading a file mode, so `/dev/null` is not mistaken for a prompt surface. Future surfaces follow the rules in [decision 0009](docs/decisions/0009-interactive-surfaces-are-opted-into.md): reached by their own flag, a declined confirmation exits `3` without mutating, quitting never cancels a mutation. Nothing prompts today: the package is the gate the coming surfaces share.

### Changed

- **Interactive surfaces share one look.** `internal/tui.Chrome` styles a title, a lane's state word and a key-bar footer from one palette, so the live board, the picker, a confirmation and the pager read as one tool. It stays byte-identical plain text under `NO_COLOR` or on a redirected stream, and long lines are cut to the terminal width in screen columns, so a narrow pane truncates instead of wrapping a table.

- **Progress is one renderer, not a copy per verb.** `uta repo sync` and `uta repo refs` now draw their bar through `internal/tui` (`Progress.Step`/`Done`) instead of a private pair of helpers, so the next surface that shows work has one place to grow; the bar is unchanged on a terminal, writes nothing to a redirected stream, and `0`-entry or over-counted runs clamp instead of dividing by zero.
- **The repo progress bar uses the shared terminal probe.** `uta repo sync` and `uta repo refs` no longer carry a private file-mode check, so a character device such as `/dev/null` no longer receives carriage-return frames; output on a real terminal is unchanged.

### Fixed

- **The resolved skills file names the command that writes it.** Its header pointed at a target that no longer exists, so a re-run of `uta skills` on an up-to-date workspace always showed a diff in `.agents/skills.resolved.toml` ([#17](https://github.com/azusachino/uta/issues/17)).

## 0.4.2 — 2026-12-09

### Added

- **`uta loop bg --wait` settles its own block** ([#12](https://github.com/azusachino/uta/issues/12)). It waits for the command, prints the last 20 lines of the block's screen, closes the block when the command exits `0`, and keeps a failing block open, saying how to read and close it. uta exits with the command's own code, as `uta loop heavy` does. The code is read from the block's process record: rex 1.0.1's `rex wait` also returns the child's status, but its `1` (closed before reporting) and `3` (not found) collide with real exit codes. Without `--wait`, `bg` starts the block as before.
- **`uta loop wait <block-id>`** settles one existing block the same way, so waiting on a gate no longer needs a raw `rex wait`.
- **`uta loop prune --session`** ([#12](https://github.com/azusachino/uta/issues/12)). `bg` without `--run` now records its block under the calling session (`.tmp/session-<REX_BLOCK>/blocks`), and `--session` closes the finished ones, so a session's forgotten gate blocks have a sweep.

## 0.4.1 — 2026-12-09

### Changed

- **Host reviewers run as interactive rex blocks.** A `host-readonly` review route no longer runs `claude -p` or `agy -p`: the runner starts `claude --tools Read,Grep,Glob --strict-mcp-config --permission-mode auto` or `agy --mode plan` in a rex block in the run's review snapshot, through a launcher now shared with `uta loop dispatch` (`internal/agent`). It accepts the folder-trust dialog only inside its own state directory, otherwise the run stops with `loop:trust-dialog`; at `lane_timeout` it sends Escape, closes the block and stops the run with "the reviewer timed out", whatever the screen showed, instead of recording a verdict nobody gave; the verdict is read from the screen and counts only when it carries the review's random nonce, so a verdict quoted in the diff on screen never approves; a reviewer that ended in error never approves. Podman agents are unchanged, except that their prompt asks for the same nonce. See [decision 0008](docs/decisions/0008-host-reviewers-run-in-rex-blocks.md).

### Added

- **A folder-trust dialog nobody answered is reported, not waited on.** `claude` and `agy` open a folder-trust dialog before they report any status. `uta loop dispatch` still accepts it on a recorded lane, and now watches the first screen of any agent it starts; if the window ends with the dialog on screen, it prints the started line, then `loop:trust-dialog <block-id>: <cli> asks to trust <cwd>` on stderr, and exits `3` with the block kept open. `uta loop wait` returns the same message at once for a watched block that has no status yet and shows the dialog, instead of waiting out `--timeout` on it. The new machine code and exit use are recorded in [decision 0007](docs/decisions/0007-trust-dialog-stop.md).

### Fixed

- **The runner says why a lane or reviewer stopped.** A lane or reviewer killed by `lane_timeout` stops as "timed out after <d>" instead of a generic failure. A gate log tail is cut at a UTF-8 rune boundary and says how many bytes it dropped. The lane prompt now says the container holds no GitHub credential, and that a dirty worktree stops the run only when the lane made no commit.

## 0.4.0 — 2026-12-09

### Changed

- **uta's own settings live in two config files.** What the tool knew about one setup moved out of the binary: the site list, the shared mise config with its pin exceptions, and the GitHub owner whose skill sources skip the cooldown into `uta.toml`; the model gateway and the variable holding its key, the commit address a lane uses, the login whose `run*` label starts a run, the protected paths, the roles and the per-repo policy into `runner.toml`. Both are read from `$XDG_CONFIG_HOME/uta/` (default `~/.config/uta/`) and then `<root>/.config/uta/`, decoding into one value so the root file overrides per key, and an unknown key is an error naming the file that carries it. The defaults name no setup: the gateway key comes from `UTA_GATEWAY_KEY`, lanes commit as `uta-runner@localhost`, and a `start_actor` nobody set starts no run. `uta loop`'s heavy lock and the runner's run records live under `~/.local/state/uta`, and `uta repo sync` names the workspace's own row after its directory. A `[site.<id>]` or `[toolchain]` entry may also name a catalog repo with `repo`, so its `dir`, `dist` or `shared` are relative to that checkout and the file never writes the `vendor/` layout down. A breaking change: `<root>/runner.toml` is no longer read, and a workspace needs these files before `uta site`, `uta toolchain check` and the runner verbs work ([decision 0006](docs/decisions/0006-configuration-files.md)).
- **An open-source layout.** A README that says what uta is and how to install and configure it, a contributing guide, a security policy, and documentation that describes only uta. Documentation for commands that no longer exist (`loop rate`, `loop stats`) is gone.

### Fixed

- **A JSON receipt, report or review whose check command contains `;`.** A checks array is already structured, so `uta loop check` now reads each item as one entry — an object holds the command and its exit code as separate fields — instead of splitting the `;`-joined `checks:` line, where a `;` inside a command used to cut it in two and fail as `check:block-value`. The fenced block form is unchanged.

## 0.3.0 — 2026-12-09 (retracted)

Retracted in `go.mod`: these versions were published before the configuration rework and are not supported; use a later version.

### Changed

- **The command is `uta`.** The binary, every subcommand, the runner binary (`uta-runner`), its state directory (`~/.local/state/uta`) and the lane ref namespace (`refs/uta/lane`) now carry the project's name. A breaking change: the environment variables are `UTA_ROOT`, `UTA_NET_TIMEOUT`, `UTA_RUNNER_AUTHORS`, `UTA_RUNNER_MODELS`, `UTA_DIRTY_WORKTREE` and `UTA_EXTRA`, and earlier names are not read.

## 0.2.3 — 2026-12-09 (retracted)

Retracted in `go.mod`: these versions were published before the configuration rework and are not supported; use a later version.

The first public release, under the MIT license.

### Added

- **Receipts, reports and reviews as JSON files.** `uta loop check` and `capture` read a file holding one JSON object with a `kind`, through the same rules and error codes as the fenced block. An agent can write its result as a record rather than hand-formatted `key: value` lines; screen capture still reads the fenced block.
- **SHA-256 repositories.** A full commit name may be 40 or 64 hex digits wherever uta checks one: receipts, reports, reviews, scope blocks, the run record and skill pins.
