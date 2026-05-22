package runner

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildFirstThingPrompt_StandaloneIssue(t *testing.T) {
	in := FirstThingInput{
		ItemID:      "item-1",
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 42,
		IssueTitle:  "Implement auth module",
		IssueBody:   "This issue describes the auth module implementation.",
	}
	prompt := BuildFirstThingPrompt(in)

	assert.Contains(t, prompt, "owner/repo#42")
	assert.Contains(t, prompt, "Implement auth module")
	assert.Contains(t, prompt, "This issue describes the auth module implementation.")
	// standalone issue must not have parent/sibling sections
	assert.NotContains(t, prompt, "## 親 issue:")
	assert.NotContains(t, prompt, "## 完了済み兄弟 sub-issue")
	// new decision-point format — spec-hole detection
	assert.Contains(t, prompt, "仕様の穴")
	assert.Contains(t, prompt, "### 決断ポイント")
	assert.NotContains(t, prompt, "選択肢:")
	assert.Contains(t, prompt, "無効とみなされます")
	assert.Contains(t, prompt, "仕様判断ポイントは検出されませんでした")
	// 0件 is positive signal
	assert.Contains(t, prompt, "0 件が正しい出力")
	// no recommendation template
	assert.NotContains(t, prompt, "**推奨:**")
	// standalone issue prompt does not mention sibling check
	assert.NotContains(t, prompt, "完了済み兄弟 sub-issue がある場合")
}

func TestBuildFirstThingPrompt_SubIssueWithParentAndSiblings(t *testing.T) {
	in := FirstThingInput{
		ItemID:      "item-2",
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 10,
		IssueTitle:  "Sub: implement login",
		IssueBody:   "Login form implementation.",
		ParentIssue: &IssueRef{
			Owner:  "owner",
			Repo:   "repo",
			Number: 5,
			Title:  "Parent: auth system",
			Body:   "Parent issue describing the full auth system.",
		},
		DoneSiblings: []IssueRef{
			{
				Owner:  "owner",
				Repo:   "repo",
				Number: 7,
				Title:  "Sub: implement logout",
				Body:   "Logout was already done. Do not modify the session cookie name.",
			},
		},
	}
	prompt := BuildFirstThingPrompt(in)

	// Main issue present
	assert.Contains(t, prompt, "owner/repo#10")
	assert.Contains(t, prompt, "Sub: implement login")
	assert.Contains(t, prompt, "Login form implementation.")

	// Parent section present
	assert.Contains(t, prompt, "## 親 issue: owner/repo#5")
	assert.Contains(t, prompt, "Parent: auth system")

	// Sibling section present
	assert.Contains(t, prompt, "## 完了済み兄弟 sub-issue")
	assert.Contains(t, prompt, "owner/repo#7")
	assert.Contains(t, prompt, "Sub: implement logout")
	assert.Contains(t, prompt, "Do not modify the session cookie name.")

	// Sibling check instruction included when siblings present
	assert.Contains(t, prompt, "完了済み兄弟 sub-issue がある場合")
}

func TestBuildFirstThingPrompt_SubIssueNoSiblings(t *testing.T) {
	in := FirstThingInput{
		ItemID:      "item-3",
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 11,
		IssueTitle:  "Sub: first sub",
		IssueBody:   "First sub-issue.",
		ParentIssue: &IssueRef{
			Owner:  "owner",
			Repo:   "repo",
			Number: 5,
			Title:  "Parent",
			Body:   "Parent body.",
		},
		DoneSiblings: nil,
	}
	prompt := BuildFirstThingPrompt(in)

	assert.Contains(t, prompt, "## 親 issue: owner/repo#5")
	// No sibling section when DoneSiblings is empty
	assert.NotContains(t, prompt, "兄弟 sub-issue (1/")
	// No sibling check instruction when DoneSiblings is empty
	assert.NotContains(t, prompt, "完了済み兄弟 sub-issue がある場合")
}

func TestBuildFirstThingPrompt_TruncatesLongBody(t *testing.T) {
	longBody := strings.Repeat("a", firstThingMaxBodyBytes+1000)
	in := FirstThingInput{
		IssueOwner:  "o",
		IssueRepo:   "r",
		IssueNumber: 1,
		IssueTitle:  "t",
		IssueBody:   longBody,
	}
	prompt := BuildFirstThingPrompt(in)

	assert.Contains(t, prompt, "以下省略")
	// Prompt length should be well below firstThingMaxBodyBytes * 4 (generous headroom)
	assert.Less(t, len(prompt), firstThingMaxBodyBytes*4)
}

func TestBuildFirstThingPrompt_EmptyBody(t *testing.T) {
	in := FirstThingInput{
		IssueOwner:  "o",
		IssueRepo:   "r",
		IssueNumber: 99,
		IssueTitle:  "empty body issue",
		IssueBody:   "",
	}
	prompt := BuildFirstThingPrompt(in)
	assert.Contains(t, prompt, "o/r#99")
	assert.NotContains(t, prompt, "以下省略")
}

