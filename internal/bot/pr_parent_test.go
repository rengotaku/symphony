package bot

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/projects"
)

func TestParseParentIssueFromBranch(t *testing.T) {
	tests := []struct {
		name   string
		branch string
		want   int
		ok     bool
	}{
		{"hashed convention", "feat/issue-37-e4fee390", 37, true},
		{"no-hash legacy", "feat/issue-12", 12, true},
		{"unrelated branch", "main", 0, false},
		{"missing number", "feat/issue-", 0, false},
		{"non-issue prefix", "fix/issue-37", 0, false},
		{"trailing slash extras", "feat/issue-37-foo/bar", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseParentIssueFromBranch(tc.branch)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

type stubGQL struct {
	ref projects.PullRequestRef
	err error
}

func (s stubGQL) ResolvePullRequest(_ context.Context, _, _ string, _ int) (projects.PullRequestRef, error) {
	if s.err != nil {
		return projects.PullRequestRef{}, s.err
	}
	return s.ref, nil
}

func TestPRParentResolver_BranchNameWins(t *testing.T) {
	r := NewPRParentResolver(stubGQL{ref: projects.PullRequestRef{
		HeadRefName:         "feat/issue-99-abc123",
		ClosingIssueNumbers: []int{7, 8},
	}})
	n, method, err := r.ResolveParentIssue(context.Background(), "o", "n", 42)
	require.NoError(t, err)
	assert.Equal(t, 99, n)
	assert.Equal(t, "branch_name", method)
}

func TestPRParentResolver_ClosingIssuesFallback_MinForStability(t *testing.T) {
	r := NewPRParentResolver(stubGQL{ref: projects.PullRequestRef{
		HeadRefName:         "dependabot/npm/react",
		ClosingIssueNumbers: []int{42, 7, 19},
	}})
	n, method, err := r.ResolveParentIssue(context.Background(), "o", "n", 42)
	require.NoError(t, err)
	assert.Equal(t, 7, n, "smallest closing-issue number wins so the choice does not flap when GitHub reorders the array")
	assert.Equal(t, "closing_issues", method)
}

func TestPRParentResolver_NoParent_ReturnsZero(t *testing.T) {
	r := NewPRParentResolver(stubGQL{ref: projects.PullRequestRef{
		HeadRefName: "renovate/lockfile",
	}})
	n, _, err := r.ResolveParentIssue(context.Background(), "o", "n", 42)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

func TestPRParentResolver_GraphQLError_Propagates(t *testing.T) {
	r := NewPRParentResolver(stubGQL{err: errors.New("transport boom")})
	_, _, err := r.ResolveParentIssue(context.Background(), "o", "n", 42)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resolve PR ref")
}

func TestPRParentResolver_NilClient_ReturnsZero(t *testing.T) {
	r := NewPRParentResolver(nil)
	n, _, err := r.ResolveParentIssue(context.Background(), "o", "n", 42)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}
