package web

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

func seedGitHubAPICalls(t *testing.T, calls []metrics.GitHubAPICall) *metrics.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "metrics.db")
	w, err := metrics.Open(path)
	require.NoError(t, err)
	for _, c := range calls {
		require.NoError(t, w.RecordGitHubAPICall(context.Background(), c))
	}
	require.NoError(t, w.Close())
	ro, err := metrics.OpenReadOnly(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ro.Close() })
	return ro
}

func seedGitHubAPICallsWithRateLimits(t *testing.T, calls []metrics.GitHubAPICall, rateLimits []metrics.GitHubRateLimit) *metrics.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "metrics.db")
	w, err := metrics.Open(path)
	require.NoError(t, err)
	for _, c := range calls {
		require.NoError(t, w.RecordGitHubAPICall(context.Background(), c))
	}
	for _, rl := range rateLimits {
		resetAt, _ := time.Parse(time.RFC3339, rl.ResetAt)
		require.NoError(t, w.UpsertGitHubRateLimit(context.Background(), rl.Resource, rl.Limit, rl.Remaining, resetAt))
	}
	require.NoError(t, w.Close())
	ro, err := metrics.OpenReadOnly(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ro.Close() })
	return ro
}

func TestGitHubAPICallsAggregate_NilStore_Returns200Empty(t *testing.T) {
	api := &GitHubAPICallsAPI{Store: nil}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate")
	assert.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	data, ok := body["data"].([]any)
	require.True(t, ok, "data must be an array: %v", body)
	assert.Empty(t, data)
	rl, ok := body["rate_limit"].([]any)
	require.True(t, ok, "rate_limit must be an array: %v", body)
	assert.Empty(t, rl)
}

func TestGitHubAPICallsAggregate_GroupsByDayAndOp(t *testing.T) {
	day1 := time.Date(2026, 5, 10, 8, 0, 0, 0, time.UTC)
	day1b := time.Date(2026, 5, 10, 9, 30, 0, 0, time.UTC)
	day2 := time.Date(2026, 5, 11, 10, 0, 0, 0, time.UTC)

	calls := []metrics.GitHubAPICall{
		{CalledAt: day1, Subcommand: "pr view"},
		{CalledAt: day1b, Subcommand: "pr list"},
		{CalledAt: day2, Subcommand: "pr close"},
	}
	store := seedGitHubAPICalls(t, calls)
	api := &GitHubAPICallsAPI{Store: store}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate")
	require.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	data := body["data"].([]any)
	// Ordered by day, subcommand: "pr list" < "pr view" alphabetically
	require.Len(t, data, 3)

	row0 := data[0].(map[string]any)
	assert.Equal(t, "2026-05-10", row0["date"])
	assert.Equal(t, "pr list", row0["op"])
	assert.Equal(t, float64(1), row0["count"])
	assert.Equal(t, float64(0), row0["error_count"])

	row1 := data[1].(map[string]any)
	assert.Equal(t, "2026-05-10", row1["date"])
	assert.Equal(t, "pr view", row1["op"])
	assert.Equal(t, float64(1), row1["count"])

	row2 := data[2].(map[string]any)
	assert.Equal(t, "2026-05-11", row2["date"])
	assert.Equal(t, "pr close", row2["op"])
	assert.Equal(t, float64(1), row2["count"])
}

func TestGitHubAPICallsAggregate_CountsErrors(t *testing.T) {
	calls := []metrics.GitHubAPICall{
		{CalledAt: time.Date(2026, 5, 10, 8, 0, 0, 0, time.UTC), Subcommand: "pr view", ExitCode: 0},
		{CalledAt: time.Date(2026, 5, 10, 9, 0, 0, 0, time.UTC), Subcommand: "pr view", ExitCode: 1},
		{CalledAt: time.Date(2026, 5, 10, 9, 30, 0, 0, time.UTC), Subcommand: "pr view", ExitCode: 2},
	}
	store := seedGitHubAPICalls(t, calls)
	api := &GitHubAPICallsAPI{Store: store}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate")
	require.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	data := body["data"].([]any)
	require.Len(t, data, 1)
	row := data[0].(map[string]any)
	assert.Equal(t, "2026-05-10", row["date"])
	assert.Equal(t, "pr view", row["op"])
	assert.Equal(t, float64(3), row["count"])
	assert.Equal(t, float64(2), row["error_count"])
}

func TestGitHubAPICallsAggregate_FiltersByDateRange(t *testing.T) {
	calls := []metrics.GitHubAPICall{
		{CalledAt: time.Date(2026, 5, 10, 8, 0, 0, 0, time.UTC), Subcommand: "pr view"},
		{CalledAt: time.Date(2026, 5, 11, 8, 0, 0, 0, time.UTC), Subcommand: "pr view"},
		{CalledAt: time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC), Subcommand: "pr view"},
	}
	store := seedGitHubAPICalls(t, calls)
	api := &GitHubAPICallsAPI{Store: store}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate?from=2026-05-11T00:00:00Z&to=2026-05-12T00:00:00Z")
	require.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	data := body["data"].([]any)
	require.Len(t, data, 1)
	row := data[0].(map[string]any)
	assert.Equal(t, "2026-05-11", row["date"])
	assert.Equal(t, "pr view", row["op"])
}

func TestGitHubAPICallsAggregate_IncludesRateLimits(t *testing.T) {
	rateLimits := []metrics.GitHubRateLimit{
		{Resource: "graphql", Limit: 5000, Remaining: 4523, ResetAt: "2026-05-10T11:00:00Z"},
	}
	store := seedGitHubAPICallsWithRateLimits(t, nil, rateLimits)
	api := &GitHubAPICallsAPI{Store: store}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate")
	require.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	rl, ok := body["rate_limit"].([]any)
	require.True(t, ok)
	require.Len(t, rl, 1)
	rlRow := rl[0].(map[string]any)
	assert.Equal(t, "graphql", rlRow["resource"])
	assert.Equal(t, float64(5000), rlRow["limit"])
	assert.Equal(t, float64(4523), rlRow["remaining"])
}

func TestGitHubAPICallsAggregate_InvalidFrom_Returns400(t *testing.T) {
	api := &GitHubAPICallsAPI{Store: nil}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate?from=not-a-date")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestGitHubAPICallsAggregate_EmptyDB_Returns200EmptyArray(t *testing.T) {
	store := seedGitHubAPICalls(t, nil)
	api := &GitHubAPICallsAPI{Store: store}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	assert.Empty(t, data)
	rl := body["rate_limit"].([]any)
	assert.Empty(t, rl)
}
