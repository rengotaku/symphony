package runner

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// stubTokenSrc is the smallest struct that satisfies installTokenSource —
// it lets the tests assert that NewRunner accepts the interface and rejects
// nil without spinning up the full bot package.
type stubTokenSrc struct{ tok string }

func (s stubTokenSrc) InstallationTokenWithMinTTL(_ context.Context, _ time.Duration) (string, error) {
	return s.tok, nil
}

// TestNewRunner_RejectsNilTokenSource locks in the #76 contract: the coding
// flow's sandbox GH_TOKEN now comes exclusively from the GitHub App
// installation token, so a nil source at construction is a hard error rather
// than a deferred mid-run failure.
func TestNewRunner_RejectsNilTokenSource(t *testing.T) {
	_, err := NewRunner(&config.Config{}, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "installation token source is required")
}

// TestNewRunner_AcceptsTokenSource is the happy-path complement: a non-nil
// source produces a usable Runner. The home dir is whatever os.UserHomeDir
// returns in the test process — we only care that construction succeeds.
func TestNewRunner_AcceptsTokenSource(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)
	require.NotNil(t, r)
	assert.NotNil(t, r.tokenSrc)
}

// TestStageToSummary_WorktreeEnsureClone verifies that the
// "worktree_ensure_clone" stage has a human-readable summary that
// distinguishes a clone failure from a worktree-add failure. This is the
// operator-facing triage signal from #106 DoD.
func TestStageToSummary_WorktreeEnsureClone(t *testing.T) {
	got := stageToSummary("worktree_ensure_clone")
	assert.Contains(t, got, "clone",
		"summary for worktree_ensure_clone must mention 'clone'")
	assert.NotEqual(t, stageToSummary("worktree"), got,
		"worktree_ensure_clone summary must differ from worktree summary")
}
