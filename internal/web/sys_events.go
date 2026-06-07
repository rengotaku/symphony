package web

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"symphony/internal/eventlog"
	"symphony/internal/metrics"
)

// sysEventsStore is the subset of metrics.Store the SysEventsAPI depends on.
type sysEventsStore interface {
	ListSysEvents(ctx context.Context, f metrics.SysEventsFilter) ([]metrics.SysEvent, error)
	CountSysEvents(ctx context.Context, f metrics.SysEventsFilter) (int64, error)
	ListGitHubRateLimits(ctx context.Context) ([]metrics.GitHubRateLimit, error)
	SummarizeGitHubAPICalls(ctx context.Context, since, until time.Time) ([]metrics.GitHubAPICallStat, error)
}

// SysEventsAPI wires the GET /api/sys-events endpoint.
// Store may be nil before the daemon writes the first sys_events row; the
// handler returns an empty array rather than 500.
//
// #382: Log is the jsonl event log. When non-nil, /api/sys-events reads
// rows from `sys-events/*.jsonl` instead of the SQLite table. The summary
// endpoint still touches SQLite for `github_rate_limits` /
// `SummarizeGitHubAPICalls` because those tables stay in SQLite for this
// PR (the migration only covers the event-sourcing streams).
type SysEventsAPI struct {
	Store sysEventsStore
	Log   *eventlog.Log
}

func (a *SysEventsAPI) register(r *gin.Engine) {
	r.GET("/api/sys-events", a.list)
	r.GET("/api/sys-events/summary", a.summary)
}

const (
	defaultSysEventsLimit = 200
	maxSysEventsLimit     = 1000
)

// SysEventRow is the JSON shape for one sys_events row. Field names mirror the
// DB columns with snake_case JSON keys.
type SysEventRow struct {
	ID           int64  `json:"id"`
	Ts           string `json:"ts"`
	Op           string `json:"op"`
	Phase        string `json:"phase"`
	OpID         string `json:"op_id"`
	Scope        string `json:"scope"`
	TargetRepo   string `json:"target_repo"`
	TargetNumber *int64 `json:"target_number,omitempty"`
	DurationMs   int64  `json:"duration_ms"`
	Level        string `json:"level"`
	Error        string `json:"error,omitempty"`
	Attrs        string `json:"attrs"`
}

// list handles GET /api/sys-events with optional query params:
//
//	since, until (RFC3339), op, scope, target_repo, level, limit, offset
func (a *SysEventsAPI) list(c *gin.Context) {
	if a.Store == nil && a.Log == nil {
		c.JSON(http.StatusOK, gin.H{"data": []SysEventRow{}, "total": int64(0)})
		return
	}

	since := c.Query("since")
	until := c.Query("until")
	op := c.Query("op")
	scope := c.Query("scope")
	targetRepo := c.Query("target_repo")
	level := c.Query("level")
	limit := defaultSysEventsLimit
	offset := 0
	var targetNumber *int64

	if v := c.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "limit must be a positive integer")
			return
		}
		if n > maxSysEventsLimit {
			n = maxSysEventsLimit
		}
		limit = n
	}
	if v := c.Query("offset"); v != "" {
		n, err := ParsePositiveInt(v, 0, 0)
		if err != nil {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "offset must be a non-negative integer")
			return
		}
		offset = n
	}
	if v := c.Query("target_number"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "target_number must be a positive integer")
			return
		}
		targetNumber = &n
	}

	ctx := c.Request.Context()

	if a.Log != nil {
		f := eventlog.SysEventsFilter{
			Since:        since,
			Until:        until,
			Op:           op,
			Scope:        scope,
			TargetRepo:   targetRepo,
			TargetNumber: targetNumber,
			Level:        level,
			Limit:        limit,
			Offset:       offset,
		}
		total, err := a.Log.CountSysEvents(ctx, f)
		if err != nil {
			WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
			return
		}
		rows, err := a.Log.ListSysEvents(ctx, f)
		if err != nil {
			WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
			return
		}
		out := make([]SysEventRow, 0, len(rows))
		for i := range rows {
			r := &rows[i]
			out = append(out, SysEventRow{
				Ts:           r.Ts,
				Op:           r.Op,
				Phase:        r.Phase,
				OpID:         r.OpID,
				Scope:        r.Scope,
				TargetRepo:   r.TargetRepo,
				TargetNumber: r.TargetNumber,
				DurationMs:   r.DurationMs,
				Level:        r.Level,
				Error:        r.Error,
				Attrs:        r.Attrs,
			})
		}
		c.JSON(http.StatusOK, gin.H{"data": out, "total": total})
		return
	}

	f := metrics.SysEventsFilter{
		Since:        since,
		Until:        until,
		Op:           op,
		Scope:        scope,
		TargetRepo:   targetRepo,
		Level:        level,
		Limit:        limit,
		Offset:       offset,
		TargetNumber: targetNumber,
	}
	total, err := a.Store.CountSysEvents(ctx, f)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	rows, err := a.Store.ListSysEvents(ctx, f)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	out := make([]SysEventRow, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		out = append(out, SysEventRow{
			ID:           r.ID,
			Ts:           r.Ts,
			Op:           r.Op,
			Phase:        r.Phase,
			OpID:         r.OpID,
			Scope:        r.Scope,
			TargetRepo:   r.TargetRepo,
			TargetNumber: r.TargetNumber,
			DurationMs:   r.DurationMs,
			Level:        r.Level,
			Error:        r.Error,
			Attrs:        r.Attrs,
		})
	}

	c.JSON(http.StatusOK, gin.H{"data": out, "total": total})
}

