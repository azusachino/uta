# `uta loop record` and `uta loop tick`

A run's state is stored in `.tmp/<task>/run.jsonl` as an append-only JSONL event log, and `.tmp/<task>/run.md` is deterministically rendered from it by every write verb and by `uta loop record render`. Never edit `run.md` by hand.

Schema: [`run-record.events.schema.json`](run-record.events.schema.json) (`v: 1`).

## Event table

All events share `"v": 1`, `"at"` (UTC RFC3339), `"kind"` (closed set), and `"id"` (explicit `--id` or derived from the natural key so retries fail with exit `1` and append nothing). Missing required fields, unknown `kind`, or unknown `v` exit `2` and append nothing.

| Kind | CLI verb | Natural `id` | Required fields | Optional fields |
| --- | --- | --- | --- | --- |
| `run` | `record init` | `run-<run>` | `v`, `at`, `kind`, `run` | `goal`, `goal_done_when`, `owning_record`, `host`, `clock` |
| `slice` | `record slice` | `slice-<n>` / `slice-<n>:<status>` | `v`, `at`, `kind`, `slice`, `status` (`title`, `done_when` on create) | `lane`, `depends_on`, `commit`, `pr` |
| `lane` | `record lane` | `lane-<name>` / `lane-<name>:<status>` | `v`, `at`, `kind`, `lane`, `status` (`worktree`, `base` on create) | `owns`, `deny` |
| `dispatch` | `record dispatch` | `dispatch-<block>` | `v`, `at`, `kind`, `lane`, `role`, `model`, `block` | `cwd` |
| `round` | `record round` | `round-<slice>-<round>` | `v`, `at`, `kind`, `slice`, `round`, `role`, `model`, `verdict` | `commit`, `checks` (`[{"cmd","exit"}]`), `cost`, `lane`, `block` |
| `note` | `record note` | `note-<n>` | `v`, `at`, `kind`, `text` | `by` |
| `bound` | `record bound` | `bound-<slice>-<gate>-<fail>` | `v`, `at`, `kind`, `slice`, `gate`, `fail`, `max` | — |
| `stop` | `record stop` | `stop-<n>` | `v`, `at`, `kind`, `bound`, `proved` | — |
| `close` | `kill <block> --run <task>` | `close-<block>` | `v`, `at`, `kind`, `block` | — |

## Render layout (`.tmp/<task>/run.md`)

`RenderRecordMarkdown` is a pure function of `run.jsonl` and produces deterministic bytes across repeated runs:

1. Header (`# Run record: <run>`) and run metadata bullets (`Owning record`, `Host`, `Clock`, `Goal`, `Goal done-when`).
2. `## Slice queue` — `| # | Slice | Done-when | Lane | Depends on | Status | Commit | PR |` (sorted by `#`).
3. `## Lanes and ownership` — `| Lane | Worktree | Base commit | Owns | Do not touch | Status |` (creation order).
4. `## Rounds` — `| Time | Slice | Round | Role | Model | Verdict | Commit | Evidence | Cost |` (log order; `|` in cell values is escaped as `\|`).
5. `## Decisions and handoffs` — chronological bullet list of `note` events.
6. `## Bounds` — latest `fail/max` per `(slice, gate)` pair.
7. `## Stops` — chronological bullet list of `stop` events.

## Reading state (`uta loop tick`)

`uta loop tick --run <task> [--json]` reads only `.tmp/<task>/run.jsonl` and aggregates slices (and per-status counts), lanes, working dispatched blocks, bounds (both explicit gate bounds and per-slice writer rounds `used/6`), latest round, and stops. A task with only a hand-written `run.md` and no `run.jsonl` is refused with its path (exit `2`).

- **Writer rounds:** a `round` event spends one of the six writer rounds when its `role` is `writer`, is `fixer`, or starts with `writer-`. Role templates are named after the harness (`writer-pi`, `writer-claude`), so a prefixed writer counts against the bound exactly like a plain `writer`; a `verifier` or `reviewer` round never does.
- **Working blocks:** a `dispatch` event adds a working block and a `close` event removes the block id it names, which is what `uta loop kill <block> --run <task>` appends. Lane status and `round` events also settle blocks: see `settleDispatch`.

## Worked example

```sh
uta loop record init --run demo \
  --goal "Add structured run record" \
  --done-when "make check" \
  --record "https://github.com/example/project/issues/28"

uta loop record slice --run demo \
  --set 1 --title "Event log and renderer" --done-when "go test ./internal/loop/..." --lane writer

uta loop record lane --run demo \
  --name writer --worktree ".worktrees/demo-writer" \
  --base "68501532c4476bd32123fd9a8a2bcba2e9af37d9" \
  --owns "internal/loop/**,internal/feature/loop/**" --deny "Makefile"

uta loop record dispatch --run demo \
  --lane writer --role writer --model "agy/gemini-4-hydrogen-high" --block "block-1"

uta loop record round --run demo \
  --slice 1 --round 1 --role writer --model "agy/gemini-4-hydrogen-high" \
  --verdict done --commit "68501532c4476bd32123fd9a8a2bcba2e9af37d9" \
  --check "make check => 0" --cost 1337

uta loop record slice --run demo --set 1 --status done --commit "68501532c4476bd32123fd9a8a2bcba2e9af37d9"
uta loop record note --run demo --by "lead" --text "slice 1 verified at lane head"
uta loop record bound --run demo --slice 1 --gate "make check" --fail 1 --max 3
uta loop tick --run demo --json
```
