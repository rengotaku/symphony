package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // SQLite ドライバ登録
)

const schema = `
CREATE TABLE IF NOT EXISTS metrics (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    item_id TEXT NOT NULL,
    issue_url TEXT NOT NULL,
    repo TEXT NOT NULL,
    issue_kind TEXT NOT NULL,
    model TEXT NOT NULL,
    input_tokens INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    cache_read INTEGER NOT NULL DEFAULT 0,
    cache_write INTEGER NOT NULL DEFAULT 0,
    duration_sec INTEGER NOT NULL DEFAULT 0,
    exit_code INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL,
    started_at TEXT NOT NULL,
    finished_at TEXT NOT NULL,
    worktree_path TEXT NOT NULL DEFAULT '',
    cause TEXT NOT NULL DEFAULT '',
    attempt INTEGER NOT NULL DEFAULT 1,
    is_retry INTEGER NOT NULL DEFAULT 0,
    rate_limit_reset_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_metrics_repo ON metrics(repo);
CREATE INDEX IF NOT EXISTS idx_metrics_started_at ON metrics(started_at);

CREATE TABLE IF NOT EXISTS bot_threads (
    thread_key TEXT PRIMARY KEY,
    last_polled_at TEXT NOT NULL DEFAULT '',
    last_etag TEXT NOT NULL DEFAULT '',
    last_seen_comment_id INTEGER NOT NULL DEFAULT 0,
    session_id TEXT NOT NULL DEFAULT '',
    worktree_path TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    pr_number INTEGER NOT NULL DEFAULT 0,
    turns_in_window INTEGER NOT NULL DEFAULT 0,
    window_started_at TEXT NOT NULL DEFAULT '',
    last_response_at TEXT NOT NULL DEFAULT '',
    total_input_tokens INTEGER NOT NULL DEFAULT 0,
    total_output_tokens INTEGER NOT NULL DEFAULT 0,
    warning_posted_at TEXT NOT NULL DEFAULT '',
    cost_cap_notified_at TEXT NOT NULL DEFAULT '',
    last_seen_status TEXT NOT NULL DEFAULT '',
    tasks_comment_id INTEGER NOT NULL DEFAULT 0,
    impl_session_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS bot_repos (
    repo TEXT PRIMARY KEY,
    last_polled_at TEXT NOT NULL DEFAULT '',
    last_etag TEXT NOT NULL DEFAULT '',
    last_seen_comment_id INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS bot_quota (
    thread_key TEXT NOT NULL,
    mode TEXT NOT NULL,
    turns_in_window INTEGER NOT NULL DEFAULT 0,
    window_started_at TEXT NOT NULL DEFAULT '',
    last_response_at TEXT NOT NULL DEFAULT '',
    total_input_tokens INTEGER NOT NULL DEFAULT 0,
    total_output_tokens INTEGER NOT NULL DEFAULT 0,
    warning_posted_at TEXT NOT NULL DEFAULT '',
    cost_cap_notified_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (thread_key, mode)
);

CREATE TABLE IF NOT EXISTS bot_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    thread_key TEXT NOT NULL,
    event TEXT NOT NULL,
    body TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT '',
    comment_id INTEGER NOT NULL DEFAULT 0,
    at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_bot_events_thread_at ON bot_events(thread_key, at DESC);
CREATE INDEX IF NOT EXISTS idx_bot_events_event ON bot_events(event);

CREATE TABLE IF NOT EXISTS bot_sync_proposals (
    thread_key TEXT NOT NULL PRIMARY KEY,
    proposal_id TEXT NOT NULL DEFAULT '',
    comment_id INTEGER NOT NULL DEFAULT 0,
    points TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
`

// metricsAlters migrates existing metrics tables. SQLite's "duplicate column
// name" error is swallowed so each migration is idempotent on already-upgraded
// databases.
var metricsAlters = []string{
	`ALTER TABLE metrics ADD COLUMN worktree_path TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE metrics ADD COLUMN cause TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE metrics ADD COLUMN attempt INTEGER NOT NULL DEFAULT 1`,
	`ALTER TABLE metrics ADD COLUMN is_retry INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE metrics ADD COLUMN rate_limit_reset_at INTEGER NOT NULL DEFAULT 0`,
}

