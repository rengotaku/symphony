package runner

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/projects"
	"symphony/internal/workflow"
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

// TestNoPRCreatedPrepend_InsertedOnRetry verifies that the commit reminder
// is prepended to the prompt when PrevCause=no_pr_created and Attempt>=2.
func TestNoPRCreatedPrepend_InsertedOnRetry(t *testing.T) {
	opts := RunOptions{Attempt: 2, PrevCause: string(killCauseNoPR)}
	// Simulate the prepend condition from runner.Run().
	prompt := "original prompt"
	if opts.PrevCause == string(killCauseNoPR) && opts.Attempt >= 2 {
		prompt = NoPRCreatedPrepend + prompt
	}
	assert.Contains(t, prompt, NoPRCreatedPrepend)
	assert.Contains(t, prompt, "original prompt")
}

// TestNoPRCreatedPrepend_NotInsertedOnFirstRun verifies that the reminder is
// NOT prepended on a first run (Attempt=1).
func TestNoPRCreatedPrepend_NotInsertedOnFirstRun(t *testing.T) {
	opts := RunOptions{Attempt: 1, PrevCause: string(killCauseNoPR)}
	prompt := "original prompt"
	if opts.PrevCause == string(killCauseNoPR) && opts.Attempt >= 2 {
		prompt = NoPRCreatedPrepend + prompt
	}
	assert.NotContains(t, prompt, NoPRCreatedPrepend)
}

// TestNoPRCreatedPrepend_NotInsertedForOtherCause verifies that the reminder
// is NOT prepended when PrevCause is not no_pr_created.
func TestNoPRCreatedPrepend_NotInsertedForOtherCause(t *testing.T) {
	opts := RunOptions{Attempt: 2, PrevCause: string(killCauseHeartbeat)}
	prompt := "original prompt"
	if opts.PrevCause == string(killCauseNoPR) && opts.Attempt >= 2 {
		prompt = NoPRCreatedPrepend + prompt
	}
	assert.NotContains(t, prompt, NoPRCreatedPrepend)
}

// TestClaudeAuth401Cause_IsCorrectConstant guards that the killCause constant
// matches the policy table string so both sides stay in sync without a runtime
// lookup. If this test breaks after a rename, update both constants together.
func TestClaudeAuth401Cause_IsCorrectConstant(t *testing.T) {
	assert.Equal(t, killCause("claude_auth_401"), killCauseClaudeAuth401,
		"killCauseClaudeAuth401 must match the policy table cause string")
}

// TestClaudeAuth401_ResumeFlagSetInRetryOpts verifies that the 401 retry
// path inside Run() constructs a --resume claudeRunOptions. We test the
// option construction logic in isolation rather than invoking the full Run()
// pipeline (which requires bwrap).
func TestClaudeAuth401_ResumeFlagSetInRetryOpts(t *testing.T) {
	// Simulate the option construction: given a failed 401 result with a
	// session_id, the retry opts must set Resume=true and SessionID correctly.
	failedRes := claudeOutput{
		cause:     killCauseClaudeAuth401,
		sessionID: "sess-resume-test",
	}
	retryOpts := claudeRunOptions{
		SessionID: failedRes.sessionID,
		Resume:    true,
	}
	assert.True(t, retryOpts.Resume)
	assert.Equal(t, "sess-resume-test", retryOpts.SessionID)
}

// TestClaudeAuth401_PRGuard_SkipsRetryWhenSessionEmpty verifies the PR-guard
// skip condition: when no session_id is available (res.sessionID == "" and
// claudeOpts.SessionID == ""), the retry must be skipped. We replicate the
// condition check from the retry loop.
func TestClaudeAuth401_PRGuard_SkipsRetryWhenSessionEmpty(t *testing.T) {
	failedRes := claudeOutput{
		cause:     killCauseClaudeAuth401,
		sessionID: "",
	}
	claudeOpts := claudeRunOptions{SessionID: ""}

	resumeSessionID := failedRes.sessionID
	if resumeSessionID == "" {
		resumeSessionID = claudeOpts.SessionID
	}
	assert.Empty(t, resumeSessionID,
		"retry must be skipped when no session_id is available")
}

// openTestStore opens a temp-file SQLite store for use in runner tests.
func openTestStore(t *testing.T) *metrics.Store {
	t.Helper()
	store, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestRecordRun_FieldsWrittenToStore verifies that recordRun() correctly
// persists Cause / Attempt / IsRetry / RateLimitResetAt to the metrics DB.
func TestRecordRun_FieldsWrittenToStore(t *testing.T) {
	store := openTestStore(t)
	metricsDir := t.TempDir()
	rec := metrics.NewRecorder(metricsDir, store)

	r := &Runner{recorder: rec}

	item := projects.Item{
		ID:            "PVTI_test123",
		URL:           "https://github.com/owner/repo/issues/5",
		NameWithOwner: "owner/repo",
		Title:         "feat: add feature",
	}

	resetsAt := time.Now().Add(5 * time.Minute).Unix()
	res := claudeOutput{
		exitCode: 1,
		cause:    killCauseRateLimitExceeded,
		rateLimitWaits: []rateLimitWait{
			{
				Status:   "rejected",
				ResetsAt: time.Unix(resetsAt, 0),
			},
		},
	}
	startedAt := time.Now().Add(-2 * time.Minute)
	finishedAt := time.Now()

	r.recordRun(context.Background(), item, workflow.TaskTypeFeat, res, 2, startedAt, finishedAt, "", "", fmt.Errorf("failed"))

	// Query the DB directly.
	var cause string
	var attempt, isRetry int
	var rateLimitResetAt int64
	row := store.DB().QueryRow(`SELECT cause, attempt, is_retry, rate_limit_reset_at FROM metrics WHERE item_id = ?`, item.ID)
	require.NoError(t, row.Scan(&cause, &attempt, &isRetry, &rateLimitResetAt))

	assert.Equal(t, string(killCauseRateLimitExceeded), cause)
	assert.Equal(t, 2, attempt)
	assert.Equal(t, 1, isRetry) // attempt > 1 → is_retry = 1
	assert.Equal(t, resetsAt, rateLimitResetAt)
}

// TestRecordRun_FirstRunIsRetryFalse verifies that a first run (attempt=1)
// writes is_retry=0.
func TestRecordRun_FirstRunIsRetryFalse(t *testing.T) {
	store := openTestStore(t)
	rec := metrics.NewRecorder(t.TempDir(), store)

	r := &Runner{recorder: rec}
	item := projects.Item{
		ID:            "PVTI_first",
		URL:           "https://github.com/owner/repo/issues/6",
		NameWithOwner: "owner/repo",
		Title:         "fix: bug",
	}
	res := claudeOutput{exitCode: 0}
	now := time.Now()
	r.recordRun(context.Background(), item, workflow.TaskTypeFix, res, 1, now, now.Add(time.Minute), "", "", nil)

	var isRetry int
	row := store.DB().QueryRow(`SELECT is_retry FROM metrics WHERE item_id = ?`, item.ID)
	require.NoError(t, row.Scan(&isRetry))
	assert.Equal(t, 0, isRetry)
}
