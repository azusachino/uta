# Decision 0006: Two setting files in uta's own config directory

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

uta's commands carried values that belong to one setup rather than to the tool: a model gateway host and the variable holding its key, the commit address a lane commits with, the one GitHub login whose run label starts a run, two built-in repo guards, a built-in site list, the shared mise config path with three pin exceptions, and the GitHub owner whose skill sources skip the cooldown. The CLI shipped every one of them.

The workspace already has one configuration file, `platform.toml`, and it answers a different question: which repositories, read-only references, groups and machines a checkout contains. How this machine builds its sites, which gateway its lanes reach and which login may start a run is not part of that catalog, and a value that is hardcoded answers every machine with one person's setup.

## Decision

1. **Two files, each with one job.** `uta.toml` holds what the workstation's own commands read: the `[site.*]` entries `uta site` builds and previews, `[toolchain]` `shared` with its `exceptions`, and `[skills]` `owners`. `runner.toml` holds the unattended runner: its container image, cache and mirror roots, concurrency and time bounds, protected paths, git identity, start actor, `[gateway]`, `[roles.*.routes]` and per-repo `[repos.<name>]` policy. An entry may instead name a catalog repo with `repo`, and its paths — `dir` and `dist` for a site, `shared` for the toolchain — are then relative to that repo's checkout through `workstation.Repo.Path`, so a settings file says which project a value belongs to instead of writing the workspace's `vendor/` layout down; a name the catalog does not have is a usage error naming the key and the name.
2. **One lookup, lowest precedence first.** Each file is read from `$XDG_CONFIG_HOME/uta/<file>` (default `~/.config/uta/<file>`), then from `<root>/.config/uta/<file>`. `internal/config.Paths` is the one place that rule lives; `policy.RunnerPaths` reuses it, so the file name is the only difference. `--config` and `--platform` still name one file each and skip the layers.
3. **Decoded into one struct, so the root file overrides per key.** A key the later file declares wins and a key only the earlier one declares survives. A table entry is one key: a `[repos.<name>]` the root file declares replaces the user file's entry of that name whole rather than merging it field by field, because that is how a table decodes into a map. Two tables are merged more finely because their contents are values rather than one entry: `[site.<id>]` merges field by field and its verbs per verb, and `[toolchain.exceptions]` per key.
4. **Strict keys; a missing file is not an error.** Each file that exists decodes strictly, and an unknown key is an error naming the file that carries it, so a misspelling never falls back to a default in silence. `uta.toml` may be absent and a command that needs a key says which one it needs; `runner.toml` may be absent per file, but a verb that needs the runner and finds neither file is a usage error naming both paths it searched.
5. **Neutral defaults, and none of them names a setup.** `[gateway] key_env` defaults to `UTA_GATEWAY_KEY` and `[gateway] host` to empty, which adds no hosts entry. `git_email` defaults to `uta-runner@localhost`. `start_actor` has no default: empty means the runner starts nothing, because anybody could then start a run, and `uta runner start` and `once` refuse with a usage error while `status` still runs. `[repos.<name>].guard` defaults to empty, so a repo has no guard of its own. `[skills] owners` defaults to empty, so every remote source is third-party and waits out the cooldown.
6. **Rules that name no setup, checked on load.** A route whose model is a routing group — any `<x>/group/<y>`, where the second path segment is `group` — is refused, so a family cannot be pinned to something opaque; `family` must be one of `deepseek`, `glm`, `qwen`, `anthropic` or `gemini`; `execution` is `podman` unless the role is one of `slicer`, `advisor` and `runner-reviewer`, which may run `host-readonly`. `protected_paths` and `extra_protected_paths` are validated as globs before a run starts.
7. **uta's own state is not config.** `uta loop`'s `heavy.lock` and the runner's run records live under `~/.local/state/uta` (`--state-dir` overrides the runner's), outside every checkout, so state follows the machine and not the repository a command guards.

## Alternatives considered

- **Put these keys in `platform.toml`.** Rejected: the catalog lists what a checkout contains and stays the same when copied between machines; a site's port, a lane's image and a login's run label are this machine's answers, and a shared file would mix the two and make every machine edit the catalog.
- **One location only, the workspace root.** Rejected: a user default and a per-workspace value both exist. A login belongs to the person on every machine, while one workspace's sites and repos belong to that workspace, and one location forces either a copy per checkout or a machine value committed to the repository.
- **Keep a built-in default per value, overridable by config.** Rejected: that keeps one setup in the binary, and a value nobody declared is then indistinguishable from one written down.
- **Merge every table field by field in the root layer.** Rejected for `[repos.<name>]`: a repo entry is one statement about a repo, and half a user entry silently outliving a root entry is harder to reason about than a table that decodes as one value. Where the fields genuinely add up, `[site.<id>]` merges field by field and `[toolchain.exceptions]` per key.

## Consequences

- **A breaking change.** A workspace that has not written these files loses the commands that read them: `uta site` refuses a root with no `[site.*]`, `uta toolchain check` names `[toolchain] shared`, and the runner verbs name both `runner.toml` paths. A `<root>/runner.toml` is no longer read; it moves to `<root>/.config/uta/runner.toml` or the user's `~/.config/uta/runner.toml`.
- The binary carries no value from one setup, so a new machine or a new workspace is configured rather than patched.
- Two files can disagree. The root file wins per key, and every command asks the same question of the same two paths.
- `README.md` documents every key with its type and default; changing a key is a docs change and a changelog entry, not only a code change.
