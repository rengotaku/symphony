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
// avoid re-emitting MentionEvents for comments it has already seen, plus
// the per-thread Claude session/worktree binding added in #19.
//
// LastPolledAt is the wall-clock timestamp the bot used as the `since` query
// parameter on its previous request (NOT the response's max created_at). On
// first poll for a thread the field is the zero value, and the caller should
// treat that as "no diff baseline yet".
//
// SessionID / WorktreePath / Status / PRNumber are populated lazily by the
// session and worktree managers (#19) on the first dispatch for a thread.
// Cursor-only writes via Upsert leave them untouched.
//
// TurnsInWindow / WindowStartedAt / LastResponseAt / TotalInputTokens /
// TotalOutputTokens / WarningPostedAt / CostCapNotifiedAt are added in #21
// for the throttle / token cap guards. WindowStartedAt anchors the rolling
// 24h turn-count window: when the bot records a turn, it rolls over to
// `now` and resets TurnsInWindow to 1 if the previous window has expired.
// WarningPostedAt is set the first time the turn cap fires so the cap
// warning is posted exactly once per window. CostCapNotifiedAt plays the
// same role for the token cap. Both clear on rollover.
type ThreadState struct {
	ThreadKey         ThreadKey
	LastPolledAt      time.Time
	LastETag          string
	LastSeenCommentID int64
	SessionID         string
	WorktreePath      string
	Status            string
	PRNumber          int
	TurnsInWindow     int
	WindowStartedAt   time.Time
	LastResponseAt    time.Time
	TotalInputTokens  int64
	TotalOutputTokens int64
	WarningPostedAt   time.Time
	CostCapNotifiedAt time.Time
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
	const q = `SELECT last_polled_at, last_etag, last_seen_comment_id,
                  session_id, worktree_path, status, pr_number,
                  turns_in_window, window_started_at, last_response_at,
                  total_input_tokens, total_output_tokens,
                  warning_posted_at, cost_cap_notified_at
              FROM bot_threads WHERE thread_key = ?`
	var (
		st              = ThreadState{ThreadKey: key}
		lastPolledText  string
		windowStartText string
		lastRespText    string
		warningText     string
		costCapText     string
	)
	err := s.db.QueryRowContext(ctx, q, key.String()).Scan(
		&lastPolledText,
		&st.LastETag,
		&st.LastSeenCommentID,
		&st.SessionID,
		&st.WorktreePath,
		&st.Status,
		&st.PRNumber,
		&st.TurnsInWindow,
		&windowStartText,
		&lastRespText,
		&st.TotalInputTokens,
		&st.TotalOutputTokens,
		&warningText,
		&costCapText,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return st, false, nil
	}
	if err != nil {
		return st, false, fmt.Errorf("query bot_threads: %w", err)
	}
	for _, p := range []struct {
		col  string
		text string
		into *time.Time
	}{
		{"last_polled_at", lastPolledText, &st.LastPolledAt},
		{"window_started_at", windowStartText, &st.WindowStartedAt},
		{"last_response_at", lastRespText, &st.LastResponseAt},
		{"warning_posted_at", warningText, &st.WarningPostedAt},
		{"cost_cap_notified_at", costCapText, &st.CostCapNotifiedAt},
	} {
		t, perr := parseStoredTime(p.text)
		if perr != nil {
			return st, true, fmt.Errorf("parse %s %q: %w", p.col, p.text, perr)
		}
		*p.into = t
	}
	return st, true, nil
}

// parseStoredTime parses one of our stored TEXT timestamps, returning the
// zero time for an empty cell. RFC3339Nano is the canonical write format;
// fall back to RFC3339 so rows written before nano timestamps still load.
func parseStoredTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

// Upsert writes the cursor for a thread, creating the row on first poll and
// touching updated_at on every subsequent write. created_at is preserved
// across upserts so audit trails show when symphony first noticed the thread.
//
// Session / worktree columns are intentionally NOT updated here so that
// the comment poller's frequent cursor writes never clobber a session_id
// the dispatch path has already issued.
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

