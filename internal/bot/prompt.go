package bot

import (
	"fmt"
	"strings"
	"time"
)

// PromptMaxHistory caps how many recent comments are included as context.
// Token-budget protection: parent #12 forbids stuffing the whole comment
// history (#20 やってはいけないこと #3). The compaction strategy for very
// long threads is a future sub-issue.
const PromptMaxHistory = 20

// PromptCommentBodyMaxChars truncates each historical comment body so a
// single 50KB war-room dump cannot blow the prompt budget.
const PromptCommentBodyMaxChars = 1000

// IssueContext is the read-only thread state the prompt builder needs.
// IssueBody / IssueTitle come from the issue endpoint; History is the most
// recent comments newest-last (so the LLM reads them in chronological order).
//
// BotName is the GitHub App's bot login (without the `[bot]` suffix). It is
// rendered into the system role so the model addresses itself by the right
// identity. Empty is tolerated and falls back to a generic label.
type IssueContext struct {
	Thread     ThreadKey
	IssueTitle string
	IssueBody  string
	History    []Comment
	Trigger    MentionEvent
	BotName    string
}

// BuildPrompt assembles the Q&A prompt that gets piped to `claude -p` over
// stdin. Order matters: system role first (so claude knows it must not
// commit/push/PR), then thread context (issue + recent comments), then the
// user's latest mention as the "current question".
//
// Filtering rules (parent #12 + #20):
//   - Bot-authored comments are dropped to prevent the bot from echoing its
//     own past answers as if they were new context (やってはいけないこと #4).
//   - History is capped at PromptMaxHistory most-recent items.
//   - Each historical body is truncated at PromptCommentBodyMaxChars.
//   - The trigger comment is rendered separately (verbatim, untruncated)
//     so the LLM always sees the full question even if the cap drops it
//     from the History slice.
func BuildPrompt(ctx IssueContext) string {
	var sb strings.Builder
	sb.WriteString(systemRole(ctx.BotName))
	sb.WriteString("\n\n")

	fmt.Fprintf(&sb, "## Thread: %s\n\n", ctx.Thread.String())
	if ctx.IssueTitle != "" {
		fmt.Fprintf(&sb, "### Issue title\n\n%s\n\n", ctx.IssueTitle)
	}
	if body := strings.TrimSpace(ctx.IssueBody); body != "" {
		fmt.Fprintf(&sb, "### Issue body\n\n%s\n\n", truncateBody(body, PromptCommentBodyMaxChars))
	}

	hist := selectHistory(ctx.History, ctx.Trigger.CommentID)
	if len(hist) > 0 {
		sb.WriteString("### Recent comments (oldest → newest)\n\n")
		for _, c := range hist {
			renderComment(&sb, c)
		}
	}

	sb.WriteString("### Latest mention (this is the user's current question)\n\n")
	renderTrigger(&sb, ctx.Trigger)

	sb.WriteString("\n---\n\n")
	sb.WriteString("Reply in the same language the user used (default: 日本語). ")
	sb.WriteString("Keep the answer concise and grounded in the thread context above.\n")
	return sb.String()
}

// systemRole is the bot's persona. It is intentionally explicit about the
// Q&A-only constraint because claude will otherwise default to its
// implementation-helper behaviour and may try to git push if the prompt
// happens to mention "fix this".
//
// botName is configurable per deployment (cfg.BotName). When empty, the
// model is told its identity is "the assistant" — production wiring should
// always pass a real login.
func systemRole(botName string) string {
	name := strings.TrimSpace(botName)
	if name == "" {
		name = "the assistant"
	}
	return fmt.Sprintf(`# Role

You are **%s**, a GitHub bot that answers questions on issues and PRs.

## Mode: Q&A only

- Read the thread context and the user's latest mention.
- Reply with a short, helpful answer.
- You MAY read files in the worktree to ground the answer.
- You MUST NOT modify, commit, push, or open / merge / close any PR.
- You MUST NOT run `+"`git push`"+`, `+"`gh pr create`"+`, `+"`gh pr merge`"+`, or any state-changing GitHub command.
- If the user asks you to make code changes, politely explain that this thread is in Q&A mode and link them to the parent issue.`, name)
}

// selectHistory removes bot comments and the trigger comment, then keeps
// the last PromptMaxHistory entries. The trigger is excluded so it is not
// duplicated below the History block.
func selectHistory(all []Comment, triggerID int64) []Comment {
	out := make([]Comment, 0, len(all))
	for _, c := range all {
		if c.IsBot() {
			continue
		}
		if c.ID == triggerID {
			continue
		}
		out = append(out, c)
	}
	if len(out) > PromptMaxHistory {
		out = out[len(out)-PromptMaxHistory:]
	}
	return out
}

func renderComment(sb *strings.Builder, c Comment) {
	author := "(unknown)"
	if c.User != nil && c.User.Login != "" {
		author = c.User.Login
	}
	ts := c.CreatedAt.UTC().Format(time.RFC3339)
	fmt.Fprintf(sb, "#### @%s · %s\n\n%s\n\n", author, ts, truncateBody(c.Body, PromptCommentBodyMaxChars))
}

func renderTrigger(sb *strings.Builder, ev MentionEvent) {
	author := ev.AuthorLogin
	if author == "" {
		author = "(unknown)"
	}
	ts := ev.CreatedAt.UTC().Format(time.RFC3339)
	fmt.Fprintf(sb, "#### @%s · %s\n\n%s\n", author, ts, strings.TrimSpace(ev.Body))
}

// truncateBody returns body capped at maxChars, suffixed with a marker when
// truncated so the LLM does not assume the user's text ended mid-sentence.
func truncateBody(body string, maxChars int) string {
	r := []rune(body)
	if len(r) <= maxChars {
		return body
	}
	return string(r[:maxChars]) + "\n\n…(truncated)"
}
