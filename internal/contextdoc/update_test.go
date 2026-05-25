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

func TestUpdateSubIssueStateInIndex_UpdatesStateColumn(t *testing.T) {
	home := t.TempDir()
	tree := &Tree{
		TopLevel: Issue{Owner: "o", Repo: "r", Number: 100, Title: "parent", State: "open"},
		Children: []Issue{
			{Owner: "o", Repo: "r", Number: 110, Title: "sub", State: "open"},
			{Owner: "o", Repo: "r", Number: 111, Title: "other", State: "open"},
		},
	}
	if err := WriteIndex(home, "o", "r", 100, BuildIndexMarkdown(tree)); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}

	if err := UpdateSubIssueStateInIndex(home, "o", "r", 100, 110, "closed"); err != nil {
		t.Fatalf("UpdateSubIssueStateInIndex: %v", err)
	}

	data, err := os.ReadFile(IndexPath(home, "o", "r", 100))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "| #110 | sub | closed |") {
		t.Errorf("expected closed state for #110, got:\n%s", content)
	}
	if !strings.Contains(content, "| #111 | other | open |") {
		t.Errorf("expected other sub-issues unchanged, got:\n%s", content)
	}
}

func TestUpdateSubIssueStateInIndex_NoOpWhenFileNotExists(t *testing.T) {
	home := t.TempDir()
	err := UpdateSubIssueStateInIndex(home, "o", "r", 100, 110, "closed")
	if err != nil {
		t.Errorf("expected no error for missing file, got: %v", err)
	}
}

func TestUpdateSubIssueStateInIndex_NoOpWhenRowNotFound(t *testing.T) {
	home := t.TempDir()
	tree := &Tree{
		TopLevel: Issue{Owner: "o", Repo: "r", Number: 100, Title: "parent", State: "open"},
	}
	if err := WriteIndex(home, "o", "r", 100, BuildIndexMarkdown(tree)); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	if err := UpdateSubIssueStateInIndex(home, "o", "r", 100, 999, "closed"); err != nil {
		t.Errorf("expected no error for missing row, got: %v", err)
	}
}

func TestUpdateSubIssueStateInIndex_EscapedPipeInTitle(t *testing.T) {
	home := t.TempDir()
	tree := &Tree{
		TopLevel: Issue{Owner: "o", Repo: "r", Number: 100, Title: "parent", State: "open"},
		Children: []Issue{
			{Owner: "o", Repo: "r", Number: 110, Title: "title with | pipe", State: "open"},
		},
	}
	if err := WriteIndex(home, "o", "r", 100, BuildIndexMarkdown(tree)); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}

	if err := UpdateSubIssueStateInIndex(home, "o", "r", 100, 110, "closed"); err != nil {
		t.Fatalf("UpdateSubIssueStateInIndex: %v", err)
	}

	data, err := os.ReadFile(IndexPath(home, "o", "r", 100))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "| #110 |") {
		t.Errorf("row for #110 should exist:\n%s", content)
	}
	if !strings.Contains(content, "| closed |") {
		t.Errorf("expected closed state for #110, got:\n%s", content)
	}
}

func TestUpdateDocStateHeader_UpdatesStateInSubIssueDoc(t *testing.T) {
	sub := Issue{Owner: "o", Repo: "r", Number: 110, Title: "sub", State: "open"}
	data := BuildSubIssueMarkdown(sub)
	path := t.TempDir() + "/110.md"
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := UpdateDocStateHeader(path, "closed"); err != nil {
		t.Fatalf("UpdateDocStateHeader: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	content := string(got)
	if !strings.Contains(content, "_state: closed_") {
		t.Errorf("expected closed state header, got:\n%s", content)
	}
	if strings.Contains(content, "_state: open_") {
		t.Errorf("old state must be replaced, got:\n%s", content)
	}
}

func TestUpdateDocStateHeader_UpdatesStateInIndexDoc(t *testing.T) {
	tree := &Tree{
		TopLevel: Issue{Owner: "o", Repo: "r", Number: 100, Title: "parent", State: "open"},
	}
	home := t.TempDir()
	if err := WriteIndex(home, "o", "r", 100, BuildIndexMarkdown(tree)); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}

	if err := UpdateDocStateHeader(IndexPath(home, "o", "r", 100), "closed"); err != nil {
		t.Fatalf("UpdateDocStateHeader: %v", err)
	}

	data, err := os.ReadFile(IndexPath(home, "o", "r", 100))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "_state: closed_") {
		t.Errorf("expected closed state header, got:\n%s", content)
	}
	if strings.Contains(content, "_state: open_") {
		t.Errorf("old state must be replaced, got:\n%s", content)
	}
}

func TestUpdateDocStateHeader_NoOpWhenFileNotExists(t *testing.T) {
	err := UpdateDocStateHeader("/nonexistent/path.md", "closed")
	if err != nil {
		t.Errorf("expected no error for missing file, got: %v", err)
	}
}

func TestMarkSubIssueClosed_UpdatesBothFiles(t *testing.T) {
	home := t.TempDir()
	tree := &Tree{
		TopLevel: Issue{Owner: "o", Repo: "r", Number: 100, Title: "parent", State: "open"},
		Children: []Issue{
			{Owner: "o", Repo: "r", Number: 110, Title: "sub", State: "open"},
		},
	}
	if err := WriteIndex(home, "o", "r", 100, BuildIndexMarkdown(tree)); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	sub := Issue{Owner: "o", Repo: "r", Number: 110, Title: "sub", State: "open"}
	if err := WriteSubIssue(home, "o", "r", 100, 110, BuildSubIssueMarkdown(sub)); err != nil {
		t.Fatalf("WriteSubIssue: %v", err)
	}

	if err := MarkSubIssueClosed(home, "o", "r", 100, 110); err != nil {
		t.Fatalf("MarkSubIssueClosed: %v", err)
	}

	// Sub-issue .md must have _state: closed_
	subData, err := os.ReadFile(SubIssuePath(home, "o", "r", 100, 110))
	if err != nil {
		t.Fatalf("read sub: %v", err)
	}
	if !strings.Contains(string(subData), "_state: closed_") {
		t.Errorf("sub-issue doc must have closed state, got:\n%s", subData)
	}

	// _index.md must have closed state in the Sub-issues table row
	indexData, err := os.ReadFile(IndexPath(home, "o", "r", 100))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if !strings.Contains(string(indexData), "| #110 | sub | closed |") {
		t.Errorf("index must have closed state for #110, got:\n%s", indexData)
	}
}

func TestMarkTopLevelClosed_UpdatesIndexStateHeader(t *testing.T) {
	home := t.TempDir()
	tree := &Tree{
		TopLevel: Issue{Owner: "o", Repo: "r", Number: 100, Title: "parent", State: "open"},
	}
	if err := WriteIndex(home, "o", "r", 100, BuildIndexMarkdown(tree)); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}

	if err := MarkTopLevelClosed(home, "o", "r", 100); err != nil {
		t.Fatalf("MarkTopLevelClosed: %v", err)
	}

	data, err := os.ReadFile(IndexPath(home, "o", "r", 100))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), "_state: closed_") {
		t.Errorf("index must have closed state header, got:\n%s", data)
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
