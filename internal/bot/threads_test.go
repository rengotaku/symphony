package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

// openTestThreadStore opens a real :memory: SQLite via the metrics package
// so the bot_threads migration runs end-to-end. Using the real schema
// instead of an inline CREATE catches drift if metrics' DDL ever changes
// the bot_threads column types or defaults.
func openTestThreadStore(t *testing.T) (store *ThreadStore, cleanup func()) {
	t.Helper()
	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	return NewThreadStore(ms.StateDB()), func() { _ = ms.Close() }
}

// TestThreadStore_LastSilentDropNoticeAt_RoundTrip verifies the #481
// migration: the new last_silent_drop_notice_at column exists on a
// freshly-migrated DB, returns (zero, false, nil) for a missing row, and
// round-trips a Set→Get without clobbering other thread state.
func TestThreadStore_LastSilentDropNoticeAt_RoundTrip(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	key := ThreadKey{NameWithOwner: "owner/repo", Number: 12}
	ctx := context.Background()

	got, ok, err := s.GetLastSilentDropNoticeAt(ctx, key)
	require.NoError(t, err)
	assert.False(t, ok, "missing row must report ok=false")
	assert.True(t, got.IsZero())

	at := time.Date(2026, 5, 30, 7, 0, 0, 0, time.UTC)
	require.NoError(t, s.SetLastSilentDropNoticeAt(ctx, key, at))

	got, ok, err = s.GetLastSilentDropNoticeAt(ctx, key)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, got.Equal(at), "want %v, got %v", at, got)

	// Cursor-only Upsert must not clobber the silent-drop notice timestamp
	// (same invariant as the session/hint columns guarded elsewhere).
	require.NoError(t, s.Upsert(ctx, ThreadState{
		ThreadKey:    key,
		LastPolledAt: time.Now().UTC(),
	}))
	got, ok, err = s.GetLastSilentDropNoticeAt(ctx, key)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, got.Equal(at), "Upsert(cursor-only) must not clear last_silent_drop_notice_at")
}

func TestThreadStore_GetMissingReturnsZero(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	st, ok, err := s.Get(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 1})

	require.NoError(t, err)
	assert.False(t, ok, "missing rows must report ok=false to distinguish from zero-cursor rows")
	assert.True(t, st.LastPolledAt.IsZero())
	assert.Equal(t, "", st.LastETag)
	assert.Equal(t, int64(0), st.LastSeenCommentID)
}

func TestThreadStore_UpsertThenGet(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	now := time.Date(2026, 5, 9, 10, 30, 45, 123_000_000, time.UTC)
	want := ThreadState{
		ThreadKey:         ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		LastPolledAt:      now,
		LastETag:          `W/"abc123"`,
		LastSeenCommentID: 9999,
	}

	require.NoError(t, s.Upsert(context.Background(), want))

	got, ok, err := s.Get(context.Background(), want.ThreadKey)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, want.ThreadKey, got.ThreadKey)
	assert.True(t, got.LastPolledAt.Equal(want.LastPolledAt), "got %v, want %v", got.LastPolledAt, want.LastPolledAt)
	assert.Equal(t, want.LastETag, got.LastETag)
	assert.Equal(t, want.LastSeenCommentID, got.LastSeenCommentID)
}

// TestThreadStore_UpsertSessionPersistsAcrossCursorUpserts asserts that the
// cursor-only Upsert path leaves the session/worktree fields untouched. The
// real bug this guards against: comment poller writes happen every ~minute,
// and if they accidentally clobbered session_id the next mention would
// resume against an empty UUID and start a fresh Claude conversation.
func TestThreadStore_UpsertSessionPersistsAcrossCursorUpserts(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	key := ThreadKey{NameWithOwner: "o/r", Number: 1}

	require.NoError(t, s.UpsertSession(context.Background(), ThreadState{
		ThreadKey:    key,
		SessionID:    "session-abc",
		WorktreePath: "/tmp/wt",
		Status:       "Backlog",
		PRNumber:     0,
	}))

	// Comment-poller-style write: only cursor fields populated.
	require.NoError(t, s.Upsert(context.Background(), ThreadState{
		ThreadKey:         key,
		LastPolledAt:      time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC),
		LastETag:          `W/"e1"`,
		LastSeenCommentID: 42,
	}))

	got, ok, err := s.Get(context.Background(), key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "session-abc", got.SessionID, "cursor Upsert must NOT clobber session_id")
	assert.Equal(t, "/tmp/wt", got.WorktreePath, "cursor Upsert must NOT clobber worktree_path")
	assert.Equal(t, "Backlog", got.Status)
	assert.Equal(t, int64(42), got.LastSeenCommentID)
}

