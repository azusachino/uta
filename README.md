# uta

uta is a command-line toolset for running a multi-repository workspace with coding agents.
One Go binary keeps a set of Git checkouts in step, checks a Markdown knowledge base, and drives agent work loops whose results are verified against Git rather than trusted.

It grew out of one person's workspace and is shaped by it: most commands expect that layout (below).
`uta version`, `uta completion` and `uta kb style` work anywhere.

## Install

uta needs Go 1.27 or later.

```sh
go install github.com/azusachino/uta/cmd/uta@latest
```

To build from a checkout, `make build` writes `bin/uta`, and `make install` installs it with the version and commit stamped.

## Commands

| Command | What it does |
| --- | --- |
| `uta repo` | List, sync, inspect and run commands across the workspace's checkouts (`ls`, `status`, `sync`, `forall`, `context`, `worktrees`, `refs`) |
| `uta loop` | Drive and check agent work loops: dispatch roles into terminal blocks, wait on them, and validate their receipts, reports and reviews against Git ([block format](docs/loop.md), [run record](docs/run-record.md)) |
| `uta runner` | An unattended loop that takes labelled GitHub issues through a container lane, a gate, a cross-family review and a merge |
| `uta kb` | Check, fix and index a Markdown knowledge base; `kb style` flags sentences wrapped across lines |
| `uta policy` | Answer allow, ask or deny for one action on one repo |
| `uta git`, `uta pr` | Push and open or merge pull requests behind that policy and a secret scan |
| `uta skills` | Sync agent skills pinned to commits |
| `uta toolchain` | Check that every checkout's tool pins match the shared ones |
| `uta site` | Preview a documentation site |
| `uta trilium` | Read and write TriliumNext notes through ETAPI (`search`, `note get|create|update|append`, `day append`, `import`, `export`) |
| `uta scratch` | Move idle entries in the workspace's `.tmp/` to the system Trash |
| `uta host` | Name the machine this checkout runs on |
| `uta version`, `uta completion` | Build information and shell completion |

Every command has `--help`.

## Interactive surfaces

uta is a scriptable tool first: no command prompts, redraws or colours unless a person asks for it. Four surfaces exist, each reached by its own flag, and each runs only when `UTA_INTERACTIVE=1` is set **and** stdin and stdout are terminals:

| Flag | What it does |
| --- | --- |
| `uta loop board --live` | Redraws the lane board every `--interval` until `q` |
| `uta repo context\|forall\|sync --pick` | Chooses an entry or group from a filterable list |
| `uta repo worktrees --prune --apply`, `uta loop prune --apply` | Lists what would go, then asks `y/N`; only `y` accepts and a decline exits `3` with nothing changed |
| `uta loop read <block> --page` | Scrolls a capture, with `/` to search and `q` to quit |

Without the opt-in, or with either stream redirected, every one of them falls back to the plain output earlier versions printed, so a script or an agent's terminal block is never left waiting on a prompt. `NO_COLOR` turns styling off. The rules, and why a terminal alone is not enough, are in [decision 0009](docs/decisions/0009-interactive-surfaces-are-opted-into.md).

## The workspace

A workspace is a directory with a `platform.toml` at its root.
It lists the repositories (`[repo.<name>]`, cloned under `vendor/<name>/`), read-only references, groups of repositories, and the machines the workspace runs on.
uta finds the root by walking up from the current directory; `--root <dir>` or `UTA_ROOT` overrides that.

## Configuration

uta reads two files of its own besides the workspace catalog: `uta.toml` for the sites, the shared toolchain and the skill owners, and `runner.toml` for the runner and the policy that `uta policy`, `uta git push`, `uta pr` and `uta runner` apply. Both are found in the same two places, lowest precedence first:

1. `$XDG_CONFIG_HOME/uta/<file>`, which is `~/.config/uta/<file>` when `XDG_CONFIG_HOME` is unset: this machine's defaults.
2. `<root>/.config/uta/<file>`: the workspace's own values.

A key the root file declares overrides the same key in the user's file, and a key only one file declares keeps its value. A file that is absent is skipped; a key neither file declares keeps its zero value. Each file that exists decodes strictly, so an unknown key is an error naming the file that carries it rather than a silent fallback. `platform.toml` stays the workspace's catalog — which repositories, references, groups and machines a checkout contains — and never holds how this machine builds them.

