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
	return NewThreadStore(ms.DB()), func() { _ = ms.Close() }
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

// TestThreadStore_RecordTurn_AccumulatesAndPreservesSession asserts the
// throttle / cost-cap counter writes do NOT clobber session_id or
// cursor columns owned by other code paths.
func TestThreadStore_RecordTurn_AccumulatesAndPreservesSession(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 5}

	require.NoError(t, s.UpsertSession(ctx, ThreadState{
		ThreadKey:    key,
		SessionID:    "session-rt",
		WorktreePath: "/tmp/wt",
		Status:       "Backlog",
	}))

	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	require.NoError(t, s.RecordTurn(ctx, key, 1, now, now, 5_000, 1_000))
	require.NoError(t, s.RecordTurn(ctx, key, 2, now, now.Add(time.Minute), 10_000, 2_500))

	got, ok, err := s.Get(ctx, key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "session-rt", got.SessionID, "RecordTurn must not reset session_id")
	assert.Equal(t, 2, got.TurnsInWindow)
	assert.Equal(t, int64(10_000), got.TotalInputTokens)
	assert.Equal(t, int64(2_500), got.TotalOutputTokens)
	assert.True(t, got.WindowStartedAt.Equal(now))
	assert.True(t, got.LastResponseAt.Equal(now.Add(time.Minute)))
}

// TestThreadStore_MarkAndResetWarning covers the one-shot warning flag:
// MarkWarningPosted writes a timestamp; ResetWindow clears it on roll.
func TestThreadStore_MarkAndResetWarning(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 6}
	at := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	require.NoError(t, s.MarkWarningPosted(ctx, key, at))

	got, ok, err := s.Get(ctx, key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, got.WarningPostedAt.Equal(at))

	require.NoError(t, s.ResetWindow(ctx, key))

	got, _, err = s.Get(ctx, key)
	require.NoError(t, err)
	assert.True(t, got.WarningPostedAt.IsZero(), "ResetWindow must clear warning_posted_at")
}

// TestThreadStore_MarkCostCapNotified persists the cost-cap notice flag
// so the dispatcher can post-once across daemon restarts.
func TestThreadStore_MarkCostCapNotified(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	ctx := context.Background()
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 7}
	at := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	require.NoError(t, s.MarkCostCapNotified(ctx, key, at))

	got, ok, err := s.Get(ctx, key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, got.CostCapNotifiedAt.Equal(at))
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
