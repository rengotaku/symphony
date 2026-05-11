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
