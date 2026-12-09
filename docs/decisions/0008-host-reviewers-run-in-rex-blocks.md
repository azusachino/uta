# Decision 0008: Host reviewers run as interactive rex blocks, not `-p`

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

A `host-readonly` review route ran `claude -p … --output-format text` or `agy -p …` through the runner's command runner. The owner's rule is that an agent on the host runs interactively in a rex block, visible and attachable, never headless. The runner's podman agents (`pi -p` in a container: lanes, the fixer and podman reviewers) are a different kind of agent and are not touched ([issue #13](https://github.com/azusachino/uta/issues/13)).

## Decision

1. **One launcher.** What `uta loop dispatch` uses to start and watch an agent (role argv from `LaunchArgv`, `rex run`, the first-screen trust window, waiting for the program status to leave `working`) moved to `internal/agent`, shared by `uta loop` and the runner. `uta loop` behaves as before.
2. **A host reviewer is a rex block.** `rex run --label <run>-review -c <run>/review` with `claude --tools Read,Grep,Glob --strict-mcp-config --permission-mode auto` or `agy --mode plan`, and the prompt as its first message. The runner uses the rex on its own host. No host agent argv holds `-p` or `--print`; a test enforces it.
3. **Folder trust.** The runner accepts the trust dialog only when the cwd is inside its own state directory, which it created. Any other dialog stops the step with the existing `loop:trust-dialog` machine code ([decision 0007](0007-trust-dialog-stop.md)) as the run's stop reason, and the block is closed.
4. **Turn end and timeout.** The turn ends when the block's program status leaves `working`. At `lane_timeout` the runner sends Escape, closes the block and records `the <harness> reviewer timed out after <duration>`.
5. **Verdict.** The reviewer's final message is the one-line JSON verdict; the runner reads the screen with `rex capture` (unwrapped) before closing the block, and `parseReviewVerdict` keeps the last verdict object. A rate limit is read from the captured text with `IsRateLimitError`.
6. **Tokens.** None are recorded for a host reviewer: it runs on a subscription, and `daily_token_cap` bounds gateway spend.

## Alternatives considered

- **Keep `-p` for host reviewers.** Rejected by the owner's rule.
- **Drop the host families.** Rejected: the owner kept the Claude and Gemini review families.

## Consequences

- A `host-readonly` review needs a rex server reachable from the runner. Without one the reviewer step fails to start and the run stops with the reason; nothing falls back to `-p`.
- A new stop reason, `loop:trust-dialog …`, can now appear in a run's journal and issue packet.
- The screen is the verdict channel, and the screen also shows what the reviewer read, so a `{"verdict":"pass"}` quoted in `diff.patch` can be on it. Every review therefore carries a random nonce: the prompt asks for it in the verdict, and only an object with that exact nonce counts. The diff was snapshotted before the nonce existed, so it cannot carry one.
- A reviewer that ended in error (a timeout, a failed start, a lost screen) never approves, whatever its screen holds; a missing or unparseable verdict is a rejection, as before.
