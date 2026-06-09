package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

type fakeSysEventsStore struct {
	rows       []metrics.SysEvent
	total      int64
	listErr    error
	rateLimits []metrics.GitHubRateLimit
	apiCalls   []metrics.GitHubAPICallStat

	// Captured args from the most recent SummarizeGitHubAPICalls call.
	gotSince time.Time
	gotUntil time.Time
}

func (f *fakeSysEventsStore) ListSysEvents(_ context.Context, _ metrics.SysEventsFilter) ([]metrics.SysEvent, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.rows, nil
}

func (f *fakeSysEventsStore) CountSysEvents(_ context.Context, _ metrics.SysEventsFilter) (int64, error) {
	if f.listErr != nil {
		return 0, f.listErr
	}
	return f.total, nil
}

func (f *fakeSysEventsStore) ListGitHubRateLimits(_ context.Context) ([]metrics.GitHubRateLimit, error) {
	return f.rateLimits, nil
}

func (f *fakeSysEventsStore) SummarizeGitHubAPICalls(_ context.Context, since, until time.Time) ([]metrics.GitHubAPICallStat, error) {
	f.gotSince = since
	f.gotUntil = until
	return f.apiCalls, nil
}

func newSysEventsHandler(api *SysEventsAPI) http.Handler {
	return Routes(staticStub(), nil, nil, nil, nil, api, nil, nil, nil, nil, nil, nil, nil, nil)
}

func TestSysEventsAPI_ListEmpty(t *testing.T) {
	h := newSysEventsHandler(&SysEventsAPI{Store: nil})
	req := httptest.NewRequest(http.MethodGet, "/api/sys-events", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, float64(0), body["total"])
	data, ok := body["data"].([]any)
	require.True(t, ok)
	assert.Empty(t, data)
}

func TestSysEventsAPI_ListRows(t *testing.T) {
	num := int64(42)
	store := &fakeSysEventsStore{
		total: 1,
		rows: []metrics.SysEvent{
			{
				ID:           1,
				Ts:           "2026-05-19T10:00:00Z",
				Op:           "projects.UpdateStatus",
				Phase:        "ok",
				OpID:         "uuid-1",
				Scope:        "issue",
				TargetRepo:   "owner/repo",
				TargetNumber: &num,
				DurationMs:   120,
				Level:        "INFO",
				Error:        "",
				Attrs:        "{}",
			},
		},
	}
	h := newSysEventsHandler(&SysEventsAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/sys-events", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data  []SysEventRow `json:"data"`
		Total int64         `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, int64(1), body.Total)
	require.Len(t, body.Data, 1)
	assert.Equal(t, "projects.UpdateStatus", body.Data[0].Op)
	assert.Equal(t, int64(42), *body.Data[0].TargetNumber)
}

func TestSysEventsAPI_InvalidLimit(t *testing.T) {
	h := newSysEventsHandler(&SysEventsAPI{Store: &fakeSysEventsStore{}})
	req := httptest.NewRequest(http.MethodGet, "/api/sys-events?limit=bad", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestSysEventsAPI_StoreError(t *testing.T) {
	store := &fakeSysEventsStore{listErr: assert.AnError}
	h := newSysEventsHandler(&SysEventsAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/sys-events", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestSysEventsAPI_SummaryNilStore(t *testing.T) {
	h := newSysEventsHandler(&SysEventsAPI{Store: nil})
	req := httptest.NewRequest(http.MethodGet, "/api/sys-events/summary", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, time.Hour.String(), body["window"])
	rl, ok := body["rate_limit"].([]any)
	require.True(t, ok)
	assert.Empty(t, rl)
	ac, ok := body["api_calls"].([]any)
	require.True(t, ok)
	assert.Empty(t, ac)
}

func TestSysEventsAPI_SummaryWithData(t *testing.T) {
	store := &fakeSysEventsStore{
		rateLimits: []metrics.GitHubRateLimit{
			{Resource: "graphql", Limit: 5000, Remaining: 4523, ResetAt: "2026-05-19T11:00:00Z", ObservedAt: "2026-05-19T10:22:00Z"},
		},
		apiCalls: []metrics.GitHubAPICallStat{
			{Op: "projects.FetchItems", Count: 134, ErrorCount: 0},
			{Op: "projects.UpdateStatus", Count: 42, ErrorCount: 1},
		},
	}
	h := newSysEventsHandler(&SysEventsAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/sys-events/summary?window=1h", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Window    string           `json:"window"`
		RateLimit []rateLimitRow   `json:"rate_limit"`
		APICalls  []apiCallStatRow `json:"api_calls"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, time.Hour.String(), body.Window)
	require.Len(t, body.RateLimit, 1)
	assert.Equal(t, "graphql", body.RateLimit[0].Resource)
	assert.Equal(t, 4523, body.RateLimit[0].Remaining)
	require.Len(t, body.APICalls, 2)
	assert.Equal(t, "projects.FetchItems", body.APICalls[0].Op)
	assert.Equal(t, int64(134), body.APICalls[0].Count)
	assert.Equal(t, int64(1), body.APICalls[1].ErrorCount)
	// window= path → until should be zero (no upper bound).
	assert.True(t, store.gotUntil.IsZero(), "window= path should not set until")
	assert.False(t, store.gotSince.IsZero(), "window= path should set since")
}

func TestSysEventsAPI_SummaryFromTo(t *testing.T) {
	store := &fakeSysEventsStore{
		apiCalls: []metrics.GitHubAPICallStat{
			{Op: "projects.FetchItems", Count: 7, ErrorCount: 0},
		},
	}
	h := newSysEventsHandler(&SysEventsAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet,
		"/api/sys-events/summary?from=2026-05-01T00:00:00Z&to=2026-05-08T00:00:00Z", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Window string `json:"window"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "2026-05-01T00:00:00Z..2026-05-08T00:00:00Z", body.Window)
	wantSince, _ := time.Parse(time.RFC3339, "2026-05-01T00:00:00Z")
	wantUntil, _ := time.Parse(time.RFC3339, "2026-05-08T00:00:00Z")
	assert.True(t, store.gotSince.Equal(wantSince), "since=%v want=%v", store.gotSince, wantSince)
	assert.True(t, store.gotUntil.Equal(wantUntil), "until=%v want=%v", store.gotUntil, wantUntil)
}

func TestSysEventsAPI_SummaryFromOnly(t *testing.T) {
	h := newSysEventsHandler(&SysEventsAPI{Store: &fakeSysEventsStore{}})
	req := httptest.NewRequest(http.MethodGet,
		"/api/sys-events/summary?from=2026-05-01T00:00:00Z", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestSysEventsAPI_SummaryToOnly(t *testing.T) {
	h := newSysEventsHandler(&SysEventsAPI{Store: &fakeSysEventsStore{}})
	req := httptest.NewRequest(http.MethodGet,
		"/api/sys-events/summary?to=2026-05-01T00:00:00Z", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestSysEventsAPI_SummaryFromToInvalidFormat(t *testing.T) {
	h := newSysEventsHandler(&SysEventsAPI{Store: &fakeSysEventsStore{}})
	req := httptest.NewRequest(http.MethodGet,
		"/api/sys-events/summary?from=bad&to=2026-05-01T00:00:00Z", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}
