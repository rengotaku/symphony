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
// verification run. The prompt asks Claude to identify specification-level
// decision points that a human must decide before implementation can proceed.
func BuildFirstThingPrompt(in FirstThingInput) string {
	var b strings.Builder

	b.WriteString("このissueの実装に着手する前に、**人が決断しなければ実装を進められない仕様レベルの選択肢**を列挙してください。\n")
	if len(in.DoneSiblings) > 0 {
		b.WriteString("完了済み兄弟 sub-issue がある場合、それらの DoD / 「やってはいけないこと」と本 issue のスコープがずれていないかも確認してください。\n")
	}
	b.WriteString("\n")
	b.WriteString("【優先して拾う軸】\n")
	b.WriteString("- UX/UI の選択肢が複数ある箇所 (e.g. 折りたたみ default vs 展開 default)\n")
	b.WriteString("- 既存ワークフロー・API との互換性のために決めるべき境界\n")
	b.WriteString("- エッジケース: 「2 tick 目以降」「再フリップ」「daemon restart 直後」「同時並行」など状態機械的な穴\n")
	b.WriteString("- エラー時の挙動 (誰がロールバックするか、再試行可否、UI フィードバック)\n")
	b.WriteString("- スコープの境界 (issue に「やる」とも「やらない」とも書かれていない領域)\n")
	b.WriteString("\n")
	b.WriteString("【除外する軸】\n")
	b.WriteString("以下を出力した項目は無効とみなされます:\n")
	b.WriteString("- 関数名・正規表現・型シグネチャ等のコード詳細\n")
	b.WriteString("- 「現状◯◯を確認してください」系の調査タスク\n")
	b.WriteString("- 実装者が自然に解決する技術的な doability チェック\n")
	b.WriteString("\n")
	b.WriteString("【出力形式】\n")
	b.WriteString("各項目を以下のテンプレで出力:\n")
	b.WriteString("(N) 【決断ポイント】<1 行で論点>\n")
	b.WriteString("    選択肢:\n")
	b.WriteString("      A) <選択肢 A と帰結>\n")
	b.WriteString("      B) <選択肢 B と帰結>\n")
	b.WriteString("    推奨: <あなたの推奨と理由> (任意・確信があるときだけ)\n")
	b.WriteString("\n")
	b.WriteString("3〜7 件。仕様レベルの決断が無ければ「仕様判断ポイントは検出されませんでした」と一行で返す。\n")
	b.WriteString("\n")
	b.WriteString("【悪い例 — 除外軸に該当するため無効】\n")
	b.WriteString("(例) 【決断ポイント】URL ルータが既存パスを透過するか\n")
	b.WriteString("    選択肢:\n")
	b.WriteString("      A) 既存パスはルータを透過させる (実装者が読めば分かる)\n")
	b.WriteString("      B) 明示的なリダイレクト処理を追加する\n")
	b.WriteString("    → 実装者が既存コードを読めば判断できる doability チェック。除外。\n")
	b.WriteString("\n")
	b.WriteString("【良い例 — 仕様レベルの決断】\n")
	b.WriteString("(例) 【決断ポイント】ソート責務をサーバー側と UI 側どちらに置くか\n")
	b.WriteString("    選択肢:\n")
	b.WriteString("      A) サーバー側でソートして返す — UI はシンプルになるが API 仕様が固定化する\n")
	b.WriteString("      B) UI 側でソートする — 柔軟性は高いがクライアント負荷が上がる\n")
	b.WriteString("    推奨: A — 既存 API との整合性を優先しクライアント実装を簡素に保つ\n")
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
