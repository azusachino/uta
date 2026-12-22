package runner

import (
	"fmt"
	"strings"
)

// lanePrompt is the whole instruction a lane receives: the issue exactly as it was
// snapshotted at claim time, the failed gate output on a fix round, and the rules
// that keep the lane inside its container. Nothing else reaches the model, and no
// later edit to the issue body can change what the lane was asked to do.
func lanePrompt(state RunState, role, gateLog string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the uta runner %s working %s issue #%d.\n\n", role, state.Repo, state.Issue)
	fmt.Fprintf(&b, "## Issue\n\n%s\n\n%s\n\n", state.IssueTitle, strings.TrimSpace(state.IssueBody))
	if role == RoleFixer {
		b.WriteString("## Why you are here\n\n")
		b.WriteString("The independent gate or the reviewer rejected the previous work. ")
		b.WriteString("Fix the cause, keep what already works, and commit again.\n\n")
		// A rejected review is answered by the reviewer's own words. The gate log
		// belongs to a gate that passed, so it is never labelled as the failure.
		switch {
		case state.LastReviewReason != "" && state.GateVerdict == GatePass:
			fmt.Fprintf(&b, "## Reviewer feedback\n\n%s\n\n", strings.TrimSpace(state.LastReviewReason))
		case gateLog != "":
			fmt.Fprintf(&b, "## The failed gate\n\n```\n%s\n```\n\n", strings.TrimSpace(gateLog))
		}
	}
	b.WriteString("## Rules\n\n")
	b.WriteString("- Work only inside /workspace. There is no network except the model route.\n")
	b.WriteString("- Follow the repository's own AGENTS.md and CLAUDE.md instructions.\n")
	b.WriteString("- Commit your work on the branch that is already checked out, with a conventional message.\n")
	b.WriteString("- Do not push, do not create branches, and do not try to reach GitHub: this container holds no GitHub credential.\n")
	b.WriteString("- Leave the worktree clean. Anything uncommitted is discarded; if you made no commit, the run stops.\n")
	b.WriteString("- Run the repository's own checks before you finish if they are quick enough.\n")
	b.WriteString("- If the issue or this environment is broken so the work cannot be done, make no commit and say in your reply what is broken. Nobody answers during the run. Never include a secret value.\n")
	b.WriteString("\nWhen you are done, reply with a short summary of what changed.\n")
	return b.String()
}
