package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

// seedStore builds a writable Store, inserts rows, closes it, then returns a
// fresh read-only handle. This mirrors how the production server opens the
// DB after the daemon has written to it.
func seedStore(t *testing.T, rows []metrics.Row) *metrics.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "metrics.db")
	w, err := metrics.Open(path)
	require.NoError(t, err)
	for i := range rows {
		require.NoError(t, w.Insert(context.Background(), rows[i]))
	}
	require.NoError(t, w.Close())
	ro, err := metrics.OpenReadOnly(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ro.Close() })
	return ro
}

func newRow(itemID, repo, kind, model, startedAt string, in, out int64) metrics.Row {
	return metrics.Row{
		ItemID:       itemID,
		IssueURL:     "https://github.com/" + repo + "/issues/1",
		Repo:         repo,
		IssueKind:    kind,
		Model:        model,
		InputTokens:  in,
		OutputTokens: out,
		CacheRead:    0,
		CacheWrite:   0,
		DurationSec:  60,
		ExitCode:     0,
		Status:       "In review",
		StartedAt:    startedAt,
		FinishedAt:   startedAt,
	}
}

func mustGET(t *testing.T, h http.Handler, url string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, url, http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &m))
	return m
}

func TestList_NilStore_Returns200EmptyArray(t *testing.T) {
	// DoD: "DB が存在しない / 空の場合に 200 + 空配列を返す"
	api := &MetricsAPI{Store: nil, LogsDir: ""}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics?limit=10")
	assert.Equal(t, http.StatusOK, rec.Code)

	body := decode(t, rec)
	data, ok := body["data"].([]any)
	require.True(t, ok, "data must be an array: %v", body)
	assert.Empty(t, data)

	meta, ok := body["meta"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(0), meta["total"])
	assert.Equal(t, float64(10), meta["limit"])
}

func TestList_Limit10_ReturnsRecent10(t *testing.T) {
	// DoD: "GET /api/metrics?limit=10 が直近 10 件を返すことが確認できる"
	rows := make([]metrics.Row, 0, 15)
	for i := 0; i < 15; i++ {
		// minute granularity guarantees DESC determinism
		ts := time.Date(2025, 5, 4, 10, i, 0, 0, time.UTC).Format(time.RFC3339)
		rows = append(rows, newRow(
			"item-"+string(rune('a'+i)), "owner/repo", "feat", "claude-sonnet-4-6", ts, int64(100*(i+1)), 50,
		))
	}
	api := &MetricsAPI{Store: seedStore(t, rows)}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics?limit=10")
	assert.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	assert.Len(t, data, 10)

	// Most-recent first: item-o (i=14) then item-n …
	first := data[0].(map[string]any)
	assert.Equal(t, "item-o", first["item_id"])

	meta := body["meta"].(map[string]any)
	assert.Equal(t, float64(15), meta["total"])
	assert.Equal(t, float64(10), meta["limit"])
	assert.Equal(t, float64(0), meta["offset"])
}

func TestList_FiltersAppliedToWhere(t *testing.T) {
	// DoD: "フィルタ（repo/issue_kind/model/日付レンジ）が正しく WHERE 句に
	// 反映されるテストが PASS する"
	rows := []metrics.Row{
		newRow("a", "owner/x", "feat", "claude-sonnet-4-6", "2025-04-30T10:00:00Z", 100, 0),
		newRow("b", "owner/x", "fix", "claude-sonnet-4-6", "2025-05-04T10:00:00Z", 200, 0),
		newRow("c", "owner/y", "feat", "claude-opus-4-7", "2025-05-05T10:00:00Z", 300, 0),
	}
	api := &MetricsAPI{Store: seedStore(t, rows)}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	cases := []struct {
		name, q string
		wantIDs []string
	}{
		{"repo", "repo=owner/x", []string{"b", "a"}},
		{"issue_kind", "issue_kind=feat", []string{"c", "a"}},
		{"model", "model=claude-opus-4-7", []string{"c"}},
		{"from", "from=2025-05-01T00:00:00Z", []string{"c", "b"}},
		{"to", "to=2025-05-05T00:00:00Z", []string{"b", "a"}},
		{"range", "from=2025-05-01T00:00:00Z&to=2025-05-05T00:00:00Z", []string{"b"}},
		{"combined", "repo=owner/x&issue_kind=feat", []string{"a"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := mustGET(t, h, "/api/metrics?"+c.q)
			require.Equal(t, http.StatusOK, rec.Code)
			body := decode(t, rec)
			data := body["data"].([]any)
			require.Len(t, data, len(c.wantIDs))
			for i, want := range c.wantIDs {
				assert.Equal(t, want, data[i].(map[string]any)["item_id"], "idx %d", i)
			}
		})
	}
}

