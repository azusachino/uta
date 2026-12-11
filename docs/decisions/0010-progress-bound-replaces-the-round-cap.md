# Decision 0010: A progress bound replaces the fixed writer-round cap

- **Status:** Accepted
- **Date:** 2026-12-11

## Context

`uta loop tick` reported a per-slice `writer rounds used/6` bound, mirroring the autoloop skill's rule that a slice stops after six writer dispatches. In the iroha-improve run (2026-12-11) a slice reached `8/6` while each round was closing real findings, and the owner lifted the cap and asked why a fixed count exists at all, preferring a "train, verify, test" shape: stop when the work stops improving, not after a number of tries ([azusachino/uta#29](https://github.com/azusachino/uta/issues/29)).

A count cannot tell a slice converging from a slice going in circles. The run already has a measure that can: the verifier's findings count at each commit. The writer runs its own gates (the train set); the verifier's probes are ones the writer never ran (the held-out test).

## Decision

1. `record round --findings <n>` records the verifier's or reviewer's findings count on the round event (`findings`, a non-negative integer, optional).
2. `tick` derives one `no progress` bound per slice from rounds that carry `findings`: the first sets the slice's best, one below the best sets a new best and resets the count to `0`, any other adds `1`. The bound's `max` is `2`. A new best after a stall resets it.
3. Writer rounds spend no bound. `DefaultWriterRoundMax` and the derived `writer rounds` bound are gone.
4. An explicit `record bound --gate "no progress"` replaces the derived one, as an explicit bound already replaced `writer rounds`.

## Alternatives considered

- **Keep the cap and raise it.** Rejected: any fixed number stops a converging slice or lets a circling one run; the owner's objection is to the kind of rule, not its value.
- **Keep the cap as a cost backstop next to the progress bound.** Rejected for now: a slice that improves every round is the case the owner wants to continue, and cost is bounded by the per-gate failure bound, review capacity and the owner's own stop. Revisit if a run shows a slice improving by one finding per round for long enough to matter.
- **Count findings from report files instead of a flag.** Rejected: `tick` reads only `run.jsonl`, and the lead already records each round from the checked report.

## Consequences

- `tick --json` keeps its shape; the `bounds` array no longer has `gate: "writer rounds"` entries and gains `gate: "no progress"` ones. A script that matched on `writer rounds` sees none.
- Logs written before this change carry no `findings`, so they show no progress bound until a round records one.
- The autoloop skill's per-slice bound changes with this release; the lead must pass `--findings` on verifier and reviewer rounds.
