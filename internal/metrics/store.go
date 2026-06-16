package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// BotEvent is one bot_events row as returned by ListBotEvents.
type BotEvent struct {
	ID        int64
	ThreadKey string
	Event     string
	Body      string
	Actor     string
	CommentID int64
	At        string
}

// ThreadSummary is one row of GET /api/issues — the per-thread snapshot
// the UI lists. All fields come from bot_threads except the worktree
// counts, which are filled by the API layer when needed.
//
// Token breakdown:
//   - QA*:    aggregated from bot_quota (mode=issue_ops|pr_ops)
//   - Impl*:  aggregated from metrics table (all impl runs)
//   - Total*: QA* + Impl* (the canonical totals for the thread)
type ThreadSummary struct {
	ThreadKey         string
	LastSeenStatus    string
	WorktreePath      string
	LastResponseAt    string
	UpdatedAt         string
	SessionID         string
	TotalInputTokens  int64
	TotalOutputTokens int64
	QAInputTokens     int64
	QAOutputTokens    int64
	ImplInputTokens   int64
	ImplOutputTokens  int64
	LastActionAt      string // bot_threads.last_event_at, or updated_at when empty (#382)
	PRNumber          int
	ItemID            string // most recent item_id from metrics table; "" when no impl run yet
}

// Store wraps the two SQLite handles introduced by #378:
//   - stateDB   : bot_threads / bot_quota / bot_events / detection_events …
//   - metricsDB : metrics / github_api_calls / github_rate_limits
//
// Each handle owns its own writer lock so a long write transaction on
// bot_threads (Project v2 tickFetchItems) does not block metrics inserts
// from the runner, and vice versa. Per-DB schemas live in stateSchema
// and metricsSchema above; transactions never span the two handles.
type Store struct {
	stateDB   *sql.DB
	metricsDB *sql.DB

	// One housekeeping goroutine per DB so a busy state writer never
	// starves the metrics WAL checkpoint and vice versa. The channel
	// pair is nil for `:memory:` (#372 skips housekeeping on tests so
	// there is nothing to wait for at Close).
	stateCheckpointStop   chan struct{}
	metricsCheckpointStop chan struct{}
	checkpointWG          sync.WaitGroup
}

// StatePathFor returns the on-disk path of state.db that pairs with the
// given metrics.db path. The two DBs always sit side-by-side in the same
// directory so callers do not need a second config knob.
func StatePathFor(metricsPath string) string {
	if metricsPath == ":memory:" {
		return ":memory:"
	}
	return filepath.Join(filepath.Dir(metricsPath), "state.db")
}

// SchemaVersion returns the max of state.db and metrics.db user_version.
// The split (#378) leaves each DB with its own PRAGMA user_version, but
// the binary stamps the same BinarySchemaVersion onto both at Open, so
// taking MAX preserves the original "newer-than-binary" warning in
// cmd/daemon.go without making callers reason about two numbers.
func (s *Store) SchemaVersion() (int, error) {
	var stateVer, metricsVer int
	if err := s.stateDB.QueryRow("PRAGMA user_version").Scan(&stateVer); err != nil {
		return 0, err
	}
	if err := s.metricsDB.QueryRow("PRAGMA user_version").Scan(&metricsVer); err != nil {
		return 0, err
	}
	if stateVer > metricsVer {
		return stateVer, nil
	}
	return metricsVer, nil
}

