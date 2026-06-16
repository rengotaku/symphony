package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

// itemHistorySetup creates a MetricsAPI backed by a seeded read-only store and
// a temp logs directory. Returns the handler, logsDir, and botDir.
func itemHistorySetup(t *testing.T, rows []metrics.Row) (api *MetricsAPI, logsDir, botDir string) {
	t.Helper()
	store := seedStore(t, rows)
	root := t.TempDir()
	logsDir = filepath.Join(root, "logs")
	botDir = filepath.Join(logsDir, "bot")
	require.NoError(t, os.MkdirAll(logsDir, 0o700))
	require.NoError(t, os.MkdirAll(botDir, 0o700))
	api = &MetricsAPI{Store: store, LogsDir: logsDir}
	return api, logsDir, botDir
}

// writeBotLog creates a bot log file in botDir with the given mtime.
func writeBotLog(t *testing.T, botDir, id string, mtime time.Time) {
	t.Helper()
	p := filepath.Join(botDir, id+".log")
	require.NoError(t, os.WriteFile(p, []byte("bot run\n"), 0o600))
	require.NoError(t, os.Chtimes(p, mtime, mtime))
}

func makeItemRow(itemID, issueURL, startedAt string, attempt int, worktreePath string) metrics.Row {
	return metrics.Row{
		ItemID:       itemID,
		IssueURL:     issueURL,
		Repo:         "owner/repo",
		IssueKind:    "feat",
		Model:        "claude-sonnet-4-6",
		InputTokens:  100,
		OutputTokens: 50,
		DurationSec:  60,
		ExitCode:     0,
		Status:       "In review",
		StartedAt:    startedAt,
		FinishedAt:   startedAt,
		WorktreePath: worktreePath,
		Attempt:      attempt,
	}
}

func TestItemHistory_NilStore_Returns200Empty(t *testing.T) {
	api := &MetricsAPI{Store: nil, LogsDir: ""}
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_aaa/history")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	assert.Empty(t, data)
	meta := body["meta"].(map[string]any)
	assert.Equal(t, float64(0), meta["impl_count"])
	assert.Equal(t, float64(0), meta["qa_count"])
}

func TestItemHistory_NotFound_Returns200Empty(t *testing.T) {
	api, _, _ := itemHistorySetup(t, []metrics.Row{})
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_absent/history")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	assert.Empty(t, body["data"].([]any))
}

func TestItemHistory_ImplOnly_SkipsHeaderRow(t *testing.T) {
	// 3 impl rows → header (row[0]) skipped → 2 in Past Runs response.
	rows := []metrics.Row{
		makeItemRow("PVTI_aaa", "https://github.com/owner/repo/issues/9", "2026-05-01T08:00:00Z", 1, "/wt/a"),
		makeItemRow("PVTI_aaa", "https://github.com/owner/repo/issues/9", "2026-05-01T09:00:00Z", 2, "/wt/a"),
		makeItemRow("PVTI_aaa", "https://github.com/owner/repo/issues/9", "2026-05-01T10:00:00Z", 3, "/wt/a"),
	}
	api, _, _ := itemHistorySetup(t, rows)
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_aaa/history")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	// 3 total rows, header (most-recent attempt=3) skipped → 2 rows.
	require.Len(t, data, 2)
	meta := body["meta"].(map[string]any)
	assert.Equal(t, float64(2), meta["impl_count"])
	assert.Equal(t, float64(0), meta["qa_count"])
	assert.Equal(t, false, meta["truncated"])

	// Rows should be sorted descending: attempt=2 before attempt=1.
	row0 := data[0].(map[string]any)
	assert.Equal(t, "impl", row0["kind"])
	assert.Equal(t, float64(2), row0["attempt"])
	assert.Equal(t, "a", row0["source"])

	row1 := data[1].(map[string]any)
	assert.Equal(t, float64(1), row1["attempt"])
}

