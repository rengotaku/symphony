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
	"sync"
	"time"

	_ "modernc.org/sqlite" // SQLite ドライバ登録
)

// walCheckpointInterval is how often the housekeeping goroutine runs
// `PRAGMA wal_checkpoint(TRUNCATE)` to keep the WAL file from growing
// unboundedly under bursty bot_poller load. Picked low enough that the
// WAL stays in single-digit MB at steady state (#372) and high enough
// that the checkpoint never fights with every transaction.
const walCheckpointInterval = 1 * time.Minute

// walJournalSizeLimitBytes caps the on-disk WAL file size that SQLite
// retains after a checkpoint. Bursts past this can still happen
// mid-transaction; the cap kicks in only when the next
// `wal_checkpoint(TRUNCATE)` truncates the file. 64 MiB is generous
// enough to absorb the hot-path bot_poller burst without thrashing
// and small enough that a runaway writer is obvious in disk-usage
// alerts (#372).
const walJournalSizeLimitBytes = 64 * 1024 * 1024

// walCheckpointTimeout bounds how long the housekeeping checkpoint
// statement may queue behind active writers. Larger than the writer
// busy_timeout so a long-running write does not silently drop the
// checkpoint, small enough that a wedged daemon recovers within a
// minute.
const walCheckpointTimeout = 30 * time.Second

// BinarySchemaVersion is the schema version this binary was compiled against.
// It is written to PRAGMA user_version on Open (to BOTH state.db and metrics.db
// — #378 split them physically) so a stale daemon (older binary opening a
// newer-migrated DB) can detect the mismatch at startup.
// Increment this constant whenever a new migration batch is added.
const BinarySchemaVersion = 15

// metricsSchema is the CREATE statements for the tables that live in
// `metrics.db` — i.e. the rolled-up run / API-call history that the web
// dashboard reads. Per #378 this DB has only three tables; everything
// else moved to state.db so writer locks on bot_threads / bot_quota do
// not block metrics inserts.
const metricsSchema = `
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

CREATE TABLE IF NOT EXISTS github_rate_limits (
    resource    TEXT PRIMARY KEY,
    limit_val   INTEGER NOT NULL DEFAULT 0,
    remaining   INTEGER NOT NULL DEFAULT 0,
    reset_at    TEXT NOT NULL DEFAULT '',
    observed_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS github_api_calls (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    called_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    subcommand  TEXT NOT NULL DEFAULT '',
    endpoint    TEXT NOT NULL DEFAULT '',
    repo        TEXT NOT NULL DEFAULT '',
    exit_code   INTEGER NOT NULL DEFAULT 0,
    duration_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_github_api_calls_called_at ON github_api_calls(called_at DESC);
`

