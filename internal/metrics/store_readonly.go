package metrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// OpenReadOnly opens metrics.db AND state.db in read-only mode.
//
// Distinct from Open: no MkdirAll, no schema migration, no ALTER. Used by
// `symphony web` API handlers (#7) which must coexist with the writer daemon
// and must never mutate the file.
//
// If metricsPath does not exist, returns fs.ErrNotExist wrapped — callers
// should treat that as "no data yet" (DoD #7: 200 + empty array), not a hard
// error. state.db (sitting next to metrics.db, see StatePathFor) is opened
// only when present so a fresh install pre-daemon-write still serves the
// metrics-only endpoints; state-table handlers will see the same "no data
// yet" behaviour because the corresponding tables are absent.
func OpenReadOnly(metricsPath string) (*Store, error) {
	if _, err := os.Stat(metricsPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("metrics db not found at %s: %w", metricsPath, fs.ErrNotExist)
		}
		return nil, fmt.Errorf("stat metrics db: %w", err)
	}
	metricsDB, err := openRO(metricsPath)
	if err != nil {
		return nil, fmt.Errorf("open metrics db read-only: %w", err)
	}

	statePath := StatePathFor(metricsPath)
	stateDB, err := openRO(statePath)
	if err != nil {
		_ = metricsDB.Close()
		return nil, fmt.Errorf("open state db read-only: %w", err)
	}
	return &Store{stateDB: stateDB, metricsDB: metricsDB}, nil
}

// openRO opens one SQLite file in read-only mode. When the path does not
// exist (e.g. state.db has not been created yet on a fresh install) it
// returns a handle backed by an empty in-memory DB so callers can still
// query state-table endpoints — every such query returns the empty result
// because the tables do not exist.
func openRO(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			db, openErr := sql.Open("sqlite", "file::memory:?cache=shared&_pragma=query_only(1)")
			if openErr != nil {
				return nil, fmt.Errorf("open empty in-memory fallback: %w", openErr)
			}
			if pingErr := db.Ping(); pingErr != nil {
				_ = db.Close()
				return nil, fmt.Errorf("ping empty in-memory fallback: %w", pingErr)
			}
			return db, nil
		}
		return nil, fmt.Errorf("stat db file %s: %w", path, err)
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite read-only %s: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite %s: %w", path, err)
	}
	return db, nil
}

// ListFilter holds query parameters for the web `/api/metrics` list endpoint.
// Distinct from the CLI's Filter (which uses Month) — web uses RFC3339 range
// + model + pagination.
type ListFilter struct {
	Repo      string
	IssueKind string
	Model     string
	From      string // RFC3339; inclusive lower bound
	To        string // RFC3339; exclusive upper bound
	Limit     int
	Offset    int
}

// ListRow is a metrics row exposed via the web API. Mirrors the columns of
// the metrics table 1:1 — the web API is a thin projection.
type ListRow struct {
	ItemID       string
	IssueURL     string
	Repo         string
	IssueKind    string
	Model        string
	InputTokens  int64
	OutputTokens int64
	CacheRead    int64
	CacheWrite   int64
	DurationSec  int64
	ExitCode     int
	Status       string
	StartedAt    string
	FinishedAt   string
	WorktreePath string
}

// AggregateFilter holds query parameters for the `/api/metrics/aggregate`
// endpoint. Same filters as ListFilter minus pagination.
type AggregateFilter struct {
	Repo      string
	IssueKind string
	Model     string
	From      string
	To        string
}

// TokenAgg is one row of an aggregate result. Key is the grouping value
// (day "YYYY-MM-DD" / model name / repo name). All token fields are SUM
// across the group.
type TokenAgg struct {
	Key          string
	Runs         int64
	InputTokens  int64
	OutputTokens int64
	CacheRead    int64
	CacheWrite   int64
}

