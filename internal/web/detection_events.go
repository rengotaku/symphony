package web

import (
	"context"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"symphony/internal/metrics"
)

// detectionEventsStore is the subset of metrics.Store the DetectionEventsAPI depends on.
type detectionEventsStore interface {
	ListDetectionEvents(ctx context.Context, f metrics.DetectionEventsFilter) ([]metrics.DetectionEvent, error)
	CountDetectionEvents(ctx context.Context, f metrics.DetectionEventsFilter) (int64, error)
}

// DetectionEventsAPI wires the GET /api/detection-events endpoint.
// Store may be nil before the daemon writes the first detection_events row; the
// handler returns an empty array rather than 500.
type DetectionEventsAPI struct {
	Store detectionEventsStore
}

func (a *DetectionEventsAPI) register(r *gin.Engine) {
	r.GET("/api/detection-events", a.list)
}

const (
	defaultDetectionEventsLimit = 50
	maxDetectionEventsLimit     = 500
)

// DetectionEventRow is the JSON shape for one detection_events row.
type DetectionEventRow struct {
	ID              int64  `json:"id"`
	Kind            string `json:"kind"`
	ThreadKey       string `json:"thread_key"`
	ExternalID      string `json:"external_id"`
	GithubCreatedAt string `json:"github_created_at"`
	DetectedAt      string `json:"detected_at"`
	StartedAt       string `json:"started_at"`
	CompletedAt     string `json:"completed_at"`
	LagMs           int64  `json:"lag_ms"`
	Op              string `json:"op"`
	Attrs           string `json:"attrs"`
	SkipReason      string `json:"skip_reason"`
}

// list handles GET /api/detection-events with optional query params:
//
//	kind, thread_key, since, until (RFC3339), min_lag_ms, limit, offset
func (a *DetectionEventsAPI) list(c *gin.Context) {
	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{"data": []DetectionEventRow{}, "total": int64(0)})
		return
	}

	f := metrics.DetectionEventsFilter{
		Kind:      c.Query("kind"),
		ThreadKey: c.Query("thread_key"),
		Since:     c.Query("since"),
		Until:     c.Query("until"),
		Limit:     defaultDetectionEventsLimit,
	}

	if c.Query("exclude_synthetic") == "true" {
		f.ExcludeSynthetic = true
	}
	if c.Query("exclude_no_mention") == "true" {
		f.ExcludeNoMention = true
	}

	if v := c.Query("skip_reason"); v != "" {
		f.SkipReasonFilter = v
	}

	if v := c.Query("min_lag_ms"); v != "" {
		n, err := ParseNonNegativeInt64(v, 0)
		if err != nil {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "min_lag_ms must be a non-negative integer")
			return
		}
		f.MinLagMs = n
	}
	if v := c.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "limit must be a positive integer")
			return
		}
		if n > maxDetectionEventsLimit {
			n = maxDetectionEventsLimit
		}
		f.Limit = n
	}
	if v := c.Query("offset"); v != "" {
		n, err := ParsePositiveInt(v, 0, 0)
		if err != nil {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "offset must be a non-negative integer")
			return
		}
		f.Offset = n
	}

	ctx := c.Request.Context()

	total, err := a.Store.CountDetectionEvents(ctx, f)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	rows, err := a.Store.ListDetectionEvents(ctx, f)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	out := make([]DetectionEventRow, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		out = append(out, DetectionEventRow{
			ID:              r.ID,
			Kind:            r.Kind,
			ThreadKey:       r.ThreadKey,
			ExternalID:      r.ExternalID,
			GithubCreatedAt: r.GithubCreatedAt,
			DetectedAt:      r.DetectedAt,
			StartedAt:       r.StartedAt,
			CompletedAt:     r.CompletedAt,
			LagMs:           r.LagMs,
			Op:              r.Op,
			Attrs:           r.Attrs,
			SkipReason:      r.SkipReason,
		})
	}

	c.JSON(http.StatusOK, gin.H{"data": out, "total": total})
}
