package web

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"symphony/internal/metrics"
)

// githubAPICallsStore is the subset of metrics.Store used by GitHubAPICallsAPI.
type githubAPICallsStore interface {
	AggregateGitHubAPICallsByDay(ctx context.Context, from, to string) ([]metrics.GitHubAPICallAgg, error)
}

// GitHubAPICallsAPI wires the `/api/github-api-calls/aggregate` endpoint.
// Store=nil means the DB does not yet exist — the handler returns 200 + empty array.
type GitHubAPICallsAPI struct {
	Store githubAPICallsStore
}

// GitHubAPICallAggRow is the JSON shape for one aggregate row.
type GitHubAPICallAggRow struct {
	Date  string `json:"date"`
	Count int64  `json:"count"`
}

func (a *GitHubAPICallsAPI) register(r *gin.Engine) {
	r.GET("/api/github-api-calls/aggregate", a.aggregate)
}

func (a *GitHubAPICallsAPI) aggregate(c *gin.Context) {
	q := c.Request.URL.Query()

	from, err := ParseRFC3339("from", q.Get("from"))
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "from must be RFC3339")
		return
	}
	to, err := ParseRFC3339("to", q.Get("to"))
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "to must be RFC3339")
		return
	}

	meta := gin.H{"from": from, "to": to}

	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{"data": []GitHubAPICallAggRow{}, "meta": meta})
		return
	}

	rows, err := a.Store.AggregateGitHubAPICallsByDay(c.Request.Context(), from, to)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	out := make([]GitHubAPICallAggRow, len(rows))
	for i, r := range rows {
		out[i] = GitHubAPICallAggRow{Date: r.Date, Count: r.Count}
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "meta": meta})
}