// issueURLToThreadKey converts a canonical GitHub issue URL to the
// bot_threads primary-key format used throughout Symphony.
// "https://github.com/owner/repo/issues/N" → "owner/repo#N"
// Returns ("", false) for URLs that do not match the expected pattern.
func issueURLToThreadKey(issueURL string) (string, bool) {
	const prefix = "https://github.com/"
	if !strings.HasPrefix(issueURL, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(issueURL, prefix)
	// Expected segments after prefix: owner / repo / "issues" / N
	parts := strings.SplitN(rest, "/", 5)
	if len(parts) < 4 || parts[2] != "issues" {
		return "", false
	}
	owner, repo, numStr := parts[0], parts[1], parts[3]
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 || owner == "" || repo == "" {
		return "", false
	}
	return fmt.Sprintf("%s/%s#%d", owner, repo, n), true
}

// threadKeyToIssueURL is the inverse of issueURLToThreadKey.
// "owner/repo#N" → "https://github.com/owner/repo/issues/N"
// Returns ("", false) when the thread_key is not in owner/repo#N form.
func threadKeyToIssueURL(threadKey string) (string, bool) {
	repoPart, numStr, found := strings.Cut(threadKey, "#")
	if !found {
		return "", false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return "", false
	}
	owner, repo, found2 := strings.Cut(repoPart, "/")
	if !found2 || owner == "" || repo == "" {
		return "", false
	}
	return fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, n), true
}

// Close closes both DB handles after draining the per-DB checkpoint
// goroutines (#372). The first close error is returned; the other
// handle is still closed so a partial-shutdown does not leak fds.
func (s *Store) Close() error {
	if s.metricsCheckpointStop != nil {
		close(s.metricsCheckpointStop)
		s.metricsCheckpointStop = nil
	}
	if s.stateCheckpointStop != nil {
		close(s.stateCheckpointStop)
		s.stateCheckpointStop = nil
	}
	s.checkpointWG.Wait()

	stateErr := s.stateDB.Close()
	metricsErr := s.metricsDB.Close()
	if stateErr != nil {
		return stateErr
	}
	return metricsErr
}

// StateDB returns the *sql.DB backing state.db. internal/bot stores
// (ThreadStore / RepoStore / MentionStore / ProjectItemStore / SyncProposalStore)
// run their statements against this handle. The metrics package owns
// the lifecycle — callers must not Close it.
func (s *Store) StateDB() *sql.DB {
	return s.stateDB
}

// MetricsDB returns the *sql.DB backing metrics.db (metrics /
// github_api_calls / github_rate_limits). Used by tests that need raw
// SQL access; the metrics package owns the lifecycle.
func (s *Store) MetricsDB() *sql.DB {
	return s.metricsDB
}

// UpdateThreadLastEventAt sets bot_threads.last_event_at for threadKey
// when `at` is strictly greater than the existing value. The compare-
// and-swap guards against out-of-order writes (e.g. a backfill job
// running concurrently with a live event) clobbering a newer timestamp.
//
// `at` must be RFC3339 / RFC3339Nano so lexicographic compare matches
// chronological order. An empty `at` is a no-op so callers can pass the
// raw record without normalizing first.
//
// The row is NOT created here — bot_threads is upserted by ThreadStore
// on the first poll, and pre-creation last_event_at writes would race
// with that path. A WHERE-clause miss is silently tolerated for the
// same reason the cursor self-heal tolerates a missing row (#382).
func (s *Store) UpdateThreadLastEventAt(ctx context.Context, threadKey, at string) error {
	if threadKey == "" || at == "" {
		return nil
	}
	const q = `UPDATE bot_threads
	              SET last_event_at = ?
	              WHERE thread_key = ? AND last_event_at < ?`
	if _, err := s.stateDB.ExecContext(ctx, q, at, threadKey, at); err != nil {
		return fmt.Errorf("update bot_threads.last_event_at: %w", err)
	}
	return nil
}