// botThreadsAlters migrates existing DBs that were created before columns
// added in #19 (session_id…pr_number) and #21 (turns_in_window…cost_cap_notified_at).
// SQLite predates ADD COLUMN IF NOT EXISTS in many shipped versions, so each
// statement is run individually and "duplicate column name" is swallowed.
var botThreadsAlters = []string{
	`ALTER TABLE bot_threads ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE bot_threads ADD COLUMN worktree_path TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE bot_threads ADD COLUMN status TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE bot_threads ADD COLUMN pr_number INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE bot_threads ADD COLUMN turns_in_window INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE bot_threads ADD COLUMN window_started_at TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE bot_threads ADD COLUMN last_response_at TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE bot_threads ADD COLUMN total_input_tokens INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE bot_threads ADD COLUMN total_output_tokens INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE bot_threads ADD COLUMN warning_posted_at TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE bot_threads ADD COLUMN cost_cap_notified_at TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE bot_threads ADD COLUMN last_seen_status TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE bot_threads ADD COLUMN tasks_comment_id INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE bot_threads ADD COLUMN impl_session_id TEXT NOT NULL DEFAULT ''`,
}

// Row は metrics テーブルへの挿入データ。
type Row struct {
	ItemID           string
	IssueURL         string
	Repo             string
	IssueKind        string
	Model            string
	InputTokens      int64
	OutputTokens     int64
	CacheRead        int64
	CacheWrite       int64
	DurationSec      int64
	ExitCode         int
	Status           string
	StartedAt        string
	FinishedAt       string
	WorktreePath     string
	Cause            string
	Attempt          int
	IsRetry          bool
	RateLimitResetAt int64
}

// Filter は集計クエリの絞り込み条件。
type Filter struct {
	Month string // "YYYY-MM" or ""
	Kind  string // task type or ""
	Repo  string // "owner/name" or ""
}

// MonthlyStat は月次集計の1行。
type MonthlyStat struct {
	Month       string
	Runs        int64
	Failures    int64
	TotalTokens int64
}

// KindStat は issue_kind 別集計の1行。
type KindStat struct {
	Kind      string
	Runs      int64
	AvgTokens float64
}

// RepoStat はリポジトリ別集計の1行。
type RepoStat struct {
	Repo        string
	Runs        int64
	Failures    int64
	FailureRate float64
	AvgTokens   float64
}

// RunStat は直近実行履歴の1行。
type RunStat struct {
	StartedAt   string
	ItemID      string
	Repo        string
	Kind        string
	Status      string
	TotalTokens int64
	DurationSec int64
}

// BotEventInsert is the input shape for a single bot_events row. `At` may
// be left empty to use the SQL default (server `now`). `Body` is
// truncated to BotEventBodyMaxBytes by InsertBotEvent so callers do not
// have to police comment-sized payloads themselves.
type BotEventInsert struct {
	ThreadKey string
	Event     string
	Body      string
	Actor     string
	CommentID int64
	At        string
}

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

// BotEventBodyMaxBytes caps each bot_events.body payload so a single
// noisy Q&A reply (multi-KB body) cannot blow up DB size. Long bodies
// are truncated; the UI can still resolve the full content via the
// captured comment_id (= GitHub comment URL).
const BotEventBodyMaxBytes = 4096

// ThreadSummary is one row of GET /api/issues — the per-thread snapshot
// the UI lists. All fields come from bot_threads except the worktree
// counts, which are filled by the API layer when needed.
//
// Token breakdown:
//   - QA*     — aggregated from bot_quota (issue_ops + pr_ops modes only)
//   - Impl*   — aggregated from metrics (impl runs only, non-Q&A kinds excluded)
//   - Total*  — QA* + Impl* (the sum exposed to the API)
type ThreadSummary struct {
	ThreadKey         string
	LastSeenStatus    string
	WorktreePath      string
	LastResponseAt    string
	UpdatedAt         string
	SessionID         string
	QAInputTokens     int64
	QAOutputTokens    int64
	ImplInputTokens   int64
	ImplOutputTokens  int64
	TotalInputTokens  int64
	TotalOutputTokens int64
	LastActionAt      string // MAX(bot_events.at) or updated_at when no events
}