func TestList_InvalidLimit_Returns400(t *testing.T) {
	api := &MetricsAPI{Store: seedStore(t, nil)}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics?limit=abc")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	body := decode(t, rec)
	errObj, ok := body["error"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "INVALID_PARAM", errObj["code"])
}

func TestList_InvalidFrom_Returns400(t *testing.T) {
	api := &MetricsAPI{Store: seedStore(t, nil)}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics?from=not-a-time")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestList_LimitClampedToMax(t *testing.T) {
	api := &MetricsAPI{Store: seedStore(t, nil)}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics?limit=99999")
	assert.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	meta := body["meta"].(map[string]any)
	assert.Equal(t, float64(maxListLimit), meta["limit"])
}

func TestAggregate_GroupByDay_SumsTokens(t *testing.T) {
	// DoD: "GET /api/metrics/aggregate?groupBy=day&from=...&to=... が日別
	// input/output/cache の合算を返すテストが PASS する"
	r1 := newRow("a", "owner/r", "feat", "claude-sonnet-4-6", "2025-05-04T08:00:00Z", 1000, 500)
	r1.CacheRead = 100
	r1.CacheWrite = 50
	r2 := newRow("b", "owner/r", "fix", "claude-sonnet-4-6", "2025-05-04T09:00:00Z", 200, 100)
	r3 := newRow("c", "owner/r", "feat", "claude-sonnet-4-6", "2025-05-05T10:00:00Z", 300, 150)
	r3.CacheRead = 10
	api := &MetricsAPI{Store: seedStore(t, []metrics.Row{r1, r2, r3})}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics/aggregate?groupBy=day&from=2025-05-01T00:00:00Z&to=2025-06-01T00:00:00Z")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	require.Len(t, data, 2)

	day1 := data[0].(map[string]any)
	assert.Equal(t, "2025-05-04", day1["key"])
	assert.Equal(t, float64(2), day1["runs"])
	assert.Equal(t, float64(1200), day1["input_tokens"])
	assert.Equal(t, float64(600), day1["output_tokens"])
	assert.Equal(t, float64(100), day1["cache_read"])
	assert.Equal(t, float64(50), day1["cache_write"])

	day2 := data[1].(map[string]any)
	assert.Equal(t, "2025-05-05", day2["key"])
	assert.Equal(t, float64(1), day2["runs"])
	assert.Equal(t, float64(300), day2["input_tokens"])

	meta := body["meta"].(map[string]any)
	assert.Equal(t, "day", meta["groupBy"])
}

func TestAggregate_InvalidGroupBy_Returns400(t *testing.T) {
	api := &MetricsAPI{Store: seedStore(t, nil)}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/aggregate?groupBy=year")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestAggregate_NilStore_Returns200Empty(t *testing.T) {
	api := &MetricsAPI{Store: nil}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/aggregate?groupBy=day")
	assert.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	assert.Empty(t, data)
}

