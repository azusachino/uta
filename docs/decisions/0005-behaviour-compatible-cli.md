# Decision 0005: A behaviour-compatible CLI, not a frozen one

- **Status:** Accepted
- **Date:** 2026-12-02

## Context

uta's commands replaced earlier scripts, and while that happened each command was held to byte-identical output against the script it replaced. Once the scripts were gone there was nothing left to compare against. Keeping the rule would freeze every line of output against an implementation nobody could run, and make every improvement a breaking change by definition.

Scripts and agents still read uta's output, though. A workspace `Makefile` gates its targets on exit codes, and agent role files match on machine-code prefixes. Some of the output is an interface.

## Decision

1. **The stable contract is what a caller can branch on:** exit codes `0`–`3`, every `name:code` machine code on stderr, and the `--json` shapes scripts read.
2. **Everything else may improve:** success prose, table layout, internal structure and a feature's own package shape.
3. **A breaking change is a named change.** Changing an exit code, a machine code or a `--json` shape needs a decision record and a changelog entry, in the same change that updates the known callers.
4. **Tests pin behaviour.** A change lands with a test that fails when the change is reverted.

## Alternatives considered

- **Keep byte-identical output where it still exists.** Rejected: with no reference left the claim can't be checked, and an unmeasurable freeze only freezes memory.
- **No contract; change anything.** Rejected: exit codes and machine codes already have callers that break silently.

## Consequences

- Output a person reads can change without a decision record; output a script reads can't.
- `README.md` and `docs/design.md` describe behaviour; this record decides what must not move.