func listWhere(f ListFilter) (where string, args []any) {
	var clauses []string
	if f.Repo != "" {
		clauses = append(clauses, "repo = ?")
		args = append(args, f.Repo)
	}
	if f.IssueKind != "" {
		clauses = append(clauses, "issue_kind = ?")
		args = append(args, f.IssueKind)
	}
	if f.Model != "" {
		clauses = append(clauses, "model = ?")
		args = append(args, f.Model)
	}
	if f.From != "" {
		clauses = append(clauses, "started_at >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		clauses = append(clauses, "started_at < ?")
		args = append(args, f.To)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(clauses, " AND "), args
}

func aggWhere(f AggregateFilter) (where string, args []any) {
	return listWhere(ListFilter{
		Repo:      f.Repo,
		IssueKind: f.IssueKind,
		Model:     f.Model,
		From:      f.From,
		To:        f.To,
	})
}

const listSelectCols = `item_id, issue_url, repo, issue_kind, model,
    input_tokens, output_tokens, cache_read, cache_write,
    duration_sec, exit_code, status, started_at, finished_at, worktree_path`

// ListMetrics returns rows matching f, ordered by "last action time" DESC.
// Last action time uses finished_at when set, falling back to started_at
// for runs still in flight, so an in-flight row does not vanish to the
// bottom while a recently-finished run bubbles to the top. Mirrors the
// Issues list change (#171) where "最終アクション順" replaced
// "最終レスポンス順". started_at acts as a deterministic tiebreaker so two
// runs that finished in the same second still order the same way the
// live console did.
// Limit ≤ 0 is treated as no limit; callers must clamp in the HTTP layer.
func (s *Store) ListMetrics(ctx context.Context, f ListFilter) ([]ListRow, error) {
	where, args := listWhere(f)
	q := `SELECT ` + listSelectCols + ` FROM metrics ` + where +
		` ORDER BY COALESCE(NULLIF(finished_at, ''), started_at) DESC, started_at DESC`
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
		if f.Offset > 0 {
			q += " OFFSET ?"
			args = append(args, f.Offset)
		}
	}
	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list metrics query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ListRow, 0)
	for rows.Next() {
		var r ListRow
		if err := rows.Scan(
			&r.ItemID, &r.IssueURL, &r.Repo, &r.IssueKind, &r.Model,
			&r.InputTokens, &r.OutputTokens, &r.CacheRead, &r.CacheWrite,
			&r.DurationSec, &r.ExitCode, &r.Status, &r.StartedAt, &r.FinishedAt,
			&r.WorktreePath,
		); err != nil {
			return nil, fmt.Errorf("scan list row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountMetrics returns the total row count for f (ignoring Limit/Offset).
// Used to populate meta.total for pagination.
func (s *Store) CountMetrics(ctx context.Context, f ListFilter) (int64, error) {
	cf := f
	cf.Limit = 0
	cf.Offset = 0
	where, args := listWhere(cf)
	q := `SELECT COUNT(*) FROM metrics ` + where
	var n int64
	if err := s.metricsDB.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count metrics: %w", err)
	}
	return n, nil
}

// GetMetric returns the most recent row for the given item_id.
// Returns sql.ErrNoRows when there is no match — callers translate to 404.
func (s *Store) GetMetric(ctx context.Context, itemID string) (ListRow, error) {
	q := `SELECT ` + listSelectCols + ` FROM metrics WHERE item_id = ? ORDER BY started_at DESC LIMIT 1`
	row := s.metricsDB.QueryRowContext(ctx, q, itemID)
	var r ListRow
	if err := row.Scan(
		&r.ItemID, &r.IssueURL, &r.Repo, &r.IssueKind, &r.Model,
		&r.InputTokens, &r.OutputTokens, &r.CacheRead, &r.CacheWrite,
		&r.DurationSec, &r.ExitCode, &r.Status, &r.StartedAt, &r.FinishedAt,
		&r.WorktreePath,
	); err != nil {
		return ListRow{}, err
	}
	return r, nil
}

// BulkLookupWorktreePaths returns a map of item_id → most-recent worktree_path
// for the given ids. IDs absent from the DB or with an empty worktree_path are
// silently omitted. A single IN(...) query is used so callers avoid N+1
// lookups on a history page of 50–200 runs.
// ItemHistoryRow holds the columns needed for the /api/metrics/:item_id/history
// endpoint. Includes cause and attempt (post-#117) for Past Runs display.
type ItemHistoryRow struct {
	IssueURL     string // used to derive the bot_threads key for QA run lookup
	StartedAt    string
	FinishedAt   string
	Status       string
	Cause        string
	DurationSec  int64
	Attempt      int
	WorktreePath string
}

const itemHistorySelectCols = `issue_url, started_at, finished_at, status, cause, duration_sec, attempt, worktree_path`

// ListMetricsByItem returns all rows for the given item_id ordered by
// started_at DESC. limit ≤ 0 means no limit; callers must enforce a hard cap.
func (s *Store) ListMetricsByItem(ctx context.Context, itemID string, limit int) ([]ItemHistoryRow, error) {
	q := `SELECT ` + itemHistorySelectCols + ` FROM metrics WHERE item_id = ? ORDER BY started_at DESC`
	args := []any{itemID}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list metrics by item: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ItemHistoryRow, 0)
	for rows.Next() {
		var r ItemHistoryRow
		if err := rows.Scan(
			&r.IssueURL, &r.StartedAt, &r.FinishedAt, &r.Status,
			&r.Cause, &r.DurationSec, &r.Attempt, &r.WorktreePath,
		); err != nil {
			return nil, fmt.Errorf("scan item history row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// BulkLookupWorktreePaths returns a map of item_id → most-recent worktree_path
func (s *Store) BulkLookupWorktreePaths(ctx context.Context, itemIDs []string) (map[string]string, error) {
	if len(itemIDs) == 0 {
		return map[string]string{}, nil
	}
	placeholders := strings.Repeat("?,", len(itemIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	q := `SELECT item_id, worktree_path FROM metrics WHERE item_id IN (` + placeholders +
		`) AND worktree_path != '' ORDER BY started_at DESC`
	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bulk lookup worktree paths: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]string, len(itemIDs))
	for rows.Next() {
		var itemID, wtPath string
		if err := rows.Scan(&itemID, &wtPath); err != nil {
			return nil, fmt.Errorf("scan bulk lookup row: %w", err)
		}
		if _, exists := out[itemID]; !exists {
			out[itemID] = wtPath
		}
	}
	return out, rows.Err()
}

func aggregateBy(ctx context.Context, s *Store, keyExpr string, f AggregateFilter) ([]TokenAgg, error) {
	where, args := aggWhere(f)
	q := fmt.Sprintf(`
SELECT
    %s AS key,
    COUNT(*) AS runs,
    COALESCE(SUM(input_tokens), 0)  AS input_tokens,
    COALESCE(SUM(output_tokens), 0) AS output_tokens,
    COALESCE(SUM(cache_read), 0)    AS cache_read,
    COALESCE(SUM(cache_write), 0)   AS cache_write
FROM metrics
%s
GROUP BY key
ORDER BY key`, keyExpr, where)

	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]TokenAgg, 0)
	for rows.Next() {
		var a TokenAgg
		if err := rows.Scan(&a.Key, &a.Runs, &a.InputTokens, &a.OutputTokens, &a.CacheRead, &a.CacheWrite); err != nil {
			return nil, fmt.Errorf("scan agg row: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AggregateByDay groups by started_at[:10] (YYYY-MM-DD).
func (s *Store) AggregateByDay(ctx context.Context, f AggregateFilter) ([]TokenAgg, error) {
	return aggregateBy(ctx, s, "substr(started_at, 1, 10)", f)
}

// AggregateByModel groups by model column.
func (s *Store) AggregateByModel(ctx context.Context, f AggregateFilter) ([]TokenAgg, error) {
	return aggregateBy(ctx, s, "model", f)
}

// AggregateByRepo groups by repo column.
//
// Note: this is the SUM-based counterpart of RepoStats (which uses AVG for
// the CLI `symphony stats` display). Both call sites coexist by design —
// see #7 Q1.
func (s *Store) AggregateByRepo(ctx context.Context, f AggregateFilter) ([]TokenAgg, error) {
	return aggregateBy(ctx, s, "repo", f)
}

// GitHubAPICallAgg is one row of the github_api_calls daily aggregate.
type GitHubAPICallAgg struct {
	Date  string // YYYY-MM-DD
	Count int64
}

// AggregateGitHubAPICallsByDay groups github_api_calls by called_at[:10].
// Returns an empty slice when the table does not exist (old DB files created
// before this feature was added).
func (s *Store) AggregateGitHubAPICallsByDay(ctx context.Context, from, to string) ([]GitHubAPICallAgg, error) {
	// Table may be absent in DB files created before schema version 11.
	var tableExists int
	if err := s.metricsDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name='github_api_calls'`).Scan(&tableExists); err != nil || tableExists == 0 {
		return []GitHubAPICallAgg{}, nil
	}

	q := `SELECT substr(called_at, 1, 10) AS day, COUNT(*) AS count
	      FROM github_api_calls WHERE 1=1`
	var args []any
	if from != "" {
		q += " AND called_at >= ?"
		args = append(args, from)
	}
	if to != "" {
		q += " AND called_at < ?"
		args = append(args, to)
	}
	q += " GROUP BY day ORDER BY day"

	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate github api calls by day: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]GitHubAPICallAgg, 0)
	for rows.Next() {
		var a GitHubAPICallAgg
		if err := rows.Scan(&a.Date, &a.Count); err != nil {
			return nil, fmt.Errorf("scan github api call agg: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GitHubAPICallAggByOp is one row of the github_api_calls aggregate grouped by date and subcommand.
type GitHubAPICallAggByOp struct {
	Date       string // YYYY-MM-DD
	Op         string // subcommand value
	Count      int64
	ErrorCount int64
}

// AggregateGitHubAPICallsByDayAndOp groups github_api_calls by (called_at[:10], subcommand).
// ErrorCount counts rows where exit_code != 0.
// Returns an empty slice when the table does not exist.
func (s *Store) AggregateGitHubAPICallsByDayAndOp(ctx context.Context, from, to string) ([]GitHubAPICallAggByOp, error) {
	var tableExists int
	if err := s.metricsDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name='github_api_calls'`).Scan(&tableExists); err != nil || tableExists == 0 {
		return []GitHubAPICallAggByOp{}, nil
	}

	q := `SELECT substr(called_at, 1, 10) AS day,
	             subcommand,
	             COUNT(*) AS count,
	             SUM(CASE WHEN exit_code != 0 THEN 1 ELSE 0 END) AS error_count
	      FROM github_api_calls WHERE 1=1`
	var args []any
	if from != "" {
		q += " AND called_at >= ?"
		args = append(args, from)
	}
	if to != "" {
		q += " AND called_at < ?"
		args = append(args, to)
	}
	q += " GROUP BY day, subcommand ORDER BY day, subcommand"

	rows, err := s.metricsDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate github api calls by day and op: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]GitHubAPICallAggByOp, 0)
	for rows.Next() {
		var a GitHubAPICallAggByOp
		if err := rows.Scan(&a.Date, &a.Op, &a.Count, &a.ErrorCount); err != nil {
			return nil, fmt.Errorf("scan github api call agg by op: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
