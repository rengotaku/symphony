package web

import (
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

// historySetup builds a RunsAPI rooted in t.TempDir() so the history
// scanner sees a clean logs layout. Mirrors runsSetup but without the
// run-dir / active-window plumbing (history doesn't use them).
func historySetup(t *testing.T) (api *RunsAPI, logsDir, botDir string) {
	t.Helper()
	root := t.TempDir()
	logsDir = filepath.Join(root, "logs")
	botDir = filepath.Join(logsDir, "bot")
	require.NoError(t, os.MkdirAll(logsDir, 0o700))
	require.NoError(t, os.MkdirAll(botDir, 0o700))
	api = &RunsAPI{
		RunDir:  filepath.Join(root, "run"),
		LogsDir: logsDir,
		Now:     time.Now,
	}
	return api, logsDir, botDir
}

// writeHistoryFlowLog creates a flow-style log at <logsDir>/<id>.log.
// mtime drives the EndedAt column; size drives LogSize.
func writeHistoryFlowLog(t *testing.T, logsDir, id, body string, mtime time.Time) {
	t.Helper()
	p := filepath.Join(logsDir, id+".log")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	require.NoError(t, os.Chtimes(p, mtime, mtime))
}

// writeHistoryBotLog creates a bot-style log at <logsDir>/bot/<id>.log.
func writeHistoryBotLog(t *testing.T, botDir, id, body string, mtime time.Time) {
	t.Helper()
	p := filepath.Join(botDir, id+".log")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	require.NoError(t, os.Chtimes(p, mtime, mtime))
}

func TestHistory_List_Empty_NoLogsDir(t *testing.T) {
	api := &RunsAPI{LogsDir: filepath.Join(t.TempDir(), "absent"), Now: time.Now}
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data, ok := body["data"].([]any)
	require.True(t, ok)
	assert.Empty(t, data)
}

func TestHistory_List_FlowAndBot_SortedByEndedDesc(t *testing.T) {
	api, logsDir, botDir := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_aaa-1778444000", "old\n", t0)
	writeHistoryFlowLog(t, logsDir, "PVTI_bbb-1778444600", "newer\n", t0.Add(10*time.Minute))
	writeHistoryBotLog(t, botDir, "rengotaku_symphony_42-1778444500", "bot reply\n", t0.Add(5*time.Minute))

	// Proxy / events siblings must NOT show up as their own rows.
	require.NoError(t, os.WriteFile(filepath.Join(logsDir, "PVTI_aaa-1778444000-proxy.log"), []byte("p"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(logsDir, "PVTI_aaa-1778444000-events.jsonl"), []byte("{}\n"), 0o600))

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	rows := body["data"].([]any)
	require.Len(t, rows, 3)

	// started_at is derived from the trailing unix segment → newest first.
	got := []string{
		rows[0].(map[string]any)["id"].(string),
		rows[1].(map[string]any)["id"].(string),
		rows[2].(map[string]any)["id"].(string),
	}
	assert.Equal(t, []string{
		"PVTI_bbb-1778444600",
		"rengotaku_symphony_42-1778444500",
		"PVTI_aaa-1778444000",
	}, got)

	first := rows[0].(map[string]any)
	assert.Equal(t, "flow", first["kind"])
	assert.Equal(t, "PVTI_bbb", first["source"])
	bot := rows[1].(map[string]any)
	assert.Equal(t, "bot", bot["kind"])
	assert.Equal(t, "rengotaku/symphony#42", bot["source"])
	assert.True(t, rows[2].(map[string]any)["has_events"].(bool), "events.jsonl sibling must set has_events")
}

// TestHistory_List_SortByEndedAtOverStartedAt verifies that the list
// sort uses EndedAt (= log mtime) — not StartedAt (parsed from the
// filename) — when the two diverge. A long-running flow whose log file
// keeps getting appended to should appear above a more recently
// *started* run that has not produced new output. Mirrors the Issues
// "最終アクション順" change (#171).
func TestHistory_List_SortByEndedAtOverStartedAt(t *testing.T) {
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)

	// older started_at (unix 1778444000) but newest mtime → should be #1
	writeHistoryFlowLog(t, logsDir, "PVTI_old_start-1778444000", "x\n", t0.Add(30*time.Minute))
	// newer started_at (unix 1778445000) but oldest mtime → should be #2
	writeHistoryFlowLog(t, logsDir, "PVTI_new_start-1778445000", "x\n", t0)

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 2)
	assert.Equal(t, "PVTI_old_start-1778444000", rows[0].(map[string]any)["id"])
	assert.Equal(t, "PVTI_new_start-1778445000", rows[1].(map[string]any)["id"])
}

