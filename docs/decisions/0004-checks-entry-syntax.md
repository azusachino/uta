# Decision 0004: Explicit `=>` separator for `checks:` and `gates:` entries

- **Status:** Accepted
- **Date:** 2026-12-01

## Context

`uta loop` validates semicolon-separated command entries in `checks:` (on `receipt` and `report` blocks) and `gates:` (on `review` blocks). Originally, entries used `<command> <exit>`, with a trailing-flag guard (`flagIntRe`) rejecting entries such as `hc read --lines 180` so a command whose flag argument is an integer cannot masquerade as a command with an exit code.

That heuristic rejects valid entries whose command ends in a flag, such as `./bin/uta --help 0`, because `./bin/uta --help 0` and `hc read --lines 180` share the same surface shape (`<word> --<flag> <int>`). Distinguishing `--help` (no argument) from `--lines` (takes an integer argument) requires knowing the CLI grammar of every arbitrary shell command a worker runs, which is impossible in general.

## Decision

1. **Add `<command> => <exit>` syntax.** The ` => ` separator explicitly marks the exit code in `checks:` and `gates:` entries (for example, `./bin/uta --help => 0; make check => 0`).
2. **Enforce exit codes `0`–`3` after ` => `.** An entry using ` => ` must supply a command before the separator and an integer exit code in `0`–`3` after it, or `check:block-value` fails. The legacy trailing-flag rejection (`flagIntRe`) does not apply to ` => ` entries, so commands ending in a flag or flag+integer pass.
3. **Keep parsing legacy `<command> <exit>`.** Entries without ` => ` continue to parse under the existing rules (with `flagIntRe` active) so existing receipts and fixtures remain valid.
4. **Use ` => ` in new briefs and role files.** All new templates, briefs, role files, and documentation use `<command> => <exit>`.

## Alternatives considered

- **Smarter flag parser:** Maintain an allowlist of boolean flags vs argument-taking flags. Rejected because workers invoke arbitrary binaries (`make`, `bun`, `rg`, `./bin/uta`, project scripts); the two forms are genuinely ambiguous without an explicit separator.
- **Drop legacy `<command> <exit>` immediately:** Rejected because existing receipts use the space-separated form.

## Consequences

- `parseStrictChecks` accepts both `<command> => <exit>` and legacy `<command> <exit>` (plus `none`), shared by `receipt` `checks:`, `report` `checks:`, and `review` `gates:`.