// rateLimitRow is the JSON shape for one github_rate_limits snapshot.
type rateLimitRow struct {
	Resource   string `json:"resource"`
	Limit      int    `json:"limit"`
	Remaining  int    `json:"remaining"`
	ResetAt    string `json:"reset_at"`
	ObservedAt string `json:"observed_at"`
}

// apiCallStatRow is the JSON shape for one sys_events GROUP BY op summary row.
type apiCallStatRow struct {
	Op         string `json:"op"`
	Count      int64  `json:"count"`
	ErrorCount int64  `json:"error_count"`
}

const defaultSummaryWindow = time.Hour

// summary handles GET /api/sys-events/summary. Accepts either:
//
//   - ?window=<duration> (e.g. "1h", "15m") — relative window ending now (default 1h).
//   - ?from=<RFC3339>&to=<RFC3339> — explicit absolute range. Both must be set
//     together; supplying only one returns 400.
//
// Returns:
//
//	{
//	  "window": "1h"  // or "<from>..<to>" when from/to were supplied
//	  "rate_limit": [{resource, limit, remaining, reset_at, observed_at}...],
//	  "api_calls":  [{op, count, error_count}...]
//	}
//
// rate_limit is always the latest snapshot (period-independent).
func (a *SysEventsAPI) summary(c *gin.Context) {
	q := c.Request.URL.Query()
	fromRaw := q.Get("from")
	toRaw := q.Get("to")

	var (
		since, until time.Time
		windowLabel  string
	)

	switch {
	case fromRaw != "" && toRaw != "":
		from, err := ParseRFC3339("from", fromRaw)
		if err != nil {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "from must be RFC3339")
			return
		}
		to, err := ParseRFC3339("to", toRaw)
		if err != nil {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "to must be RFC3339")
			return
		}
		since, _ = time.Parse(time.RFC3339, from)
		until, _ = time.Parse(time.RFC3339, to)
		windowLabel = from + ".." + to
	case fromRaw != "" || toRaw != "":
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "from and to must be provided together")
		return
	default:
		window := defaultSummaryWindow
		if ws := q.Get("window"); ws != "" {
			if d, err := time.ParseDuration(ws); err == nil && d > 0 {
				window = d
			}
		}
		since = time.Now().Add(-window)
		windowLabel = window.String()
	}

	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{
			"window":     windowLabel,
			"rate_limit": []rateLimitRow{},
			"api_calls":  []apiCallStatRow{},
		})
		return
	}

	ctx := c.Request.Context()

	rateLimits, err := a.Store.ListGitHubRateLimits(ctx)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	apiCalls, err := a.Store.SummarizeGitHubAPICalls(ctx, since, until)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	rlOut := make([]rateLimitRow, 0, len(rateLimits))
	for _, r := range rateLimits {
		rlOut = append(rlOut, rateLimitRow{
			Resource:   r.Resource,
			Limit:      r.Limit,
			Remaining:  r.Remaining,
			ResetAt:    r.ResetAt,
			ObservedAt: r.ObservedAt,
		})
	}

	acOut := make([]apiCallStatRow, 0, len(apiCalls))
	for _, ac := range apiCalls {
		acOut = append(acOut, apiCallStatRow{
			Op:         ac.Op,
			Count:      ac.Count,
			ErrorCount: ac.ErrorCount,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"window":     windowLabel,
		"rate_limit": rlOut,
		"api_calls":  acOut,
	})
}
