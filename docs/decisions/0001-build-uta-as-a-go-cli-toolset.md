# Decision 0001: Build uta as one Go CLI toolset

- **Status:** Accepted
- **Date:** 2026-12-01

## Context

The workspace uta serves had grown a set of separate operational scripts: syncing and inspecting checkouts, checking the knowledge base, syncing skills, checking tool pins, previewing sites, sweeping scratch files, and driving agent work loops. Each script carried its own parsing, its own error handling and its own idea of exit codes, and nothing shared code between them.

## Decision

1. **One Go binary.** Go 1.27, pinned in `.mise.toml`, compiles to a single static binary that installs with `go install` or `make install`, and gives typed code, `go test -race` and shared `internal/` packages.
2. **Cobra for commands, BurntSushi/toml for the catalog.** `spf13/cobra` provides subcommand routing, persistent flags and shell completion; `BurntSushi/toml` parses `platform.toml` without a configuration framework.
3. **One registry seam.** Each command group lives in `internal/feature/<group>/`, exports `Command(env *cli.Env) *cobra.Command`, and is registered once in `internal/app/registry.go`. Features import shared packages (`cli`, `sys`, `workstation`) and never `app` or a sibling feature.
4. **Side effects through `cli.Env`.** Commands take stdio, the process runner (`sys.Runner`), the workspace root and the clock from `Env`. `app.Run` maps usage errors to exit code `2` and `*cli.ExitError` to `0`–`3`, so the whole CLI runs in memory in tests with `sys.FakeRunner`.

## Alternatives considered

- **Keep separate scripts.** Fine while they are small, but every script repeats argument parsing, process handling and exit-code conventions, and nothing is shared or tested together.
- **A configuration framework or plugin system.** Rejected: the catalog is one TOML file, and the registry is one list.

## Consequences

- The first slice was the skeleton: `version`, `completion`, `cli`, `sys` and `workstation`. The original "no dependencies beyond `cobra` and `BurntSushi/toml`" constraint was later replaced by [decision 0003](0003-prefer-mature-libraries.md).
- Each command group arrived with table tests and CLI tests. Since [decision 0005](0005-behaviour-compatible-cli.md), those tests, not a reference implementation, define the behaviour.
