package retry

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/metrics"
)

func openTestStore(t *testing.T) *metrics.Store {
	t.Helper()
	store, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func defaultRetryConfig() config.RunnerRetry {
	return config.RunnerRetry{
		MaxAttempts:  2,
		WindowSecs:   86400,
		MaxPerWindow: 4,
	}
}

func insertRun(t *testing.T, store *metrics.Store, itemID, cause string, attempt int, startedAt time.Time) {
	t.Helper()
	isRetry := attempt > 1
	row := metrics.Row{
		ItemID:     itemID,
		IssueURL:   "https://github.com/owner/repo/issues/1",
		Repo:       "owner/repo",
		IssueKind:  "feat",
		Model:      "claude-sonnet-4-6",
		ExitCode:   1,
		Status:     "Failed",
		StartedAt:  startedAt.Format(time.RFC3339),
		FinishedAt: startedAt.Add(time.Minute).Format(time.RFC3339),
		Cause:      cause,
		Attempt:    attempt,
		IsRetry:    isRetry,
	}
	require.NoError(t, store.Insert(context.Background(), row))
}

// TestClassifyCause_Auto verifies that heartbeat_killed, rate_limit_exceeded,
// and context_fetch are classified as auto.
func TestClassifyCause_Auto(t *testing.T) {
	cases := []string{"heartbeat_killed", "rate_limit_exceeded", "context_fetch"}
	for _, cause := range cases {
		p := ClassifyCause(cause)
		assert.Equal(t, PolicyClassAuto, p.Class, "cause=%s should be auto", cause)
	}
}

// TestClassifyCause_Mention verifies that timeout, no_pr_created, and worktree
// stages are classified as mention.
func TestClassifyCause_Mention(t *testing.T) {
	cases := []string{"timeout", "no_pr_created", "worktree", "worktree_ensure_clone", "tasks_marker_missing", "empty_issue_body"}
	for _, cause := range cases {
		p := ClassifyCause(cause)
		assert.Equal(t, PolicyClassMention, p.Class, "cause=%s should be mention", cause)
	}
}

// TestClassifyCause_Infra verifies that runtime_error, prompt_render,
// oauth_refresh, and install_token are classified as infra.
func TestClassifyCause_Infra(t *testing.T) {
	cases := []string{"runtime_error", "prompt_render", "oauth_refresh", "install_token", "proxy"}
	for _, cause := range cases {
		p := ClassifyCause(cause)
		assert.Equal(t, PolicyClassInfra, p.Class, "cause=%s should be infra", cause)
	}
}

// TestClassifyCause_Unknown verifies unknown causes default to infra (fail-safe).
func TestClassifyCause_Unknown(t *testing.T) {
	p := ClassifyCause("totally_unknown_cause")
	assert.Equal(t, PolicyClassInfra, p.Class)
}

// TestNextRetryAt_RateLimitExceeded verifies NextRetryAt uses ResetsAt + buffer
// for rate_limit_exceeded.
func TestNextRetryAt_RateLimitExceeded(t *testing.T) {
	store := openTestStore(t)
	sched := NewScheduler(store, defaultRetryConfig())

	resetsAt := time.Now().Add(5 * time.Minute).Unix()
	finishedAt := time.Now().Add(-time.Hour)
	got := sched.NextRetryAt("rate_limit_exceeded", resetsAt, finishedAt, 60)
	want := time.Unix(resetsAt, 0).Add(rateLimitResetBuffer)
	assert.Equal(t, want, got)
}

// TestNextRetryAt_HeartbeatKilled verifies NextRetryAt uses finishedAt + fixed
// cooldown for heartbeat_killed.
func TestNextRetryAt_HeartbeatKilled(t *testing.T) {
	store := openTestStore(t)
	sched := NewScheduler(store, defaultRetryConfig())

	finishedAt := time.Now().Add(-2 * time.Hour)
	got := sched.NextRetryAt("heartbeat_killed", 0, finishedAt, 45)
	want := finishedAt.Add(45 * time.Second)
	assert.Equal(t, want, got)
}

// TestRetryQuotaOK_ExceedsMaxAttempts verifies RetryQuotaOK returns false
// when nextAttempt > max_attempts.
func TestRetryQuotaOK_ExceedsMaxAttempts(t *testing.T) {
	store := openTestStore(t)
	cfg := defaultRetryConfig()
	cfg.MaxAttempts = 2
	sched := NewScheduler(store, cfg)

	allowed, reason := sched.RetryQuotaOK(context.Background(), "item1", 3, time.Now())
	assert.False(t, allowed)
	assert.Contains(t, reason, "max_attempts")
}

// TestRetryQuotaOK_WithinMaxAttempts verifies RetryQuotaOK returns true
// when nextAttempt <= max_attempts.
func TestRetryQuotaOK_WithinMaxAttempts(t *testing.T) {
	store := openTestStore(t)
	sched := NewScheduler(store, defaultRetryConfig())

	allowed, _ := sched.RetryQuotaOK(context.Background(), "item1", 2, time.Now())
	assert.True(t, allowed)
}

// TestRetryQuotaOK_ExceedsMaxPerWindow verifies RetryQuotaOK returns false
// when runs in window >= max_per_window.
func TestRetryQuotaOK_ExceedsMaxPerWindow(t *testing.T) {
	store := openTestStore(t)
	cfg := config.RunnerRetry{MaxAttempts: 10, WindowSecs: 86400, MaxPerWindow: 4}
	sched := NewScheduler(store, cfg)
	ctx := context.Background()

	now := time.Now()
	for i := 0; i < 4; i++ {
		insertRun(t, store, "item2", "heartbeat_killed", i+1, now.Add(-time.Duration(i)*time.Hour))
	}

	allowed, reason := sched.RetryQuotaOK(ctx, "item2", 5, now)
	assert.False(t, allowed)
	assert.Contains(t, reason, "max_per_window")
}

// TestRetryQuotaOK_WindowBoundary verifies that runs outside the window do not
// count toward the cap.
func TestRetryQuotaOK_WindowBoundary(t *testing.T) {
	store := openTestStore(t)
	cfg := config.RunnerRetry{MaxAttempts: 10, WindowSecs: 3600, MaxPerWindow: 2}
	sched := NewScheduler(store, cfg)
	ctx := context.Background()

	now := time.Now()
	// Insert 2 runs just inside the 1-hour window.
	insertRun(t, store, "item3", "heartbeat_killed", 1, now.Add(-30*time.Minute))
	insertRun(t, store, "item3", "heartbeat_killed", 2, now.Add(-20*time.Minute))
	// Insert 1 run outside the window (should not count).
	insertRun(t, store, "item3", "heartbeat_killed", 3, now.Add(-2*time.Hour))

	// Window [now-60m, now] has 2 runs, cap is 2 → deny.
	allowed, reason := sched.RetryQuotaOK(ctx, "item3", 4, now)
	assert.False(t, allowed)
	assert.Contains(t, reason, "max_per_window")

	// Advance to now+35min: window becomes [now-25min, now+35min].
	// Only the run at now-20min is inside; count = 1 < cap → allow.
	future := now.Add(35 * time.Minute)
	allowed2, _ := sched.RetryQuotaOK(ctx, "item3", 4, future)
	assert.True(t, allowed2)
}

// TestDecideRetry_AutoCause verifies DecideRetry returns ShouldRetry=true
// for an auto cause within quota.
func TestDecideRetry_AutoCause(t *testing.T) {
	store := openTestStore(t)
	sched := NewScheduler(store, defaultRetryConfig())
	ctx := context.Background()

	now := time.Now()
	insertRun(t, store, "item-auto", "heartbeat_killed", 1, now.Add(-time.Hour))

	decision, err := sched.DecideRetry(ctx, "item-auto", now)
	require.NoError(t, err)
	assert.True(t, decision.ShouldRetry)
	assert.Equal(t, 2, decision.NextAttempt)
	assert.Equal(t, "heartbeat_killed", decision.PrevCause)
}

// TestDecideRetry_MentionCause verifies DecideRetry returns ShouldRetry=false
// for a mention cause.
func TestDecideRetry_MentionCause(t *testing.T) {
	store := openTestStore(t)
	sched := NewScheduler(store, defaultRetryConfig())
	ctx := context.Background()

	now := time.Now()
	insertRun(t, store, "item-mention", "no_pr_created", 1, now.Add(-time.Hour))

	decision, err := sched.DecideRetry(ctx, "item-mention", now)
	require.NoError(t, err)
	assert.False(t, decision.ShouldRetry)
	assert.Contains(t, decision.DenyReason, "mention")
}

// TestDecideRetry_InfraCause verifies DecideRetry returns ShouldRetry=false
// for an infra cause.
func TestDecideRetry_InfraCause(t *testing.T) {
	store := openTestStore(t)
	sched := NewScheduler(store, defaultRetryConfig())
	ctx := context.Background()

	now := time.Now()
	insertRun(t, store, "item-infra", "runtime_error", 1, now.Add(-time.Hour))

	decision, err := sched.DecideRetry(ctx, "item-infra", now)
	require.NoError(t, err)
	assert.False(t, decision.ShouldRetry)
}

// TestDecideRetry_CapExceeded verifies DecideRetry returns ShouldRetry=false
// when max_attempts is reached.
func TestDecideRetry_CapExceeded(t *testing.T) {
	store := openTestStore(t)
	cfg := config.RunnerRetry{MaxAttempts: 2, WindowSecs: 86400, MaxPerWindow: 4}
	sched := NewScheduler(store, cfg)
	ctx := context.Background()

	now := time.Now()
	insertRun(t, store, "item-cap", "heartbeat_killed", 2, now.Add(-time.Hour))

	decision, err := sched.DecideRetry(ctx, "item-cap", now)
	require.NoError(t, err)
	assert.False(t, decision.ShouldRetry)
	assert.Contains(t, decision.DenyReason, "max_attempts")
}

// TestDecideRetry_RateLimitNextRetryAt verifies NextRetryAt for rate_limit_exceeded
// uses ResetsAt + buffer.
func TestDecideRetry_RateLimitNextRetryAt(t *testing.T) {
	store := openTestStore(t)
	sched := NewScheduler(store, defaultRetryConfig())
	ctx := context.Background()

	now := time.Now()
	resetsAt := now.Add(5 * time.Minute).Unix()

	row := metrics.Row{
		ItemID:           "item-rl",
		IssueURL:         "https://github.com/owner/repo/issues/2",
		Repo:             "owner/repo",
		IssueKind:        "feat",
		Model:            "claude-sonnet-4-6",
		ExitCode:         1,
		Status:           "Failed",
		StartedAt:        now.Add(-time.Hour).Format(time.RFC3339),
		FinishedAt:       now.Add(-time.Hour + time.Minute).Format(time.RFC3339),
		Cause:            "rate_limit_exceeded",
		Attempt:          1,
		RateLimitResetAt: resetsAt,
	}
	require.NoError(t, store.Insert(ctx, row))

	decision, err := sched.DecideRetry(ctx, "item-rl", now)
	require.NoError(t, err)
	require.True(t, decision.ShouldRetry)
	want := time.Unix(resetsAt, 0).Add(rateLimitResetBuffer)
	assert.Equal(t, want, decision.NextRetryAt)
}

// TestDecideRetry_TasksMarkerMissingIsNotAutoRetried is the DoD regression guard:
// once a pre-claude failure is recorded with cause=tasks_marker_missing (Bug 1 fix),
// DecideRetry must deny the retry (Bug 4 fix) because PolicyClassMention != PolicyClassAuto.
// This test covers the full chain: record exists → classify → deny retry.
func TestDecideRetry_TasksMarkerMissingIsNotAutoRetried(t *testing.T) {
	store := openTestStore(t)
	sched := NewScheduler(store, defaultRetryConfig())
	ctx := context.Background()

	now := time.Now()
	insertRun(t, store, "item-tasks-marker", "tasks_marker_missing", 1, now.Add(-time.Hour))

	decision, err := sched.DecideRetry(ctx, "item-tasks-marker", now)
	require.NoError(t, err)
	assert.False(t, decision.ShouldRetry,
		"tasks_marker_missing must not be auto-retried (PolicyClassMention)")
	assert.Contains(t, decision.DenyReason, "mention",
		"deny reason must name the class so operators understand why retry was blocked")
}

// TestRetryQuotaOK_TasksMarkerMissingCountsInWindow verifies that rows recorded
// with cause=tasks_marker_missing count toward the per-window cap, providing
// the safety net that stops the 30 s loop even if ClassifyCause is bypassed.
func TestRetryQuotaOK_TasksMarkerMissingCountsInWindow(t *testing.T) {
	store := openTestStore(t)
	cfg := config.RunnerRetry{MaxAttempts: 10, WindowSecs: 86400, MaxPerWindow: 2}
	sched := NewScheduler(store, cfg)
	ctx := context.Background()

	now := time.Now()
	insertRun(t, store, "item-tmm-quota", "tasks_marker_missing", 1, now.Add(-30*time.Minute))
	insertRun(t, store, "item-tmm-quota", "tasks_marker_missing", 2, now.Add(-10*time.Minute))

	allowed, reason := sched.RetryQuotaOK(ctx, "item-tmm-quota", 3, now)
	assert.False(t, allowed,
		"window already full with tasks_marker_missing rows; quota must fire")
	assert.Contains(t, reason, "max_per_window")
}
