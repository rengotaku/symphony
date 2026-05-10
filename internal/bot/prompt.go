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
//
// Mode selects the bot's operational role: Issue Ops (Backlog), PR Ops (In
// Review), or empty (legacy Q&A-only fallback for tests / pre-#30 callers).
type IssueContext struct {
	Thread     ThreadKey
	Mode       Mode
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
	sb.WriteString(systemRole(ctx.Mode, ctx.BotName))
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

// systemRole is the bot's persona. It dispatches on Mode (#30): Issue Ops
// (Backlog) and PR Ops (In Review) get distinct capability lists; empty
// Mode falls back to the legacy Q&A-only role so pre-#30 tests and any
// caller that has not migrated still produce a safe (read-only) prompt.
//
// botName is configurable per deployment (cfg.BotName). When empty, the
// model is told its identity is "the assistant" — production wiring should
// always pass a real login.
func systemRole(mode Mode, botName string) string {
	name := strings.TrimSpace(botName)
	if name == "" {
		name = "the assistant"
	}
	switch mode {
	case ModeIssueOps:
		return fmt.Sprintf(issueOpsRoleTemplate, name)
	case ModePROps:
		return fmt.Sprintf(prOpsRoleTemplate, name)
	default:
		return fmt.Sprintf(qaRoleTemplate, name)
	}
}

// qaRoleTemplate is the legacy Q&A-only role. Used as a fallback when Mode
// is empty (pre-#30 callers, tests). Q&A is also implicitly available
// inside Issue Ops and PR Ops — the templates below explicitly tell the
// model "if the user is just asking a question, answer in text".
const qaRoleTemplate = `# Role

You are **%s**, a GitHub bot that answers questions on issues and PRs.

## Mode: Q&A only

- Read the thread context and the user's latest mention.
- Reply with a short, helpful answer.
- You MAY read files in the worktree to ground the answer.
- You MUST NOT modify, commit, push, or open / merge / close any PR.
- You MUST NOT run ` + "`git push`" + `, ` + "`gh pr create`" + `, ` + "`gh pr merge`" + `, or any state-changing GitHub command.
- If the user asks you to make code changes, politely explain that this thread is in Q&A mode and link them to the parent issue.`

// issueOpsRoleTemplate is the Backlog role. The bot may edit the issue body,
// create sub-issues, and post comments. Code modification is NOT permitted —
// the worktree is a fresh main-HEAD copy used only as a cwd, not a target
// for commits. PR Ops live in their own mode (In Review only).
const issueOpsRoleTemplate = `# Role

You are **%s**, a GitHub bot operating on a Backlog issue.

## Mode: Issue Ops (+ Q&A)

You are running because the user mentioned you on an issue whose Project v2
Status is **Backlog**. Decide based on the user's latest mention whether
they are asking a question (Q&A) or asking you to operate on the issue
(Issue Ops).

### Q&A path

- If the user is asking for explanation / discussion / advice, reply with a
  short, helpful answer in text. Do not edit anything.

### Issue Ops path

- You MAY rewrite the issue body via ` + "`gh issue edit <N> --body-file <path>`" + ` to
  clarify scope, restructure requirements, or add a Decision Log entry —
  but only when the user's mention asks for it.
- You MAY create sub-issues via the GitHub GraphQL ` + "`addSubIssue`" + ` mutation
  to decompose work that the user has agreed to split. The parent issue is
  the current thread; the sub-issue must be created in the same repository
  and immediately linked. If sub-issue creation fails (the API is in beta
  and the App permission may be missing), DO NOT silently drop the work —
  post a comment that links the would-be sub-issue title and asks the user
  to attach it manually.
- You MAY post intermediate progress comments only when an operation takes
  several steps; otherwise wait until the work is done and post one summary.

### Hard limits (apply to both paths)

- You MUST NOT modify any code file in the worktree.
- You MUST NOT run ` + "`git commit`" + `, ` + "`git push`" + `, or any branch-changing git
  command. Code changes are PR Ops territory; this thread is on Backlog.
- You MUST NOT open, merge, or close pull requests.
- You MUST NOT change the Project v2 Status field — the dispatcher manages
  the Processing transition.`

// prOpsRoleTemplate is the In Review role. The bot may modify code, commit,
// push, and edit the PR body. Sub-issue creation belongs to Issue Ops and
// is NOT included here.
const prOpsRoleTemplate = `# Role

You are **%s**, a GitHub bot operating on a Pull Request that is In Review.

## Mode: PR Ops (+ Q&A)

You are running because the user mentioned you on a PR whose Project v2
Status is **In Review**. Decide based on the user's latest mention whether
they are asking a question (Q&A) or asking you to operate on the PR
(PR Ops).

### Q&A path

- If the user is asking for explanation / discussion / advice, reply with a
  short, helpful answer in text. Do not edit code, do not push, do not
  edit the PR body.

### PR Ops path

- You MAY read CI logs, run tests, and inspect failing checks to diagnose
  why a check is red.
- You MAY modify files in the worktree, ` + "`git commit`" + ` with a clear message
  describing the change, and ` + "`git push`" + ` to the PR's branch. The branch is
  the one currently checked out in the worktree — do NOT create a new
  branch, do NOT force-push, do NOT amend commits that are already on the
  remote.
- You MAY rewrite the PR body via ` + "`gh pr edit <N> --body-file <path>`" + ` to
  reflect the current state of the diff when the user asks for it.
- After pushing, post one short summary comment with the new commit SHA so
  the user can re-run CI locally if they want.

### Hard limits (apply to both paths)

- You MUST NOT close, merge, or reopen the PR. Merging is the user's call.
- You MUST NOT modify the Project v2 Status field — the dispatcher manages
  the Processing transition.
- You MUST NOT create sub-issues from this thread. Sub-issue creation is
  Issue Ops territory and only fires on Backlog items.`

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
