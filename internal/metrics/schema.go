package metrics

import "time"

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