### `uta.toml`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `site.<id>` | table | none | One site `uta site` builds, tests and previews; `<id>` names the target. A root with no `[site.*]` entry is a usage error |
| `site.<id>.label` | string | the id | The name printed in front of each step |
| `site.<id>.aliases` | list of strings | none | Extra target names accepted for the site |
| `site.<id>.repo` | string | none | The `[repo.<name>]` entry of `platform.toml` whose checkout `dir` and `dist` are relative to; with it, `dir` defaults to the checkout itself, so the entry never writes the workspace's layout |
| `site.<id>.dir` | string | the root, or the `repo` checkout | The site's directory, relative to the root unless `repo` names one; it is both the `make -C` directory and the preview working directory |
| `site.<id>.dist` | string | none | The build output, relative to the root or to the `repo` checkout; with none, every preview rebuilds |
| `site.<id>.port` | integer | `0` | The port the preview server listens on |
| `site.<id>.slot` | integer | `0` | The tailnet slot the preview is served under (`tailscale serve --https=<slot>`) |
| `site.<id>.build` | list of strings | none | The argv of the preview build |
| `site.<id>.env` | list of strings | none | `KEY=VALUE` entries passed to the `astro` command the preview runs; `make` verbs do not read them |
| `site.<id>.verbs` | table of lists | none | `make` targets per verb; `uta site` reads `check`, `e2e` and `e2e-install` |
| `toolchain.repo` | string | none | The `[repo.<name>]` entry of `platform.toml` whose checkout `shared` is relative to, so the entry never writes the workspace's layout |
| `toolchain.shared` | string | none | The shared mise config every checkout's pins are compared with, relative to the root or to the `repo` checkout; `uta toolchain check` refuses a root that names none |
| `toolchain.exceptions` | table of strings | none | `"<repo>:<tool>" = "<reason>"` for a pin allowed to differ from the shared one, and the reason it may |
| `skills.owners` | list of strings | none | GitHub owners whose skill sources the workspace maintains: their HEAD needs no cooldown, and with none set every remote source waits it out |
| `trilium.url` | string | none | Base URL of the TriliumNext instance `uta trilium` calls; missing is a usage error |
| `trilium.token_env` | string | `TRILIUM_API_TOKEN` | Environment variable holding the ETAPI token; an unset variable sends no `Authorization` header |

A `[site.<id>]` entry merges field by field and its verbs per verb, so the root file can override `dir` and add an `e2e` target without repeating the rest.

```toml
[site.docs]
label = "Docs"
dir = "site"
dist = "site/dist"
port = 4321
slot = 1
build = ["bun", "run", "build"]

[site.docs.verbs]
check = ["check"]
e2e = ["e2e"]

[site.blog]
repo = "blog"
dist = "dist"
port = 4322
slot = 2
build = ["bun", "run", "build"]

[site.blog.verbs]
check = ["check"]

[toolchain]
shared = ".mise.toml"

[toolchain.exceptions]
"site:node" = "the builder is pinned to the older Node"

[skills]
owners = ["example-owner"]
```

