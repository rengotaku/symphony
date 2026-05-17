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
	b.WriteString("## 出力形式\n\n")
	b.WriteString("```\n")
	b.WriteString("## タスクリスト\n\n")
	b.WriteString("### 実装タスク\n- [ ] タスク1\n- [ ] タスク2\n\n")
	b.WriteString("### エッジケース・設計上の注意点\n- [ ] ケース1（例: 2tick目以降の挙動）\n- [ ] ケース2\n\n")
	b.WriteString("### テスト\n- [ ] テスト項目1\n- [ ] テスト項目2\n")
	b.WriteString("```\n\n")
	b.WriteString("**必須要件**:\n")
	b.WriteString("- エッジケースは「2回目以降の呼び出し」「daemon再起動後」「再エントリ（A→B→A遷移）」などの状態遷移系を重点的に列挙してください\n")
	b.WriteString("- 各タスクは実装者が「完了/未完了」を判断できる具体的な粒度にしてください\n")
	b.WriteString("- 合計10〜20項目程度を目安にしてください\n\n")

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