// TestThreadStore_UpsertSessionDoesNotResetCursor is the symmetric guard:
// the dispatch path's UpsertSession must not zero out cursor columns the
// poller advanced.
func TestThreadStore_UpsertSessionDoesNotResetCursor(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	key := ThreadKey{NameWithOwner: "o/r", Number: 2}
	cursor := time.Date(2026, 5, 9, 8, 0, 0, 0, time.UTC)
	require.NoError(t, s.Upsert(context.Background(), ThreadState{
		ThreadKey:         key,
		LastPolledAt:      cursor,
		LastETag:          "etag-x",
		LastSeenCommentID: 99,
	}))

	require.NoError(t, s.UpsertSession(context.Background(), ThreadState{
		ThreadKey: key,
		SessionID: "session-xyz",
	}))

	got, ok, err := s.Get(context.Background(), key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, got.LastPolledAt.Equal(cursor), "session upsert must preserve cursor timestamp")
	assert.Equal(t, "etag-x", got.LastETag)
	assert.Equal(t, int64(99), got.LastSeenCommentID)
	assert.Equal(t, "session-xyz", got.SessionID)
}

// TestThreadStore_RecordQuotaTurn_AccumulatesPerMode asserts that
// quota writes target one (thread, mode) bucket and a second mode for
// the same thread accumulates independently — the #60 invariant.
func TestThreadStore_RecordQuotaTurn_AccumulatesPerMode(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 5}
	issueOps := QuotaKey{Thread: thread, Mode: QuotaModeIssueOps}
	prOps := QuotaKey{Thread: thread, Mode: QuotaModePROps}

	require.NoError(t, s.UpsertSession(ctx, ThreadState{
		ThreadKey:    thread,
		SessionID:    "session-rt",
		WorktreePath: "/tmp/wt",
		Status:       "Backlog",
	}))

	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	require.NoError(t, s.RecordQuotaTurn(ctx, issueOps, 1, now, now, 5_000, 1_000))
	require.NoError(t, s.RecordQuotaTurn(ctx, issueOps, 2, now, now.Add(time.Minute), 10_000, 2_500))
	require.NoError(t, s.RecordQuotaTurn(ctx, prOps, 1, now, now.Add(2*time.Minute), 80_000, 20_000))

	gotIssue, ok, err := s.GetQuota(ctx, issueOps)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, 2, gotIssue.TurnsInWindow)
	assert.Equal(t, int64(10_000), gotIssue.TotalInputTokens)
	assert.Equal(t, int64(2_500), gotIssue.TotalOutputTokens)
	assert.True(t, gotIssue.WindowStartedAt.Equal(now))
	assert.True(t, gotIssue.LastResponseAt.Equal(now.Add(time.Minute)))

	gotPR, ok, err := s.GetQuota(ctx, prOps)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, 1, gotPR.TurnsInWindow, "pr_ops counter must not include issue_ops turns")
	assert.Equal(t, int64(80_000), gotPR.TotalInputTokens)
	assert.Equal(t, int64(20_000), gotPR.TotalOutputTokens)

	// The shared bot_threads row stays intact across quota writes.
	thr, ok, err := s.Get(ctx, thread)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "session-rt", thr.SessionID, "RecordQuotaTurn must not touch bot_threads.session_id")
}

// TestThreadStore_MarkAndResetQuotaWarning covers the one-shot warning
// flag in the (thread, mode) bucket: MarkQuotaWarning writes a
// timestamp; ResetQuotaWindow clears it on roll.
func TestThreadStore_MarkAndResetQuotaWarning(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	key := QuotaKey{
		Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 6},
		Mode:   QuotaModePROps,
	}
	at := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	require.NoError(t, s.MarkQuotaWarning(ctx, key, at))

	got, ok, err := s.GetQuota(ctx, key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, got.WarningPostedAt.Equal(at))

	require.NoError(t, s.ResetQuotaWindow(ctx, key))

	got, _, err = s.GetQuota(ctx, key)
	require.NoError(t, err)
	assert.True(t, got.WarningPostedAt.IsZero(), "ResetQuotaWindow must clear warning_posted_at")
}

