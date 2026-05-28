package bot

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseNewIssueNumbers_BasicMatch(t *testing.T) {
	reply := "Issue #42 を作成しました: https://github.com/owner/repo/issues/42"
	got := ParseNewIssueNumbers(reply, "owner/repo")
	assert.Equal(t, []int{42}, got)
}

func TestParseNewIssueNumbers_MultipleIssues(t *testing.T) {
	reply := `以下の Issue を起票しました:
- https://github.com/owner/repo/issues/10
- https://github.com/owner/repo/issues/11
- https://github.com/owner/repo/issues/12`
	got := ParseNewIssueNumbers(reply, "owner/repo")
	assert.Equal(t, []int{10, 11, 12}, got)
}

func TestParseNewIssueNumbers_Deduplication(t *testing.T) {
	reply := "https://github.com/owner/repo/issues/5 と https://github.com/owner/repo/issues/5"
	got := ParseNewIssueNumbers(reply, "owner/repo")
	assert.Equal(t, []int{5}, got, "duplicate URLs should produce one entry")
}

func TestParseNewIssueNumbers_CrossRepoFiltered(t *testing.T) {
	reply := "https://github.com/owner/other-repo/issues/99 https://github.com/owner/repo/issues/7"
	got := ParseNewIssueNumbers(reply, "owner/repo")
	assert.Equal(t, []int{7}, got, "cross-repo URL should be filtered out")
}

func TestParseNewIssueNumbers_CaseInsensitiveOwnerRepo(t *testing.T) {
	reply := "https://github.com/Owner/Repo/issues/3"
	got := ParseNewIssueNumbers(reply, "owner/repo")
	assert.Equal(t, []int{3}, got)
}

func TestParseNewIssueNumbers_NoMatch(t *testing.T) {
	reply := "このリクエストは実装できません。新しい issue を作成してください。"
	got := ParseNewIssueNumbers(reply, "owner/repo")
	assert.Empty(t, got)
}

func TestParseNewIssueNumbers_InvalidNameWithOwner(t *testing.T) {
	reply := "https://github.com/owner/repo/issues/1"
	got := ParseNewIssueNumbers(reply, "invalid-no-slash")
	assert.Nil(t, got)
}

func TestParseNewIssueNumbers_IssueCommentURLNotMatched(t *testing.T) {
	// issuecomment fragments should not produce extra numbers
	reply := "https://github.com/owner/repo/issues/5#issuecomment-12345"
	got := ParseNewIssueNumbers(reply, "owner/repo")
	assert.Equal(t, []int{5}, got, "issue URL with comment anchor should match the issue number once")
}
