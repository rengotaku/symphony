package bot

import (
	"bytes"
	_ "embed"
	"fmt"
	"strings"
	"text/template"
	"time"
)

// Role templates are stored as standalone Markdown files under prompts/ so
// they can be diffed and reviewed without wading through Go escape
// sequences. They are embedded at build time so production binaries are
// still self-contained.
//
//go:embed prompts/qa.md
var qaRoleSource string

//go:embed prompts/issue_ops.md
var issueOpsRoleSource string

//go:embed prompts/pr_ops.md
var prOpsRoleSource string

// Each role file uses text/template `{{.BotName}}` as the single rendered
// variable so the model addresses itself by the configured GitHub App
// login. Parsing happens once at init; rendering is per-mention.
var (
	qaRoleTmpl       = template.Must(template.New("qa").Parse(qaRoleSource))
	issueOpsRoleTmpl = template.Must(template.New("issue_ops").Parse(issueOpsRoleSource))
	prOpsRoleTmpl    = template.Must(template.New("pr_ops").Parse(prOpsRoleSource))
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
	// PR-direct mentions (#37) route on Thread = parent Issue but the
	// conversation lives on Source = PR. Surface this so Claude does not
	// confuse the two; otherwise it would happily talk about the issue
	// number when the user is asking about the PR.
	if src := ctx.Trigger.ResolvedSource(); src != ctx.Thread {
		switch ctx.Trigger.SourceKind {
		case SourceKindPRReviewLine:
			fmt.Fprintf(&sb, "### Source\n\nPR review-line comment on %s (parent Issue: %s)\n\n",
				src.String(), ctx.Thread.String())
		default:
			fmt.Fprintf(&sb, "### Source\n\nPR thread %s (parent Issue: %s)\n\n",
				src.String(), ctx.Thread.String())
		}
		renderReviewContext(&sb, ctx.Trigger.ReviewContext)
	}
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
//
// The actual role text lives in prompts/{qa,issue_ops,pr_ops}.md so it can
// be reviewed and diffed as plain Markdown.
func systemRole(mode Mode, botName string) string {
	name := strings.TrimSpace(botName)
	if name == "" {
		name = "the assistant"
	}
	var tmpl *template.Template
	switch mode {
	case ModeIssueOps:
		tmpl = issueOpsRoleTmpl
	case ModePROps:
		tmpl = prOpsRoleTmpl
	default:
		tmpl = qaRoleTmpl
	}
	var buf bytes.Buffer
	// The template is parsed once at init and renders a single {{.BotName}}
	// variable; failure here would indicate a corrupted embed, which is a
	// build-time concern, not a runtime one. Falling back to the raw source
	// rather than panicking keeps the bot resilient if a future template
	// edit introduces a typo on a hot path.
	if err := tmpl.Execute(&buf, struct{ BotName string }{BotName: name}); err != nil {
		return strings.ReplaceAll(tmpl.Name(), "{{.BotName}}", name)
	}
	return strings.TrimRight(buf.String(), "\n")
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

// renderReviewContext appends the diff anchor (path / line / hunk) for a
// PR review-line mention so Claude sees the exact code the user is asking
// about. No-op when the context is empty (i.e. not a review-line mention
// or the hunk is missing).
func renderReviewContext(sb *strings.Builder, rc ReviewLineContext) {
	if rc.Path == "" && rc.DiffHunk == "" {
		return
	}
	sb.WriteString("### Review-line anchor\n\n")
	if rc.Path != "" {
		if rc.Line > 0 {
			fmt.Fprintf(sb, "- File: `%s` (line %d)\n", rc.Path, rc.Line)
		} else {
			fmt.Fprintf(sb, "- File: `%s` (outdated — line no longer in diff)\n", rc.Path)
		}
	}
	if rc.InReplyToID > 0 {
		fmt.Fprintf(sb, "- In reply to review comment #%d\n", rc.InReplyToID)
	}
	if hunk := strings.TrimSpace(rc.DiffHunk); hunk != "" {
		sb.WriteString("\n```diff\n")
		sb.WriteString(hunk)
		sb.WriteString("\n```\n\n")
	} else {
		sb.WriteString("\n")
	}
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