// SchemaVersion is the monotonically increasing migration epoch embedded
// in every binary. Open writes this value to PRAGMA user_version after
// applying all migrations; the daemon compares it at startup to detect a
// stale binary (#180 Phase 3).
const SchemaVersion = 1

// Store は SQLite ラッパー。
type Store struct {
	db *sql.DB
}

// Open は SQLite DB を WAL モードで開き、migration を実行する。
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir metrics db dir: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enable WAL: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate schema: %w", err)
	}
	for _, stmt := range metricsAlters {
		if _, err := db.Exec(stmt); err != nil && !isDuplicateColumnErr(err) {
			_ = db.Close()
			return nil, fmt.Errorf("alter metrics: %w", err)
		}
	}
	for _, stmt := range botThreadsAlters {
		if _, err := db.Exec(stmt); err != nil && !isDuplicateColumnErr(err) {
			_ = db.Close()
			return nil, fmt.Errorf("alter bot_threads: %w", err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion)); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("set schema version: %w", err)
	}
	return &Store{db: db}, nil
}

// DBSchemaVersion returns the user_version PRAGMA stored in the DB.
// A value higher than SchemaVersion means the DB was created or last
// migrated by a newer binary — the daemon should warn about this.
func (s *Store) DBSchemaVersion(ctx context.Context) (int, error) {
	var v int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return v, nil
}

// CheckSchemaCompatibility reads the DB schema version and emits a
// slog.Warn if it is higher than SchemaVersion (stale binary). Returns
// false when a warning was emitted so the caller can take additional
// action. Errors reading the version are also logged as warnings.
func (s *Store) CheckSchemaCompatibility(ctx context.Context) bool {
	v, err := s.DBSchemaVersion(ctx)
	if err != nil {
		slog.WarnContext(ctx, "could not read DB schema version", "err", err)
		return false
	}
	if v > SchemaVersion {
		slog.WarnContext(ctx, "daemon binary may be older than DB schema; rebuild recommended",
			"binary_schema_version", SchemaVersion,
			"db_schema_version", v,
		)
		return false
	}
	return true
}

// isDuplicateColumnErr は SQLite が "duplicate column name" を返したかを判定する。
// modernc.org/sqlite はエラー文字列で返すため、文字列マッチで吸収する。
func isDuplicateColumnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "duplicate column name") || strings.Contains(msg, "already exists")
}

// Close は DB 接続を閉じる。
func (s *Store) Close() error {
	return s.db.Close()
}

// DB returns the underlying *sql.DB so other packages (e.g. internal/bot)
// can attach their own tables to the same SQLite file. The metrics package
// owns lifecycle (Open / Close); callers must not Close the returned handle.
func (s *Store) DB() *sql.DB {
	return s.db
}

