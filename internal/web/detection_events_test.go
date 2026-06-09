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

type fakeDetectionStore struct {
	rows    []metrics.DetectionEvent
	total   int64
	listErr error
}

func (f *fakeDetectionStore) ListDetectionEvents(_ context.Context, _ metrics.DetectionEventsFilter) ([]metrics.DetectionEvent, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.rows, nil
}

func (f *fakeDetectionStore) CountDetectionEvents(_ context.Context, _ metrics.DetectionEventsFilter) (int64, error) {
	if f.listErr != nil {
		return 0, f.listErr
	}
	return f.total, nil
}

// capturingDetectionStore records the last filter passed to ListDetectionEvents.
type capturingDetectionStore struct {
	fakeDetectionStore
	lastFilter metrics.DetectionEventsFilter
}

func (s *capturingDetectionStore) ListDetectionEvents(ctx context.Context, f metrics.DetectionEventsFilter) ([]metrics.DetectionEvent, error) {
	s.lastFilter = f
	return s.fakeDetectionStore.ListDetectionEvents(ctx, f)
}

func (s *capturingDetectionStore) CountDetectionEvents(ctx context.Context, f metrics.DetectionEventsFilter) (int64, error) {
	return s.fakeDetectionStore.CountDetectionEvents(ctx, f)
}

func newDetectionEventsHandler(api *DetectionEventsAPI) http.Handler {
	return Routes(staticStub(), nil, nil, nil, nil, nil, nil, api, nil, nil, nil, nil, nil, nil)
}

func TestDetectionEventsAPI_ListEmpty(t *testing.T) {
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: nil})
	req := httptest.NewRequest(http.MethodGet, "/api/detection-events", http.NoBody)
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

func TestDetectionEventsAPI_ListRows(t *testing.T) {
	store := &fakeDetectionStore{
		total: 1,
		rows: []metrics.DetectionEvent{
			{
				ID:              1,
				Kind:            "reaction",
				ThreadKey:       "owner/repo#5",
				ExternalID:      "react-10",
				GithubCreatedAt: "2026-05-24T09:00:00Z",
				DetectedAt:      "2026-05-24T09:00:05Z",
				StartedAt:       "2026-05-24T09:00:06Z",
				CompletedAt:     "2026-05-24T09:00:07Z",
				LagMs:           5000,
				Op:              "issues.FetchReactions",
				Attrs:           `{"content":"rocket","user_login":"alice"}`,
			},
		},
	}
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/detection-events", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data  []DetectionEventRow `json:"data"`
		Total int64               `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, int64(1), body.Total)
	require.Len(t, body.Data, 1)
	row := body.Data[0]
	assert.Equal(t, "reaction", row.Kind)
	assert.Equal(t, "owner/repo#5", row.ThreadKey)
	assert.Equal(t, int64(5000), row.LagMs)
	assert.Equal(t, "issues.FetchReactions", row.Op)
	assert.Equal(t, "2026-05-24T09:00:06Z", row.StartedAt)
	assert.Equal(t, "2026-05-24T09:00:07Z", row.CompletedAt)
}

func TestDetectionEventsAPI_InvalidLimit(t *testing.T) {
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: &fakeDetectionStore{}})
	req := httptest.NewRequest(http.MethodGet, "/api/detection-events?limit=bad", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestDetectionEventsAPI_StoreError(t *testing.T) {
	store := &fakeDetectionStore{listErr: assert.AnError}
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/detection-events", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestDetectionEventsAPI_FilterKind(t *testing.T) {
	store := &fakeDetectionStore{
		total: 0,
		rows:  []metrics.DetectionEvent{},
	}
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/detection-events?kind=reaction", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestDetectionEventsAPI_InvalidMinLagMs(t *testing.T) {
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: &fakeDetectionStore{}})
	req := httptest.NewRequest(http.MethodGet, "/api/detection-events?min_lag_ms=notanumber", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestDetectionEventsAPI_ExcludeNoMention(t *testing.T) {
	store := &capturingDetectionStore{fakeDetectionStore: fakeDetectionStore{total: 0, rows: []metrics.DetectionEvent{}}}
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/detection-events?exclude_no_mention=true", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.True(t, store.lastFilter.ExcludeNoMention, "ExcludeNoMention must be true when exclude_no_mention=true")
}

func TestDetectionEventsAPI_ExcludeNoMentionDefault(t *testing.T) {
	store := &capturingDetectionStore{fakeDetectionStore: fakeDetectionStore{total: 0, rows: []metrics.DetectionEvent{}}}
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/detection-events", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.False(t, store.lastFilter.ExcludeNoMention, "ExcludeNoMention must be false by default")
}

func TestDetectionEventsAPI_SkipReasonIncludedInResponse(t *testing.T) {
	store := &fakeDetectionStore{
		total: 1,
		rows: []metrics.DetectionEvent{
			{
				ID:              2,
				Kind:            "issue_comment",
				ThreadKey:       "owner/repo#1",
				ExternalID:      "comment-77",
				GithubCreatedAt: "2026-05-28T09:00:00Z",
				DetectedAt:      "2026-05-28T09:00:01Z",
				LagMs:           1000,
				Op:              "issues.FetchComments",
				Attrs:           `{"user_login":"alice"}`,
				SkipReason:      "no_mention",
			},
		},
	}
	h := newDetectionEventsHandler(&DetectionEventsAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/detection-events", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data  []DetectionEventRow `json:"data"`
		Total int64               `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 1)
	assert.Equal(t, "no_mention", body.Data[0].SkipReason)
}
