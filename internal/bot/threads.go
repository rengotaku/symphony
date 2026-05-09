package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ThreadState is the bot's per-thread polling cursor. It captures everything
// the comment poller needs to make a 304-aware diff polling request and to
// avoid re-emitting MentionEvents for comments it has already seen.
//
// LastPolledAt is the wall-clock timestamp the bot used as the `since` query
// parameter on its previous request (NOT the response's max created_at). On
// first poll for a thread the field is the zero value, and the caller should
// treat that as "no diff baseline yet".
type ThreadState struct {
	ThreadKey         ThreadKey
	LastPolledAt      time.Time
	LastETag          string
	LastSeenCommentID int64
}

// ThreadStore persists ThreadState rows in the bot_threads SQLite table. The
// underlying *sql.DB is shared with the metrics package so the bot does not
// own the file lifecycle (open/close).
type ThreadStore struct {
	db *sql.DB
}

// NewThreadStore wraps a shared *sql.DB. The bot_threads schema is created by
// the metrics package's migration, so this constructor is intentionally
// trivial; the indirection still exists so the comment poller can swap in a
// fake store in tests.
func NewThreadStore(db *sql.DB) *ThreadStore {
	return &ThreadStore{db: db}
}

// Get returns the persisted state for a thread. When the thread has never
// been polled before Get returns a zero-valued ThreadState (with ThreadKey
// populated) and ok=false so callers can distinguish "first poll" from "row
// found but cursor is zero".
func (s *ThreadStore) Get(ctx context.Context, key ThreadKey) (ThreadState, bool, error) {
	const q = `SELECT last_polled_at, last_etag, last_seen_comment_id FROM bot_threads WHERE thread_key = ?`
	var (
		st             = ThreadState{ThreadKey: key}
		lastPolledText string
	)
	err := s.db.QueryRowContext(ctx, q, key.String()).Scan(&lastPolledText, &st.LastETag, &st.LastSeenCommentID)
	if errors.Is(err, sql.ErrNoRows) {
		return st, false, nil
	}
	if err != nil {
		return st, false, fmt.Errorf("query bot_threads: %w", err)
	}
	if lastPolledText != "" {
		t, perr := time.Parse(time.RFC3339Nano, lastPolledText)
		if perr != nil {
			// Fall back to the looser RFC3339 parser so legacy rows (without
			// nanos) still load. We never write that format ourselves.
			t, perr = time.Parse(time.RFC3339, lastPolledText)
			if perr != nil {
				return st, true, fmt.Errorf("parse last_polled_at %q: %w", lastPolledText, perr)
			}
		}
		st.LastPolledAt = t
	}
	return st, true, nil
}

// Upsert writes the cursor for a thread, creating the row on first poll and
// touching updated_at on every subsequent write. created_at is preserved
// across upserts so audit trails show when symphony first noticed the thread.
func (s *ThreadStore) Upsert(ctx context.Context, st ThreadState) error {
	const q = `
INSERT INTO bot_threads (thread_key, last_polled_at, last_etag, last_seen_comment_id, created_at, updated_at)
VALUES (?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    last_polled_at = excluded.last_polled_at,
    last_etag = excluded.last_etag,
    last_seen_comment_id = excluded.last_seen_comment_id,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	var lastPolledText string
	if !st.LastPolledAt.IsZero() {
		lastPolledText = st.LastPolledAt.UTC().Format(time.RFC3339Nano)
	}
	if _, err := s.db.ExecContext(ctx, q, st.ThreadKey.String(), lastPolledText, st.LastETag, st.LastSeenCommentID); err != nil {
		return fmt.Errorf("upsert bot_threads: %w", err)
	}
	return nil
}