// stateSchema is the CREATE statements for the tables that live in
// `state.db` — bot/thread/quota/event state plus the detection_events
// timeline. Per #378, splitting these from metrics keeps a busy writer
// on bot_threads from blocking metrics inserts (and vice versa).
const stateSchema = `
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
    last_silent_drop_notice_at TEXT NOT NULL DEFAULT '',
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

CREATE TABLE IF NOT EXISTS bot_mentions (
    comment_id INTEGER PRIMARY KEY,
    thread_key TEXT NOT NULL,
    state TEXT NOT NULL,
    received_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_bot_mentions_thread ON bot_mentions(thread_key);

CREATE TABLE IF NOT EXISTS sys_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ts TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    op TEXT NOT NULL,
    phase TEXT NOT NULL,
    op_id TEXT NOT NULL DEFAULT '',
    scope TEXT NOT NULL DEFAULT '',
    target_repo TEXT NOT NULL DEFAULT '',
    target_number INTEGER,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    level TEXT NOT NULL DEFAULT 'INFO',
    error TEXT NOT NULL DEFAULT '',
    attrs TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_sys_events_ts ON sys_events(ts DESC);
CREATE INDEX IF NOT EXISTS idx_sys_events_target ON sys_events(target_repo, target_number, ts DESC);
CREATE INDEX IF NOT EXISTS idx_sys_events_op ON sys_events(op, ts DESC);

CREATE TABLE IF NOT EXISTS bot_issue_prs (
    thread_key TEXT NOT NULL,
    pr_number  INTEGER NOT NULL,
    pr_url     TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (thread_key, pr_number)
);
CREATE INDEX IF NOT EXISTS idx_bot_issue_prs_thread ON bot_issue_prs(thread_key);

CREATE TABLE IF NOT EXISTS bot_issue_worktrees (
    thread_key TEXT NOT NULL,
    path       TEXT NOT NULL,
    branch     TEXT NOT NULL DEFAULT '',
    head       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    removed_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (thread_key, path)
);
CREATE INDEX IF NOT EXISTS idx_bot_issue_worktrees_thread ON bot_issue_worktrees(thread_key);

CREATE TABLE IF NOT EXISTS bot_sessions (
    thread_key    TEXT NOT NULL,
    worktree_path TEXT NOT NULL,
    session_id    TEXT NOT NULL,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (thread_key, worktree_path)
);
CREATE INDEX IF NOT EXISTS idx_bot_sessions_thread ON bot_sessions(thread_key);

CREATE TABLE IF NOT EXISTS bot_project_items (
    project_item_id  TEXT PRIMARY KEY,
    name_with_owner  TEXT NOT NULL,
    number           INTEGER NOT NULL,
    url              TEXT NOT NULL DEFAULT '',
    title            TEXT NOT NULL DEFAULT '',
    status_option_id TEXT NOT NULL,
    fetched_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    removed_at       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_bot_project_items_status
    ON bot_project_items(status_option_id);
CREATE INDEX IF NOT EXISTS idx_bot_project_items_removed
    ON bot_project_items(removed_at);

CREATE TABLE IF NOT EXISTS detection_events (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    kind             TEXT NOT NULL,
    thread_key       TEXT NOT NULL,
    external_id      TEXT NOT NULL,
    github_created_at TEXT NOT NULL,
    detected_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    started_at       TEXT,
    completed_at     TEXT,
    lag_ms           INTEGER NOT NULL DEFAULT 0,
    op               TEXT NOT NULL DEFAULT '',
    attrs            TEXT NOT NULL DEFAULT '{}',
    skip_reason      TEXT,
    UNIQUE(kind, external_id)
);
CREATE INDEX IF NOT EXISTS idx_detection_events_detected ON detection_events(detected_at DESC);
CREATE INDEX IF NOT EXISTS idx_detection_events_thread ON detection_events(thread_key, detected_at DESC);
CREATE INDEX IF NOT EXISTS idx_detection_events_kind ON detection_events(kind, detected_at DESC);

CREATE TABLE IF NOT EXISTS pr_body_repair_attempts (
    repo_with_owner   TEXT NOT NULL,
    pr_number         INTEGER NOT NULL,
    attempts          INTEGER NOT NULL DEFAULT 0,
    last_attempted_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (repo_with_owner, pr_number)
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
	`ALTER TABLE metrics ADD COLUMN decision_count INTEGER NOT NULL DEFAULT 0`,
}

// detectionEventsAlters adds the processing-timestamp columns introduced in #403
// and the skip_reason column introduced in #449.
var detectionEventsAlters = []string{
	`ALTER TABLE detection_events ADD COLUMN started_at TEXT`,
	`ALTER TABLE detection_events ADD COLUMN completed_at TEXT`,
	`ALTER TABLE detection_events ADD COLUMN skip_reason TEXT`,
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
	`ALTER TABLE bot_threads ADD COLUMN last_hint_at TEXT NOT NULL DEFAULT ''`,
	// #382: last_event_at lets ListThreadSummaries / GetThreadSummary
	// avoid the LEFT JOIN to bot_events. The column is written from
	// EventRecorder.Record (one UPDATE per event) and backfilled once at
	// daemon startup from the jsonl LastBotEventAt scan.
	`ALTER TABLE bot_threads ADD COLUMN last_event_at TEXT NOT NULL DEFAULT ''`,
	// #481: silent-drop notice throttle. Records the last time the bot
	// posted a "メンションは認識したが scope 外のため対応しません" notice on
	// this thread, so subsequent silent drops within the throttle window
	// do not re-spam the same comment.
	`ALTER TABLE bot_threads ADD COLUMN last_silent_drop_notice_at TEXT NOT NULL DEFAULT ''`,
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
	DecisionCount    int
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

// SysEventInsert is the input shape for a single sys_events row.
type SysEventInsert struct {
	Op           string
	Phase        string
	OpID         string
	Scope        string
	TargetRepo   string
	TargetNumber *int64
	DurationMs   int64
	Level        string
	Error        string
	Attrs        string // JSON, defaults to "{}"
}

// SysEvent is one sys_events row as returned by ListSysEvents.
type SysEvent struct {
	ID           int64
	Ts           string
	Op           string
	Phase        string
	OpID         string
	Scope        string
	TargetRepo   string
	TargetNumber *int64
	DurationMs   int64
	Level        string
	Error        string
	Attrs        string
}

// SysEventsFilter holds query parameters for the /api/sys-events endpoint.
type SysEventsFilter struct {
	Since        string // RFC3339 inclusive lower bound
	Until        string // RFC3339 exclusive upper bound
	Op           string
	Scope        string
	TargetRepo   string
	TargetNumber *int64
	Level        string
	Limit        int
	Offset       int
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

// openRW opens one read/write handle with the standard PRAGMA set and
// the #372 single-writer pool. Extracted so Open() can mint state and
// metrics handles with identical busy_timeout / WAL / synchronous /
// journal_size_limit semantics — diverging here would be a silent
// footgun (see #360 for the per-connection PRAGMA bug we already hit
// on a single DB).
func openRW(path string) (*sql.DB, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("mkdir db dir: %w", err)
		}
	}
	// Use a file: URI for on-disk DBs so that WAL, busy_timeout,
	// synchronous=NORMAL, and journal_size_limit are encoded in the DSN
	// and applied to every new connection the pool creates — not just
	// the first one. Without this, goroutines that get a fresh
	// connection from the pool have busy_timeout=0 and return
	// SQLITE_BUSY immediately when another goroutine holds a write lock
	// (issue #360). :memory: keeps its plain name for per-connection
	// isolation in tests.
	dsn := path
	if path != ":memory:" {
		dsn = fmt.Sprintf(
			"file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(%d)",
			path, walJournalSizeLimitBytes,
		)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// #372: physically serialize writers. SQLite already allows only one
	// writer at a time, but Go's `database/sql` pool can hand out multiple
	// connections that then queue on the SQLite file lock and surface
	// SQLITE_BUSY under bursty load. Pinning to 1 connection collapses that
	// queue into the in-process pool wait, which respects ctx cancellation
	// and Go's scheduler. Read-only consumers (`symphony web`) open a
	// separate *sql.DB via OpenReadOnly() so dashboard reads keep their
	// concurrency.
	db.SetMaxOpenConns(1)
	if path == ":memory:" {
		if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("enable WAL: %w", err)
		}
	}
	return db, nil
}

// applyMigrations runs the CREATE TABLE batch + ALTERs for one handle.
// alters may be nil for a DB that has no historical columns to add.
func applyMigrations(db *sql.DB, schemaSQL string, alters []string) error {
	if _, err := db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}
	for _, stmt := range alters {
		if _, err := db.Exec(stmt); err != nil && !isDuplicateColumnErr(err) {
			return fmt.Errorf("alter: %w", err)
		}
	}
	// Only ever advance user_version forward so a stale binary can detect
	// it is older than the DB it just opened.
	var dbVer int
	if verErr := db.QueryRow("PRAGMA user_version").Scan(&dbVer); verErr == nil && dbVer < BinarySchemaVersion {
		_, _ = db.Exec(fmt.Sprintf("PRAGMA user_version = %d", BinarySchemaVersion))
	}
	return nil
}

// startCheckpointLoop spins up the housekeeping goroutine that periodically
// truncates the WAL file for one handle. Errors are logged but never fatal —
// a missed checkpoint just means the WAL stays larger until the next tick.
// `label` is included in log lines so failures on state.db vs metrics.db are
// distinguishable in production telemetry.
func (s *Store) startCheckpointLoop(db *sql.DB, stop <-chan struct{}, label string) {
	s.checkpointWG.Add(1)
	go func() {
		defer s.checkpointWG.Done()
		t := time.NewTicker(walCheckpointInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				ctx, cancel := context.WithTimeout(context.Background(), walCheckpointTimeout)
				if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
					slog.WarnContext(ctx, "metrics: wal_checkpoint(TRUNCATE) failed", "db", label, "err", err)
				}
				cancel()
			}
		}
	}()
}

// Open opens the metrics.db + state.db pair in WAL mode and runs
// migrations on each. metricsPath points at metrics.db; state.db is
// derived via StatePathFor so callers don't need a second flag.
// path == ":memory:" yields two independent in-memory DBs for tests.
func Open(metricsPath string) (*Store, error) {
	metricsDB, err := openRW(metricsPath)
	if err != nil {
		return nil, fmt.Errorf("open metrics db: %w", err)
	}
	if err := applyMigrations(metricsDB, metricsSchema, metricsAlters); err != nil {
		_ = metricsDB.Close()
		return nil, fmt.Errorf("migrate metrics db: %w", err)
	}

	// #379: upgrading from a pre-#378 binary leaves the state tables
	// (bot_threads, bot_quota, ...) inside metrics.db. Migrate them
	// into the sibling state.db once, before openRW(statePath) below
	// would create an empty file and short-circuit the detection.
	if err := migrateMetricsToState(context.Background(), metricsPath); err != nil {
		_ = metricsDB.Close()
		return nil, fmt.Errorf("migrate metrics->state: %w", err)
	}

	statePath := StatePathFor(metricsPath)
	stateDB, err := openRW(statePath)
	if err != nil {
		_ = metricsDB.Close()
		return nil, fmt.Errorf("open state db: %w", err)
	}
	stateAlters := make([]string, 0, len(botThreadsAlters)+len(detectionEventsAlters))
	stateAlters = append(stateAlters, botThreadsAlters...)
	stateAlters = append(stateAlters, detectionEventsAlters...)
	if err := applyMigrations(stateDB, stateSchema, stateAlters); err != nil {
		_ = metricsDB.Close()
		_ = stateDB.Close()
		return nil, fmt.Errorf("migrate state db: %w", err)
	}

	s := &Store{stateDB: stateDB, metricsDB: metricsDB}
	// :memory: has no WAL file on disk, so skip housekeeping (#372)
	// to keep tests goroutine-free.
	if metricsPath != ":memory:" {
		s.metricsCheckpointStop = make(chan struct{})
		s.startCheckpointLoop(metricsDB, s.metricsCheckpointStop, "metrics")
		s.stateCheckpointStop = make(chan struct{})
		s.startCheckpointLoop(stateDB, s.stateCheckpointStop, "state")
	}
	return s, nil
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

// isDuplicateColumnErr は SQLite が "duplicate column name" を返したかを判定する。
// modernc.org/sqlite はエラー文字列で返すため、文字列マッチで吸収する。
func isDuplicateColumnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "duplicate column name") || strings.Contains(msg, "already exists")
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
     cause, attempt, is_retry, rate_limit_reset_at, decision_count)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := s.metricsDB.ExecContext(ctx, q,
		row.ItemID, row.IssueURL, row.Repo, row.IssueKind, row.Model,
		row.InputTokens, row.OutputTokens, row.CacheRead, row.CacheWrite,
		row.DurationSec, row.ExitCode, row.Status, row.StartedAt, row.FinishedAt,
		row.WorktreePath,
		row.Cause, row.Attempt, isRetryInt, row.RateLimitResetAt, row.DecisionCount,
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
//
// #382: bot_threads.last_event_at is updated in the same call so the
// Issues list query can avoid the LEFT JOIN to bot_events. When At is
// empty (i.e. SQL fills `strftime('now')`), the column is bumped to
// `now()` from Go-side so both sides converge within the same logical
// instant.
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
	atForCol := ev.At
	if ev.At == "" {
		const q = `INSERT INTO bot_events (thread_key, event, body, actor, comment_id) VALUES (?, ?, ?, ?, ?)`
		if _, err := s.stateDB.ExecContext(ctx, q, ev.ThreadKey, ev.Event, body, ev.Actor, ev.CommentID); err != nil {
			return fmt.Errorf("insert bot_events: %w", err)
		}
		atForCol = time.Now().UTC().Format(time.RFC3339Nano)
	} else {
		const q = `INSERT INTO bot_events (thread_key, event, body, actor, comment_id, at) VALUES (?, ?, ?, ?, ?, ?)`
		if _, err := s.stateDB.ExecContext(ctx, q, ev.ThreadKey, ev.Event, body, ev.Actor, ev.CommentID, ev.At); err != nil {
			return fmt.Errorf("insert bot_events: %w", err)
		}
	}
	if err := s.UpdateThreadLastEventAt(ctx, ev.ThreadKey, atForCol); err != nil {
		return err
	}
	return nil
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
// event type exists for threadKey. Used by BacklogRocketRunner (#359) to
// distinguish "marker added but flip not done" from "fully dispatched".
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

	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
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

	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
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

	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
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

// InsertSysEvent appends one row to sys_events. Ts is set by SQL default when empty.
// Attrs defaults to "{}" when empty.
func (s *Store) InsertSysEvent(ctx context.Context, ev SysEventInsert) error {
	attrs := ev.Attrs
	if attrs == "" {
		attrs = "{}"
	}
	const q = `INSERT INTO sys_events
	    (op, phase, op_id, scope, target_repo, target_number, duration_ms, level, error, attrs)
	    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := s.stateDB.ExecContext(ctx, q,
		ev.Op, ev.Phase, ev.OpID, ev.Scope, ev.TargetRepo, ev.TargetNumber,
		ev.DurationMs, ev.Level, ev.Error, attrs,
	)
	if err != nil {
		return fmt.Errorf("insert sys_events: %w", err)
	}
	return nil
}