func TestDetail_ReturnsRowAndLogFile(t *testing.T) {
	logsDir := t.TempDir()
	logPath := filepath.Join(logsDir, "item1-1700000000.log")
	require.NoError(t, os.WriteFile(logPath, []byte("hello"), 0o644))

	rows := []metrics.Row{newRow("item1", "owner/r", "feat", "claude-sonnet-4-6", "2025-05-04T10:00:00Z", 100, 50)}
	api := &MetricsAPI{Store: seedStore(t, rows), LogsDir: logsDir}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics/item1")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].(map[string]any)
	assert.Equal(t, "item1", data["item_id"])
	assert.Equal(t, float64(100), data["input_tokens"])
	assert.Equal(t, logPath, data["log_file"])
}

func TestDetail_LogMissing_LogFileNull(t *testing.T) {
	rows := []metrics.Row{newRow("item1", "owner/r", "feat", "claude-sonnet-4-6", "2025-05-04T10:00:00Z", 100, 50)}
	api := &MetricsAPI{Store: seedStore(t, rows), LogsDir: t.TempDir()}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics/item1")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].(map[string]any)
	// json.Unmarshal turns null into Go nil; key still present.
	assert.Nil(t, data["log_file"])
}

func TestDetail_NotFound_Returns404(t *testing.T) {
	api := &MetricsAPI{Store: seedStore(t, nil)}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/absent")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	body := decode(t, rec)
	errObj := body["error"].(map[string]any)
	assert.Equal(t, "NOT_FOUND", errObj["code"])
}

func TestDetail_NilStore_Returns404(t *testing.T) {
	api := &MetricsAPI{Store: nil}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/anything")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestAggregateBeats_DetailRoute(t *testing.T) {
	// Both /api/metrics/aggregate and /api/metrics/:item_id are registered;
	// gin's tree must route the static segment to aggregate, not treat
	// "aggregate" as an item_id.
	api := &MetricsAPI{Store: seedStore(t, nil)}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics/aggregate?groupBy=day")
	assert.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	// detail endpoint would have wrapped data as object, not array.
	_, ok := body["data"].([]any)
	assert.True(t, ok, "aggregate must return data as an array")

	// Sanity check the dynamic route still works for non-"aggregate" ids.
	rec = mustGET(t, h, "/api/metrics/xyz")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestDetail_PicksLatestLogByMtime(t *testing.T) {
	logsDir := t.TempDir()
	older := filepath.Join(logsDir, "item1-1700000000.log")
	newer := filepath.Join(logsDir, "item1-1700001000.log")
	require.NoError(t, os.WriteFile(older, []byte("old"), 0o644))
	require.NoError(t, os.WriteFile(newer, []byte("new"), 0o644))
	// Force mtime ordering.
	past := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(older, past, past))

	rows := []metrics.Row{newRow("item1", "owner/r", "feat", "claude-sonnet-4-6", "2025-05-04T10:00:00Z", 1, 1)}
	api := &MetricsAPI{Store: seedStore(t, rows), LogsDir: logsDir}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics/item1")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].(map[string]any)
	assert.Equal(t, newer, data["log_file"])
}

func TestDetail_IgnoresProxyAndDebug(t *testing.T) {
	logsDir := t.TempDir()
	main := filepath.Join(logsDir, "item1-1700000000.log")
	proxy := filepath.Join(logsDir, "item1-1700001000-proxy.log")
	debug := filepath.Join(logsDir, "item1-1700001000-debug.txt")
	require.NoError(t, os.WriteFile(main, []byte("main"), 0o644))
	require.NoError(t, os.WriteFile(proxy, []byte("proxy"), 0o644))
	require.NoError(t, os.WriteFile(debug, []byte("debug"), 0o644))

	rows := []metrics.Row{newRow("item1", "owner/r", "feat", "claude-sonnet-4-6", "2025-05-04T10:00:00Z", 1, 1)}
	api := &MetricsAPI{Store: seedStore(t, rows), LogsDir: logsDir}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/metrics/item1")
	body := decode(t, rec)
	data := body["data"].(map[string]any)
	got, _ := data["log_file"].(string)
	if !strings.HasSuffix(got, "1700000000.log") {
		t.Errorf("log_file = %q, want main log file", got)
	}
}
