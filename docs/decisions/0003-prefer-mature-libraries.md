# Decision 0003: Prefer mature libraries over hand-rolled code

- **Status:** Accepted
- **Date:** 2026-12-01
- **Supersedes:** the dependency constraint in [decision 0001](0001-build-uta-as-a-go-cli-toolset.md) ("no dependencies beyond `cobra` and `BurntSushi/toml`")

## Context

uta's first slice allowed no dependencies beyond `cobra` and `BurntSushi/toml`. That led to hand-rolled utilities, such as glob-to-regex matching and column-padded tables, where well-tested standard library or ecosystem packages already existed.

## Decision

1. **Prefer mature, popular Go libraries over hand-rolled code** wherever a library fits. "Mature" means widely used and actively maintained.
2. **Name each new dependency and why in the pull request.**
3. **Keep the stable interface.** When a library replaces hand-rolled code, exit codes, `name:code` machine codes and `--json` shapes stay as they were. If the library differs on an edge case, record the difference here and choose explicitly.

## Libraries in use

| Package | Role |
| --- | --- |
| `github.com/spf13/cobra` | Subcommand routing, persistent flags and shell completion |
| `github.com/BurntSushi/toml` | Parsing `platform.toml` |
| `github.com/bmatcuk/doublestar/v4` | Repo-relative glob matching (`*`, `**`) in `loop.MatchesScopeRule` |
| `github.com/google/shlex` | Shell-style tokenizing of role launch commands |
| `gopkg.in/yaml.v3` | YAML frontmatter in role templates |
| `golang.org/x/term` | The terminal probe in `internal/tui`; a file-mode check cannot tell a tty from `/dev/null` |
| `charm.land/bubbletea/v2` | The live `uta loop board` model and the picker; an Elm-style loop keeps refresh, keys and rendering out of the command |
| `charm.land/bubbles/v2` | The picker's filterable list: fuzzy filtering, paging and a key map we would otherwise reimplement |
| `github.com/yuin/goldmark` | Rendering Markdown to the HTML Trilium stores for `uta trilium day append` |
| `golang.org/x/net/html` | Converting Trilium's stored HTML to plain text in `uta trilium note get` |
| `text/tabwriter` (stdlib) | Column-aligned tables (`internal/table`) |

## Replacements made

- **`loop.MatchesScopeRule`:** the hand-rolled glob-to-regex compiler became `doublestar.Match`, keeping the directory-prefix rule (a rule without glob metacharacters `*?[{\` matches itself or anything below it).
- **Tables:** duplicated column-width code became one `text/tabwriter` helper.

### Glob edge cases (`doublestar` against the old matcher)

`parseStrictGlobs` only rejects whitespace, backticks and `<`/`>`, so four edge cases changed with `doublestar`:

| Case | `doublestar` | Old matcher | Choice |
| --- | --- | --- | --- |
| `docs/**` against bare `docs` | Matches | Did not match | **Accept:** a `**` subtree that includes its directory is standard glob behaviour. |
| `{a,b}` | Expands alternation (`src/{a,b}.go` matches `src/a.go`) | Matched literally | **Accept:** brace alternation is standard and useful. |
| `?` and `[...]` | Glob syntax; a malformed class (`src/[a*`) fails closed | Matched literally | **Accept:** standard syntax, and failing closed is safe. |
| `\` | Escape character | Matched literally | **Accept:** repo-relative paths use `/`. |

## Consequences

- `go.mod` grows as features need mature libraries rather than reimplementing standard algorithms.
- Hand-rolled parsers, matchers and formatters in `internal/` are candidates for replacement when a library or the standard library covers them cleanly.
