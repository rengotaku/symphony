package bot

import (
	"fmt"

	"symphony/internal/config"
)

// Mode is the operational mode the bot adopts for a single mention. It is
// derived from the Project v2 Status of the item that carries the mention
// (#30): Backlog → Issue Ops, In Review → PR Ops. Q&A is implicit in every
// mode — the model decides whether the user is asking a question or
// requesting an operation based on the trigger comment.
type Mode string

const (
	// ModeIssueOps is the bot's mode for Backlog items: spec triage,
	// issue body edits, and sub-issue creation. Code modification is NOT
	// permitted.
	ModeIssueOps Mode = "issue_ops"
	// ModePROps is the bot's mode for In Review items: PR description
	// edits and code modifications culminating in `git commit`/`git push`
	// on the PR branch.
	ModePROps Mode = "pr_ops"
)

// ResolveMode maps a Project v2 Status option ID to its operational Mode.
// `issueOpsStatus` and `prOpsStatus` are the option IDs that gate each mode;
// production wiring passes config.StatusBacklog / config.StatusInReview, but
// the function takes them as arguments so tests (and a future env-driven
// override) can substitute alternate values without re-importing config.
//
// An empty status or any unmapped status returns a non-nil error so the
// caller MUST early-abort (#30 やってはいけないこと #4: status 取得失敗時に
// デフォルトモードで走らせない).
func ResolveMode(statusOptionID, issueOpsStatus, prOpsStatus string) (Mode, error) {
	switch statusOptionID {
	case "":
		return "", fmt.Errorf("mode resolve: status option id is empty")
	case issueOpsStatus:
		return ModeIssueOps, nil
	case prOpsStatus:
		return ModePROps, nil
	}
	return "", fmt.Errorf("mode resolve: unsupported status option id %q", statusOptionID)
}

// ResolveModeFromConfig resolves a mode using the package-level Status
// constants (config.StatusBacklog → IssueOps, config.StatusInReview →
// PROps). This is the production-default; callers needing custom mappings
// should call ResolveMode directly.
func ResolveModeFromConfig(statusOptionID string) (Mode, error) {
	return ResolveMode(statusOptionID, config.StatusBacklog, config.StatusInReview)
}
