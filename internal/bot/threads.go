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
// Cap counters (turns / tokens / warning flags) were originally fields here
// (#21) but moved to the per-mode bot_quota table in #60 — see QuotaState.
// The legacy columns on bot_threads remain for back-compat but are no
// longer read at runtime.
type ThreadState struct {
	ThreadKey         ThreadKey
	LastPolledAt      time.Time
	LastETag          string
	LastSeenCommentID int64
	SessionID         string
	WorktreePath      string
	Status            string
	PRNumber          int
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
                  session_id, worktree_path, status, pr_number
              FROM bot_threads WHERE thread_key = ?`
	var (
		st             = ThreadState{ThreadKey: key}
		lastPolledText string
	)
	err := s.db.QueryRowContext(ctx, q, key.String()).Scan(
		&lastPolledText,
		&st.LastETag,
		&st.LastSeenCommentID,
		&st.SessionID,
		&st.WorktreePath,
		&st.Status,
		&st.PRNumber,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return st, false, nil
	}
	if err != nil {
		return st, false, fmt.Errorf("query bot_threads: %w", err)
	}
	t, perr := parseStoredTime(lastPolledText)
	if perr != nil {
		return st, true, fmt.Errorf("parse last_polled_at %q: %w", lastPolledText, perr)
	}
	st.LastPolledAt = t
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

// ListSessionRows returns every row with a non-empty session_id. The result
// carries only the fields the self-heal pass needs (ThreadKey / SessionID /
// WorktreePath) so callers can `os.Stat` the per-thread JSONL without
// pulling cursor columns.
//
// Rows that have never minted a session (empty session_id) are skipped at the
// SQL level because the daemon self-heal only invalidates stale UUIDs;
// uninvolved rows must not be visited so a future migration that drops
// columns from bot_threads cannot accidentally Scan into a removed field.
func (s *ThreadStore) ListSessionRows(ctx context.Context) ([]ThreadState, error) {
	const q = `SELECT thread_key, session_id, worktree_path
              FROM bot_threads WHERE session_id != ''`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list bot_threads sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ThreadState
	for rows.Next() {
		var (
			threadKey string
			st        ThreadState
		)
		if err := rows.Scan(&threadKey, &st.SessionID, &st.WorktreePath); err != nil {
			return nil, fmt.Errorf("scan bot_threads session row: %w", err)
		}
		key, err := parseThreadKey(threadKey)
		if err != nil {
			return nil, fmt.Errorf("parse thread_key %q: %w", threadKey, err)
		}
		st.ThreadKey = key
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bot_threads sessions: %w", err)
	}
	return out, nil
}

// ClearSession sets session_id to the empty string for one thread without disturbing the
// cursor or worktree columns. Used by the daemon-startup self-heal pass when
// a row's session_id points at a JSONL that no longer exists at the cwd
// claude would compute from worktree_path. The next mention then mints a
// fresh UUID via SessionManager instead of failing the `--resume`.
//
// updated_at is bumped so the audit trail records the heal. A miss (no row
// with that key) is treated as a no-op — the row could have been deleted
// between our SELECT and this UPDATE in a hypothetical concurrent admin
// edit, and re-erroring on a benign race would surface noise in the WARN
// log.
func (s *ThreadStore) ClearSession(ctx context.Context, key ThreadKey) error {
	const q = `UPDATE bot_threads
              SET session_id = '',
                  updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
              WHERE thread_key = ?`
	if _, err := s.db.ExecContext(ctx, q, key.String()); err != nil {
		return fmt.Errorf("clear bot_threads session: %w", err)
	}
	return nil
}

// UpsertSession persists the per-thread Claude session binding (session_id,
// worktree_path, status, pr_number). The row is created if absent so the
// dispatch path does not depend on the comment poller having seen the
// thread first. Cursor columns are left at their existing values (or
// defaults for a brand-new row).
//
// When worktree_path and session_id are both non-empty, also upserts to
// bot_sessions so the worktree→session mapping is preserved even after
// bot_threads.session_id is overwritten by a later session.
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
	if st.WorktreePath != "" && st.SessionID != "" {
		if err := s.upsertBotSession(ctx, st.ThreadKey.String(), st.WorktreePath, st.SessionID); err != nil {
			return err
		}
	}
	return nil
}

// upsertBotSession writes or refreshes the worktree→session_id mapping in
// bot_sessions. Called from UpsertSession whenever a concrete worktree path
// and session id are both known.
func (s *ThreadStore) upsertBotSession(ctx context.Context, threadKey, worktreePath, sessionID string) error {
	const q = `
INSERT INTO bot_sessions (thread_key, worktree_path, session_id, created_at, updated_at)
VALUES (?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key, worktree_path) DO UPDATE SET
    session_id = excluded.session_id,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q, threadKey, worktreePath, sessionID); err != nil {
		return fmt.Errorf("upsert bot_sessions: %w", err)
	}
	return nil
}

