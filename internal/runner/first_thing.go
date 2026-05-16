// Package runner contains the data types and prompt builder for the First thing
// verification run (GitHub Issue #124). The concrete runner lives in
// internal/bot/first_thing.go so it can reuse bot infrastructure without
// creating a circular import.
package runner

import (
	"fmt"
	"strings"
)

// IssueRef holds minimal data for a GitHub issue used during First thing verification.
type IssueRef struct {
	Owner  string
	Repo   string
	Number int
	Title  string
	Body   string
}

// FirstThingInput carries all pre-fetched data for one First thing verification run.
// The caller (internal/bot/first_thing.go) populates this from GitHub REST API calls
// before invoking Claude.
type FirstThingInput struct {
	ItemID      string
	IssueOwner  string
	IssueRepo   string
	IssueNumber int
	IssueTitle  string
	IssueBody   string

	// ParentIssue is nil when the item is a standalone (non-sub) issue.
	ParentIssue *IssueRef

	// DoneSiblings holds the closed sibling sub-issues (state=closed) when
	// ParentIssue is non-nil. Open siblings are intentionally excluded because
	// their scope is still changing.
	DoneSiblings []IssueRef
}

// firstThingMaxBodyBytes is the maximum byte length of any single body section
// in the prompt. Longer bodies are truncated to keep total tokens under the
// QA mode budget (~5-10k input).
const firstThingMaxBodyBytes = 6000

// BuildFirstThingPrompt constructs the Claude prompt for a First thing
// verification run. The prompt asks Claude to identify ambiguities, design
// risks, and scope conflicts with completed sibling sub-issues.
func BuildFirstThingPrompt(in FirstThingInput) string {
	var b strings.Builder

	b.WriteString("以下のissueについて、実装着手前に確認しておくべき **不明点 / 矛盾 / 設計上の見落とし** があれば指摘してください。")
	if len(in.DoneSiblings) > 0 {
		b.WriteString("完了済み兄弟 sub-issue がある場合、それらの DoD / 「やってはいけないこと」と本 issue のスコープがずれていないかも確認してください。")
	}
	b.WriteString("応答は (1)(2)(3) 形式の箇条書きで、3-7 件、各 50-150 字。不明点がなければ「不明点は検出されませんでした」と一行で返してください。\n\n")

	b.WriteString(fmt.Sprintf("## 対象 issue: %s/%s#%d %s\n\n", in.IssueOwner, in.IssueRepo, in.IssueNumber, in.IssueTitle))
	b.WriteString("### 本文\n\n")
	b.WriteString(truncateFirstThingBody(in.IssueBody))
	b.WriteString("\n\n")

	if in.ParentIssue != nil {
		b.WriteString(fmt.Sprintf("## 親 issue: %s/%s#%d %s\n\n", in.ParentIssue.Owner, in.ParentIssue.Repo, in.ParentIssue.Number, in.ParentIssue.Title))
		b.WriteString("### 本文\n\n")
		b.WriteString(truncateFirstThingBody(in.ParentIssue.Body))
		b.WriteString("\n\n")
	}

	for i, sib := range in.DoneSiblings {
		b.WriteString(fmt.Sprintf("## 完了済み兄弟 sub-issue (%d/%d): %s/%s#%d %s\n\n",
			i+1, len(in.DoneSiblings), sib.Owner, sib.Repo, sib.Number, sib.Title))
		b.WriteString("### 本文\n\n")
		b.WriteString(truncateFirstThingBody(sib.Body))
		b.WriteString("\n\n")
	}

	return b.String()
}

// truncateFirstThingBody limits body content so that the returned string
// (including the truncation notice) is always shorter than the input when
// the input exceeds firstThingMaxBodyBytes.
func truncateFirstThingBody(body string) string {
	const suffix = "\n\n...(以下省略)"
	if len(body) <= firstThingMaxBodyBytes {
		return body
	}
	cutAt := firstThingMaxBodyBytes - len(suffix)
	if cutAt < 0 {
		cutAt = 0
	}
	return body[:cutAt] + suffix
}
