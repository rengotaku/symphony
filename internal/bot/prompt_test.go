package bot

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestBuildPrompt_IncludesSystemRoleAndTrigger(t *testing.T) {
	ctx := IssueContext{
		Thread:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		IssueTitle: "Investigate intermittent 500s",
		IssueBody:  "Some 500s on /api/v1/foo",
		BotName:    "symphony-bot-rengotaku",
		Trigger: MentionEvent{
			AuthorLogin: "alice",
			CommentID:   100,
			Body:        "@symphony what could cause this?",
			CreatedAt:   time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC),
		},
	}
	prompt := BuildPrompt(ctx)
	assert.Contains(t, prompt, "symphony-bot-rengotaku", "system role names the bot from BotName")
	assert.Contains(t, prompt, "Q&A only", "system role declares Q&A constraint")
	assert.Contains(t, prompt, "MUST NOT", "system role forbids state-changing actions")
	assert.Contains(t, prompt, "owner/repo#42", "thread key surfaced")
	assert.Contains(t, prompt, "Investigate intermittent 500s", "issue title surfaced")
	assert.Contains(t, prompt, "Some 500s on /api/v1/foo", "issue body surfaced")
	assert.Contains(t, prompt, "@alice", "trigger author surfaced")
	assert.Contains(t, prompt, "what could cause this?", "trigger body surfaced")
}

// TestBuildPrompt_BotNameConfigurable verifies that swapping BotName changes
// the bot identity rendered into the system role. This is the test seam for
// #29: bot name must be config-driven, not hardcoded.
func TestBuildPrompt_BotNameConfigurable(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "o/r", Number: 1},
		BotName: "alice-bot-acme",
		Trigger: MentionEvent{CommentID: 1, Body: "@alice ping"},
	})
	assert.Contains(t, prompt, "alice-bot-acme", "config-supplied bot name must be rendered")
	assert.NotContains(t, prompt, "symphony-bot-rengotaku", "no hardcoded bot name leaks through")
}

// TestBuildPrompt_BotNameEmptyFallback covers the safety net: if config did
// not supply a bot name (test or partial wiring), the prompt still renders
// without a stray "**" that would unbalance the markdown.
func TestBuildPrompt_BotNameEmptyFallback(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "o/r", Number: 1},
		Trigger: MentionEvent{CommentID: 1, Body: "@symphony ping"},
	})
	assert.Contains(t, prompt, "the assistant", "empty BotName falls back to a generic label")
}

func TestBuildPrompt_DropsBotComments(t *testing.T) {
	history := []Comment{
		{ID: 1, Body: "human comment", User: &CommentUser{Login: "alice", Type: "User"}, CreatedAt: time.Now()},
		{ID: 2, Body: "earlier bot reply", User: &CommentUser{Login: "symphony-bot-rengotaku[bot]", Type: "Bot"}, CreatedAt: time.Now()},
	}
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		History: history,
		Trigger: MentionEvent{CommentID: 99, Body: "ping"},
	})
	assert.Contains(t, prompt, "human comment", "user comment kept")
	assert.NotContains(t, prompt, "earlier bot reply", "bot comment must be excluded (#20 やってはいけないこと #4)")
}

func TestBuildPrompt_ExcludesTriggerFromHistory(t *testing.T) {
	now := time.Now()
	history := []Comment{
		{ID: 7, Body: "older context", User: &CommentUser{Login: "alice"}, CreatedAt: now.Add(-time.Hour)},
		{ID: 8, Body: "@symphony-bot-rengotaku trigger body", User: &CommentUser{Login: "alice"}, CreatedAt: now},
	}
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		History: history,
		Trigger: MentionEvent{CommentID: 8, Body: "@symphony-bot-rengotaku trigger body", AuthorLogin: "alice", CreatedAt: now},
	})
	assert.Contains(t, prompt, "older context")
	// The trigger body should appear exactly once (under Latest mention),
	// not duplicated under Recent comments.
	count := strings.Count(prompt, "trigger body")
	assert.Equal(t, 1, count, "trigger comment must not be duplicated in history block")
}