### `runner.toml`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `base_image` | string | required | The pinned agent-base image every container a run starts runs |
| `cache_dir` | string | required | Host cache root: `<cache_dir>/mise` and `<cache_dir>/repos/<repo>` |
| `mirror_dir` | string | required | The bare mirrors `<mirror_dir>/<repo>.git` a lane and a gate clone from |
| `max_concurrent` | integer | required, `> 0` | Runs in flight before a claim waits for one to finish |
| `max_concurrent_per_repo` | integer | required, `> 0` | Runs in flight for one repo |
| `max_fix_rounds` | integer | required, `> 0` | Fixer rounds a run may take before it stops |
| `lane_timeout` | duration | required, `> 0` | Ceiling for one lane container |
| `gate_timeout` | duration | required, `> 0` | Ceiling for one gate container |
| `cooldown` | duration | required, `> 0` | How long a rate-limited route is left alone |
| `daily_run_cap` | integer | required, `> 0` | Runs one day may start |
| `daily_token_cap` | integer | required, `> 0` | Tokens one day may spend; a run stops when it is reached |
| `protected_paths` | list of globs | none | Patterns added to the built-in ones (`**/Makefile`, `**/*mise.toml`, `.github/**`, `.gitmodules`, `**/AGENTS.md`, `**/CLAUDE.md`); a change under one goes to owner review |
| `git_email` | string | `uta-runner@localhost` | The commit address a lane commits with |
| `start_actor` | string | none | The one GitHub login whose `run*` label starts a run; empty starts nothing, so `uta runner start` and `once` exit `2` while `status` still runs. `UTA_RUNNER_AUTHORS` widens who may author an issue, never who may label one |
| `gateway.host` | string | none | Added to a networked lane's hosts file as the host gateway; empty adds no entry |
| `gateway.key_env` | string | `UTA_GATEWAY_KEY` | The environment variable holding the gateway key; the container receives it by name, so its value never appears in an argv |
| `roles.<role>.routes` | list of tables | none | A role's model routes, in preference order |
| `roles.<role>.routes[].harness` | string | required | The agent CLI: a container lane runs `pi`, and a `host-readonly` review route names `claude` or `agy`, started interactively in a rex block on the runner's host |
| `roles.<role>.routes[].model` | string | required | A concrete model ID; a routing group (`<x>/group/<y>`) is refused |
| `roles.<role>.routes[].family` | string | required | One of `deepseek`, `glm`, `qwen`, `anthropic`, `gemini`; cross-review skips the families a run already used |
| `roles.<role>.routes[].execution` | string | required | `podman`, or `host-readonly` for the `slicer`, `advisor` and `runner-reviewer` roles only |
| `repos.<name>` | table | none | A repo the runner may work on; a repo absent here, or with `enabled = false`, is not run |
| `repos.<name>.enabled` | boolean | `false` | Whether the runner works this repo at all |
| `repos.<name>.review_tier` | string | `gate-only` | `gate-only`, `cross-review` or `owner-review`; a run label may only raise it |
| `repos.<name>.setup_cmd` | string | none | Run in a warmup container after `mise install`, to fill the dependency caches |
| `repos.<name>.gate_cmd` | string | none | The gate; a repo with none can never pass |
| `repos.<name>.wait_for_ci` | boolean | `false` | Declared for a run that waits on the repo's own CI; no step reads it yet |
| `repos.<name>.extra_protected_paths` | list of globs | none | Repo-specific patterns that go to owner review |
| `repos.<name>.env` | table of strings | none | `KEY = "VALUE"` entries a lane container runs with |
| `repos.<name>.guard` | string | none | A reason, written by the owner, that sends every change to this repo to owner review |

A `[repos.<name>]` entry is one value: a root file that declares the entry replaces the user file's entry of that name whole rather than merging it field by field, so a repo belongs to one file. `[gateway]` merges key by key.

```toml
base_image = "registry.example.com/agent-base:1"
cache_dir = "/var/cache/uta"
mirror_dir = "/var/lib/uta/mirrors"
max_concurrent = 2
max_concurrent_per_repo = 1
max_fix_rounds = 3
lane_timeout = "2h"
gate_timeout = "30m"
cooldown = "15m"
daily_run_cap = 20
daily_token_cap = 20000000
git_email = "runner@localhost"
start_actor = "example-owner"

[gateway]
host = "gw.example.com"
key_env = "UTA_GATEWAY_KEY"

[roles.slicer]
routes = [{ harness = "pi", model = "gw/deepseek/deepseek-coder", family = "deepseek", execution = "podman" }]

[roles.runner-reviewer]
routes = [{ harness = "agy", model = "gemini-4-hydrogen-high", family = "gemini", execution = "host-readonly" }]

[repos.notes]
enabled = true
review_tier = "cross-review"
setup_cmd = "bun install --frozen-lockfile"
gate_cmd = "make check"
guard = "the release notes are published from this repo"
```

### Environment variables

| Variable | Effect |
| --- | --- |
| `UTA_ROOT` | The workspace root, instead of walking up to `platform.toml` |
| `UTA_NET_TIMEOUT` | Ceiling for commands that wait on another machine, as a Go duration (default 2m per request and 10m per transfer; `0` removes it) |
| `UTA_GATEWAY_KEY` | The model gateway key a lane receives, when `[gateway] key_env` names no other variable |
| `UTA_RUNNER_MODELS` | The model catalog a runner lane mounts read-only |
| `UTA_RUNNER_AUTHORS` | Extra GitHub logins whose issues the runner may take, comma separated |
| `UTA_INTERACTIVE` | `1` allows an interactive surface, reached by its own flag, to prompt; it also needs stdin and stdout to be terminals ([decision 0009](docs/decisions/0009-interactive-surfaces-are-opted-into.md)) |

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | A check or command failed |
| `2` | Usage or environment error |
| `3` | A domain stop, such as a held lock or a loop with nothing left to wait on |

Exit codes, the `name:code` machine codes on stderr and `--json` output are the stable interface; human-readable output may change between versions ([decision 0005](docs/decisions/0005-behaviour-compatible-cli.md)).

## Documentation

- [Design](docs/design.md): architecture, seams and the runner.
- [Decisions](docs/decisions/): why it's built the way it is.
- [Changelog](CHANGELOG.md).
- [Contributing](CONTRIBUTING.md).

## License

[MIT](LICENSE)
