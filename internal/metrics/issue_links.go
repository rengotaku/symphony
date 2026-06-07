package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// IssuePR is one row of `bot_issue_prs` — a single PR attached to an
// issue thread. Multiple PRs may share the same thread_key when a run
// is retried after a previous PR is closed without being merged (#274).
type IssuePR struct {
	ThreadKey string
	PRNumber  int
	PRURL     string
	CreatedAt string
}

// IssueWorktreeRow is one row of `bot_issue_worktrees` — a single
// worktree directory associated with an issue thread. RemovedAt is
// empty for live worktrees; the row is soft-deleted (RemovedAt set to
// the invalidation time) when WorktreeManager fires
// `worktree.invalidated` so the timeline remains queryable.
type IssueWorktreeRow struct {
	ThreadKey string
	Path      string
	Branch    string
	Head      string
	CreatedAt string
	RemovedAt string
}

// RecordIssuePR upserts one (thread_key, pr_number) link. Calling this
// twice with the same pair is a no-op — `INSERT OR IGNORE` keeps the
// original created_at so the timeline order is preserved across runner
// retries that observe the same PR.
func (s *Store) RecordIssuePR(ctx context.Context, threadKey string, prNumber int, prURL string) error {
	if threadKey == "" || prNumber <= 0 {
		return fmt.Errorf("bot_issue_prs: thread_key and pr_number are required")
	}
	const q = `INSERT OR IGNORE INTO bot_issue_prs (thread_key, pr_number, pr_url) VALUES (?, ?, ?)`
	if _, err := s.stateDB.ExecContext(ctx, q, threadKey, prNumber, prURL); err != nil {
		return fmt.Errorf("insert bot_issue_prs: %w", err)
	}
	return nil
}

// ListIssuePRs returns every PR linked to the thread, newest first.
// Empty slice (not nil) when none exist so JSON encoders emit `[]`.
func (s *Store) ListIssuePRs(ctx context.Context, threadKey string) ([]IssuePR, error) {
	out := []IssuePR{}
	if threadKey == "" {
		return out, nil
	}
	const q = `SELECT thread_key, pr_number, pr_url, created_at
	           FROM bot_issue_prs
	           WHERE thread_key = ?
	           ORDER BY pr_number DESC`
	rows, err := s.stateDB.QueryContext(ctx, q, threadKey)
	if err != nil {
		return nil, fmt.Errorf("query bot_issue_prs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var p IssuePR
		if scanErr := rows.Scan(&p.ThreadKey, &p.PRNumber, &p.PRURL, &p.CreatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan bot_issue_prs: %w", scanErr)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListLatestIssuePRsByThreadKeys returns the highest-pr_number IssuePR row
// for each supplied thread_key. Thread keys with no PR rows are absent from
// the result map. An empty input slice returns an empty map without hitting
// the database. Callers that only need the URL should use
// ListLatestPRURLsByThreadKeys instead.
func (s *Store) ListLatestIssuePRsByThreadKeys(ctx context.Context, threadKeys []string) (map[string]IssuePR, error) {
	if len(threadKeys) == 0 {
		return map[string]IssuePR{}, nil
	}
	placeholders := make([]string, len(threadKeys))
	args := make([]interface{}, len(threadKeys))
	for i, k := range threadKeys {
		placeholders[i] = "?"
		args[i] = k
	}
	q := fmt.Sprintf(`
		SELECT thread_key, pr_number, pr_url, created_at
		FROM bot_issue_prs
		WHERE thread_key IN (%s)
		ORDER BY pr_number DESC`,
		strings.Join(placeholders, ","))
	rows, err := s.stateDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query bot_issue_prs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]IssuePR, len(threadKeys))
	for rows.Next() {
		var p IssuePR
		if scanErr := rows.Scan(&p.ThreadKey, &p.PRNumber, &p.PRURL, &p.CreatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan bot_issue_prs: %w", scanErr)
		}
		if _, seen := out[p.ThreadKey]; !seen {
			out[p.ThreadKey] = p
		}
	}
	return out, rows.Err()
}

// ListLatestPRURLsByThreadKeys returns the most-recently-created (highest
// pr_number) non-empty PR URL for each supplied thread_key. Thread keys
// with no PR rows are absent from the result map. An empty input slice
// returns an empty map without hitting the database.
func (s *Store) ListLatestPRURLsByThreadKeys(ctx context.Context, threadKeys []string) (map[string]string, error) {
	if len(threadKeys) == 0 {
		return map[string]string{}, nil
	}
	placeholders := make([]string, len(threadKeys))
	args := make([]interface{}, len(threadKeys))
	for i, k := range threadKeys {
		placeholders[i] = "?"
		args[i] = k
	}
	q := fmt.Sprintf(`
		SELECT thread_key, pr_url
		FROM bot_issue_prs
		WHERE thread_key IN (%s)
		  AND pr_url != ''
		ORDER BY pr_number DESC`,
		strings.Join(placeholders, ","))
	rows, err := s.stateDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query bot_issue_prs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]string, len(threadKeys))
	for rows.Next() {
		var threadKey, prURL string
		if scanErr := rows.Scan(&threadKey, &prURL); scanErr != nil {
			return nil, fmt.Errorf("scan bot_issue_prs: %w", scanErr)
		}
		if _, seen := out[threadKey]; !seen {
			out[threadKey] = prURL
		}
	}
	return out, rows.Err()
}