func TestHistory_List_KindFilter(t *testing.T) {
	api, logsDir, botDir := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_aaa-1778444000", "", t0)
	writeHistoryBotLog(t, botDir, "rengotaku_symphony_42-1778444500", "", t0)

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history?kind=bot")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 1)
	assert.Equal(t, "bot", rows[0].(map[string]any)["kind"])

	rec = mustGET(t, h, "/api/runs/history?kind=flow")
	require.Equal(t, http.StatusOK, rec.Code)
	rows = decode(t, rec)["data"].([]any)
	require.Len(t, rows, 1)
	assert.Equal(t, "flow", rows[0].(map[string]any)["kind"])

	rec = mustGET(t, h, "/api/runs/history?kind=bogus")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestHistory_List_RepoSubstringFilter(t *testing.T) {
	api, _, botDir := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	writeHistoryBotLog(t, botDir, "rengotaku_symphony_42-1778444500", "", t0)
	writeHistoryBotLog(t, botDir, "rengotaku_wt_17-1778444600", "", t0)

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history?repo=symphony")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 1)
	assert.Equal(t, "rengotaku_symphony_42-1778444500", rows[0].(map[string]any)["id"])
}

func TestHistory_List_PaginationViaLimitOffset(t *testing.T) {
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		id := "PVTI_aaa-" + jsonInt(1778444000+int64(i))
		writeHistoryFlowLog(t, logsDir, id, "", t0)
	}
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history?limit=2")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	rows := body["data"].([]any)
	assert.Len(t, rows, 2)
	meta := body["meta"].(map[string]any)
	assert.Equal(t, float64(5), meta["total"])

	rec = mustGET(t, h, "/api/runs/history?limit=2&offset=4")
	rows = decode(t, rec)["data"].([]any)
	assert.Len(t, rows, 1)

	rec = mustGET(t, h, "/api/runs/history?limit=2&offset=20")
	rows = decode(t, rec)["data"].([]any)
	assert.Empty(t, rows)
}

func TestHistory_Log_FullBody(t *testing.T) {
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_aaa-1778444000", "hello world\n", t0)

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history/PVTI_aaa-1778444000/log")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/plain; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "hello world\n", rec.Body.String())
}