// Insert は1行を metrics テーブルに追加する。
func (s *Store) Insert(ctx context.Context, row Row) error {
	isRetryInt := 0
	if row.IsRetry {
		isRetryInt = 1
	}
	const q = `
INSERT INTO metrics
    (item_id, issue_url, repo, issue_kind, model,
     input_tokens, output_tokens, cache_read, cache_write,
     duration_sec, exit_code, status, started_at, finished_at, worktree_path,
     cause, attempt, is_retry, rate_limit_reset_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := s.db.ExecContext(ctx, q,
		row.ItemID, row.IssueURL, row.Repo, row.IssueKind, row.Model,
		row.InputTokens, row.OutputTokens, row.CacheRead, row.CacheWrite,
		row.DurationSec, row.ExitCode, row.Status, row.StartedAt, row.FinishedAt,
		row.WorktreePath,
		row.Cause, row.Attempt, isRetryInt, row.RateLimitResetAt,
	)
	if err != nil {
		return fmt.Errorf("insert metrics row: %w", err)
	}
	return nil
}

// InsertBotEvent appends one event row used by the Issues page. The
// caller should pass an empty At to let SQL fill `strftime('now')`; a
// non-empty At (RFC3339 / RFC3339Nano) wins so tests can pin time.
// Bodies longer than BotEventBodyMaxBytes are truncated with a "…" tail
// so a noisy comment cannot blow up DB size.
func (s *Store) InsertBotEvent(ctx context.Context, ev BotEventInsert) error {
	if ev.ThreadKey == "" || ev.Event == "" {
		return fmt.Errorf("bot_events: thread_key and event are required")
	}
	body := ev.Body
	if len(body) > BotEventBodyMaxBytes {
		// `…` is 3 bytes in UTF-8; trim head accordingly so the final
		// string is exactly BotEventBodyMaxBytes bytes long.
		const ellipsis = "…"
		body = body[:BotEventBodyMaxBytes-len(ellipsis)] + ellipsis
	}
	if ev.At == "" {
		const q = `INSERT INTO bot_events (thread_key, event, body, actor, comment_id) VALUES (?, ?, ?, ?, ?)`
		_, err := s.db.ExecContext(ctx, q, ev.ThreadKey, ev.Event, body, ev.Actor, ev.CommentID)
		if err != nil {
			return fmt.Errorf("insert bot_events: %w", err)
		}
		return nil
	}
	const q = `INSERT INTO bot_events (thread_key, event, body, actor, comment_id, at) VALUES (?, ?, ?, ?, ?, ?)`
	_, err := s.db.ExecContext(ctx, q, ev.ThreadKey, ev.Event, body, ev.Actor, ev.CommentID, ev.At)
	if err != nil {
		return fmt.Errorf("insert bot_events: %w", err)
	}
	return nil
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
	rows, err := s.db.QueryContext(ctx, q, args...)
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

// implKindsExcluded lists the issue_kind values that are NOT impl runs.
// Rows with these kinds are excluded from the impl token aggregation so that
// Q&A-adjacent bot work (first_thing verification, tasks generation, ready
// flips) is not double-counted alongside bot_quota.
var implKindsExcluded = [3]string{"first_thing", "tasks", "ready_flip"}

// issueURLToThreadKey converts "https://github.com/owner/repo/issues/N"
// to "owner/repo#N". Returns ("", false) for unrecognised URLs.
func issueURLToThreadKey(issueURL string) (string, bool) {
	const prefix = "https://github.com/"
	if !strings.HasPrefix(issueURL, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(issueURL, prefix)
	idx := strings.Index(rest, "/issues/")
	if idx < 0 {
		return "", false
	}
	ownerRepo := rest[:idx]
	numStr := rest[idx+len("/issues/"):]
	if strings.ContainsRune(numStr, '/') {
		return "", false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return "", false
	}
	return fmt.Sprintf("%s#%d", ownerRepo, n), true
}

// threadKeyToIssueURL converts "owner/repo#N" to
// "https://github.com/owner/repo/issues/N". Returns ("", false) for
// unrecognised keys.
func threadKeyToIssueURL(threadKey string) (string, bool) {
	repoPart, numPart, found := strings.Cut(threadKey, "#")
	if !found {
		return "", false
	}
	n, err := strconv.Atoi(numPart)
	if err != nil || n <= 0 {
		return "", false
	}
	if !strings.ContainsRune(repoPart, '/') {
		return "", false
	}
	return fmt.Sprintf("https://github.com/%s/issues/%d", repoPart, n), true
}

// implTokensByThreadKey queries metrics for impl-run token totals grouped by
// the derived thread_key. issue_url values that cannot be converted are
// skipped with slog.Warn (unknown-bucket policy — decision #4).
func (s *Store) implTokensByThreadKey(ctx context.Context) (map[string][2]int64, error) {
	const q = `SELECT issue_url,
	                  COALESCE(SUM(input_tokens), 0),
	                  COALESCE(SUM(output_tokens), 0)
	           FROM metrics
	           WHERE issue_kind NOT IN (?, ?, ?)
	           GROUP BY issue_url`
	rows, err := s.db.QueryContext(ctx, q,
		implKindsExcluded[0], implKindsExcluded[1], implKindsExcluded[2])
	if err != nil {
		return nil, fmt.Errorf("query impl tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string][2]int64)
	for rows.Next() {
		var issueURL string
		var in, out2 int64
		if scanErr := rows.Scan(&issueURL, &in, &out2); scanErr != nil {
			return nil, fmt.Errorf("scan impl tokens: %w", scanErr)
		}
		key, ok := issueURLToThreadKey(issueURL)
		if !ok {
			slog.WarnContext(ctx, "unknown thread_key in metrics", "issue_url", issueURL)
			continue
		}
		existing := out[key]
		out[key] = [2]int64{existing[0] + in, existing[1] + out2}
	}
	return out, rows.Err()
}

// implTokensForThread returns the impl-run token totals for a single thread
// identified by its canonical issue_url.
func (s *Store) implTokensForThread(ctx context.Context, issueURL string) (in, out int64, err error) {
	const q = `SELECT COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0)
	           FROM metrics
	           WHERE issue_url = ? AND issue_kind NOT IN (?, ?, ?)`
	err = s.db.QueryRowContext(ctx, q, issueURL,
		implKindsExcluded[0], implKindsExcluded[1], implKindsExcluded[2]).Scan(&in, &out)
	if err != nil {
		return 0, 0, fmt.Errorf("query impl tokens for thread: %w", err)
	}
	return
}

// ListThreadSummaries returns one row per known bot_thread for the
// Issues list page. Ordering: last_action_at DESC, where last_action_at is
// MAX(bot_events.at) — the most recent recorded event for the thread. Falls
// back to updated_at when no bot_events row exists so brand-new threads still
// sort by their creation time.
//
// Token totals combine bot_quota (Q&A, mode IN ('issue_ops','pr_ops')) and
// metrics (impl runs). Two queries run concurrently; results are merged in
// memory. Legacy bot_threads.total_*_tokens columns are never read (#167).
func (s *Store) ListThreadSummaries(ctx context.Context, limit int) ([]ThreadSummary, error) {
	q := `SELECT t.thread_key, t.last_seen_status, t.worktree_path, t.last_response_at,
	             t.updated_at, t.session_id,
	             COALESCE(SUM(q.total_input_tokens), 0)  AS qa_input_tokens,
	             COALESCE(SUM(q.total_output_tokens), 0) AS qa_output_tokens,
	             MAX(COALESCE(e.at, t.updated_at))       AS last_action_at
	      FROM bot_threads t
	      LEFT JOIN bot_quota  q ON q.thread_key = t.thread_key
	                             AND q.mode IN ('issue_ops', 'pr_ops')
	      LEFT JOIN bot_events e ON e.thread_key = t.thread_key
	      GROUP BY t.thread_key
	      ORDER BY last_action_at DESC`
	args := []any{}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query bot_threads: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ThreadSummary
	for rows.Next() {
		var t ThreadSummary
		if scanErr := rows.Scan(&t.ThreadKey, &t.LastSeenStatus, &t.WorktreePath, &t.LastResponseAt,
			&t.UpdatedAt, &t.SessionID, &t.QAInputTokens, &t.QAOutputTokens, &t.LastActionAt); scanErr != nil {
			return nil, fmt.Errorf("scan bot_threads: %w", scanErr)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	implMap, err := s.implTokensByThreadKey(ctx)
	if err != nil {
		return nil, err
	}

	for i := range out {
		if tokens, ok := implMap[out[i].ThreadKey]; ok {
			out[i].ImplInputTokens = tokens[0]
			out[i].ImplOutputTokens = tokens[1]
		}
		out[i].TotalInputTokens = out[i].QAInputTokens + out[i].ImplInputTokens
		out[i].TotalOutputTokens = out[i].QAOutputTokens + out[i].ImplOutputTokens
	}
	return out, nil
}

// GetThreadSummary returns the bot_threads row for a single thread_key
// or (zero, false, nil) when no row exists. Used by the Issues detail
// API so it can return 404 instead of an empty 200.
//
// Token totals combine bot_quota (Q&A) and metrics (impl runs) — same
// rationale as ListThreadSummaries.
func (s *Store) GetThreadSummary(ctx context.Context, threadKey string) (ThreadSummary, bool, error) {
	const q = `SELECT t.thread_key, t.last_seen_status, t.worktree_path, t.last_response_at,
	                  t.updated_at, t.session_id,
	                  COALESCE(SUM(q.total_input_tokens), 0)  AS qa_input_tokens,
	                  COALESCE(SUM(q.total_output_tokens), 0) AS qa_output_tokens,
	                  MAX(COALESCE(e.at, t.updated_at))       AS last_action_at
	           FROM bot_threads t
	           LEFT JOIN bot_quota  q ON q.thread_key = t.thread_key
	                                  AND q.mode IN ('issue_ops', 'pr_ops')
	           LEFT JOIN bot_events e ON e.thread_key = t.thread_key
	           WHERE t.thread_key = ?
	           GROUP BY t.thread_key`
	var t ThreadSummary
	err := s.db.QueryRowContext(ctx, q, threadKey).Scan(
		&t.ThreadKey, &t.LastSeenStatus, &t.WorktreePath, &t.LastResponseAt,
		&t.UpdatedAt, &t.SessionID, &t.QAInputTokens, &t.QAOutputTokens, &t.LastActionAt,
	)
	if err == sql.ErrNoRows {
		return ThreadSummary{}, false, nil
	}
	if err != nil {
		return ThreadSummary{}, false, fmt.Errorf("query bot_threads row: %w", err)
	}

	issueURL, ok := threadKeyToIssueURL(threadKey)
	if ok {
		implIn, implOut, implErr := s.implTokensForThread(ctx, issueURL)
		if implErr != nil {
			return ThreadSummary{}, false, implErr
		}
		t.ImplInputTokens = implIn
		t.ImplOutputTokens = implOut
	}
	t.TotalInputTokens = t.QAInputTokens + t.ImplInputTokens
	t.TotalOutputTokens = t.QAOutputTokens + t.ImplOutputTokens
	return t, true, nil
}

// LastRunForItem は指定 item の最新 run の cause / attempt / rate_limit_reset_at /
// finished_at を返す。レコードがなければゼロ値と nil error を返す。
func (s *Store) LastRunForItem(ctx context.Context, itemID string) (cause string, attempt int, rateLimitResetAt int64, finishedAt time.Time, err error) {
	const q = `SELECT cause, attempt, rate_limit_reset_at, finished_at FROM metrics WHERE item_id = ? ORDER BY started_at DESC LIMIT 1`
	row := s.db.QueryRowContext(ctx, q, itemID)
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
	if err := s.db.QueryRowContext(ctx, q, itemID, since.Format(time.RFC3339)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count runs in window: %w", err)
	}
	return n, nil
}

// whereClause は Filter から WHERE 句とバインド引数を生成する。
func whereClause(f Filter) (where string, args []any) {
	var clauses []string
	if f.Month != "" {
		clauses = append(clauses, "substr(started_at, 1, 7) = ?")
		args = append(args, f.Month)
	}
	if f.Kind != "" {
		clauses = append(clauses, "issue_kind = ?")
		args = append(args, f.Kind)
	}
	if f.Repo != "" {
		clauses = append(clauses, "repo = ?")
		args = append(args, f.Repo)
	}
	if len(clauses) == 0 {
		return "", args
	}
	where = "WHERE "
	for i, c := range clauses {
		if i > 0 {
			where += " AND "
		}
		where += c
	}
	return where, args
}

// MonthlyStats は月次集計を返す。
func (s *Store) MonthlyStats(ctx context.Context, f Filter) ([]MonthlyStat, error) {
	where, args := whereClause(f)
	q := `