// RecordIssueWorktree inserts one (thread_key, path) link. Re-running
// with the same path is a no-op (INSERT OR IGNORE); to refresh a
// previously-removed row, callers should re-record explicitly via
// ReopenIssueWorktree.
func (s *Store) RecordIssueWorktree(ctx context.Context, threadKey, path, branch, head string) error {
	if threadKey == "" || path == "" {
		return fmt.Errorf("bot_issue_worktrees: thread_key and path are required")
	}
	const q = `INSERT OR IGNORE INTO bot_issue_worktrees (thread_key, path, branch, head)
	           VALUES (?, ?, ?, ?)`
	if _, err := s.stateDB.ExecContext(ctx, q, threadKey, path, branch, head); err != nil {
		return fmt.Errorf("insert bot_issue_worktrees: %w", err)
	}
	return nil
}

// MarkIssueWorktreeRemoved soft-deletes a worktree row by stamping
// `removed_at`. Missing rows are silently ignored so a stale event
// firing after a manual rm cannot 500.
func (s *Store) MarkIssueWorktreeRemoved(ctx context.Context, threadKey, path string) error {
	if threadKey == "" || path == "" {
		return nil
	}
	const q = `UPDATE bot_issue_worktrees
	           SET removed_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
	           WHERE thread_key = ? AND path = ? AND removed_at = ''`
	if _, err := s.stateDB.ExecContext(ctx, q, threadKey, path); err != nil {
		return fmt.Errorf("update bot_issue_worktrees: %w", err)
	}
	return nil
}