func TestHistory_Log_RangeSuffix(t *testing.T) {
	api, _, botDir := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	body := strings.Repeat("a", 1000) + "TAIL_MARKER"
	writeHistoryBotLog(t, botDir, "rengotaku_symphony_42-1778444500", body, t0)

	req := httptest.NewRequest(http.MethodGet, "/api/runs/history/rengotaku_symphony_42-1778444500/log", http.NoBody)
	req.Header.Set("Range", "bytes=-12")
	rec := httptest.NewRecorder()
	Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(rec, req)
	require.Equal(t, http.StatusPartialContent, rec.Code)
	last12 := body[len(body)-12:]
	assert.Equal(t, last12, rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Range"), "/")
}

func TestHistory_Log_NotFound(t *testing.T) {
	api, _, _ := historySetup(t)
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history/PVTI_missing-1/log")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestHistory_Log_PathTraversalRejected(t *testing.T) {
	api, logsDir, _ := historySetup(t)
	// Plant a secret outside logsDir.
	parent := filepath.Dir(logsDir)
	secret := filepath.Join(parent, "secret.log")
	require.NoError(t, os.WriteFile(secret, []byte("top secret"), 0o600))

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	// `..%2F…` must not surface the secret regardless of how gin's
	// router handles the percent-encoded slash: either the request
	// routes to /api/runs/history/secret/log (404 NoRoute), or the
	// id pattern rejects the `..` segment (400). The single contract
	// the test pins is "secret content never reaches the response".
	for _, attempt := range []string{
		"/api/runs/history/..%2Fsecret/log",
		"/api/runs/history/" + "..%2F..%2Fsecret/log",
		"/api/runs/history/..%2F..%2F..%2Fetc%2Fpasswd/log",
	} {
		rec := mustGET(t, h, attempt)
		assert.NotContains(t, rec.Body.String(), "top secret", "url=%s", attempt)
	}
}

func TestHistory_Events_MasksTokens(t *testing.T) {
	api, _, botDir := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	writeHistoryBotLog(t, botDir, "rengotaku_symphony_42-1778444500", "", t0)
	events := filepath.Join(botDir, "rengotaku_symphony_42-1778444500-events.jsonl")
	line := `{"tool":"Bash","tool_response":"ghs_abcdefghijklmnopqrstuvwxyz0123 bearer Authorization: Bearer abc.def.ghi"}` + "\n"
	require.NoError(t, os.WriteFile(events, []byte(line), 0o600))

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history/rengotaku_symphony_42-1778444500/events")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.NotContains(t, body, "ghs_abcdefghijklmnopqrstuvwxyz0123")
	assert.NotContains(t, body, "Bearer abc.def.ghi")
	assert.Contains(t, body, "REDACTED")
}

func TestHistory_Events_NotFound(t *testing.T) {
	api, _, _ := historySetup(t)
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history/PVTI_missing-1/events")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestWorktreeBasename(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/home/u/.symphony/symphony/symphony--feat-issue-9-abc123", "symphony--feat-issue-9-abc123"},
		{"/home/u/.symphony/symphony/symphony--feat-issue-9-abc123/", "symphony--feat-issue-9-abc123"},
		{"symphony--feat-issue-9-abc123", "symphony--feat-issue-9-abc123"},
		{"", ""},
		{"/", ""},
		{"\\\\host\\share\\worktree", "worktree"},
		{"C:\\Users\\user\\worktrees\\repo--feat-1-abc", "repo--feat-1-abc"},
	}
	for _, c := range cases {
		got := worktreeBasename(c.in)
		if got != c.want {
			t.Errorf("worktreeBasename(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSourceFromID_WithWorktreePath(t *testing.T) {
	cases := []struct {
		id           string
		kind         string
		worktreePath string
		want         string
	}{
		// flow + hit → basename
		{"PVTI_aaa-1778444000", "flow", "/home/u/.symphony/symphony/symphony--feat-issue-9-abc123", "symphony--feat-issue-9-abc123"},
		// flow + empty path → stem fallback
		{"PVTI_aaa-1778444000", "flow", "", "PVTI_aaa"},
		// flow + path without separator → path itself
		{"PVTI_aaa-1778444000", "flow", "symphony--feat-issue-9-abc123", "symphony--feat-issue-9-abc123"},
		// bot → owner/repo#num (worktreePath ignored)
		{"rengotaku_symphony_42-1778444500", "bot", "/some/path", "rengotaku/symphony#42"},
		// bot → stem when ambiguous
		{"rengotaku_42-1778444500", "bot", "", "rengotaku_42"},
	}
	for _, c := range cases {
		got := sourceFromID(c.id, c.kind, c.worktreePath)
		if got != c.want {
			t.Errorf("sourceFromID(%q, %q, %q) = %q, want %q", c.id, c.kind, c.worktreePath, got, c.want)
		}
	}
}

// openMemoryMetricsStore opens a metrics store backed by an in-memory SQLite DB.
func openMemoryMetricsStore(t *testing.T) *metrics.Store {
	t.Helper()
	s, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// seedMetricsWorktreePath inserts a minimal metrics row for the given item_id
// and worktree_path into s.
func seedMetricsWorktreePath(t *testing.T, s *metrics.Store, itemID, worktreePath string) {
	t.Helper()
	err := s.Insert(t.Context(), metrics.Row{
		ItemID:       itemID,
		IssueURL:     "https://github.com/owner/repo/issues/1",
		Repo:         "owner/repo",
		IssueKind:    "feat",
		Model:        "claude-sonnet-4-6",
		Status:       "success",
		StartedAt:    "2026-05-01T10:00:00Z",
		FinishedAt:   "2026-05-01T10:01:00Z",
		WorktreePath: worktreePath,
	})
	require.NoError(t, err)
}

func TestHistory_List_FlowSource_WorktreePath(t *testing.T) {
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_xxx-1778444000", "log\n", t0)

	ms := openMemoryMetricsStore(t)
	seedMetricsWorktreePath(t, ms, "PVTI_xxx", "/home/u/.symphony/symphony/symphony--feat-issue-9-abc123")
	api.Metrics = ms

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 1)
	assert.Equal(t, "symphony--feat-issue-9-abc123", rows[0].(map[string]any)["source"])
}

func TestHistory_List_FlowSource_MetricsMiss(t *testing.T) {
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_yyy-1778444000", "log\n", t0)

	ms := openMemoryMetricsStore(t)
	// seed a different item_id, so PVTI_yyy has no match
	seedMetricsWorktreePath(t, ms, "PVTI_other", "/home/u/.symphony/symphony/symphony--feat-issue-9-abc123")
	api.Metrics = ms

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 1)
	assert.Equal(t, "PVTI_yyy", rows[0].(map[string]any)["source"], "should fall back to stem when no metrics row")
}

func TestHistory_List_FlowSource_MetricsNil(t *testing.T) {
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_zzz-1778444000", "log\n", t0)
	// api.Metrics stays nil

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 1)
	assert.Equal(t, "PVTI_zzz", rows[0].(map[string]any)["source"], "nil metrics should fall back to stem")
}

