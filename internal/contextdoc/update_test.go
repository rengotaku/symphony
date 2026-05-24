package contextdoc

import (
	"os"
	"strings"
	"testing"
)

func TestReplaceSectionBody_StatusSection(t *testing.T) {
	content := "## Status\n\n<!-- placeholder -->\n\n## Goal\n\nbody\n"
	got := replaceSectionBody(content, "Status", "CLOSED — work done")
	if !strings.Contains(got, "CLOSED — work done") {
		t.Errorf("expected new Status body, got:\n%s", got)
	}
	if strings.Contains(got, "placeholder") {
		t.Errorf("old placeholder should be replaced, got:\n%s", got)
	}
	if !strings.Contains(got, "## Goal") {
		t.Errorf("Goal section must be preserved, got:\n%s", got)
	}
}

func TestReplaceSectionBody_LastSection(t *testing.T) {
	// Section at the end of the file (no following ##)
	content := "## Status\n\n<!-- placeholder -->\n"
	got := replaceSectionBody(content, "Status", "done")
	if !strings.Contains(got, "done") {
		t.Errorf("expected new body at EOF section, got:\n%s", got)
	}
}

func TestReplaceSectionBody_SectionBeforeSeparator(t *testing.T) {
	content := "## Adopted Design\n\n<!-- old -->\n\n---\n\n## Raw issue body\n\ncontent\n"
	got := replaceSectionBody(content, "Adopted Design", "new design")
	if !strings.Contains(got, "new design") {
		t.Errorf("expected new body, got:\n%s", got)
	}
	if !strings.Contains(got, "## Raw issue body") {
		t.Errorf("raw section must be preserved, got:\n%s", got)
	}
}

func TestReplaceSectionBody_HeadingNotFound(t *testing.T) {
	content := "## Status\n\nbody\n"
	got := replaceSectionBody(content, "Nonexistent", "new")
	if got != content {
		t.Errorf("content should be unchanged when heading not found")
	}
}

func TestUpdateIndexSections_RoundTrip(t *testing.T) {
	home := t.TempDir()
	owner, repo := "o", "r"
	parent := 42

	// Write an _index.md with placeholder content using the generator
	tree := &Tree{
		TopLevel: Issue{
			Owner:  owner,
			Repo:   repo,
			Number: parent,
			Title:  "parent issue",
			State:  "CLOSED",
		},
	}
	if err := WriteIndex(home, owner, repo, parent, BuildIndexMarkdown(tree)); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}

	sections := map[string]string{
		"Status":         "CLOSED — implementation complete",
		"Goal":           "Improve context doc generation.",
		"Adopted Design": "Claude --resume one-shot approach.",
	}
	if err := UpdateIndexSections(home, owner, repo, parent, sections); err != nil {
		t.Fatalf("UpdateIndexSections: %v", err)
	}

	data, err := os.ReadFile(IndexPath(home, owner, repo, parent))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	content := string(data)

	for heading, want := range sections {
		if !strings.Contains(content, want) {
			t.Errorf("section %q: expected %q in output:\n%s", heading, want, content)
		}
	}
	// Raw issue body section must survive the update
	if !strings.Contains(content, "## Raw issue body") {
		t.Errorf("Raw issue body section must be preserved after update")
	}
}
