// Package runner contains the data types and prompt builder for the Tasks
// breakdown run (GitHub Issue #145). The concrete runner lives in
// internal/bot/tasks.go so it can reuse bot infrastructure without creating
// a circular import.
package runner

import (
	_ "embed"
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

//go:embed tasks_prompt.md
var tasksPromptTemplate string

// BuildTasksPrompt constructs the Claude prompt for a Tasks breakdown run.
// The prompt asks Claude to enumerate implementation tasks and edge cases so
// that the implementer can check off each item during In Progress (#145).
func BuildTasksPrompt(in TasksInput) string {
	var b strings.Builder

	b.WriteString(tasksPromptTemplate)
	b.WriteString("\n")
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