func TestBuildPrompt_CapsHistoryAtPromptMaxHistory(t *testing.T) {
	history := make([]Comment, PromptMaxHistory+5)
	for i := range history {
		history[i] = Comment{
			ID:        int64(1000 + i),
			Body:      "comment-" + itoa(i),
			User:      &CommentUser{Login: "alice"},
			CreatedAt: time.Now(),
		}
	}
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		History: history,
		Trigger: MentionEvent{CommentID: 99, Body: "ping"},
	})
	// Earliest 5 must be dropped; the most recent PromptMaxHistory remain.
	assert.NotContains(t, prompt, "comment-0", "oldest comment outside cap must be dropped")
	assert.NotContains(t, prompt, "comment-4", "comment just outside cap must be dropped")
	assert.Contains(t, prompt, "comment-5", "first kept comment present")
	assert.Contains(t, prompt, "comment-"+itoa(PromptMaxHistory+4), "newest kept comment present")
}

// TestBuildPrompt_IssueOpsModeRendersIssueOpsRole asserts the Issue Ops
// system role is selected when Mode=ModeIssueOps and that the Q&A-only
// prohibition is replaced by the broader Issue Ops capability list.
func TestBuildPrompt_IssueOpsModeRendersIssueOpsRole(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		Mode:    ModeIssueOps,
		BotName: "symphony-bot-rengotaku",
		Trigger: MentionEvent{CommentID: 1, Body: "@symphony"},
	})
	assert.Contains(t, prompt, "Issue Ops", "Issue Ops role title surfaced")
	assert.Contains(t, prompt, "gh issue edit", "issue edit capability surfaced")
	assert.Contains(t, prompt, "addSubIssue", "sub-issue capability surfaced")
	assert.NotContains(t, prompt, "Q&A only", "Issue Ops must not advertise Q&A-only")
	// PR Ops scope must be excluded so Backlog runs cannot push.
	assert.Contains(t, prompt, "MUST NOT run `git commit`", "code-change push prohibition retained for Backlog")
}

// TestBuildPrompt_PROpsModeRendersPROpsRole asserts the PR Ops system role
// is selected when Mode=ModePROps and includes the git push / pr edit
// capability list.
func TestBuildPrompt_PROpsModeRendersPROpsRole(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		Mode:    ModePROps,
		BotName: "symphony-bot-rengotaku",
		Trigger: MentionEvent{CommentID: 1, Body: "@symphony"},
	})
	assert.Contains(t, prompt, "PR Ops", "PR Ops role title surfaced")
	assert.Contains(t, prompt, "git push", "push capability surfaced")
	assert.Contains(t, prompt, "gh pr edit", "PR body edit capability surfaced")
	assert.NotContains(t, prompt, "Q&A only", "PR Ops must not advertise Q&A-only")
	// Sub-issue creation belongs to Issue Ops.
	assert.NotContains(t, prompt, "addSubIssue", "PR Ops must not advertise sub-issue creation")
}

// TestBuildPrompt_EmptyModeFallsBackToQA guards backwards compatibility:
// callers that haven't migrated to Mode (legacy tests, pre-#30 wiring)
// must still get the conservative Q&A-only role.
func TestBuildPrompt_EmptyModeFallsBackToQA(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		BotName: "symphony-bot-rengotaku",
		Trigger: MentionEvent{CommentID: 1, Body: "@symphony"},
	})
	assert.Contains(t, prompt, "Q&A only", "empty mode falls back to Q&A role")
	assert.Contains(t, prompt, "MUST NOT modify, commit, push", "empty mode keeps full Q&A prohibition")
}

func TestBuildPrompt_TruncatesLongComments(t *testing.T) {
	longBody := strings.Repeat("x", PromptCommentBodyMaxChars+200)
	history := []Comment{
		{ID: 1, Body: longBody, User: &CommentUser{Login: "alice"}, CreatedAt: time.Now()},
	}
	prompt := BuildPrompt(IssueContext{
		Thread:  ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		History: history,
		Trigger: MentionEvent{CommentID: 99, Body: "ping"},
	})
	assert.Contains(t, prompt, "(truncated)", "oversized comment must be truncated")
}

// itoa is a tiny dependency-free strconv.Itoa to keep the test imports
// minimal (the file already pulls in strings/time/testing).
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
