# Contributing to uta

## Build and check

uta pins Go 1.27 in [`.mise.toml`](.mise.toml).

```sh
make check
```

`make check` is the acceptance gate for every change. It runs `gofmt -l`, `go mod tidy -diff`, `go vet`, `go mod verify`, `go test -race ./...` and `make build`. There is no CI; run it locally before you push.

`make build` writes `bin/uta`. `make install` installs it to `~/go/bin` (override with `INSTALL_DIR`) with the version and commit stamped from `git describe`, and marks a build from a dirty tree `-dirty`.

## Layout

```text
cmd/uta/main.go             entrypoint; delegates to app.Run
internal/app/               root command, global flags, registry.go
internal/cli/               Env, ExitError codes, JSON output helper
internal/sys/               Runner interface over os/exec, and FakeRunner for tests
internal/workstation/       workspace root discovery (UTA_ROOT, else walk up) and the platform.toml catalog
internal/feature/<group>/   one package per top-level command group
internal/<library>/         code shared across features: config, gate, gitx, loop, policy, rex, runner, table
```

## Adding a command group

1. Create `internal/feature/<group>/` exporting `func Command(env *cli.Env) *cobra.Command`.
2. Add `<group>.Command` to `features` in `internal/app/registry.go`, the one registry seam.
3. Import `cli`, `sys`, `workstation` and the shared library packages. Never import `app` or a sibling feature: move shared code down into an `internal/` package instead.
4. Route every side effect through `cli.Env`: stdio, external commands via `env.Runner`, time via `env.Clock()`, and the workspace root via `env.Root()` (workspace commands only). A command then runs in tests against `sys.FakeRunner` and buffers. A general command must work without a workspace.

## Compatibility

Exit codes, the `name:code` machine codes on stderr and `--json` shapes are the interface scripts depend on. Changing one is a breaking change: it needs a decision record and a changelog entry. Human-readable output is free to improve ([decision 0005](docs/decisions/0005-behaviour-compatible-cli.md)).

Each behaviour change lands with a test that fails when the change is reverted.

## Dependencies

Prefer a mature, widely used library to hand-rolled code ([decision 0003](docs/decisions/0003-prefer-mature-libraries.md)), and say in the pull request why each new dependency is needed.

## Decisions

A choice that constrains later work goes in `docs/decisions/NNNN-<slug>.md`, with its context, the decision, the alternatives and the consequences.

## Releases

1. Move `[Unreleased]` in [`CHANGELOG.md`](CHANGELOG.md) to `## [x.y.z] — <date>`. Each entry says what changed and why, written as prose rather than pasted from `git log`.
2. Tag `vX.Y.Z` (annotated) on the commit that carries that entry, and push the tag.
3. Publish the GitHub release with that changelog section as its notes.

Versions follow [SemVer](https://semver.org/); while uta is `0.x`, a breaking change bumps the minor version.
