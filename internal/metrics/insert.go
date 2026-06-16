package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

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

// GitHubAPICall is one row of the github_api_calls table.
type GitHubAPICall struct {
	CalledAt   time.Time
	Subcommand string
	Endpoint   string
	Repo       string
	ExitCode   int
	DurationMs int64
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
		calledAt.UTC().Format(time.RFC3339), call.Subcommand, call.Endpoint, call.Repo, call.ExitCode, call.DurationMs,
	)
	if err != nil {
		return fmt.Errorf("insert github_api_calls: %w", err)
	}
	return nil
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