// MarkAbandonedSysEvents sets phase='abandoned' on any sys_events rows that
// are still in phase='start' — i.e., orphaned by a daemon restart before
// their end() callback fired. Called once at daemon startup.
func (s *Store) MarkAbandonedSysEvents(ctx context.Context) (int64, error) {
	const q = `UPDATE sys_events SET phase = 'abandoned' WHERE phase = 'start'`
	res, err := s.stateDB.ExecContext(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("mark abandoned sys_events: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ListSysEvents returns rows matching f ordered by ts DESC, id DESC.
func (s *Store) ListSysEvents(ctx context.Context, f SysEventsFilter) ([]SysEvent, error) {
	where, args := sysEventsWhere(f)
	q := `SELECT id, ts, op, phase, op_id, scope, target_repo, target_number,
	             duration_ms, level, error, attrs
	      FROM sys_events` + where + ` ORDER BY ts DESC, id DESC`
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
		if f.Offset > 0 {
			q += " OFFSET ?"
			args = append(args, f.Offset)
		}
	}
	rows, err := s.stateDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list sys_events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []SysEvent
	for rows.Next() {
		var e SysEvent
		if scanErr := rows.Scan(
			&e.ID, &e.Ts, &e.Op, &e.Phase, &e.OpID, &e.Scope,
			&e.TargetRepo, &e.TargetNumber, &e.DurationMs, &e.Level, &e.Error, &e.Attrs,
		); scanErr != nil {
			return nil, fmt.Errorf("scan sys_events: %w", scanErr)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountSysEvents returns the total row count matching f (ignoring Limit/Offset).
func (s *Store) CountSysEvents(ctx context.Context, f SysEventsFilter) (int64, error) {
	cf := f
	cf.Limit = 0
	cf.Offset = 0
	where, args := sysEventsWhere(cf)
	q := `SELECT COUNT(*) FROM sys_events` + where
	var n int64
	if err := s.stateDB.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count sys_events: %w", err)
	}
	return n, nil
}

// ListGCHistoryEvents returns sys_events rows whose op is worktree.gc_removed
// or worktree.gc_skipped, ordered by ts DESC, id DESC. Used by the
// /api/worktrees/gc/history endpoint. Also used by /api/worktrees/gc/candidates
// to derive per-worktree GC verdicts without calling the GitHub API.
func (s *Store) ListGCHistoryEvents(ctx context.Context, limit, offset int) ([]SysEvent, int64, error) {
	const baseWhere = " WHERE op IN ('worktree.gc_removed', 'worktree.gc_skipped')"

	var total int64
	if err := s.stateDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sys_events"+baseWhere).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count gc history: %w", err)
	}

	q := `SELECT id, ts, op, phase, op_id, scope, target_repo, target_number,
	             duration_ms, level, error, attrs
	      FROM sys_events` + baseWhere + ` ORDER BY ts DESC, id DESC`
	var args []any
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
		if offset > 0 {
			q += " OFFSET ?"
			args = append(args, offset)
		}
	}

	rows, err := s.stateDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list gc history events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []SysEvent
	for rows.Next() {
		var e SysEvent
		if scanErr := rows.Scan(
			&e.ID, &e.Ts, &e.Op, &e.Phase, &e.OpID, &e.Scope,
			&e.TargetRepo, &e.TargetNumber, &e.DurationMs, &e.Level, &e.Error, &e.Attrs,
		); scanErr != nil {
			return nil, 0, fmt.Errorf("scan gc history event: %w", scanErr)
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}

func sysEventsWhere(f SysEventsFilter) (where string, args []any) {
	var clauses []string
	if f.Since != "" {
		clauses = append(clauses, "ts >= ?")
		args = append(args, f.Since)
	}
	if f.Until != "" {
		clauses = append(clauses, "ts < ?")
		args = append(args, f.Until)
	}
	if f.Op != "" {
		clauses = append(clauses, "op = ?")
		args = append(args, f.Op)
	}
	if f.Scope != "" {
		clauses = append(clauses, "scope = ?")
		args = append(args, f.Scope)
	}
	if f.TargetRepo != "" {
		clauses = append(clauses, "target_repo = ?")
		args = append(args, f.TargetRepo)
	}
	if f.TargetNumber != nil {
		clauses = append(clauses, "target_number = ?")
		args = append(args, *f.TargetNumber)
	}
	if f.Level != "" {
		clauses = append(clauses, "level = ?")
		args = append(args, f.Level)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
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

	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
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

// GitHubRateLimit is one row of the github_rate_limits table.
type GitHubRateLimit struct {
	Resource   string
	Limit      int
	Remaining  int
	ResetAt    string // RFC3339
	ObservedAt string // RFC3339
}

// GitHubAPICallStat is one row of the sys_events GROUP BY summary.
type GitHubAPICallStat struct {
	Op         string
	Count      int64
	ErrorCount int64
}

// githubAPIOps is the fixed set of sys_events.op values that represent GitHub
// API calls. Callers that add new GitHub-backed ops must extend this list.
var githubAPIOps = []string{
	"projects.FetchItems",
	"projects.UpdateStatus",
	"issues.PostComment",
	"issues.FetchComments",
}

// UpsertGitHubRateLimit writes (or overwrites) a rate limit snapshot for the
// given resource (e.g. "graphql", "core"). Called by the rate-limit-capturing
// transport on every GitHub API response that carries X-RateLimit-* headers.
func (s *Store) UpsertGitHubRateLimit(ctx context.Context, resource string, limit, remaining int, resetAt time.Time) error {
	const q = `INSERT INTO github_rate_limits (resource, limit_val, remaining, reset_at, observed_at)
	    VALUES (?, ?, ?, ?, ?)
	    ON CONFLICT(resource) DO UPDATE SET
	        limit_val   = excluded.limit_val,
	        remaining   = excluded.remaining,
	        reset_at    = excluded.reset_at,
	        observed_at = excluded.observed_at`
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.metricsDB.ExecContext(ctx, q, resource, limit, remaining,
		resetAt.UTC().Format(time.RFC3339), now,
	)
	if err != nil {
		return fmt.Errorf("upsert github_rate_limits: %w", err)
	}
	return nil
}

// ListGitHubRateLimits returns all stored rate limit snapshots ordered by resource name.
func (s *Store) ListGitHubRateLimits(ctx context.Context) ([]GitHubRateLimit, error) {
	const q = `SELECT resource, limit_val, remaining, reset_at, observed_at
	           FROM github_rate_limits ORDER BY resource`
	rows, err := s.metricsDB.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list github_rate_limits: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []GitHubRateLimit
	for rows.Next() {
		var r GitHubRateLimit
		if scanErr := rows.Scan(&r.Resource, &r.Limit, &r.Remaining, &r.ResetAt, &r.ObservedAt); scanErr != nil {
			return nil, fmt.Errorf("scan github_rate_limits: %w", scanErr)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SummarizeGitHubAPICalls aggregates sys_events rows whose op is a known
// GitHub API op and whose ts >= since (and ts < until when until is non-zero).
// Returns one row per op with total call count and error count
// (phase='error' or level='ERROR').
func (s *Store) SummarizeGitHubAPICalls(ctx context.Context, since, until time.Time) ([]GitHubAPICallStat, error) {
	placeholders := strings.Repeat("?,", len(githubAPIOps))
	placeholders = placeholders[:len(placeholders)-1]
	args := []any{since.UTC().Format(time.RFC3339Nano)}
	upperClause := ""
	if !until.IsZero() {
		upperClause = " AND ts < ?"
		args = append(args, until.UTC().Format(time.RFC3339Nano))
	}
	for _, op := range githubAPIOps {
		args = append(args, op)
	}
	q := `SELECT op,
	             COUNT(*) AS count,
	             SUM(CASE WHEN phase = 'error' OR level = 'ERROR' THEN 1 ELSE 0 END) AS error_count
	      FROM sys_events
	      WHERE ts >= ?` + upperClause + ` AND op IN (` + placeholders + `)
	        AND phase IN ('ok', 'error', 'heartbeat')
	      GROUP BY op
	      ORDER BY op`
	rows, err := s.stateDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("summarize github api calls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []GitHubAPICallStat
	for rows.Next() {
		var st GitHubAPICallStat
		if scanErr := rows.Scan(&st.Op, &st.Count, &st.ErrorCount); scanErr != nil {
			return nil, fmt.Errorf("scan github api call stat: %w", scanErr)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// GitHubAPICall is one row of the github_api_calls table.
type GitHubAPICall struct {
	CalledAt   time.Time
	Subcommand string
	Endpoint   string
	Repo       string
	ExitCode   int
	DurationMs int64
}

// RecordGitHubAPICall inserts one row into github_api_calls.
// CalledAt defaults to time.Now() when zero.
func (s *Store) RecordGitHubAPICall(ctx context.Context, call GitHubAPICall) error {
	calledAt := call.CalledAt
	if calledAt.IsZero() {
		calledAt = time.Now().UTC()
	}
	const q = `INSERT INTO github_api_calls (called_at, subcommand, endpoint, repo, exit_code, duration_ms)
	    VALUES (?, ?, ?, ?, ?, ?)`
	_, err := s.metricsDB.ExecContext(ctx, q,
		calledAt.UTC().Format(time.RFC3339),
		call.Subcommand, call.Endpoint, call.Repo, call.ExitCode, call.DurationMs,
	)
	if err != nil {
		return fmt.Errorf("insert github_api_calls: %w", err)
	}
	return nil
}

// DetectionEventInsert is the input shape for a single detection_events row.
type DetectionEventInsert struct {
	Kind            string    // "reaction" or "issue_comment"
	ThreadKey       string    // "owner/repo#N"
	ExternalID      string    // GitHub reaction ID or comment ID (as string)
	GithubCreatedAt time.Time // from GitHub API
	Op              string    // op name that detected the event
	Attrs           string    // JSON extra info (content, user_login, etc.)
	SkipReason      string    // empty string → NULL; non-empty stores the skip reason (#449)
}

// DetectionEvent is one detection_events row as returned by ListDetectionEvents.
type DetectionEvent struct {
	ID              int64
	Kind            string
	ThreadKey       string
	ExternalID      string
	GithubCreatedAt string // RFC3339
	DetectedAt      string // RFC3339
	StartedAt       string // RFC3339; empty when dispatch has not started
	CompletedAt     string // RFC3339; empty when dispatch has not completed
	LagMs           int64
	Op              string
	Attrs           string
	SkipReason      string // empty when not skipped (#449)
}

// DetectionEventsFilter holds query parameters for the /api/detection-events endpoint.
type DetectionEventsFilter struct {
	Kind             string // "" = all
	ThreadKey        string
	Since            string // RFC3339 inclusive lower bound on detected_at
	Until            string // RFC3339 exclusive upper bound on detected_at
	MinLagMs         int64  // if > 0, only rows with lag_ms >= MinLagMs
	ExcludeSynthetic bool   // when true, kind="synthetic" rows are excluded (#450)
	// SkipReasonFilter filters by skip_reason (#517):
	//   ""          → all rows (no filter)
	//   "__none__"  → only rows where skip_reason IS NULL (genuine completions)
	//   other value → only rows where skip_reason = value
	SkipReasonFilter string
	ExcludeNoMention bool // when true, rows with skip_reason="no_mention" are excluded (#579)
	Limit            int
	Offset           int
}

// InsertDetectionEvent appends one row to detection_events using INSERT OR IGNORE
// so duplicate (kind, external_id) pairs keep the first-detection timestamp.
// lag_ms is computed at call time from GithubCreatedAt.
// SkipReason may be empty (→ NULL) for events that are expected to be dispatched.
func (s *Store) InsertDetectionEvent(ctx context.Context, ev DetectionEventInsert) error {
	attrs := ev.Attrs
	if attrs == "" {
		attrs = "{}"
	}
	lagMs := time.Since(ev.GithubCreatedAt).Milliseconds()
	if lagMs < 0 {
		lagMs = 0
	}
	githubCreatedAt := ev.GithubCreatedAt.UTC().Format(time.RFC3339)
	var skipReason any
	if ev.SkipReason != "" {
		skipReason = ev.SkipReason
	}
	const q = `INSERT OR IGNORE INTO detection_events
	    (kind, thread_key, external_id, github_created_at, lag_ms, op, attrs, skip_reason)
	    VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := s.stateDB.ExecContext(ctx, q,
		ev.Kind, ev.ThreadKey, ev.ExternalID, githubCreatedAt, lagMs, ev.Op, attrs, skipReason,
	)
	if err != nil {
		return fmt.Errorf("insert detection_events: %w", err)
	}
	return nil
}

// UpdateDetectionEventSkipReason sets skip_reason for the matching row only when
// skip_reason is currently NULL. This first-write-wins guard prevents a re-poll
// of the same event from overwriting an already-recorded reason.
func (s *Store) UpdateDetectionEventSkipReason(ctx context.Context, kind, externalID, skipReason string) error {
	const q = `UPDATE detection_events SET skip_reason = ?
	            WHERE kind = ? AND external_id = ? AND skip_reason IS NULL`
	_, err := s.stateDB.ExecContext(ctx, q, skipReason, kind, externalID)
	if err != nil {
		return fmt.Errorf("update detection_events skip_reason: %w", err)
	}
	return nil
}

// ListDetectionEvents returns rows matching f ordered by detected_at DESC, id DESC.
func (s *Store) ListDetectionEvents(ctx context.Context, f DetectionEventsFilter) ([]DetectionEvent, error) {
	where, args := detectionEventsWhere(f)
	q := `SELECT id, kind, thread_key, external_id, github_created_at, detected_at,
	             COALESCE(started_at,''), COALESCE(completed_at,''), lag_ms, op, attrs,
	             COALESCE(skip_reason,'')
	      FROM detection_events` + where + ` ORDER BY detected_at DESC, id DESC`
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
		if f.Offset > 0 {
			q += " OFFSET ?"
			args = append(args, f.Offset)
		}
	}
	rows, err := s.stateDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list detection_events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []DetectionEvent
	for rows.Next() {
		var e DetectionEvent
		if scanErr := rows.Scan(
			&e.ID, &e.Kind, &e.ThreadKey, &e.ExternalID,
			&e.GithubCreatedAt, &e.DetectedAt, &e.StartedAt, &e.CompletedAt, &e.LagMs, &e.Op, &e.Attrs,
			&e.SkipReason,
		); scanErr != nil {
			return nil, fmt.Errorf("scan detection_events: %w", scanErr)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountDetectionEvents returns the total row count matching f (ignoring Limit/Offset).
func (s *Store) CountDetectionEvents(ctx context.Context, f DetectionEventsFilter) (int64, error) {
	cf := f
	cf.Limit = 0
	cf.Offset = 0
	where, args := detectionEventsWhere(cf)
	q := `SELECT COUNT(*) FROM detection_events` + where
	var n int64
	if err := s.stateDB.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count detection_events: %w", err)
	}
	return n, nil
}

// UpdateDetectionEventStarted sets started_at for the first matching row.
// The WHERE clause guards against overwriting when called more than once.
func (s *Store) UpdateDetectionEventStarted(ctx context.Context, kind, externalID string) error {
	const q = `UPDATE detection_events SET started_at = ?
	            WHERE kind = ? AND external_id = ? AND started_at IS NULL`
	_, err := s.stateDB.ExecContext(ctx, q,
		time.Now().UTC().Format(time.RFC3339), kind, externalID,
	)
	if err != nil {
		return fmt.Errorf("update detection_events started_at: %w", err)
	}
	return nil
}

// UpdateDetectionEventCompleted sets completed_at for the matching row.
func (s *Store) UpdateDetectionEventCompleted(ctx context.Context, kind, externalID string) error {
	const q = `UPDATE detection_events SET completed_at = ? WHERE kind = ? AND external_id = ?`
	_, err := s.stateDB.ExecContext(ctx, q,
		time.Now().UTC().Format(time.RFC3339), kind, externalID,
	)
	if err != nil {
		return fmt.Errorf("update detection_events completed_at: %w", err)
	}
	return nil
}

func detectionEventsWhere(f DetectionEventsFilter) (where string, args []any) {
	var clauses []string
	if f.Kind != "" {
		clauses = append(clauses, "kind = ?")
		args = append(args, f.Kind)
	}
	if f.ThreadKey != "" {
		clauses = append(clauses, "thread_key = ?")
		args = append(args, f.ThreadKey)
	}
	if f.Since != "" {
		clauses = append(clauses, "detected_at >= ?")
		args = append(args, f.Since)
	}
	if f.Until != "" {
		clauses = append(clauses, "detected_at < ?")
		args = append(args, f.Until)
	}
	if f.MinLagMs > 0 {
		clauses = append(clauses, "lag_ms >= ?")
		args = append(args, f.MinLagMs)
	}
	if f.ExcludeSynthetic {
		clauses = append(clauses, "kind != 'synthetic'")
	}
	if f.ExcludeNoMention {
		clauses = append(clauses, "(skip_reason IS NULL OR skip_reason != 'no_mention')")
	}
	switch f.SkipReasonFilter {
	case "":
		// no filter
	case "__none__":
		clauses = append(clauses, "skip_reason IS NULL")
	default:
		clauses = append(clauses, "skip_reason = ?")
		args = append(args, f.SkipReasonFilter)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// GetPRBodyRepairAttempts returns the number of times the PR body checker has
// attempted to repair the given PR. Returns 0 when no row exists yet.
func (s *Store) GetPRBodyRepairAttempts(ctx context.Context, repoWithOwner string, prNumber int) (int, error) {
	const q = `SELECT attempts FROM pr_body_repair_attempts WHERE repo_with_owner = ? AND pr_number = ?`
	var n int
	err := s.stateDB.QueryRowContext(ctx, q, repoWithOwner, prNumber).Scan(&n)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("get pr_body_repair_attempts: %w", err)
	}
	return n, nil
}

// IncrementPRBodyRepairAttempts upserts a repair-attempt row for the given PR
// and returns the new attempt count.
func (s *Store) IncrementPRBodyRepairAttempts(ctx context.Context, repoWithOwner string, prNumber int) (int, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	const q = `INSERT INTO pr_body_repair_attempts (repo_with_owner, pr_number, attempts, last_attempted_at)
               VALUES (?, ?, 1, ?)
               ON CONFLICT (repo_with_owner, pr_number)
               DO UPDATE SET attempts = attempts + 1, last_attempted_at = ?`
	if _, err := s.stateDB.ExecContext(ctx, q, repoWithOwner, prNumber, now, now); err != nil {
		return 0, fmt.Errorf("increment pr_body_repair_attempts: %w", err)
	}
	return s.GetPRBodyRepairAttempts(ctx, repoWithOwner, prNumber)
}
