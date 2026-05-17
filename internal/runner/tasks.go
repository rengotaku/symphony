// Package runner contains the data types and prompt builder for the Tasks
// breakdown run (GitHub Issue #145). The concrete runner lives in
// internal/bot/tasks.go so it can reuse bot infrastructure without creating
// a circular import.
package runner

import (
	"fmt"
	"strings"
)

// TasksInput carries the pre-fetched issue data for one Tasks breakdown run.
// The caller (internal/bot/tasks.go) populates this before invoking Claude.
type TasksInput struct {
	IssueOwner  string
	IssueRepo   string
	IssueNumber int
	IssueTitle  string
	IssueBody   string
}

// tasksMaxBodyBytes is the maximum byte length of the issue body section in
// the Tasks prompt. Keeps total tokens within the QA mode budget.
const tasksMaxBodyBytes = 8000

// BuildTasksPrompt constructs the Claude prompt for a Tasks breakdown run.
// The prompt asks Claude to enumerate implementation tasks and edge cases so
// that the implementer can check off each item during In Progress (#145).
func BuildTasksPrompt(in TasksInput) string {
	var b strings.Builder

	b.WriteString("以下のissueを実装するための **タスクリスト（チェックリスト形式）** を作成してください。\n\n")
	b.WriteString("issue 本文から仕様（Goal）を抽出し、各 Phase がどの Goal に紐付くかを `→ Gn` 形式で明示してください。\n\n")
	b.WriteString("## 出力形式\n\n")
	b.WriteString("```\n")
	b.WriteString("## Goal（仕様）\n")
	b.WriteString("- **G1**: <issue から抽出した1つ目の仕様>\n")
	b.WriteString("- **G2**: <issue から抽出した2つ目の仕様>\n")
	b.WriteString("- **G3**: <issue から抽出した3つ目の仕様>\n\n")
	b.WriteString("## タスクリスト\n\n")
	b.WriteString("### Phase 1: <Phase名> _(→ G1, G2)_\n- [ ] タスク1\n- [ ] タスク2\n\n")
	b.WriteString("### Phase 2: <Phase名> _(→ G2, G3)_\n- [ ] タスク3\n- [ ] タスク4\n\n")
	b.WriteString("### エッジケース・設計上の注意点 _(→ 関連 Gn)_\n- [ ] ケース1（例: 2tick目以降の挙動）\n- [ ] ケース2\n\n")
	b.WriteString("### テスト _(→ 関連 Gn)_\n- [ ] テスト項目1\n- [ ] テスト項目2\n")
	b.WriteString("```\n\n")
	b.WriteString("**必須要件**:\n")
	b.WriteString("- まず issue 本文から **Goal（仕様）を 2〜5 個** 抽出してください（実装手段ではなく、達成すべき状態を記述する）\n")
	b.WriteString("- 各 Phase / エッジケース / テストの見出し行末尾に `_(→ G1, G2)_` の形で関連 Goal を後置してください（**個々のタスク行には Goal タグを付けない**）\n")
	b.WriteString("- Phase は実装順に並べ、2〜5 個程度にまとめてください\n")
	b.WriteString("- エッジケースは「2回目以降の呼び出し」「daemon再起動後」「再エントリ（A→B→A遷移）」などの状態遷移系を重点的に列挙してください\n")
	b.WriteString("- 各タスクは実装者が「完了/未完了」を判断できる具体的な粒度にしてください\n")
	b.WriteString("- タスク合計は10〜20項目程度を目安にしてください\n\n")

	fmt.Fprintf(&b, "## 対象 issue: %s/%s#%d %s\n\n", in.IssueOwner, in.IssueRepo, in.IssueNumber, in.IssueTitle)
	b.WriteString("### 本文\n\n")
	b.WriteString(truncateTasksBody(in.IssueBody))
	b.WriteString("\n")

	return b.String()
}

// truncateTasksBody limits body content so the returned string is always
// shorter than the input when the input exceeds tasksMaxBodyBytes.
func truncateTasksBody(body string) string {
	const suffix = "\n\n...(以下省略)"
	if len(body) <= tasksMaxBodyBytes {
		return body
	}
	cutAt := tasksMaxBodyBytes - len(suffix)
	if cutAt < 0 {
		cutAt = 0
	}
	return body[:cutAt] + suffix
}