SELECT
    substr(started_at, 1, 7) AS month,
    COUNT(*) AS runs,
    SUM(CASE WHEN exit_code != 0 THEN 1 ELSE 0 END) AS failures,
    SUM(input_tokens + output_tokens + cache_read + cache_write) AS total_tokens
FROM metrics
` + where + `
GROUP BY month
ORDER BY month DESC`

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("monthly stats query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var stats []MonthlyStat
	for rows.Next() {
		var st MonthlyStat
		if err := rows.Scan(&st.Month, &st.Runs, &st.Failures, &st.TotalTokens); err != nil {
			return nil, fmt.Errorf("scan monthly stat: %w", err)
		}
		stats = append(stats, st)
	}
	return stats, rows.Err()
}

// KindStats は issue_kind 別の集計を返す。
func (s *Store) KindStats(ctx context.Context, f Filter) ([]KindStat, error) {
	where, args := whereClause(f)
	q := `
SELECT
    issue_kind,
    COUNT(*) AS runs,
    AVG(input_tokens + output_tokens + cache_read + cache_write) AS avg_tokens
FROM metrics
` + where + `
GROUP BY issue_kind
ORDER BY issue_kind`

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("kind stats query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var stats []KindStat
	for rows.Next() {
		var st KindStat
		if err := rows.Scan(&st.Kind, &st.Runs, &st.AvgTokens); err != nil {
			return nil, fmt.Errorf("scan kind stat: %w", err)
		}
		stats = append(stats, st)
	}
	return stats, rows.Err()
}

// RepoStats はリポジトリ別の集計を返す。
func (s *Store) RepoStats(ctx context.Context, f Filter) ([]RepoStat, error) {
	where, args := whereClause(f)
	q := `