func TestItemHistory_QAOnly_FromLogFiles(t *testing.T) {
	// One impl row (header-only), plus a bot log file for the same issue.
	rows := []metrics.Row{
		makeItemRow("PVTI_bbb", "https://github.com/owner/repo/issues/42", "2026-05-01T10:00:00Z", 1, ""),
	}
	api, _, botDir := itemHistorySetup(t, rows)

	t0 := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	writeBotLog(t, botDir, "owner_repo_42-1746090000", t0)

	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_bbb/history")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	require.Len(t, data, 1)
	row := data[0].(map[string]any)
	assert.Equal(t, "qa", row["kind"])
	assert.Equal(t, "log only", row["status"])
	assert.Equal(t, "owner/repo#42", row["source"])
	assert.Equal(t, "owner_repo_42-1746090000", row["run_id"])

	meta := body["meta"].(map[string]any)
	assert.Equal(t, float64(0), meta["impl_count"])
	assert.Equal(t, float64(1), meta["qa_count"])
}

func TestItemHistory_ImplAndQA_MergedDescending(t *testing.T) {
	// 3 impl rows + 2 QA bot logs → 4 total in Past Runs (2 impl + 2 QA),
	// sorted by started_at DESC.
	//
	// 2026-05-01T00:00:00Z = unix 1777593600
	// +07:00:00 = 1777618800 (07:00)
	// +08:00:00 = 1777622400 (08:00)
	// +09:00:00 = 1777626000 (09:00)
	// +10:00:00 = 1777629600 (10:00, header)
	const issueURL = "https://github.com/owner/repo/issues/7"
	rows := []metrics.Row{
		makeItemRow("PVTI_ccc", issueURL, "2026-05-01T06:00:00Z", 1, ""),
		makeItemRow("PVTI_ccc", issueURL, "2026-05-01T08:00:00Z", 2, ""),
		makeItemRow("PVTI_ccc", issueURL, "2026-05-01T10:00:00Z", 3, ""),
	}
	api, _, botDir := itemHistorySetup(t, rows)

	// Bot logs use 2026-era unix timestamps so startedAtFromRunID returns 2026 times.
	t1 := time.Date(2026, 5, 1, 7, 0, 0, 0, time.UTC)     // mtime (EndedAt)
	t2 := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)     // mtime (EndedAt)
	writeBotLog(t, botDir, "owner_repo_7-1777618800", t1) // started_at = 2026-05-01T07:00:00Z
	writeBotLog(t, botDir, "owner_repo_7-1777626000", t2) // started_at = 2026-05-01T09:00:00Z

	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_ccc/history")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	// header (attempt=3, 10:00) skipped → impl[08:00, 06:00] + qa[09:00, 07:00]
	// merged desc: qa-09:00, impl-08:00, qa-07:00, impl-06:00
	require.Len(t, data, 4)
	assert.Equal(t, "qa", data[0].(map[string]any)["kind"])
	assert.Equal(t, "impl", data[1].(map[string]any)["kind"])
	assert.Equal(t, "qa", data[2].(map[string]any)["kind"])
	assert.Equal(t, "impl", data[3].(map[string]any)["kind"])

	meta := body["meta"].(map[string]any)
	assert.Equal(t, float64(2), meta["impl_count"])
	assert.Equal(t, float64(2), meta["qa_count"])
}

func TestItemHistory_SingleImpl_HeaderOnly_EmptyPastRuns(t *testing.T) {
	// Only one impl row → it becomes the header card, Past Runs = empty.
	rows := []metrics.Row{
		makeItemRow("PVTI_ddd", "https://github.com/owner/repo/issues/1", "2026-05-01T10:00:00Z", 1, ""),
	}
	api, _, _ := itemHistorySetup(t, rows)
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_ddd/history")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	assert.Empty(t, body["data"].([]any))
	meta := body["meta"].(map[string]any)
	assert.Equal(t, float64(0), meta["impl_count"])
	assert.Equal(t, false, meta["truncated"])
}

