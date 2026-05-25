package contextdoc

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// stateLineRe matches the "_state: <word>_" metadata line in context doc files.
var stateLineRe = regexp.MustCompile(`_state: \w+_`)

// UpdateIndexSections reads the existing _index.md for the given top-level
// parent, replaces the body of each named section with the provided content,
// and writes the result back atomically.
//
// sections is a map from H2 heading text (e.g. "Status") to the new body
// text. Only sections that appear in the file are updated; unknown keys are
// silently ignored. A section's body is the text between its "## Heading\n"
// line and the next "## " heading or "---" separator.
func UpdateIndexSections(home, owner, repo string, topLevelParent int, sections map[string]string) error {
	path := IndexPath(home, owner, repo, topLevelParent)
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("contextdoc: read index: %w", err)
	}
	content := string(data)
	for heading, body := range sections {
		content = replaceSectionBody(content, heading, body)
	}
	return writeAtomic(path, []byte(content))
}

// UpdateSubIssueStateInIndex updates the 状態 column for a specific sub-issue row
// in the parent's _index.md Sub-issues table. If the file does not exist or the
// row is not found, the function is a no-op.
func UpdateSubIssueStateInIndex(home, owner, repo string, topLevelParent, subIssueNumber int, state string) error {
	path := IndexPath(home, owner, repo, topLevelParent)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("contextdoc: read index: %w", err)
	}
	content := string(data)

	rowPrefix := fmt.Sprintf("| #%d |", subIssueNumber)
	lines := strings.Split(content, "\n")
	updated := false
	for i, line := range lines {
		if !strings.HasPrefix(line, rowPrefix) {
			continue
		}
		if newLine, ok := replaceTableRowState(line, state); ok {
			lines[i] = newLine
			updated = true
		}
		break
	}
	if !updated {
		return nil
	}
	return writeAtomic(path, []byte(strings.Join(lines, "\n")))
}

// replaceTableRowState replaces the state (3rd) column in a markdown table row.
// The row format is: | #N | title | state | rest |
// Escaped pipes (\|) in title cells are handled by counting only unescaped pipes.
func replaceTableRowState(line, state string) (string, bool) {
	var pipes []int
	for i := 0; i < len(line); i++ {
		if line[i] == '|' && (i == 0 || line[i-1] != '\\') {
			pipes = append(pipes, i)
		}
	}
	// Need at least 4 pipes: | #N | title | state | rest |
	if len(pipes) < 4 {
		return line, false
	}
	// State column is between pipe[2] and pipe[3].
	colStart := pipes[2] + 1
	colEnd := pipes[3]
	return line[:colStart] + " " + state + " " + line[colEnd:], true
}

// UpdateDocStateHeader replaces the "_state: <old>_" metadata line in any context
// doc file with "_state: <state>_". If the file does not exist or the line is not
// present, the function is a no-op.
func UpdateDocStateHeader(path, state string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("contextdoc: read doc: %w", err)
	}
	updated := stateLineRe.ReplaceAll(data, []byte("_state: "+state+"_"))
	if bytes.Equal(updated, data) {
		return nil
	}
	return writeAtomic(path, updated)
}

// MarkSubIssueClosed performs the incremental Context Doc update for a closed
// sub-issue: (1) updates _state: in the sub-issue's .md and (2) updates the
// 状態 column in the parent's _index.md Sub-issues table. Both steps are
// best-effort — a missing file or row is silently ignored.
func MarkSubIssueClosed(home, owner, repo string, topLevelParent, subIssueNumber int) error {
	subPath := SubIssuePath(home, owner, repo, topLevelParent, subIssueNumber)
	if err := UpdateDocStateHeader(subPath, "closed"); err != nil {
		return fmt.Errorf("sub-issue doc state: %w", err)
	}
	if err := UpdateSubIssueStateInIndex(home, owner, repo, topLevelParent, subIssueNumber, "closed"); err != nil {
		return fmt.Errorf("sub-issue index state: %w", err)
	}
	return nil
}

// MarkTopLevelClosed performs the incremental Context Doc update for a closed
// top-level parent issue: updates _state: in _index.md.
func MarkTopLevelClosed(home, owner, repo string, topLevelParent int) error {
	return UpdateDocStateHeader(IndexPath(home, owner, repo, topLevelParent), "closed")
}

// replaceSectionBody replaces the content of a single H2 section. The section
// starts immediately after "## <heading>\n" and extends to the next "## "
// heading or "---" separator (a \n followed by "## " or "---"). If the
// heading is not found the content is returned unchanged.
func replaceSectionBody(content, heading, newBody string) string {
	marker := "## " + heading + "\n"
	idx := strings.Index(content, marker)
	if idx < 0 {
		return content
	}
	bodyStart := idx + len(marker)

	// Find where this section ends: next H2 or horizontal rule.
	rest := content[bodyStart:]
	nextIdx := -1
	for _, sep := range []string{"\n## ", "\n---"} {
		i := strings.Index(rest, sep)
		if i >= 0 && (nextIdx < 0 || i < nextIdx) {
			nextIdx = i
		}
	}

	var bodyEnd int
	if nextIdx >= 0 {
		// +1 to consume the leading newline that precedes the separator
		bodyEnd = bodyStart + nextIdx + 1
	} else {
		bodyEnd = len(content)
	}

	body := strings.TrimSpace(newBody)
	replacement := "\n" + body + "\n\n"
	return content[:bodyStart] + replacement + content[bodyEnd:]
}