SELECT
    repo,
    COUNT(*) AS runs,
    SUM(CASE WHEN exit_code != 0 THEN 1 ELSE 0 END) AS failures,
    AVG(input_tokens + output_tokens + cache_read + cache_write) AS avg_tokens
FROM metrics
` + where + `
GROUP BY repo
ORDER BY repo`

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("repo stats query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var stats []RepoStat
	for rows.Next() {
		var st RepoStat
		if err := rows.Scan(&st.Repo, &st.Runs, &st.Failures, &st.AvgTokens); err != nil {
			return nil, fmt.Errorf("scan repo stat: %w", err)
		}
		if st.Runs > 0 {
			st.FailureRate = float64(st.Failures) / float64(st.Runs) * 100
		}
		stats = append(stats, st)
	}
	return stats, rows.Err()
}

// ItemIDForIssueURL returns the most recent item_id matching the exact issue URL.
func (s *Store) ItemIDForIssueURL(ctx context.Context, issueURL string) (string, error) {
	const q = `SELECT item_id FROM metrics WHERE issue_url = ? ORDER BY started_at DESC LIMIT 1`
	var itemID string
	if err := s.db.QueryRowContext(ctx, q, issueURL).Scan(&itemID); err != nil {
		return "", err
	}
	return itemID, nil
}

// ItemIDForIssueNumber returns the most recent item_id whose issue_url ends with /issues/<number>.
func (s *Store) ItemIDForIssueNumber(ctx context.Context, issueNumber string) (string, error) {
	const q = `SELECT item_id FROM metrics WHERE issue_url LIKE ? ORDER BY started_at DESC LIMIT 1`
	var itemID string
	if err := s.db.QueryRowContext(ctx, q, "%/issues/"+issueNumber).Scan(&itemID); err != nil {
		return "", err
	}
	return itemID, nil
}

// HasFirstThingRun reports whether a first_thing verification run has already
// been recorded for the given itemID. Used to enforce the one-run-per-item cap
// so a re-flip of Backlog → First thing does not spawn a second Claude run.
func (s *Store) HasFirstThingRun(ctx context.Context, itemID string) (bool, error) {
	const q = `SELECT 1 FROM metrics WHERE item_id = ? AND issue_kind = 'first_thing' AND status = 'success' LIMIT 1`
	var x int
	err := s.db.QueryRowContext(ctx, q, itemID).Scan(&x)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check first_thing run: %w", err)
	}
	return true, nil
}

// RecentRuns は直近 n 件の実行履歴を返す。
func (s *Store) RecentRuns(ctx context.Context, n int, f Filter) ([]RunStat, error) {
	where, args := whereClause(f)
	args = append(args, n)
	q := `
SELECT
    started_at,
    item_id,
    repo,
    issue_kind,
    status,
    input_tokens + output_tokens + cache_read + cache_write AS total_tokens,
    duration_sec
FROM metrics
` + where + `
ORDER BY started_at DESC
LIMIT ?`

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("recent runs query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var stats []RunStat
	for rows.Next() {
		var st RunStat
		if err := rows.Scan(&st.StartedAt, &st.ItemID, &st.Repo, &st.Kind, &st.Status, &st.TotalTokens, &st.DurationSec); err != nil {
			return nil, fmt.Errorf("scan run stat: %w", err)
		}
		stats = append(stats, st)
	}
	return stats, rows.Err()
}
