package bot

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestBuildPrompt_IssueMentionPointsAtIssueThread covers the default issue
// path: the prompt names the issue thread as the reply target, labels it
// as "issue", and quotes the mention verbatim. The minimal shape is the
// whole API surface — there is no system role, no thread history, no
// truncation; the model relies on `--resume` for prior turns and on
// `gh api` for first-turn issue body lookup.
func TestBuildPrompt_IssueMentionPointsAtIssueThread(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		Trigger: MentionEvent{
			Thread:      ThreadKey{NameWithOwner: "owner/repo", Number: 42},
			AuthorLogin: "alice",
			Body:        "@symphony なんで CI が落ちてる？",
		},
	})
	assert.Contains(t, prompt, "owner/repo#42", "thread surfaced as reply target")
	assert.Contains(t, prompt, "(issue)", "issue mentions are labelled 'issue', not 'PR'")
	assert.Contains(t, prompt, "@alice:", "trigger author surfaced verbatim")
	assert.Contains(t, prompt, "なんで CI が落ちてる？", "mention body surfaced verbatim")
}

// TestBuildPrompt_PRDirectMentionRoutesToPRSurface guards #37: PR-direct
// mentions have Thread = parent Issue but Source = PR. The reply must
// land on the PR (where the human is reading), so the prompt names the
// PR (not the parent issue) and labels it as "PR".
func TestBuildPrompt_PRDirectMentionRoutesToPRSurface(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		Trigger: MentionEvent{
			Thread:      ThreadKey{NameWithOwner: "owner/repo", Number: 42},
			Source:      ThreadKey{NameWithOwner: "owner/repo", Number: 99},
			SourceKind:  SourceKindPRConversation,
			AuthorLogin: "alice",
			Body:        "@symphony rebase してくれ",
		},
	})
	assert.Contains(t, prompt, "owner/repo#99", "reply target is the PR (Source), not the parent issue")
	assert.NotContains(t, prompt, "owner/repo#42", "parent issue must not be named as reply target")
	assert.Contains(t, prompt, "(PR)", "PR mentions are labelled 'PR'")
}

// TestBuildPrompt_PRReviewLineMentionLabelledAsPR ensures review-line
// comments (Files-changed tab) are also labelled PR — the dispatcher's
// PostReviewReply path will land the reply at the right inline anchor;
// the prompt only needs to name the surface so the model writes a reply
// suitable for that channel.
func TestBuildPrompt_PRReviewLineMentionLabelledAsPR(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		Trigger: MentionEvent{
			Thread:      ThreadKey{NameWithOwner: "owner/repo", Number: 1},
			Source:      ThreadKey{NameWithOwner: "owner/repo", Number: 7},
			SourceKind:  SourceKindPRReviewLine,
			AuthorLogin: "bob",
			Body:        "@symphony この行に nil チェック要らんやろ",
		},
	})
	assert.Contains(t, prompt, "owner/repo#7 (PR)", "review-line is still a PR-class surface")
}

// TestBuildPrompt_TrimsWhitespaceAroundMentionBody guards against trailing
// newlines from GitHub's API leaking into the prompt as blank lines —
// claude tends to mistake those for separator semantics in markdown
// instructions.
func TestBuildPrompt_TrimsWhitespaceAroundMentionBody(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread: ThreadKey{NameWithOwner: "o/r", Number: 1},
		Trigger: MentionEvent{
			Thread:      ThreadKey{NameWithOwner: "o/r", Number: 1},
			AuthorLogin: "alice",
			Body:        "\n\n  @symphony hi  \n\n",
		},
	})
	assert.Contains(t, prompt, "@symphony hi")
	// Exactly one trailing newline; no triple-newline gap before it.
	assert.False(t, strings.Contains(prompt, "\n\n\n"), "no blank-line runs introduced by trimming")
}

// TestBuildPrompt_FallbackAuthorWhenLoginMissing covers a synthesised /
// test-only event that arrives without AuthorLogin. The mention block
// must still render so the model has something to react to; the role
// rules (~/.claude/rules/role.md) instruct claude on how to address an
// unknown caller.
func TestBuildPrompt_FallbackAuthorWhenLoginMissing(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread: ThreadKey{NameWithOwner: "o/r", Number: 1},
		Trigger: MentionEvent{
			Thread: ThreadKey{NameWithOwner: "o/r", Number: 1},
			Body:   "@symphony ping",
		},
	})
	assert.Contains(t, prompt, "@unknown:", "missing AuthorLogin renders as @unknown rather than a stray @ symbol")
}

