package web

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"symphony/internal/metrics"
)

// githubAPICallsStore is the subset of metrics.Store used by GitHubAPICallsAPI.
type githubAPICallsStore interface {
	AggregateGitHubAPICallsByDayAndOp(ctx context.Context, from, to string) ([]metrics.GitHubAPICallAggByOp, error)
	ListGitHubRateLimits(ctx context.Context) ([]metrics.GitHubRateLimit, error)
}

// GitHubAPICallsAPI wires the `/api/github-api-calls/aggregate` endpoint.
// Store=nil means the DB does not yet exist — the handler returns 200 + empty array.
type GitHubAPICallsAPI struct {
	Store githubAPICallsStore
}

// GitHubAPICallAggRow is the JSON shape for one aggregate row.
type GitHubAPICallAggRow struct {
	Date       string `json:"date"`
	Op         string `json:"op"`
	Count      int64  `json:"count"`
	ErrorCount int64  `json:"error_count"`
}

func (a *GitHubAPICallsAPI) register(r *gin.Engine) {
	r.GET("/api/github-api-calls/aggregate", a.aggregate)
}

func (a *GitHubAPICallsAPI) aggregate(c *gin.Context) {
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

	meta := gin.H{"from": from, "to": to}

	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{
			"data":       []GitHubAPICallAggRow{},
			"meta":       meta,
			"rate_limit": []rateLimitRow{},
		})
		return
	}

	ctx := c.Request.Context()

	rows, err := a.Store.AggregateGitHubAPICallsByDayAndOp(ctx, from, to)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "QUERY_FAILED", err.Error())
		return
	}

	rateLimits, err := a.Store.ListGitHubRateLimits(ctx)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "QUERY_FAILED", err.Error())
		return
	}

	out := make([]GitHubAPICallAggRow, len(rows))
	for i, r := range rows {
		out[i] = GitHubAPICallAggRow{Date: r.Date, Op: r.Op, Count: r.Count, ErrorCount: r.ErrorCount}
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

	c.JSON(http.StatusOK, gin.H{"data": out, "meta": meta, "rate_limit": rlOut})
}
