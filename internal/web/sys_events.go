package web

import (
	"context"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"symphony/internal/metrics"
)

// sysEventsStore is the subset of metrics.Store the SysEventsAPI depends on.
type sysEventsStore interface {
	ListSysEvents(ctx context.Context, f metrics.SysEventsFilter) ([]metrics.SysEvent, error)
	CountSysEvents(ctx context.Context, f metrics.SysEventsFilter) (int64, error)
}

// SysEventsAPI wires the GET /api/sys-events endpoint.
// Store may be nil before the daemon writes the first sys_events row; the
// handler returns an empty array rather than 500.
type SysEventsAPI struct {
	Store sysEventsStore
}

func (a *SysEventsAPI) register(r *gin.Engine) {
	r.GET("/api/sys-events", a.list)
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
	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{"data": []SysEventRow{}, "total": int64(0)})
		return
	}

	f := metrics.SysEventsFilter{
		Since:      c.Query("since"),
		Until:      c.Query("until"),
		Op:         c.Query("op"),
		Scope:      c.Query("scope"),
		TargetRepo: c.Query("target_repo"),
		Level:      c.Query("level"),
		Limit:      defaultSysEventsLimit,
	}

	if v := c.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeError(c, http.StatusBadRequest, "INVALID_PARAM", "limit must be a positive integer")
			return
		}
		if n > maxSysEventsLimit {
			n = maxSysEventsLimit
		}
		f.Limit = n
	}
	if v := c.Query("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(c, http.StatusBadRequest, "INVALID_PARAM", "offset must be a non-negative integer")
			return
		}
		f.Offset = n
	}
	if v := c.Query("target_number"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeError(c, http.StatusBadRequest, "INVALID_PARAM", "target_number must be a positive integer")
			return
		}
		f.TargetNumber = &n
	}

	ctx := c.Request.Context()

	total, err := a.Store.CountSysEvents(ctx, f)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "QUERY_FAILED", err.Error())
		return
	}

	rows, err := a.Store.ListSysEvents(ctx, f)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "QUERY_FAILED", err.Error())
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
