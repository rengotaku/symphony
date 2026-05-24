package contextdoc

import (
	"fmt"
	"os"
	"strings"
)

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