// TestBuildPrompt_DoesNotInstructDirectPost verifies that the prompt does NOT
// instruct claude to post a comment directly. With Plan B (#253) claude outputs
// reply text only; the daemon posts it via postReply. A direct `gh issue comment`
// call inside the sandbox would create a 1st comment, and the daemon posting
// out.Reply would create a 2nd — this test guards against that regression.
func TestBuildPrompt_DoesNotInstructDirectPost(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		Trigger: MentionEvent{
			Thread:      ThreadKey{NameWithOwner: "owner/repo", Number: 42},
			AuthorLogin: "alice",
			Body:        "@symphony なんで CI が落ちてる？",
		},
	})
	assert.NotContains(t, prompt, "コメントで返信せよ",
		"prompt must not instruct direct comment posting; daemon posts the reply")
	assert.NotContains(t, prompt, "gh issue comment",
		"prompt must not reference gh issue comment directly")
}

// TestBuildSalvageRetryPrompt_DoesNotInstructDirectPost verifies the salvage
// retry prompt does NOT instruct claude to call `gh issue comment` or similar.
// With Plan B (#253) all comments are posted by the daemon; the salvage prompt
// must tell claude to output text only so the daemon can post exactly 1 comment.
func TestBuildSalvageRetryPrompt_DoesNotInstructDirectPost(t *testing.T) {
	ev := MentionEvent{
		Thread:      ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		Source:      ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind:  SourceKindPRConversation,
		AuthorLogin: "bob",
	}
	prompt := BuildSalvageRetryPrompt(ev)
	assert.NotContains(t, prompt, "コメントせよ",
		"salvage prompt must not instruct direct comment posting")
	assert.NotContains(t, prompt, "gh issue comment",
		"salvage prompt must not reference gh issue comment")
	assert.NotContains(t, prompt, "コメント送信",
		"salvage prompt must not mention comment sending")
}

// TestBuildSalvageRetryPrompt_OutputsReplyTextForOptions verifies that salvage
// prompt options (2) and (3) instruct claude to output text (for daemon to post)
// rather than calling gh issue comment directly.
func TestBuildSalvageRetryPrompt_OutputsReplyTextForOptions(t *testing.T) {
	ev := MentionEvent{
		Thread:      ThreadKey{NameWithOwner: "o/r", Number: 5},
		AuthorLogin: "alice",
	}
	prompt := BuildSalvageRetryPrompt(ev)
	assert.Contains(t, prompt, "出力せよ",
		"salvage prompt must instruct text output for options (2) and (3)")
	assert.Contains(t, prompt, "直前のターン",
		"salvage prompt must reference the prior turn context")
}

// TestBuildPrompt_ExitPlanModeGuard_AddedWhenTrue guards #435 案1: when
// ExitPlanModeGuard is set on the IssueContext, BuildPrompt must prepend
// the plan-mode inhibitor text so Claude does not treat the next user
// message as a plan approval/rejection on resume turns.
func TestBuildPrompt_ExitPlanModeGuard_AddedWhenTrue(t *testing.T) {
	prompt := BuildPrompt(IssueContext{
		Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		Trigger: MentionEvent{
			Thread:      ThreadKey{NameWithOwner: "owner/repo", Number: 42},
			AuthorLogin: "alice",
			Body:        "実装を進めてください",
		},
		ExitPlanModeGuard: true,
	})
	assert.Contains(t, prompt, "ExitPlanMode",
		"guard text must reference ExitPlanMode when ExitPlanModeGuard is true")
	assert.Contains(t, prompt, "owner/repo#42",
		"thread must still appear in the guarded prompt")
	assert.Contains(t, prompt, "実装を進めてください",
		"mention body must still appear in the guarded prompt")
	// Guard must come before the mention body so Claude reads the instruction
	// before interpreting the user message.
	guardIdx := strings.Index(prompt, "ExitPlanMode")
	bodyIdx := strings.Index(prompt, "実装を進めてください")
	assert.Less(t, guardIdx, bodyIdx, "guard text must precede the mention body")
}

// TestBuildPrompt_ExitPlanModeGuard_AbsentWhenFalse guards #435 案1: when
// ExitPlanModeGuard is false (default) the prompt is identical to the
// pre-#435 format so existing callers that do not set the field are
// unaffected.
func TestBuildPrompt_ExitPlanModeGuard_AbsentWhenFalse(t *testing.T) {
	ctx := IssueContext{
		Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		Trigger: MentionEvent{
			Thread:      ThreadKey{NameWithOwner: "owner/repo", Number: 42},
			AuthorLogin: "alice",
			Body:        "調査してください",
		},
		// ExitPlanModeGuard intentionally omitted (false by default)
	}
	prompt := BuildPrompt(ctx)
	assert.NotContains(t, prompt, "ExitPlanMode",
		"guard text must not appear when ExitPlanModeGuard is false")
}