// GetTasksState returns the last_seen_status and tasks_comment_id for a thread.
// Returns ("", 0, nil) when the row does not exist.
func (s *ThreadStore) GetTasksState(ctx context.Context, key ThreadKey) (lastSeenStatus string, tasksCommentID int64, err error) {
	const q = `SELECT last_seen_status, tasks_comment_id FROM bot_threads WHERE thread_key = ?`
	err = s.db.QueryRowContext(ctx, q, key.String()).Scan(&lastSeenStatus, &tasksCommentID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, fmt.Errorf("get tasks state: %w", err)
	}
	return lastSeenStatus, tasksCommentID, nil
}

// SetLastSeenStatus upserts last_seen_status for a thread without disturbing
// other columns. Creates the row if it does not exist. Used by the poller to
// record the observed status for non-Tasks items so Tasks re-entry detection
// works correctly across Discussion → Tasks transitions (#145).
func (s *ThreadStore) SetLastSeenStatus(ctx context.Context, key ThreadKey, status string) error {
	const q = `
INSERT INTO bot_threads (thread_key, last_seen_status, created_at, updated_at)
VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    last_seen_status = excluded.last_seen_status,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q, key.String(), status); err != nil {
		return fmt.Errorf("set last_seen_status: %w", err)
	}
	return nil
}

// SetTasksState upserts both last_seen_status and tasks_comment_id for a thread.
// Creates the row if it does not exist. Called by the Tasks runner after generating
// a Tasks comment (#145).
func (s *ThreadStore) SetTasksState(ctx context.Context, key ThreadKey, lastSeenStatus string, tasksCommentID int64) error {
	const q = `
INSERT INTO bot_threads (thread_key, last_seen_status, tasks_comment_id, created_at, updated_at)
VALUES (?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    last_seen_status = excluded.last_seen_status,
    tasks_comment_id = excluded.tasks_comment_id,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q, key.String(), lastSeenStatus, tasksCommentID); err != nil {
		return fmt.Errorf("set tasks state: %w", err)
	}
	return nil
}

// GetTasksCommentID returns the tasks_comment_id for a thread, or 0 when no
// Tasks comment has been generated yet. Used by the dispatcher to inject the
// Tasks comment URL as --append-system-prompt (#145).
func (s *ThreadStore) GetTasksCommentID(ctx context.Context, key ThreadKey) (int64, error) {
	const q = `SELECT tasks_comment_id FROM bot_threads WHERE thread_key = ?`
	var id int64
	err := s.db.QueryRowContext(ctx, q, key.String()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("get tasks comment id: %w", err)
	}
	return id, nil
}

