package web

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"symphony/internal/logview"
	"symphony/internal/metrics"
)

// metricsStore is the subset of metrics.Store used by the API. Defined as an
// interface so tests can substitute fakes if needed; production code injects
// *metrics.Store, or nil when the DB file does not yet exist.
type metricsStore interface {
	ListMetrics(ctx context.Context, f metrics.ListFilter) ([]metrics.ListRow, error)
	CountMetrics(ctx context.Context, f metrics.ListFilter) (int64, error)
	GetMetric(ctx context.Context, itemID string) (metrics.ListRow, error)
	ListMetricsByItem(ctx context.Context, itemID string, limit int) ([]metrics.ItemHistoryRow, error)
	AggregateByDay(ctx context.Context, f metrics.AggregateFilter) ([]metrics.TokenAgg, error)
	AggregateByModel(ctx context.Context, f metrics.AggregateFilter) ([]metrics.TokenAgg, error)
	AggregateByRepo(ctx context.Context, f metrics.AggregateFilter) ([]metrics.TokenAgg, error)
}

// MetricsAPI wires the `/api/metrics*` endpoints. Either field may be zero:
// store=nil means the DB file does not exist yet (DoD #7: 200 + empty array,
// not 500); logsDir="" disables log-file lookup in the detail endpoint.
type MetricsAPI struct {
	Store   metricsStore
	LogsDir string
}

const (
	defaultListLimit = 50
	maxListLimit     = 500
)

// register attaches handlers under /api/metrics. Routes are ordered so the
// static segment "aggregate" wins over the dynamic ":item_id" — gin's tree
// resolves static children before wildcards, but listing them in this order
// also makes the precedence obvious to readers.
func (a *MetricsAPI) register(r *gin.Engine) {
	g := r.Group("/api/metrics")
	g.GET("", a.list)
	g.GET("/aggregate", a.aggregate)
	g.GET("/:item_id", a.detail)
	g.GET("/:item_id/history", a.itemHistory)
}

// MetricRow is the JSON shape returned to clients. Mirrors the DB columns
// 1:1 with snake_case keys. Defined here (rather than tagging the metrics
// package type) to keep the storage layer free of HTTP concerns.
type MetricRow struct {
	ItemID       string `json:"item_id"`
	IssueURL     string `json:"issue_url"`
	Repo         string `json:"repo"`
	IssueKind    string `json:"issue_kind"`
	Model        string `json:"model"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CacheRead    int64  `json:"cache_read"`
	CacheWrite   int64  `json:"cache_write"`
	DurationSec  int64  `json:"duration_sec"`
	ExitCode     int    `json:"exit_code"`
	Status       string `json:"status"`
	StartedAt    string `json:"started_at"`
	FinishedAt   string `json:"finished_at"`
	WorktreePath string `json:"worktree_path"`
}

func toMetricRow(r metrics.ListRow) MetricRow {
	return MetricRow{
		ItemID: r.ItemID, IssueURL: r.IssueURL, Repo: r.Repo, IssueKind: r.IssueKind,
		Model: r.Model, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
		CacheRead: r.CacheRead, CacheWrite: r.CacheWrite, DurationSec: r.DurationSec,
		ExitCode: r.ExitCode, Status: r.Status, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		WorktreePath: r.WorktreePath,
	}
}

// AggRow is the JSON shape for an aggregate result row.
type AggRow struct {
	Key          string `json:"key"`
	Runs         int64  `json:"runs"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CacheRead    int64  `json:"cache_read"`
	CacheWrite   int64  `json:"cache_write"`
}

func toAggRows(in []metrics.TokenAgg) []AggRow {
	out := make([]AggRow, len(in))
	for i, a := range in {
		out[i] = AggRow{
			Key: a.Key, Runs: a.Runs, InputTokens: a.InputTokens,
			OutputTokens: a.OutputTokens, CacheRead: a.CacheRead, CacheWrite: a.CacheWrite,
		}
	}
	return out
}

// parseRFC3339 validates that s is a non-empty RFC3339 timestamp. Returns
// the original string on success (we store as text, no conversion needed)
// or an error suitable for a 400 response.
func parseRFC3339(name, s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return "", err
	}
	return s, nil
}