// ListThreadKeysForBackfill returns every bot_threads.thread_key whose
// last_event_at column is still empty. Used once at daemon startup
// (#382) to seed the new column from the jsonl event log without
// rescanning rows that already have a non-empty value.
func (s *Store) ListThreadKeysForBackfill(ctx context.Context) ([]string, error) {
	rows, err := s.stateDB.QueryContext(ctx,
		`SELECT thread_key FROM bot_threads WHERE last_event_at = ''`)
	if err != nil {
		return nil, fmt.Errorf("list bot_threads for last_event_at backfill: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, fmt.Errorf("scan bot_threads thread_key: %w", err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// HasBotEventForThread reports whether at least one bot_events row exists for
// threadKey. Used by the Marker Eraser (#334) to determine whether an issue
// has been previously processed by the bot (bot-added marker) or is brand-new
// (manually-inserted marker).
func (s *Store) HasBotEventForThread(ctx context.Context, threadKey string) (bool, error) {
	if threadKey == "" {
		return false, nil
	}
	var n int
	err := s.stateDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM bot_events WHERE thread_key = ? LIMIT 1`, threadKey).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("query bot_events for thread: %w", err)
	}
	return n > 0, nil
}

// HasBotEventOfType reports whether at least one bot_events row with the given
// event type exists for threadKey. Used by EventRecorder.HasEventOfType to
// distinguish already-dispatched items from pending ones.
func (s *Store) HasBotEventOfType(ctx context.Context, threadKey, eventType string) (bool, error) {
	if threadKey == "" || eventType == "" {
		return false, nil
	}
	var n int
	err := s.stateDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM bot_events WHERE thread_key = ? AND event = ? LIMIT 1`,
		threadKey, eventType).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("query bot_events for thread/event: %w", err)
	}
	return n > 0, nil
}

// ListBotEvents returns the latest events for the given thread_key,
// ordered by at DESC then id DESC (stable for events that share a
// millisecond timestamp). limit <= 0 means "no cap". Callers that need
// pagination should use ListBotEventsBefore.
func (s *Store) ListBotEvents(ctx context.Context, threadKey string, limit int) ([]BotEvent, error) {
	if threadKey == "" {
		return nil, nil
	}
	q := `SELECT id, thread_key, event, body, actor, comment_id, at
	      FROM bot_events WHERE thread_key = ?
	      ORDER BY at DESC, id DESC`
	args := []any{threadKey}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.stateDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query bot_events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []BotEvent
	for rows.Next() {
		var e BotEvent
		if scanErr := rows.Scan(&e.ID, &e.ThreadKey, &e.Event, &e.Body, &e.Actor, &e.CommentID, &e.At); scanErr != nil {
			return nil, fmt.Errorf("scan bot_events: %w", scanErr)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListThreadSummaries returns one row per known bot_thread for the
// Issues list page. Ordering: last_action_at DESC, where last_action_at is
// MAX(bot_events.at) — the most recent recorded event for the thread. Falls
// back to updated_at when no bot_events row exists so brand-new threads still
// sort by their creation time.
//
// Token totals are aggregated from two sources and summed in Go:
//   - QA tokens:   bot_quota WHERE mode IN ('issue_ops','pr_ops')
//   - Impl tokens: metrics (all rows — only impl runs are stored there)
//
// The legacy bot_threads.total_*_tokens columns are never read — see #167.
func (s *Store) ListThreadSummaries(ctx context.Context, limit, offset int) ([]ThreadSummary, error) {
	// #382: read last_event_at from the bot_threads column instead of
	// joining bot_events. The column is maintained by EventRecorder so
	// the value is identical to MAX(bot_events.at) without scanning the
	// (now jsonl-backed) event log on every list request.
	q1 := `SELECT t.thread_key, t.last_seen_status, t.worktree_path, t.last_response_at,
	              t.updated_at, t.session_id,
	              COALESCE(SUM(q.total_input_tokens), 0)  AS qa_input_tokens,
	              COALESCE(SUM(q.total_output_tokens), 0) AS qa_output_tokens,
	              CASE WHEN t.last_event_at = '' THEN t.updated_at ELSE t.last_event_at END AS last_action_at,
	              t.pr_number
	       FROM bot_threads t
	       LEFT JOIN bot_quota  q ON q.thread_key = t.thread_key
	           AND q.mode IN ('issue_ops', 'pr_ops')
	       GROUP BY t.thread_key
	       ORDER BY last_action_at DESC`
	args := []any{}
	if limit > 0 {
		q1 += ` LIMIT ?`
		args = append(args, limit)
		if offset > 0 {
			q1 += ` OFFSET ?`
			args = append(args, offset)
		}
	}
	rows1, err := s.stateDB.QueryContext(ctx, q1, args...)
	if err != nil {
		return nil, fmt.Errorf("query bot_threads: %w", err)
	}
	defer func() { _ = rows1.Close() }()
	var out []ThreadSummary
	for rows1.Next() {
		var ts ThreadSummary
		if scanErr := rows1.Scan(&ts.ThreadKey, &ts.LastSeenStatus, &ts.WorktreePath, &ts.LastResponseAt,
			&ts.UpdatedAt, &ts.SessionID, &ts.QAInputTokens, &ts.QAOutputTokens, &ts.LastActionAt,
			&ts.PRNumber); scanErr != nil {
			return nil, fmt.Errorf("scan bot_threads: %w", scanErr)
		}
		out = append(out, ts)
	}
	if err := rows1.Err(); err != nil {
		return nil, err
	}

	// Query 2: metrics impl-run tokens + latest item_id, aggregated by issue_url.
	const q2 = `SELECT issue_url,
	                    COALESCE(SUM(input_tokens), 0)  AS impl_input_tokens,
	                    COALESCE(SUM(output_tokens), 0) AS impl_output_tokens,
	                    (SELECT m2.item_id FROM metrics m2
	                     WHERE m2.issue_url = metrics.issue_url
	                     ORDER BY m2.started_at DESC LIMIT 1) AS latest_item_id
	             FROM metrics
	             GROUP BY issue_url`
	rows2, err := s.metricsDB.QueryContext(ctx, q2)
	if err != nil {
		return nil, fmt.Errorf("query metrics for impl tokens: %w", err)
	}
	defer func() { _ = rows2.Close() }()

	implIn := make(map[string]int64)
	implOut := make(map[string]int64)
	itemIDs := make(map[string]string)
	for rows2.Next() {
		var issueURL string
		var in, implOutVal int64
		var latestItemID string
		if scanErr := rows2.Scan(&issueURL, &in, &implOutVal, &latestItemID); scanErr != nil {
			return nil, fmt.Errorf("scan metrics: %w", scanErr)
		}
		threadKey, ok := issueURLToThreadKey(issueURL)
		if !ok {
			slog.WarnContext(ctx, "unknown thread_key in metrics", "issue_url", issueURL)
			continue
		}
		implIn[threadKey] += in
		implOut[threadKey] += implOutVal
		if latestItemID != "" {
			itemIDs[threadKey] = latestItemID
		}
	}
	if err := rows2.Err(); err != nil {
		return nil, err
	}

	// Merge: add impl tokens, item_id, and compute totals.
	for i := range out {
		out[i].ImplInputTokens = implIn[out[i].ThreadKey]
		out[i].ImplOutputTokens = implOut[out[i].ThreadKey]
		out[i].TotalInputTokens = out[i].QAInputTokens + out[i].ImplInputTokens
		out[i].TotalOutputTokens = out[i].QAOutputTokens + out[i].ImplOutputTokens
		out[i].ItemID = itemIDs[out[i].ThreadKey]
	}
	return out, nil
}

// CountThreadSummaries returns the total number of tracked bot_threads.
// Used for pagination meta in GET /api/issues.
func (s *Store) CountThreadSummaries(ctx context.Context) (int64, error) {
	var n int64
	if err := s.stateDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM bot_threads`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count bot_threads: %w", err)
	}
	return n, nil
}

// GetThreadSummary returns the bot_threads row for a single thread_key
// or (zero, false, nil) when no row exists. Used by the Issues detail
// API so it can return 404 instead of an empty 200.
//
// Token totals are aggregated from bot_quota (QA) and metrics (impl),
// then summed in Go — same rationale as ListThreadSummaries.
func (s *Store) GetThreadSummary(ctx context.Context, threadKey string) (ThreadSummary, bool, error) {
	// #382: read last_event_at from the column (see ListThreadSummaries).
	const q1 = `SELECT t.thread_key, t.last_seen_status, t.worktree_path, t.last_response_at,
	                   t.updated_at, t.session_id,
	                   COALESCE(SUM(q.total_input_tokens), 0)  AS qa_input_tokens,
	                   COALESCE(SUM(q.total_output_tokens), 0) AS qa_output_tokens,
	                   CASE WHEN t.last_event_at = '' THEN t.updated_at ELSE t.last_event_at END AS last_action_at,
	                   t.pr_number
	            FROM bot_threads t
	            LEFT JOIN bot_quota  q ON q.thread_key = t.thread_key
	                AND q.mode IN ('issue_ops', 'pr_ops')
	            WHERE t.thread_key = ?
	            GROUP BY t.thread_key`
	var ts ThreadSummary
	err := s.stateDB.QueryRowContext(ctx, q1, threadKey).Scan(
		&ts.ThreadKey, &ts.LastSeenStatus, &ts.WorktreePath, &ts.LastResponseAt,
		&ts.UpdatedAt, &ts.SessionID, &ts.QAInputTokens, &ts.QAOutputTokens, &ts.LastActionAt,
		&ts.PRNumber,
	)
	if err == sql.ErrNoRows {
		return ThreadSummary{}, false, nil
	}
	if err != nil {
		return ThreadSummary{}, false, fmt.Errorf("query bot_threads row: %w", err)
	}

	// Fetch impl tokens from metrics for this thread's issue URL.
	if issueURL, ok := threadKeyToIssueURL(threadKey); ok {
		const q2 = `SELECT COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0)
		            FROM metrics WHERE issue_url = ?`
		var implIn, implOut int64
		if scanErr := s.metricsDB.QueryRowContext(ctx, q2, issueURL).Scan(&implIn, &implOut); scanErr == nil {
			ts.ImplInputTokens = implIn
			ts.ImplOutputTokens = implOut
		}
	}
	ts.TotalInputTokens = ts.QAInputTokens + ts.ImplInputTokens
	ts.TotalOutputTokens = ts.QAOutputTokens + ts.ImplOutputTokens
	return ts, true, nil
}

// LastRunForItem は指定 item の最新 run の cause / attempt / rate_limit_reset_at /
// finished_at を返す。レコードがなければゼロ値と nil error を返す。
func (s *Store) LastRunForItem(ctx context.Context, itemID string) (cause string, attempt int, rateLimitResetAt int64, finishedAt time.Time, err error) {
	const q = `SELECT cause, attempt, rate_limit_reset_at, finished_at FROM metrics WHERE item_id = ? ORDER BY started_at DESC LIMIT 1`
	row := s.metricsDB.QueryRowContext(ctx, q, itemID)
	var finishedAtStr string
	err = row.Scan(&cause, &attempt, &rateLimitResetAt, &finishedAtStr)
	if err == sql.ErrNoRows {
		return "", 0, 0, time.Time{}, nil
	}
	if err != nil {
		return
	}
	finishedAt, _ = time.Parse(time.RFC3339, finishedAtStr)
	return
}

// CountRunsInWindow は指定 item の since 以降の run 数を返す。
func (s *Store) CountRunsInWindow(ctx context.Context, itemID string, since time.Time) (int, error) {
	const q = `SELECT COUNT(*) FROM metrics WHERE item_id = ? AND started_at >= ?`
	var n int
	if err := s.metricsDB.QueryRowContext(ctx, q, itemID, since.Format(time.RFC3339)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count runs in window: %w", err)
	}
	return n, nil
}

// ItemIDForIssueURL returns the most recent item_id matching the exact issue URL.
func (s *Store) ItemIDForIssueURL(ctx context.Context, issueURL string) (string, error) {
	const q = `SELECT item_id FROM metrics WHERE issue_url = ? ORDER BY started_at DESC LIMIT 1`
	var itemID string
	if err := s.metricsDB.QueryRowContext(ctx, q, issueURL).Scan(&itemID); err != nil {
		return "", err
	}
	return itemID, nil
}

// ItemIDForIssueNumber returns the most recent item_id whose issue_url ends with /issues/<number>.
func (s *Store) ItemIDForIssueNumber(ctx context.Context, issueNumber string) (string, error) {
	const q = `SELECT item_id FROM metrics WHERE issue_url LIKE ? ORDER BY started_at DESC LIMIT 1`
	var itemID string
	if err := s.metricsDB.QueryRowContext(ctx, q, "%/issues/"+issueNumber).Scan(&itemID); err != nil {
		return "", err
	}
	return itemID, nil
}
