package metrics

import (
	"context"
	"fmt"
	"strings"
)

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

// DetectionEventsFilter holds query parameters for /api/detection-events endpoint.
type DetectionEventsFilter struct {
	Kind             string
	ThreadKey        string
	Since            string
	Until            string
	MinLagMs         int64 // when > 0, only rows with lag_ms >= MinLagMs
	ExcludeSynthetic bool  // when true, kind="synthetic" rows excluded (#450)
	SkipReasonFilter string
	ExcludeNoMention bool // when true, rows with skip_reason="no_mention" excluded (#579)
	Limit            int
	Offset           int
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
