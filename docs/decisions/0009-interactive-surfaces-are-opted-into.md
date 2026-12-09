# Decision 0009: Interactive surfaces are opted into, not inferred from a terminal

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

uta is a scriptable CLI: exit codes, `name:code` machine codes and `--json` shapes are what callers branch on ([decision 0005](0005-behaviour-compatible-cli.md)). Some of its verbs are also watched by a person, and a terminal UI would serve those better than a table.

The obvious gate — "is stdout a terminal?" — is wrong here. `uta loop bg` runs long commands inside a rex block, and the workstation requires that path; a rex block has a real pty, so a TTY check says yes while nobody is reading. A picker or a confirmation would then wait forever in a block the owner never opens, and uta's own tests could not tell the difference because a test writes to a buffer, not a pty.

Two smaller rules came out of the same review. uta must keep one terminal check rather than growing a second: `internal/feature/repo` already had a private `isTerminal` behind its progress bar, and two detectors that disagree are how `uta repo sync | tee log` loses progress it shows today. And a missing argument is not a request for a prompt: `repo sync`, `context` and `forall` already mean "every entry" when none is named.

## Decision

1. **Interaction is opted into.** `internal/tui` is the one place that decides: `UTA_INTERACTIVE=1` (read through `cli.Env.Getenv`, so a test can set it), and **both** stdin and stdout being terminals. All three are required; any alone falls through to today's behaviour. `NO_COLOR` turns styling off independently.
2. **A terminal is probed, not inferred from a file mode.** A character device is not a terminal: `/dev/null` passes a mode-bit check, and a prompt drawn there waits for input nobody can send. `tui.IsTerminal` asks the terminal layer (`golang.org/x/term`) on the descriptor, and `cli.Env.TerminalFn` lets a test answer without borrowing a pty.
3. **`internal/tui` owns terminal detection.** `tui.IsTerminal` replaces `internal/feature/repo`'s private helper; a new verb calls it rather than writing its own character-device test.
4. **A prompt needs its own flag.** An interactive surface is reached by an explicit flag (`--interactive`, `--live`, `--pick` as the verb reads best), never by omitting a positional argument that already has a meaning.
5. **Declining is a stop, not an error.** A confirmation the operator declines exits `3` (domain stop) and performs no mutation, matching the code the loop verbs already use for "nothing further to do".
6. **Quitting never cancels a mutation.** Closing a view does not kill work already started; the verb finishes or is interrupted exactly as it is today.

## Alternatives considered

- **TTY detection alone.** Rejected: a rex block is a pty, so it cannot distinguish a person from an agent-driven block.
- **A mode-bit character-device check.** Rejected: `/dev/null` is one. It survives in the repo progress bar only because that path never prompts, and it is gone from there too now that one probe serves both.
- **A `--interactive` flag on every verb, no environment variable.** Rejected for the first slice: one variable keeps every surface on one rule and lets the owner turn the layer off globally without remembering which verb has which flag.
- **A second terminal helper next to the existing one.** Rejected for the reason above; two detectors drift.

## What exists today

`internal/tui` holds the gate, the picker (`uta repo … --pick`), the confirmation (`uta repo worktrees --prune --apply`, `uta loop prune --apply`) and the pager (`uta loop read --page`) and the progress bar the repo verbs draw. The confirmation asks on the mutation's own flag (`--apply`), which is itself the explicit act decision 0009 rule 4 requires; no extra switch was added.

## Consequences

- A surface that prompts while nobody is attached is a defect, and the test that pins it is the fallback test each feature carries, not the presence of a pty.
- **`UTA_INTERACTIVE` is a convenience, not a boundary.** An operator who exports it in a shell profile hands it to every process that shell starts, including an agent's rex block, which has a real pty on both ends. What keeps an agent run unblocked is the per-verb flag (rule 4), not the variable: a surface an agent can trigger without its flag must not prompt.
- `UTA_INTERACTIVE` becomes part of the documented environment, and uta's behaviour with it unset is exactly what earlier versions did.
- Interactive features arrive as separate verb flags and can be retired one at a time without touching the script contract.
- The repo progress bar loses its private terminal check. Its behaviour is unchanged on a terminal, and where it used to write carriage-return frames into a character device such as `/dev/null` it now writes nothing, which no reader could observe.
