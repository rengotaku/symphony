package workflow

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testWorkflow = `# Test WORKFLOW

## feat

feat section: title={{.IssueTitle}} repo={{.RepoName}} base={{.BaseBranch}} num={{.IssueNumber}}

## fix

fix section: url={{.IssueURL}} path={{.WorktreePath}}

## docs

docs section: body={{.IssueBody}}

## default

default section: title={{.IssueTitle}} repo={{.RepoName}} num={{.IssueNumber}}
`

var testData = Data{
	IssueTitle:   "feat: add feature",
	IssueBody:    "body text",
	IssueURL:     "https://github.com/owner/repo/issues/42",
	IssueNumber:  42,
	RepoName:     "owner/repo",
	WorktreePath: "/tmp/worktree",
	BaseBranch:   "main",
	ContextFile:  "/tmp/symphony-context-42.md",
}

func TestRender_feat(t *testing.T) {
	got, err := Render(testWorkflow, TaskTypeFeat, testData)
	require.NoError(t, err)
	assert.Contains(t, got, "title=feat: add feature")
	assert.Contains(t, got, "repo=owner/repo")
	assert.Contains(t, got, "base=main")
	assert.Contains(t, got, "num=42")
}

func TestRender_fix(t *testing.T) {
	got, err := Render(testWorkflow, TaskTypeFix, testData)
	require.NoError(t, err)
	assert.Contains(t, got, "url=https://github.com/owner/repo/issues/42")
	assert.Contains(t, got, "path=/tmp/worktree")
}

func TestRender_docs(t *testing.T) {
	got, err := Render(testWorkflow, TaskTypeDocs, testData)
	require.NoError(t, err)
	assert.Contains(t, got, "body=body text")
}

func TestRender_default(t *testing.T) {
	got, err := Render(testWorkflow, TaskTypeDefault, testData)
	require.NoError(t, err)
	assert.Contains(t, got, "title=feat: add feature")
	assert.Contains(t, got, "repo=owner/repo")
	assert.Contains(t, got, "num=42")
}

func TestRender_unknownSection(t *testing.T) {
	_, err := Render(testWorkflow, "chore", testData)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "section")
}

func TestRender_invalidTemplate(t *testing.T) {
	bad := "## feat\n{{.Unclosed\n"
	_, err := Render(bad, TaskTypeFeat, testData)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse template")
}

func TestRender_doesNotBleedBetweenSections(t *testing.T) {
	got, err := Render(testWorkflow, TaskTypeFeat, testData)
	require.NoError(t, err)
	assert.False(t, strings.Contains(got, "fix section"), "feat render should not include fix section content")
	assert.False(t, strings.Contains(got, "docs section"), "feat render should not include docs section content")
}

func TestExtractSection(t *testing.T) {
	content := "## alpha\nalpha body\n## beta\nbeta body\n"
	got, ok := extractSection(content, "alpha")
	assert.True(t, ok)
	assert.Equal(t, "alpha body", got)

	got, ok = extractSection(content, "beta")
	assert.True(t, ok)
	assert.Equal(t, "beta body", got)

	_, ok = extractSection(content, "gamma")
	assert.False(t, ok)
}

func TestExtractSection_trailingSpaceInMarker(t *testing.T) {
	content := "## feat  \ncontent\n"
	got, ok := extractSection(content, "feat")
	assert.True(t, ok)
	assert.Equal(t, "content", got)
}