// UpsertSession persists the per-thread Claude session binding (session_id,
// worktree_path, status, pr_number). The row is created if absent so the
// dispatch path does not depend on the comment poller having seen the
// thread first. Cursor columns are left at their existing values (or
// defaults for a brand-new row).
func (s *ThreadStore) UpsertSession(ctx context.Context, st ThreadState) error {
	const q = `
INSERT INTO bot_threads (thread_key, session_id, worktree_path, status, pr_number, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    session_id = excluded.session_id,
    worktree_path = excluded.worktree_path,
    status = excluded.status,
    pr_number = excluded.pr_number,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q,
		st.ThreadKey.String(),
		st.SessionID,
		st.WorktreePath,
		st.Status,
		st.PRNumber,
	); err != nil {
		return fmt.Errorf("upsert bot_threads session: %w", err)
	}
	return nil
}

// RecordTurn persists a successful Q&A turn against the throttle/cost-cap
// counters. tokensIn / tokensOut are accumulated; turn count rolls over
// when windowResetTo is non-zero (indicating the caller has detected the
// previous 24h window expired). The row is created if absent so the
// dispatcher can call this without ordering against UpsertSession.
//
// Counters are written via dedicated columns rather than computed from the
// metrics table because the bot does not always have item_id / issue_url
// (Q&A turns can predate any symphony run on the issue).
func (s *ThreadStore) RecordTurn(ctx context.Context, key ThreadKey, turnsInWindow int, windowStartedAt, lastResponseAt time.Time, totalIn, totalOut int64) error {
	const q = `
INSERT INTO bot_threads (thread_key, turns_in_window, window_started_at, last_response_at, total_input_tokens, total_output_tokens, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    turns_in_window = excluded.turns_in_window,
    window_started_at = excluded.window_started_at,
    last_response_at = excluded.last_response_at,
    total_input_tokens = excluded.total_input_tokens,
    total_output_tokens = excluded.total_output_tokens,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q,
		key.String(),
		turnsInWindow,
		formatStoredTime(windowStartedAt),
		formatStoredTime(lastResponseAt),
		totalIn,
		totalOut,
	); err != nil {
		return fmt.Errorf("record bot_threads turn: %w", err)
	}
	return nil
}

// MarkWarningPosted records the time the turn-cap warning was emitted.
// Idempotent: the dispatcher gates the post on WarningPostedAt being zero,
// so the column should only ever go from zero to a real timestamp.
func (s *ThreadStore) MarkWarningPosted(ctx context.Context, key ThreadKey, at time.Time) error {
	return s.markFlag(ctx, key, "warning_posted_at", at)
}

// MarkCostCapNotified records the time the token-cap notification was
// emitted. Same idempotency contract as MarkWarningPosted.
func (s *ThreadStore) MarkCostCapNotified(ctx context.Context, key ThreadKey, at time.Time) error {
	return s.markFlag(ctx, key, "cost_cap_notified_at", at)
}

// ResetWindow clears the warning flag when the 24h window rolls over.
// Called by the dispatcher when it detects WindowStartedAt has expired —
// keeping the bookkeeping inside ThreadStore avoids leaking the column
// names to the dispatch layer.
func (s *ThreadStore) ResetWindow(ctx context.Context, key ThreadKey) error {
	const q = `UPDATE bot_threads SET warning_posted_at = '', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE thread_key = ?`
	if _, err := s.db.ExecContext(ctx, q, key.String()); err != nil {
		return fmt.Errorf("reset bot_threads window: %w", err)
	}
	return nil
}

// markFlag is the shared upsert for warning_posted_at / cost_cap_notified_at.
// Column name is interpolated because both targets are static identifiers
// owned by this file — never user input.
func (s *ThreadStore) markFlag(ctx context.Context, key ThreadKey, column string, at time.Time) error {
	q := fmt.Sprintf(`
INSERT INTO bot_threads (thread_key, %s, created_at, updated_at)
VALUES (?, ?, strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now'), strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    %s = excluded.%s,
    updated_at = strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now')`, column, column, column)
	if _, err := s.db.ExecContext(ctx, q, key.String(), formatStoredTime(at)); err != nil {
		return fmt.Errorf("mark bot_threads %s: %w", column, err)
	}
	return nil
}

// formatStoredTime renders a time as RFC3339Nano UTC, returning the empty
// string for the zero value so the column round-trips through Get.
func formatStoredTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
