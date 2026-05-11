package bot

import (
	"fmt"
	"strings"
)

// IssueContext is the per-turn input the prompt builder needs. It is
// intentionally narrow: with `claude --resume <session>` the model already
// holds the full thread context from prior turns, and on a first turn the
// model fetches the issue/PR body itself via `gh api ...`. Re-rendering
// title / body / history into every prompt would only duplicate context
// the model already has (or can fetch on demand) and would burn tokens
// against the cost cap.
//
// What the prompt MUST carry on every turn:
//   - The thread to reply on, so the model targets the right
//     `gh api .../comments` endpoint.
//   - The verbatim mention text, so the model sees exactly what the
//     human said this turn (no truncation, no rewording).
//
// Mode / BotName / IssueTitle / IssueBody / History are not used here;
// role guidance is delivered via ~/.claude/rules/role.md (mode-specific
// bind in the sandbox), and bot identity reaches the model through the
// mention text itself ("@symphony-bot-rengotaku ...").
type IssueContext struct {
	Thread  ThreadKey
	Trigger MentionEvent
}

// BuildPrompt renders the per-turn instruction piped to `claude -p` over
// stdin. Output shape (Japanese is the team's working language for bot
// directives; the role file tells claude to mirror the user's language in
// the actual reply):
//
//	下記のメンションを確認して owner/repo#42 (issue) にコメントで返信せよ。
//
//	@alice:
//	@symphony-bot-rengotaku なんで CI が落ちてる？
//
// PR-direct mentions (#37) carry Source = PR while Thread = parent Issue;
// we route on Trigger.ResolvedSource so the model replies in the surface
// the user is actually looking at.
func BuildPrompt(ctx IssueContext) string {
	target := ctx.Trigger.ResolvedSource()
	label := "issue"
	switch ctx.Trigger.SourceKind {
	case SourceKindPRConversation, SourceKindPRReviewLine:
		label = "PR"
	}

	author := strings.TrimSpace(ctx.Trigger.AuthorLogin)
	if author == "" {
		author = "unknown"
	}
	body := strings.TrimSpace(ctx.Trigger.Body)

	return fmt.Sprintf(
		"下記のメンションを確認して %s (%s) にコメントで返信せよ。\n\n@%s:\n%s\n",
		target.String(), label, author, body,
	)
}