// TestThreadStore_MarkQuotaCostCap persists the cost-cap notice flag
// against a (thread, mode) bucket so the dispatcher can post-once
// across daemon restarts.
func TestThreadStore_MarkQuotaCostCap(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	key := QuotaKey{
		Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Mode:   QuotaModeIssueOps,
	}
	at := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	require.NoError(t, s.MarkQuotaCostCap(ctx, key, at))

	got, ok, err := s.GetQuota(ctx, key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, got.CostCapNotifiedAt.Equal(at))
}

// TestThreadStore_GetQuotaMissingReturnsZero asserts the
// "first turn for this (thread, mode)" path returns ok=false instead
// of erroring, mirroring ThreadStore.Get's contract.
func TestThreadStore_GetQuotaMissingReturnsZero(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	key := QuotaKey{
		Thread: ThreadKey{NameWithOwner: "o/r", Number: 1},
		Mode:   QuotaModeQA,
	}
	got, ok, err := s.GetQuota(context.Background(), key)

	require.NoError(t, err)
	assert.False(t, ok, "missing (thread, mode) rows must report ok=false")
	assert.Equal(t, 0, got.TurnsInWindow)
	assert.True(t, got.WindowStartedAt.IsZero())
	assert.True(t, got.WarningPostedAt.IsZero())
}

// TestThreadStore_UpsertReplacesCursor verifies that a second Upsert for the
// same thread replaces the cursor instead of appending. SQLite's ON CONFLICT
// would silently no-op if the constraint were misdeclared, so this test
// guards against PK regressions.
func TestThreadStore_UpsertReplacesCursor(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	key := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	t1 := time.Date(2026, 5, 9, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	require.NoError(t, s.Upsert(context.Background(), ThreadState{ThreadKey: key, LastPolledAt: t1, LastETag: "etag-1", LastSeenCommentID: 1}))
	require.NoError(t, s.Upsert(context.Background(), ThreadState{ThreadKey: key, LastPolledAt: t2, LastETag: "etag-2", LastSeenCommentID: 5}))

	got, ok, err := s.Get(context.Background(), key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, got.LastPolledAt.Equal(t2))
	assert.Equal(t, "etag-2", got.LastETag)
	assert.Equal(t, int64(5), got.LastSeenCommentID)
}

// TestThreadStore_GetTasksState_Missing verifies that GetTasksState returns zero
// values when no row exists for the key (#145).
func TestThreadStore_GetTasksState_Missing(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	lastSeen, commentID, err := s.GetTasksState(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 99})
	require.NoError(t, err)
	assert.Equal(t, "", lastSeen)
	assert.Equal(t, int64(0), commentID)
}

// TestThreadStore_SetLastSeenStatus persists last_seen_status without touching
// other columns, and a second call updates it.
func TestThreadStore_SetLastSeenStatus(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 30}

	require.NoError(t, s.SetLastSeenStatus(ctx, key, "discussion_id"))
	lastSeen, _, err := s.GetTasksState(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, "discussion_id", lastSeen)

	// Second call updates the status.
	require.NoError(t, s.SetLastSeenStatus(ctx, key, "tasks_id"))
	lastSeen, _, err = s.GetTasksState(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, "tasks_id", lastSeen)
}

// TestThreadStore_SetTasksState persists both last_seen_status and
// tasks_comment_id, and does not disturb other columns.
func TestThreadStore_SetTasksState(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 31}

	// Pre-populate session so we can verify it's preserved.
	require.NoError(t, s.UpsertSession(ctx, ThreadState{
		ThreadKey: key,
		SessionID: "session-abc",
	}))

	require.NoError(t, s.SetTasksState(ctx, key, "tasks_id", 42000))

	lastSeen, commentID, err := s.GetTasksState(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, "tasks_id", lastSeen)
	assert.Equal(t, int64(42000), commentID)

	// session_id must still be intact.
	thr, ok, err := s.Get(ctx, key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "session-abc", thr.SessionID, "SetTasksState must not clobber session_id")
}

// TestThreadStore_GetTasksCommentID returns the stored ID or 0 when missing.
func TestThreadStore_GetTasksCommentID(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 32}

	// Missing row returns 0.
	id, err := s.GetTasksCommentID(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, int64(0), id)

	// After SetTasksState, returns the stored ID.
	require.NoError(t, s.SetTasksState(ctx, key, "tasks_id", 99999))
	id, err = s.GetTasksCommentID(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, int64(99999), id)
}
