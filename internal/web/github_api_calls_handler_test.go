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

func TestGitHubAPICallsAggregate_NilStore_Returns200Empty(t *testing.T) {
	api := &GitHubAPICallsAPI{Store: nil}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate")
	assert.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	data, ok := body["data"].([]any)
	require.True(t, ok, "data must be an array: %v", body)
	assert.Empty(t, data)
}

func TestGitHubAPICallsAggregate_GroupsByDay(t *testing.T) {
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
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate")
	require.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	data := body["data"].([]any)
	require.Len(t, data, 2)

	row0 := data[0].(map[string]any)
	assert.Equal(t, "2026-05-10", row0["date"])
	assert.Equal(t, float64(2), row0["count"])

	row1 := data[1].(map[string]any)
	assert.Equal(t, "2026-05-11", row1["date"])
	assert.Equal(t, float64(1), row1["count"])
}

func TestGitHubAPICallsAggregate_FiltersByDateRange(t *testing.T) {
	calls := []metrics.GitHubAPICall{
		{CalledAt: time.Date(2026, 5, 10, 8, 0, 0, 0, time.UTC), Subcommand: "pr view"},
		{CalledAt: time.Date(2026, 5, 11, 8, 0, 0, 0, time.UTC), Subcommand: "pr view"},
		{CalledAt: time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC), Subcommand: "pr view"},
	}
	store := seedGitHubAPICalls(t, calls)
	api := &GitHubAPICallsAPI{Store: store}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate?from=2026-05-11T00:00:00Z&to=2026-05-12T00:00:00Z")
	require.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	data := body["data"].([]any)
	require.Len(t, data, 1)
	assert.Equal(t, "2026-05-11", data[0].(map[string]any)["date"])
}

func TestGitHubAPICallsAggregate_InvalidFrom_Returns400(t *testing.T) {
	api := &GitHubAPICallsAPI{Store: nil}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate?from=not-a-date")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestGitHubAPICallsAggregate_EmptyDB_Returns200EmptyArray(t *testing.T) {
	store := seedGitHubAPICalls(t, nil)
	api := &GitHubAPICallsAPI{Store: store}
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, api, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/github-api-calls/aggregate")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	assert.Empty(t, data)
}
