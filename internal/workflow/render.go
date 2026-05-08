package workflow

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"
)

// Data holds the variables available in WORKFLOW.md templates.
type Data struct {
	IssueTitle   string
	IssueBody    string
	IssueURL     string
	IssueNumber  int
	RepoName     string // owner/repo (NameWithOwner)
	WorktreePath string
	BaseBranch   string
	ContextFile  string // path to pre-fetched ISSUE_CONTEXT.md; empty if fetch failed
}

// Render extracts the section for taskType from workflowContent and executes it
// as a Go template with data, returning the final prompt string.
func Render(workflowContent string, taskType TaskType, data Data) (string, error) {
	section, ok := extractSection(workflowContent, string(taskType))
	if !ok {
		return "", fmt.Errorf("section %q not found in WORKFLOW.md", taskType)
	}

	tmpl, err := template.New("workflow").Parse(section)
	if err != nil {
		return "", fmt.Errorf("parse template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("execute template: %w", err)
	}

	return buf.String(), nil
}

// extractSection finds the content of a `## <section>` block within content.
// Returns the trimmed body and true if found, otherwise empty string and false.
func extractSection(content, section string) (string, bool) {
	marker := "## " + section
	lines := strings.Split(content, "\n")
	var collecting bool
	var result []string
	for _, line := range lines {
		trimmed := strings.TrimRight(line, " \t")
		if trimmed == marker {
			collecting = true
			continue
		}
		if collecting && strings.HasPrefix(trimmed, "## ") {
			break
		}
		if collecting {
			result = append(result, line)
		}
	}
	if !collecting {
		return "", false
	}
	return strings.TrimSpace(strings.Join(result, "\n")), true
}