func TestHistory_List_AttemptField_InResponse(t *testing.T) {
	// Both attempt=1 (no suffix) and attempt=2 (_attempt-2) rows must include
	// the attempt and item_id fields in the response.
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_abc-1778444000", "log\n", t0)
	writeHistoryFlowLog(t, logsDir, "PVTI_abc_attempt-2-1778444100", "log\n", t0.Add(100*time.Second))

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 2)

	// Sorted newest first by default; attempt-2 is at t0+100s so it comes first.
	r2 := rows[0].(map[string]any)
	assert.Equal(t, "PVTI_abc_attempt-2-1778444100", r2["id"])
	assert.Equal(t, "PVTI_abc", r2["item_id"])
	assert.Equal(t, float64(2), r2["attempt"])

	r1 := rows[1].(map[string]any)
	assert.Equal(t, "PVTI_abc-1778444000", r1["id"])
	assert.Equal(t, "PVTI_abc", r1["item_id"])
	assert.Equal(t, float64(1), r1["attempt"])
}

func TestHistory_List_GroupByItem_Sort(t *testing.T) {
	// group_by=item sorts by (itemID ASC, startedAt DESC) so attempts of the
	// same item are grouped together; newest attempt comes first within the group.
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_xyz-1778444000", "log\n", t0)
	writeHistoryFlowLog(t, logsDir, "PVTI_abc-1778444050", "log\n", t0.Add(50*time.Second))
	writeHistoryFlowLog(t, logsDir, "PVTI_abc_attempt-2-1778444100", "log\n", t0.Add(100*time.Second))

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history?group_by=item")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 3)

	// Expect: PVTI_abc attempt-2 (newest within group), PVTI_abc attempt-1, then PVTI_xyz.
	assert.Equal(t, "PVTI_abc_attempt-2-1778444100", rows[0].(map[string]any)["id"])
	assert.Equal(t, "PVTI_abc-1778444050", rows[1].(map[string]any)["id"])
	assert.Equal(t, "PVTI_xyz-1778444000", rows[2].(map[string]any)["id"])
}

func TestHistory_List_GroupByItem_MultipleItems(t *testing.T) {
	// With three items interleaved by time, group_by=item clusters same-itemID rows.
	api, logsDir, _ := historySetup(t)
	t0 := time.Date(2026, 5, 13, 7, 0, 0, 0, time.UTC)
	writeHistoryFlowLog(t, logsDir, "PVTI_aaa-1778444010", "log\n", t0.Add(10*time.Second))
	writeHistoryFlowLog(t, logsDir, "PVTI_bbb-1778444020", "log\n", t0.Add(20*time.Second))
	writeHistoryFlowLog(t, logsDir, "PVTI_aaa_attempt-2-1778444030", "log\n", t0.Add(30*time.Second))
	writeHistoryFlowLog(t, logsDir, "PVTI_bbb_attempt-2-1778444040", "log\n", t0.Add(40*time.Second))

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/history?group_by=item")
	require.Equal(t, http.StatusOK, rec.Code)
	rows := decode(t, rec)["data"].([]any)
	require.Len(t, rows, 4)

	ids := []string{
		rows[0].(map[string]any)["id"].(string),
		rows[1].(map[string]any)["id"].(string),
		rows[2].(map[string]any)["id"].(string),
		rows[3].(map[string]any)["id"].(string),
	}
	// PVTI_aaa group (newest first), then PVTI_bbb group (newest first).
	assert.Equal(t, []string{
		"PVTI_aaa_attempt-2-1778444030",
		"PVTI_aaa-1778444010",
		"PVTI_bbb_attempt-2-1778444040",
		"PVTI_bbb-1778444020",
	}, ids)
}

// jsonInt is a tiny helper used only by the pagination test; keeps
// the test free of fmt imports for one call.
func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
