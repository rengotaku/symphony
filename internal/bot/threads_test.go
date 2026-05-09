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
