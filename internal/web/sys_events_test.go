package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

type fakeSysEventsStore struct {
	rows    []metrics.SysEvent
	total   int64
	listErr error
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

func newSysEventsHandler(api *SysEventsAPI) http.Handler {
	return Routes(staticStub(), nil, nil, nil, nil, api, nil)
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