// UpsertImplSession persists the impl-phase Claude session UUID for a thread.
// The row is created if absent. Only impl_session_id is updated so the Q&A
// session_id and other cursor columns are preserved. Used by the symphony
// poller runner before the impl run starts (401 retry path references it).
func (s *ThreadStore) UpsertImplSession(ctx context.Context, nameWithOwner string, issueNumber int, implSessionID string) error {
	key := ThreadKey{NameWithOwner: nameWithOwner, Number: issueNumber}
	const q = `
INSERT INTO bot_threads (thread_key, impl_session_id, created_at, updated_at)
VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    impl_session_id = excluded.impl_session_id,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q, key.String(), implSessionID); err != nil {
		return fmt.Errorf("upsert impl session: %w", err)
	}
	return nil
}

// LookupImplSession returns the persisted impl-phase Claude session UUID for
// the given thread, or "" when no impl run has been recorded yet.
func (s *ThreadStore) LookupImplSession(ctx context.Context, nameWithOwner string, issueNumber int) (string, error) {
	key := ThreadKey{NameWithOwner: nameWithOwner, Number: issueNumber}
	const q = `SELECT impl_session_id FROM bot_threads WHERE thread_key = ?`
	var sid string
	err := s.db.QueryRowContext(ctx, q, key.String()).Scan(&sid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("lookup impl session: %w", err)
	}
	return sid, nil
}

// GetLastHintAt returns the last_hint_at timestamp for a thread, used by
// the 24h hint throttle (#195). Returns (zero, false, nil) when the row
// does not exist, and (zero, true, nil) when the column is empty (no hint
// has been posted yet).
func (s *ThreadStore) GetLastHintAt(ctx context.Context, key ThreadKey) (time.Time, bool, error) {
	const q = `SELECT last_hint_at FROM bot_threads WHERE thread_key = ?`
	var raw string
	err := s.db.QueryRowContext(ctx, q, key.String()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("get last_hint_at: %w", err)
	}
	if raw == "" {
		return time.Time{}, true, nil
	}
	t, perr := parseStoredTime(raw)
	return t, true, perr
}

// SetLastHintAt upserts last_hint_at for a thread without disturbing other
// columns. Creates the row if it does not exist.
func (s *ThreadStore) SetLastHintAt(ctx context.Context, key ThreadKey, at time.Time) error {
	const q = `
INSERT INTO bot_threads (thread_key, last_hint_at, created_at, updated_at)
VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    last_hint_at = excluded.last_hint_at,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q, key.String(), formatStoredTime(at)); err != nil {
		return fmt.Errorf("set last_hint_at: %w", err)
	}
	return nil
}

// GetLastSilentDropNoticeAt returns the last_silent_drop_notice_at timestamp
// for a thread, used by the silent-drop notice throttle (#481). Returns
// (zero, false, nil) when the row does not exist, and (zero, true, nil) when
// the column is empty (no notice has been posted yet).
func (s *ThreadStore) GetLastSilentDropNoticeAt(ctx context.Context, key ThreadKey) (time.Time, bool, error) {
	const q = `SELECT last_silent_drop_notice_at FROM bot_threads WHERE thread_key = ?`
	var raw string
	err := s.db.QueryRowContext(ctx, q, key.String()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("get last_silent_drop_notice_at: %w", err)
	}
	if raw == "" {
		return time.Time{}, true, nil
	}
	t, perr := parseStoredTime(raw)
	return t, true, perr
}

// SetLastSilentDropNoticeAt upserts last_silent_drop_notice_at for a thread
// without disturbing other columns. Creates the row if it does not exist.
func (s *ThreadStore) SetLastSilentDropNoticeAt(ctx context.Context, key ThreadKey, at time.Time) error {
	const q = `
INSERT INTO bot_threads (thread_key, last_silent_drop_notice_at, created_at, updated_at)
VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    last_silent_drop_notice_at = excluded.last_silent_drop_notice_at,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q, key.String(), formatStoredTime(at)); err != nil {
		return fmt.Errorf("set last_silent_drop_notice_at: %w", err)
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