func TestItemHistory_BotLogNotMatchingThread_NotIncluded(t *testing.T) {
	// Bot log for a DIFFERENT issue should not appear.
	rows := []metrics.Row{
		makeItemRow("PVTI_eee", "https://github.com/owner/repo/issues/5", "2026-05-01T10:00:00Z", 1, ""),
	}
	api, _, botDir := itemHistorySetup(t, rows)

	t0 := time.Now()
	writeBotLog(t, botDir, "owner_repo_99-1746090000", t0) // issue #99, not #5

	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_eee/history")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].([]any)
	assert.Empty(t, data) // no QA, and only header impl row (skipped)
}

func TestItemHistory_RunID_ConstructedCorrectly(t *testing.T) {
	// Verify run_id = MakeRunID(itemID, attempt) + "-" + unix(started_at).
	// 2026-05-01T10:00:00Z = unix 1777629600
	// 2026-05-01T11:00:00Z = unix 1777633200
	const startedAt = "2026-05-01T10:00:00Z"
	rows := []metrics.Row{
		makeItemRow("PVTI_fff", "", startedAt, 1, ""),
		makeItemRow("PVTI_fff", "", "2026-05-01T11:00:00Z", 2, ""),
	}
	api, _, _ := itemHistorySetup(t, rows)
	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_fff/history")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].([]any)
	require.Len(t, data, 1) // header=attempt=2 at 11:00 is skipped; attempt=1 at 10:00 is shown
	runID := data[0].(map[string]any)["run_id"].(string)
	// attempt=1 → MakeRunID("PVTI_fff",1) = "PVTI_fff"; unix(2026-05-01T10:00:00Z) = 1777629600
	assert.Equal(t, "PVTI_fff-1777629600", runID)
}

func TestThreadKeyFromIssueURL(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"https://github.com/owner/repo/issues/42", "owner_repo_42"},
		{"https://github.com/rengotaku/symphony/issues/123", "rengotaku_symphony_123"},
		{"https://github.com/owner/repo/issues/", ""}, // no number
		{"https://github.com/owner/repo/pull/1", ""},  // not an issue
		{"http://github.com/owner/repo/issues/1", ""}, // http, not https
		{"", ""},
	}
	for _, tc := range cases {
		got := threadKeyFromIssueURL(tc.url)
		if got != tc.want {
			t.Errorf("threadKeyFromIssueURL(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
}

// Verify no secrets leak: the status field for QA runs should be "log only",
// not any value derived from log file contents.
func TestItemHistory_QAStatus_IsLogOnly(t *testing.T) {
	const issueURL = "https://github.com/owner/repo/issues/3"
	rows := []metrics.Row{
		makeItemRow("PVTI_ggg", issueURL, "2026-05-01T10:00:00Z", 1, ""),
	}
	api, _, botDir := itemHistorySetup(t, rows)
	writeBotLog(t, botDir, "owner_repo_3-1746090000", time.Now())

	h := Routes(staticStub(), api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/metrics/PVTI_ggg/history")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].([]any)
	require.Len(t, data, 1)
	assert.Equal(t, "log only", data[0].(map[string]any)["status"])
	// cause must be absent or empty string — never a secret value.
	cause, _ := data[0].(map[string]any)["cause"].(string)
	assert.Empty(t, cause)
}

// seedStoreDirect is a helper for item-history tests that inserts rows using
// a context-aware Insert call identical to what the daemon would write.
func init() {
	// Compile-time check: *metrics.Store satisfies metricsStore.
	var _ metricsStore = (*metrics.Store)(nil)
	// Also verify ListMetricsByItem is accessible via the interface.
	var _ interface {
		ListMetricsByItem(ctx context.Context, itemID string, limit int) ([]metrics.ItemHistoryRow, error)
	} = (*metrics.Store)(nil)
}
