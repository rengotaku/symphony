package bot

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReviewComment_PRNumber(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want int
		ok   bool
	}{
		{"happy", "https://api.github.com/repos/o/r/pulls/123", 123, true},
		{"empty", "", 0, false},
		{"no /pulls/", "https://api.github.com/repos/o/r/issues/42", 0, false},
		{"trailing slash", "https://api.github.com/repos/o/r/pulls/", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &ReviewComment{PullRequestURL: tc.url}
			n, ok := c.PRNumber()
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, n)
		})
	}
}

func TestReviewComment_IsBot(t *testing.T) {
	bot := &ReviewComment{User: &CommentUser{Login: "symphony[bot]", Type: "Bot"}}
	assert.True(t, bot.IsBot())
	suffix := &ReviewComment{User: &CommentUser{Login: "dependabot[bot]", Type: "User"}}
	assert.True(t, suffix.IsBot())
	human := &ReviewComment{User: &CommentUser{Login: "alice", Type: "User"}}
	assert.False(t, human.IsBot())
	noUser := &ReviewComment{}
	assert.False(t, noUser.IsBot())
}

func TestReviewComment_ResolvedLine_PrefersCurrentLine(t *testing.T) {
	c := &ReviewComment{Line: 42, OriginalLine: 30}
	assert.Equal(t, 42, c.ResolvedLine())
}

func TestReviewComment_ResolvedLine_FallsBackToOriginalWhenOutdated(t *testing.T) {
	c := &ReviewComment{Line: 0, OriginalLine: 30}
	assert.Equal(t, 30, c.ResolvedLine())
}
