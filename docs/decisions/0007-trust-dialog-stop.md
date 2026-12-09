# Decision 0007: A folder-trust dialog nobody answered stops with exit 3

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

`claude` and `agy` open a per-directory folder-trust dialog before they report any program status. `uta loop dispatch` accepted that dialog only when the cwd was a recorded run lane, and otherwise gave up silently after `trustTimeout` (10 s) and printed `started`. A block with no status counts as working, so a `uta loop wait` armed right after sat on the dialog until its `--timeout` expired, and the lead learned nothing until then.

## Decision

1. **A new machine code, `loop:trust-dialog`, with exit `3`.** `dispatch` prints it on stderr when the window ends with a trust dialog still on screen that it did not accept, and `wait` returns it on stdout when a watched block with no program status shows one. The message is `loop:trust-dialog <block-id>: <cli> asks to trust <cwd>; read it (uta loop read <block-id>), then answer with uta loop keys <block-id> down enter (claude) or enter (agy)`. Exit `3` is the existing domain-stop code, already used for `loop:stale-checkout` and `STALL`.
2. **`dispatch` keeps the block and the record.** The agent did start, so the started line still prints on stdout and the block stays open and recorded. Only the exit code and the stderr line change, and the owner answers the dialog with `uta loop keys`.
3. **The window is unchanged and ends early on a status.** It stays `trustTimeout`. It now watches every dispatched agent, not only lane cwds, and stops at once when the block reports a program status, because an agent reports one only after it is past the dialog. This keeps a dispatch with no dialog from waiting the full window.
4. **One detector.** `IsFolderTrustDialog(cli, screen)` in `internal/loop` holds the prompt matching; `IsTrustDialog` adds the trusted-directory check on top, so auto-accept and the new stop share one definition of the dialog.

## Alternatives considered

- **Print a warning and exit `0`.** Rejected: a script or lead that checks the exit code would arm `wait` on a block that cannot move, which is the failure this change removes.
- **Auto-accept every cwd.** Rejected: the trust dialog is the agent's guard on an unknown directory, and accepting it is the owner's decision, not dispatch's.
- **Have `wait` poll the dialog for the whole timeout.** Rejected: the block never reports a status while the dialog is open, so the check runs once before waiting, and waiting on a blocked block only delays the report.

## Consequences

- `loop:trust-dialog` is a stable machine code, and `dispatch` now exits `3` in one more case. Scripts that match `name:code` or the exit code must accept both.
- A dispatch outside a recorded lane whose agent shows no status and no dialog now takes up to `trustTimeout` (10 s) before it returns, where before it returned at once. A status ends the window early, but the agent's first status arrives only after it is past the dialog, so an already-trusted directory may still wait the full window.
- `wait` reports the trust dialog on stdout with `STALL` and the other results, not on stderr, so a caller reads one stream for the wait's outcome.
