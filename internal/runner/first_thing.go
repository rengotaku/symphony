// Package runner contains the data types and prompt builder for the First thing
// verification run (GitHub Issue #124). The concrete runner lives in
// internal/bot/first_thing.go so it can reuse bot infrastructure without
// creating a circular import.
package runner

import (
	_ "embed"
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

	// ContextDocsDir is the absolute sandbox path of the per-top-level-parent
	// context documents directory (#261). When non-empty the prompt instructs
	// Claude to read `<dir>/_index.md` and the matching sub-issue file before
	// answering. Empty preserves the legacy inline-only behavior.
	ContextDocsDir string
	// TopLevelParentIssueNumber is the issue number whose folder contains the
	// context docs. It is used to point Claude at `_index.md` and the matching
	// sub-issue file inside ContextDocsDir.
	TopLevelParentIssueNumber int
}

// firstThingMaxBodyBytes is the maximum byte length of any single body section
// in the prompt. Longer bodies are truncated to keep total tokens under the
// QA mode budget (~5-10k input).
const firstThingMaxBodyBytes = 6000

//go:embed first_thing_prompt.md
var firstThingPromptTemplate string

// BuildFirstThingPrompt constructs the Claude prompt for a First thing
// verification run. The prompt asks Claude to identify specification-level
// decision points that a human must decide before implementation can proceed.
func BuildFirstThingPrompt(in FirstThingInput) string {
	var b strings.Builder

	b.WriteString("**多くの well-defined な issue では 0 件が正しい出力です。無理に絞り出さないでください。**\n")
	b.WriteString("issue 本文内の **仕様の穴**（未確定 marker / 曖昧表現 / 自己矛盾 / 親 issue との衝突 / 完了済み兄弟との対立 / 未言及の外部影響）のみを検出してください。\n")
	if len(in.DoneSiblings) > 0 {
		b.WriteString("完了済み兄弟 sub-issue がある場合、それらの DoD / 「やってはいけないこと」と本 issue のスコープがずれていないかも確認してください。\n")
	}
	if in.ContextDocsDir != "" && in.TopLevelParentIssueNumber > 0 {
		fmt.Fprintf(&b,
			"\n## 参照ドキュメント (#261)\n本 issue のトップレベル親 #%d の現状把握ドキュメントが以下のパスに展開されています。\n"+
				"- `%s/_index.md`: 親 issue の Goal / Adopted Design / Decision Log / Sub-issues / Invariants\n"+
				"- `%s/%d.md`: 本 issue 自身のサマリー（DoD / 実装詳細 / テスト結果 / 局所的な設計決定）\n\n"+
				"これらは AI 作業用の内部ドキュメントです。inline injection の本文と矛盾する記述があった場合は **issue 本文を真実とみなして** 仕様の穴を抽出してください。\n",
			in.TopLevelParentIssueNumber, in.ContextDocsDir, in.ContextDocsDir, in.IssueNumber,
		)
	}
	b.WriteString("\n")
	b.WriteString(firstThingPromptTemplate)
	b.WriteString("\n")

	fmt.Fprintf(&b, "## 対象 issue: %s/%s#%d %s\n\n", in.IssueOwner, in.IssueRepo, in.IssueNumber, in.IssueTitle)
	b.WriteString("### 本文\n\n")
	b.WriteString(truncateFirstThingBody(in.IssueBody))
	b.WriteString("\n\n")

	if in.ParentIssue != nil {
		fmt.Fprintf(&b, "## 親 issue: %s/%s#%d %s\n\n", in.ParentIssue.Owner, in.ParentIssue.Repo, in.ParentIssue.Number, in.ParentIssue.Title)
		b.WriteString("### 本文\n\n")
		b.WriteString(truncateFirstThingBody(in.ParentIssue.Body))
		b.WriteString("\n\n")
	}

	for i, sib := range in.DoneSiblings {
		fmt.Fprintf(&b, "## 完了済み兄弟 sub-issue (%d/%d): %s/%s#%d %s\n\n",
			i+1, len(in.DoneSiblings), sib.Owner, sib.Repo, sib.Number, sib.Title)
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