func parsePositiveInt(s string, fallback, maxValue int) (int, error) {
	if s == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, errors.New("must be >= 0")
	}
	if maxValue > 0 && n > maxValue {
		n = maxValue
	}
	return n, nil
}

func writeError(c *gin.Context, status int, code, msg string) {
	c.JSON(status, gin.H{"error": gin.H{"code": code, "message": msg}})
}

func (a *MetricsAPI) list(c *gin.Context) {
	q := c.Request.URL.Query()

	from, err := parseRFC3339("from", q.Get("from"))
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "from must be RFC3339")
		return
	}
	to, err := parseRFC3339("to", q.Get("to"))
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "to must be RFC3339")
		return
	}
	limit, err := parsePositiveInt(q.Get("limit"), defaultListLimit, maxListLimit)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "limit must be a non-negative integer")
		return
	}
	if limit == 0 {
		limit = defaultListLimit
	}
	offset, err := parsePositiveInt(q.Get("offset"), 0, 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "offset must be a non-negative integer")
		return
	}

	f := metrics.ListFilter{
		Repo: q.Get("repo"), IssueKind: q.Get("issue_kind"), Model: q.Get("model"),
		From: from, To: to, Limit: limit, Offset: offset,
	}

	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{
			"data": []MetricRow{},
			"meta": gin.H{"total": 0, "limit": limit, "offset": offset},
		})
		return
	}

	ctx := c.Request.Context()
	rows, err := a.Store.ListMetrics(ctx, f)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "QUERY_FAILED", err.Error())
		return
	}
	total, err := a.Store.CountMetrics(ctx, f)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "QUERY_FAILED", err.Error())
		return
	}

	out := make([]MetricRow, len(rows))
	for i := range rows {
		out[i] = toMetricRow(rows[i])
	}
	c.JSON(http.StatusOK, gin.H{
		"data": out,
		"meta": gin.H{"total": total, "limit": limit, "offset": offset},
	})
}

func (a *MetricsAPI) detail(c *gin.Context) {
	itemID := c.Param("item_id")
	if itemID == "" {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "item_id is required")
		return
	}

	if a.Store == nil {
		writeError(c, http.StatusNotFound, "NOT_FOUND", "metrics db not initialized")
		return
	}

	row, err := a.Store.GetMetric(c.Request.Context(), itemID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(c, http.StatusNotFound, "NOT_FOUND", "metric not found")
			return
		}
		writeError(c, http.StatusInternalServerError, "QUERY_FAILED", err.Error())
		return
	}

	logPath := ""
	if a.LogsDir != "" {
		// Errors from log lookup are non-fatal: the metric row is still
		// useful even if the logs dir is unreadable.
		if p, _ := logview.LatestLogPathForItem(a.LogsDir, itemID); p != "" {
			logPath = p
		}
	}

	out := struct {
		MetricRow
		LogFile *string `json:"log_file"`
	}{MetricRow: toMetricRow(row)}
	if logPath != "" {
		out.LogFile = &logPath
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

func (a *MetricsAPI) aggregate(c *gin.Context) {
	q := c.Request.URL.Query()
	groupBy := q.Get("groupBy")
	switch groupBy {
	case "day", "model", "repo":
	default:
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "groupBy must be one of: day, model, repo")
		return
	}

	from, err := parseRFC3339("from", q.Get("from"))
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "from must be RFC3339")
		return
	}
	to, err := parseRFC3339("to", q.Get("to"))
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "to must be RFC3339")
		return
	}

	f := metrics.AggregateFilter{
		Repo: q.Get("repo"), IssueKind: q.Get("issue_kind"), Model: q.Get("model"),
		From: from, To: to,
	}

	meta := gin.H{"groupBy": groupBy, "from": from, "to": to}

	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{"data": []AggRow{}, "meta": meta})
		return
	}

	ctx := c.Request.Context()
	var rows []metrics.TokenAgg
	switch groupBy {
	case "day":
		rows, err = a.Store.AggregateByDay(ctx, f)
	case "model":
		rows, err = a.Store.AggregateByModel(ctx, f)
	case "repo":
		rows, err = a.Store.AggregateByRepo(ctx, f)
	}
	if err != nil {
		writeError(c, http.StatusInternalServerError, "QUERY_FAILED", err.Error())
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": toAggRows(rows), "meta": meta})
}
