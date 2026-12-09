# Agent instructions for uta

Read [CONTRIBUTING.md](CONTRIBUTING.md) first: the layout, the registry seam, the compatibility rules and the release steps apply to agents as well.

- `make check` must pass before every commit. A failing gate is a blocker, not a reason to try an easier check.
- Keep the stable interface stable: exit codes `0`–`3`, `name:code` machine codes and `--json` shapes. Changing one needs a decision record and a changelog entry in the same change.
- Every behaviour change carries a test that fails when the change is reverted.
- Commit with the noreply author identity the repository is configured with; never put a personal email in a commit.
- Never force-push, rewrite published tags or publish a release without the maintainer's approval.