// ListIssueWorktrees returns every worktree currently linked to the
// thread. `activeOnly` filters out soft-deleted rows; pass false to
// include historical entries (e.g. for the timeline view).
func (s *Store) ListIssueWorktrees(ctx context.Context, threadKey string, activeOnly bool) ([]IssueWorktreeRow, error) {
	out := []IssueWorktreeRow{}
	if threadKey == "" {
		return out, nil
	}
	q := `SELECT thread_key, path, branch, head, created_at, removed_at
	      FROM bot_issue_worktrees
	      WHERE thread_key = ?`
	if activeOnly {
		q += ` AND removed_at = ''`
	}
	q += ` ORDER BY created_at DESC, path ASC`
	rows, err := s.stateDB.QueryContext(ctx, q, threadKey)
	if err != nil {
		return nil, fmt.Errorf("query bot_issue_worktrees: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var w IssueWorktreeRow
		if scanErr := rows.Scan(&w.ThreadKey, &w.Path, &w.Branch, &w.Head, &w.CreatedAt, &w.RemovedAt); scanErr != nil {
			return nil, fmt.Errorf("scan bot_issue_worktrees: %w", scanErr)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// CountIssueWorktrees returns the number of bot_issue_worktrees rows
// for the active worktrees seen across all threads. Used by the
// daemon-startup backfill (#274) so it can no-op when seeded data
// already exists.
func (s *Store) CountIssueWorktrees(ctx context.Context) (int, error) {
	const q = `SELECT COUNT(*) FROM bot_issue_worktrees`
	var n int
	if err := s.stateDB.QueryRowContext(ctx, q).Scan(&n); err != nil {
		if err == sql.ErrNoRows {
			return 0, nil
		}
		return 0, fmt.Errorf("count bot_issue_worktrees: %w", err)
	}
	return n, nil
}

// UpsertBotSession records or updates the session_id for a (thread_key,
// worktree_path) pair. When the same worktree re-uses a new session (e.g.
// after a session reset), the row is updated in-place so callers always
// see the most recent session for each worktree.
func (s *Store) UpsertBotSession(ctx context.Context, threadKey, worktreePath, sessionID string) error {
	if threadKey == "" || worktreePath == "" {
		return fmt.Errorf("bot_sessions: thread_key and worktree_path are required")
	}
	const q = `
INSERT INTO bot_sessions (thread_key, worktree_path, session_id, created_at, updated_at)
VALUES (?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key, worktree_path) DO UPDATE SET
    session_id = excluded.session_id,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.stateDB.ExecContext(ctx, q, threadKey, worktreePath, sessionID); err != nil {
		return fmt.Errorf("upsert bot_sessions: %w", err)
	}
	return nil
}

// GCCandidate is one row returned by ListGCCandidates: an active worktree
// (with empty removed_at) with its highest-numbered linked PR (0 when none exist).
type GCCandidate struct {
	ThreadKey string
	Path      string
	Branch    string
	PRNumber  int // 0 means no PR is linked
}

// ListGCCandidates returns all active worktrees (with empty removed_at) together
// with the highest pr_number from bot_issue_prs for each thread (LEFT JOIN),
// ordered by thread_key, path. PRNumber is 0 when no PR is linked.
func (s *Store) ListGCCandidates(ctx context.Context) ([]GCCandidate, error) {
	const q = `
		SELECT w.thread_key, w.path, w.branch, COALESCE(p.pr_number, 0)
		FROM bot_issue_worktrees w
		LEFT JOIN (
			SELECT thread_key, MAX(pr_number) AS pr_number
			FROM bot_issue_prs
			GROUP BY thread_key
		) p ON w.thread_key = p.thread_key
		WHERE w.removed_at = ''
		ORDER BY w.thread_key, w.path`
	rows, err := s.stateDB.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query gc candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []GCCandidate
	for rows.Next() {
		var c GCCandidate
		if scanErr := rows.Scan(&c.ThreadKey, &c.Path, &c.Branch, &c.PRNumber); scanErr != nil {
			return nil, fmt.Errorf("scan gc candidates: %w", scanErr)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListBotSessionsByThread returns a map of worktree_path → session_id for
// all rows belonging to the given thread_key. Missing entries (worktrees
// not yet recorded in bot_sessions) are absent from the map; callers
// should default to empty string for those.
func (s *Store) ListBotSessionsByThread(ctx context.Context, threadKey string) (map[string]string, error) {
	out := map[string]string{}
	if threadKey == "" {
		return out, nil
	}
	const q = `SELECT worktree_path, session_id FROM bot_sessions WHERE thread_key = ?`
	rows, err := s.stateDB.QueryContext(ctx, q, threadKey)
	if err != nil {
		return nil, fmt.Errorf("query bot_sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var path, sid string
		if scanErr := rows.Scan(&path, &sid); scanErr != nil {
			return nil, fmt.Errorf("scan bot_sessions: %w", scanErr)
		}
		out[path] = sid
	}
	return out, rows.Err()
}