func TestBuildFirstThingPrompt_ContainsDecisionPointTemplate(t *testing.T) {
	in := FirstThingInput{
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 1,
		IssueTitle:  "Some feature",
		IssueBody:   "Feature body.",
	}
	prompt := BuildFirstThingPrompt(in)

	// Decision-point template markers must be present.
	assert.Contains(t, prompt, "### 決断ポイント")
	// No-finding sentinel must appear in instructions.
	assert.Contains(t, prompt, "仕様判断ポイントは検出されませんでした")
	// Few-shot bad example present.
	assert.Contains(t, prompt, "悪い例")
	// Few-shot good example present.
	assert.Contains(t, prompt, "良い例")
	// Recommendation template must be absent (論点C: complete removal).
	assert.NotContains(t, prompt, "**推奨:**")
	// Quota pressure "3〜7" must be absent.
	assert.NotContains(t, prompt, "3〜7")
	// Cap must be 0〜3.
	assert.Contains(t, prompt, "0〜3")
}

func TestBuildFirstThingPrompt_HardPenaltyWording(t *testing.T) {
	in := FirstThingInput{
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 2,
		IssueTitle:  "Another feature",
		IssueBody:   "Body.",
	}
	prompt := BuildFirstThingPrompt(in)

	// Hard penalty wording must appear (論点2=B).
	assert.Contains(t, prompt, "無効とみなされます")
}

func TestBuildFirstThingPrompt_SiblingCheckAppearsOnlyWithSiblings(t *testing.T) {
	withSiblings := FirstThingInput{
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 3,
		IssueTitle:  "Sub",
		IssueBody:   "Body.",
		ParentIssue: &IssueRef{Owner: "owner", Repo: "repo", Number: 1, Title: "Parent", Body: "P."},
		DoneSiblings: []IssueRef{
			{Owner: "owner", Repo: "repo", Number: 2, Title: "Sib", Body: "S."},
		},
	}
	withoutSiblings := FirstThingInput{
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 4,
		IssueTitle:  "Standalone",
		IssueBody:   "Body.",
	}

	assert.Contains(t, BuildFirstThingPrompt(withSiblings), "完了済み兄弟 sub-issue がある場合",
		"sibling check instruction must appear when DoneSiblings is non-empty")
	assert.NotContains(t, BuildFirstThingPrompt(withoutSiblings), "完了済み兄弟 sub-issue がある場合",
		"sibling check instruction must not appear for standalone issues")
}

func TestBuildFirstThingPrompt_NoQuotaPressure(t *testing.T) {
	in := FirstThingInput{
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 3,
		IssueTitle:  "Some feature",
		IssueBody:   "Body.",
	}
	prompt := BuildFirstThingPrompt(in)

	// Old quota "3〜7 件" must not appear — it induces hallucination.
	assert.NotContains(t, prompt, "3〜7")
	// New cap "0〜3" must be present.
	assert.Contains(t, prompt, "0〜3")
	// Prompt must affirm that 0 items is the correct output for well-defined issues.
	assert.Contains(t, prompt, "0 件が正しい出力")
	// Prompt must say "無理に絞り出さない".
	assert.Contains(t, prompt, "無理に絞り出さないでください")
}

func TestBuildFirstThingPrompt_NoRecommendationTemplate(t *testing.T) {
	in := FirstThingInput{
		IssueOwner:  "owner",
		IssueRepo:   "repo",
		IssueNumber: 4,
		IssueTitle:  "Another feature",
		IssueBody:   "Body.",
	}
	prompt := BuildFirstThingPrompt(in)

	// Recommendation template must be completely absent — it induces rubber-stamp.
	assert.NotContains(t, prompt, "**推奨:**")
	assert.NotContains(t, prompt, "推奨: A")
	// Output template must include citation requirement.
	assert.Contains(t, prompt, "> ")
}

func TestTruncateFirstThingBody_NoBelowLimit(t *testing.T) {
	body := "short body"
	got := truncateFirstThingBody(body)
	assert.Equal(t, body, got)
}

func TestTruncateFirstThingBody_AtLimit(t *testing.T) {
	body := strings.Repeat("x", firstThingMaxBodyBytes)
	got := truncateFirstThingBody(body)
	assert.Equal(t, body, got)
	assert.NotContains(t, got, "以下省略")
}

func TestTruncateFirstThingBody_OverLimit(t *testing.T) {
	body := strings.Repeat("x", firstThingMaxBodyBytes+1)
	got := truncateFirstThingBody(body)
	assert.Contains(t, got, "以下省略")
	assert.True(t, len(got) < len(body))
}
