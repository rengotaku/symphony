package web

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runsSetup builds a RunsAPI rooted in t.TempDir() with a fixed clock so
// the active-window assertions are deterministic.
func runsSetup(t *testing.T, now time.Time) (api *RunsAPI, runDir, logsDir string) {
	t.Helper()
	root := t.TempDir()
	runDir = filepath.Join(root, "run")
	logsDir = filepath.Join(root, "logs")
	require.NoError(t, os.MkdirAll(runDir, 0o700))
	require.NoError(t, os.MkdirAll(logsDir, 0o700))
	api = &RunsAPI{
		RunDir:       runDir,
		LogsDir:      logsDir,
		ActiveWindow: 2 * time.Minute,
		Now:          func() time.Time { return now },
		SSEKeepAlive: 10 * time.Second,
	}
	return api, runDir, logsDir
}

// writeRunFiles creates "<runID>.conf" in runDir and "<runID>.log" in
// logsDir with the given log mtime. The conf body is irrelevant — only
// presence is used by /api/runs.
func writeRunFiles(t *testing.T, runDir, logsDir, runID string, logMTime time.Time, logBody string) {
	t.Helper()
	confPath := filepath.Join(runDir, runID+".conf")
	require.NoError(t, os.WriteFile(confPath, []byte("Port 0\n"), 0o600))
	logPath := filepath.Join(logsDir, runID+".log")
	require.NoError(t, os.WriteFile(logPath, []byte(logBody), 0o600))
	require.NoError(t, os.Chtimes(logPath, logMTime, logMTime))
}

func TestRuns_List_NoRunDir_Returns200Empty(t *testing.T) {
	// Missing RunDir is the daemon-not-run-yet state: 200 + empty array
	// (DoD: "active run が無い場合に /api/runs が空配列を返す").
	api := &RunsAPI{
		RunDir:  filepath.Join(t.TempDir(), "does-not-exist"),
		LogsDir: t.TempDir(),
		Now:     time.Now,
	}
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/runs")
	assert.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data, ok := body["data"].([]any)
	require.True(t, ok)
	assert.Empty(t, data)
}

func TestRuns_List_EmptyRunDir_Returns200Empty(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, _, _ := runsSetup(t, now)
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/runs")
	assert.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	assert.Empty(t, body["data"].([]any))
}

func TestRuns_List_FreshLog_IncludedStaleLog_Excluded(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)

	// Active: log modified 30s ago, within the 2-minute window.
	writeRunFiles(t, runDir, logsDir, "PVTI_abc-1778444770", now.Add(-30*time.Second), "")
	// Stale: log modified 10 minutes ago.
	writeRunFiles(t, runDir, logsDir, "PVTI_xyz-1778440000", now.Add(-10*time.Minute), "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs")
	require.Equal(t, http.StatusOK, rec.Code)
	body := decode(t, rec)
	data := body["data"].([]any)
	require.Len(t, data, 1, "only the fresh run should be returned")
	first := data[0].(map[string]any)
	assert.Equal(t, "PVTI_abc-1778444770", first["run_id"])
	assert.Equal(t, "PVTI_abc", first["item_id"])
	// Without a sidecar, the run defaults to kind="flow" so legacy runs
	// keep displaying as before — backward compatibility guarantee for
	// the #74 sidecar rollout.
	assert.Equal(t, "flow", first["kind"])
	assert.Equal(t, time.Unix(1778444770, 0).UTC().Format(time.RFC3339), first["started_at"])
}

// writeBotRunFiles materialises a bot-style run: a .conf in runDir, a
// sidecar JSON pointing at a log file under <logsDir>/bot/, and that
// log file with the requested mtime. Mirrors the bot path's actual
// layout so /api/runs gets exercised through the sidecar resolver
// rather than the legacy LogsDir/<run_id>.log fallback.
func writeBotRunFiles(t *testing.T, runDir, logsDir, runID string, logMTime time.Time, logBody string) string {
	t.Helper()
	confPath := filepath.Join(runDir, runID+".conf")
	require.NoError(t, os.WriteFile(confPath, []byte("Port 0\n"), 0o600))

	botDir := filepath.Join(logsDir, "bot")
	require.NoError(t, os.MkdirAll(botDir, 0o700))
	logPath := filepath.Join(botDir, runID+".log")
	require.NoError(t, os.WriteFile(logPath, []byte(logBody), 0o600))
	require.NoError(t, os.Chtimes(logPath, logMTime, logMTime))

	sidecar := []byte(`{"kind":"bot","log_path":"` + logPath + `"}`)
	sidecarPath := filepath.Join(runDir, runID+".run.json")
	require.NoError(t, os.WriteFile(sidecarPath, sidecar, 0o600))
	return logPath
}

func TestRuns_List_BotRun_PickedUpViaSidecar(t *testing.T) {
	// #74: bot Q&A runs put logs under <logsDir>/bot/ rather than
	// <logsDir> directly, so the legacy "LogsDir/<run_id>.log" resolver
	// silently skipped them. The sidecar (.run.json) now carries the
	// real log path so /api/runs surfaces bot runs in the same list.
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)

	logPath := writeBotRunFiles(t, runDir, logsDir, "rengotaku_symphony_42-1778444770", now.Add(-30*time.Second), "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].([]any)
	require.Len(t, data, 1)
	got := data[0].(map[string]any)
	assert.Equal(t, "rengotaku_symphony_42-1778444770", got["run_id"])
	assert.Equal(t, "bot", got["kind"])
	assert.Equal(t, logPath, got["log_file"], "log_file must reflect the bot subdirectory from the sidecar")
}

func TestRuns_List_MixedKinds_BothListed(t *testing.T) {
	// #74 DoD: bot run と flow run を **同一リスト** に時系列降順で並べる。
	// Mixed test guards the regression risk that the sidecar lookup
	// accidentally shadowed the legacy resolver.
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)

	writeRunFiles(t, runDir, logsDir, "PVTI_flow-1778444600", now.Add(-90*time.Second), "")
	writeBotRunFiles(t, runDir, logsDir, "rengotaku_symphony_42-1778444700", now.Add(-15*time.Second), "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].([]any)
	require.Len(t, data, 2)
	// More recent log first (bot is at -15s, flow is at -90s).
	assert.Equal(t, "rengotaku_symphony_42-1778444700", data[0].(map[string]any)["run_id"])
	assert.Equal(t, "bot", data[0].(map[string]any)["kind"])
	assert.Equal(t, "PVTI_flow-1778444600", data[1].(map[string]any)["run_id"])
	assert.Equal(t, "flow", data[1].(map[string]any)["kind"])
}

func TestRuns_List_OrphanConf_NoLog_Skipped(t *testing.T) {
	// A leftover .conf with no matching log file should be quietly ignored —
	// e.g. tinyproxy left a stem behind from a never-started run.
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, _ := runsSetup(t, now)
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "ORPHAN_id-100.conf"), []byte("x"), 0o600))

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, decode(t, rec)["data"].([]any))
}

func TestRuns_List_SortedByLogModifiedDesc(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	writeRunFiles(t, runDir, logsDir, "PVTI_aaa-1778444600", now.Add(-90*time.Second), "")
	writeRunFiles(t, runDir, logsDir, "PVTI_bbb-1778444700", now.Add(-15*time.Second), "")
	writeRunFiles(t, runDir, logsDir, "PVTI_ccc-1778444650", now.Add(-45*time.Second), "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].([]any)
	require.Len(t, data, 3)
	assert.Equal(t, "PVTI_bbb-1778444700", data[0].(map[string]any)["run_id"])
	assert.Equal(t, "PVTI_ccc-1778444650", data[1].(map[string]any)["run_id"])
	assert.Equal(t, "PVTI_aaa-1778444600", data[2].(map[string]any)["run_id"])
}

func TestRuns_Log_NotFound_Returns404(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, _, _ := runsSetup(t, now)
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := mustGET(t, h, "/api/runs/PVTI_missing-100/log")
	assert.Equal(t, http.StatusNotFound, rec.Code, "DoD: 存在しない run_id に対して 404")
}

func TestRuns_Log_InvalidRunID_Returns400(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, _, _ := runsSetup(t, now)
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	// A single-segment run_id with a forbidden character (".") trips the
	// runIDRe guard. "../" path traversal is handled separately by gin's
	// router (multi-segment paths simply don't match :run_id), so we
	// exercise the regex-rejection branch explicitly.
	rec := mustGET(t, h, "/api/runs/PVTI.dotted-1/log")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// flushRecorder bundles httptest.ResponseRecorder with http.Flusher so the
// SSE handler's flusher type-assertion succeeds in tests.
// The embedded ResponseRecorder.Body (*bytes.Buffer) is NOT goroutine-safe, so
// we gate every write and read through mu to prevent data races in SSE tests.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushes int
	mu      sync.Mutex
}

func (f *flushRecorder) Flush() {
	f.mu.Lock()
	f.flushes++
	f.mu.Unlock()
}

// Write overrides ResponseRecorder.Write to hold mu during the write so that
// concurrent reads of Body (via BodyString) do not race.
func (f *flushRecorder) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ResponseRecorder.Write(b)
}

// WriteString overrides ResponseRecorder.WriteString for the same reason.
func (f *flushRecorder) WriteString(s string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ResponseRecorder.WriteString(s)
}

// BodyString returns the current body content under the lock.
func (f *flushRecorder) BodyString() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Body.String()
}

func TestRuns_Log_SSE_StreamsAppendedLines(t *testing.T) {
	// DoD: curl -N で JSON Lines が SSE フレームとして流れる。
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_abc-1778444770"
	writeRunFiles(t, runDir, logsDir, runID, now, "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/runs/"+runID+"/log", http.NoBody).WithContext(ctx)
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}

	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, req)
		close(done)
	}()

	// Append a JSON line; FollowLines polls every 500ms.
	logPath := filepath.Join(logsDir, runID+".log")
	go func() {
		// Stagger writes so the polling loop captures them as new content.
		time.Sleep(150 * time.Millisecond)
		f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		_, _ = f.WriteString(`{"ts":"2026-05-13T07:30:01Z","kind":"heartbeat","elapsed_min":1,"phase":"idle"}` + "\n")
		time.Sleep(700 * time.Millisecond)
		_, _ = f.WriteString(`{"ts":"2026-05-13T07:30:30Z","kind":"heartbeat","elapsed_min":1,"phase":"reading"}` + "\n")
	}()

	// Wait until both lines have been emitted (max ~3s).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		body := rec.BodyString()
		if strings.Contains(body, "phase=") {
			break
		}
		if strings.Count(body, "data: ") >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done

	body := rec.BodyString()
	assert.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
	// Each JSON line is wrapped in a "data: ...\n\n" frame.
	frames := countSSEFrames(body)
	require.GreaterOrEqual(t, frames, 2, "expected ≥2 SSE data frames, got body: %s", body)
	// SSE frames are now JSON envelopes; the original JSON is JSON-encoded in the "line" field.
	assert.Contains(t, body, `\"phase\":\"idle\"`)
	assert.Contains(t, body, `\"phase\":\"reading\"`)
}

func TestRuns_Log_SSE_BotRun_ResolvesViaSidecar(t *testing.T) {
	// #74: /api/runs/<run_id>/log must follow the sidecar's log_path so
	// bot runs (logs under <LogsDir>/bot/) are tailable from /runs/live
	// detail. Without sidecar resolution the handler 404s on bot runs
	// even though they show up in /api/runs.
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "rengotaku_symphony_42-1778444770"
	logPath := writeBotRunFiles(t, runDir, logsDir, runID, now, "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/runs/"+runID+"/log", http.NoBody).WithContext(ctx)
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}

	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, req)
		close(done)
	}()

	go func() {
		time.Sleep(150 * time.Millisecond)
		f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		_, _ = f.WriteString(`{"ts":"2026-05-13T07:30:01Z","kind":"heartbeat","elapsed_min":0,"phase":"reading"}` + "\n")
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		// With envelope format, "reading" appears inside the JSON-encoded line field.
		if strings.Contains(rec.BodyString(), "reading") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done

	assert.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	assert.Contains(t, rec.BodyString(), `\"phase\":\"reading\"`)
}

func TestRuns_Log_SSE_ClientCancelStopsFollow(t *testing.T) {
	// DoD: クライアント切断時に tail goroutine が停止する。
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_cancel-100"
	writeRunFiles(t, runDir, logsDir, runID, now, "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/runs/"+runID+"/log", http.NoBody).WithContext(ctx)
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}

	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, req)
		close(done)
	}()

	// Cancel immediately to simulate a client disconnect mid-stream.
	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case <-done:
		// handler returned cleanly → goroutine inside FollowLines also exits
		// (close of its line channel happens on ctx.Done()).
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not return within 2s after client cancel")
	}
}

func TestRuns_Log_SSE_SinceBackfillsLastNLines(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_since-100"
	body := strings.Repeat(`{"line":"x"}`+"\n", 10) +
		`{"line":"y1"}` + "\n" + `{"line":"y2"}` + "\n"
	writeRunFiles(t, runDir, logsDir, runID, now, body)

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/runs/"+runID+"/log?since=2", http.NoBody).WithContext(ctx)
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}

	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, req)
		close(done)
	}()

	// Allow the backfill loop to drain.
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-done

	got := rec.BodyString()
	assert.Equal(t, 2, countSSEFrames(got), "since=2 must emit exactly the last two lines, got: %s", got)
	// With envelope format, values appear JSON-encoded inside the "line" field.
	assert.Contains(t, got, `y1`)
	assert.Contains(t, got, `y2`)
	// Old lines ({"line":"x"}) are not emitted; "x" does not appear literally
	// in the output because the envelope escapes JSON, so \"x\" would appear if
	// present — but since those lines are excluded by since=2, nothing matches.
	assert.NotContains(t, got, `"x"`, "backfill > N must not emit older lines")
}

func TestRuns_Heartbeat_ReturnsLatest(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_hb-100"
	body := strings.Join([]string{
		`{"ts":"2026-05-13T07:25:00Z","kind":"heartbeat","elapsed_min":1,"tools":1,"phase":"reading"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}`,
		`{"ts":"2026-05-13T07:29:00Z","kind":"heartbeat","elapsed_min":5,"tools":3,"last_tool":"Read","api":2,"phase":"writing"}`,
	}, "\n") + "\n"
	writeRunFiles(t, runDir, logsDir, runID, now, body)

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/"+runID+"/heartbeat")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].(map[string]any)
	assert.Equal(t, "2026-05-13T07:29:00Z", data["ts"])
	assert.Equal(t, float64(5), data["elapsed_min"])
	assert.Equal(t, float64(3), data["tools"])
	assert.Equal(t, "Read", data["last_tool"])
	assert.Equal(t, "writing", data["phase"])
}

func TestRuns_Heartbeat_NoneRecorded_Returns404(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_nohb-100"
	writeRunFiles(t, runDir, logsDir, runID, now, "[heartbeat] T+1m  modified=0\n")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/"+runID+"/heartbeat")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestRuns_Heartbeat_LogMissing_Returns404(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, _, _ := runsSetup(t, now)
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/PVTI_absent-1/heartbeat")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestRuns_Log_SSE_EnvelopeHasReceivedAt(t *testing.T) {
	// Each SSE data frame must be a JSON envelope {"received_at":"...","line":"..."}
	// so the frontend can display timestamps even for events that lack their own ts.
	now := time.Date(2026, 5, 16, 10, 0, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_envelope-100"
	writeRunFiles(t, runDir, logsDir, runID, now, "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/runs/"+runID+"/log", http.NoBody).WithContext(ctx)
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}

	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, req)
		close(done)
	}()

	logPath := filepath.Join(logsDir, runID+".log")
	go func() {
		time.Sleep(150 * time.Millisecond)
		f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		_, _ = f.WriteString(`{"type":"assistant","message":{}}` + "\n")
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(rec.BodyString(), "received_at") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done

	body := rec.BodyString()
	assert.Contains(t, body, `"received_at"`, "SSE frame must include received_at field")
	assert.Contains(t, body, `"line"`, "SSE frame must include line field")
	// "assistant" appears JSON-encoded inside the line field value.
	assert.Contains(t, body, `assistant`, "line field must contain the original event JSON")

	// Parse the first data frame and validate envelope structure.
	for _, raw := range strings.Split(body, "\n") {
		if !strings.HasPrefix(raw, "data: ") {
			continue
		}
		frameJSON := strings.TrimPrefix(raw, "data: ")
		var envelope struct {
			ReceivedAt string `json:"received_at"`
			Line       string `json:"line"`
		}
		err := json.Unmarshal([]byte(frameJSON), &envelope)
		require.NoError(t, err, "SSE frame must be valid JSON envelope")
		_, parseErr := time.Parse(time.RFC3339, envelope.ReceivedAt)
		assert.NoError(t, parseErr, "received_at must be valid RFC3339 timestamp")
		assert.NotEmpty(t, envelope.Line, "line must not be empty")
		break
	}
}

// countSSEFrames counts the number of "data: ...\n\n" SSE frames in the
// body. Keep-alive comments (": ping\n\n") are ignored.
func countSSEFrames(body string) int {
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "data: ") {
			n++
		}
	}
	return n
}

// TestMakeRunID_* verify the attempt-suffix helper.

func TestMakeRunID_Attempt0_NoSuffix(t *testing.T) {
	assert.Equal(t, "PVTI_abc", MakeRunID("PVTI_abc", 0))
}

func TestMakeRunID_Attempt1_NoSuffix(t *testing.T) {
	assert.Equal(t, "PVTI_abc", MakeRunID("PVTI_abc", 1))
}

func TestMakeRunID_Attempt2_HasSuffix(t *testing.T) {
	assert.Equal(t, "PVTI_abc_attempt-2", MakeRunID("PVTI_abc", 2))
}

func TestMakeRunID_Attempt3_HasSuffix(t *testing.T) {
	assert.Equal(t, "PVTI_abc_attempt-3", MakeRunID("PVTI_abc", 3))
}

func TestMakeRunID_BotItem(t *testing.T) {
	assert.Equal(t, "rengotaku_symphony_96", MakeRunID("rengotaku_symphony_96", 1))
	assert.Equal(t, "rengotaku_symphony_96_attempt-2", MakeRunID("rengotaku_symphony_96", 2))
}

// TestParseRunID_* verify the two-stage extraction (unix-strip then attempt-strip).

func TestParseRunID_NormalFormat_Attempt1(t *testing.T) {
	id, att := parseRunID("PVTI_abc-1778444770")
	assert.Equal(t, "PVTI_abc", id)
	assert.Equal(t, 1, att)
}

func TestParseRunID_WithAttemptSuffix_Attempt2(t *testing.T) {
	id, att := parseRunID("PVTI_abc_attempt-2-1778444770")
	assert.Equal(t, "PVTI_abc", id)
	assert.Equal(t, 2, att)
}

func TestParseRunID_WithAttemptSuffix_Attempt3(t *testing.T) {
	id, att := parseRunID("PVTI_abc_attempt-3-1778444770")
	assert.Equal(t, "PVTI_abc", id)
	assert.Equal(t, 3, att)
}

func TestParseRunID_NoTimestamp(t *testing.T) {
	id, att := parseRunID("PVTI_abc")
	assert.Equal(t, "PVTI_abc", id)
	assert.Equal(t, 1, att)
}

func TestParseRunID_BotItem_Attempt2(t *testing.T) {
	id, att := parseRunID("rengotaku_symphony_96_attempt-2-1778444770")
	assert.Equal(t, "rengotaku_symphony_96", id)
	assert.Equal(t, 2, att)
}

func TestRuns_List_AttemptField_InResponse(t *testing.T) {
	// Active runs with _attempt-N suffix must include attempt field in response.
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)

	writeRunFiles(t, runDir, logsDir, "PVTI_abc_attempt-2-1778444770", now.Add(-30*time.Second), "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].([]any)
	require.Len(t, data, 1)
	got := data[0].(map[string]any)
	assert.Equal(t, "PVTI_abc_attempt-2-1778444770", got["run_id"])
	assert.Equal(t, "PVTI_abc", got["item_id"])
	assert.Equal(t, float64(2), got["attempt"])
}

func TestRuns_List_Attempt1_AttemptField_Is1(t *testing.T) {
	// Legacy format (no suffix) must return attempt=1.
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)

	writeRunFiles(t, runDir, logsDir, "PVTI_abc-1778444770", now.Add(-30*time.Second), "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].([]any)
	require.Len(t, data, 1)
	got := data[0].(map[string]any)
	assert.Equal(t, "PVTI_abc", got["item_id"])
	assert.Equal(t, float64(1), got["attempt"])
}

// writeRunSidecarFile materialises a <runID>.run.json in runDir with the
// given kind, logPath, and input. Used by /input endpoint tests.
func writeRunSidecarFile(t *testing.T, runDir, runID, kind, logPath, input string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"kind":     kind,
		"log_path": logPath,
		"input":    input,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(runDir, runID+".run.json"), body, 0o600))
}

func TestRuns_Input_ReturnsPrompt(t *testing.T) {
	now := time.Date(2026, 6, 8, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_abc-1778444770"
	writeRunFiles(t, runDir, logsDir, runID, now.Add(-30*time.Second), "")
	prompt := "You are a great developer. Please implement issue #703."
	writeRunSidecarFile(t, runDir, runID, "flow", filepath.Join(logsDir, runID+".log"), prompt)

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/"+runID+"/input")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].(map[string]any)
	assert.Equal(t, prompt, data["input"])
}

func TestRuns_Input_NoSidecar_Returns404(t *testing.T) {
	now := time.Date(2026, 6, 8, 7, 30, 0, 0, time.UTC)
	api, _, _ := runsSetup(t, now)

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/PVTI_missing-100/input")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestRuns_Input_EmptyInput_Returns404(t *testing.T) {
	now := time.Date(2026, 6, 8, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_noinput-100"
	writeRunFiles(t, runDir, logsDir, runID, now.Add(-30*time.Second), "")
	// sidecar exists but no input field (legacy run)
	writeRunSidecarFile(t, runDir, runID, "flow", filepath.Join(logsDir, runID+".log"), "")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/"+runID+"/input")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestRuns_Input_InvalidRunID_Returns400(t *testing.T) {
	now := time.Date(2026, 6, 8, 7, 30, 0, 0, time.UTC)
	api, _, _ := runsSetup(t, now)
	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/PVTI.bad-1/input")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// roundtripHeartbeat is a sanity helper: round-trips an event JSON through
// the API to confirm the wire shape matches what runner/claude.go emits.
func TestRuns_Heartbeat_WireMatchesRunnerEmitFormat(t *testing.T) {
	now := time.Date(2026, 5, 13, 7, 30, 0, 0, time.UTC)
	api, runDir, logsDir := runsSetup(t, now)
	runID := "PVTI_wire-100"

	// Build the line the runner actually writes (subset of fields we care
	// about for the heartbeat endpoint). If runner's heartbeatEvent shape
	// changes in a breaking way, this test catches it.
	src := struct {
		Ts         string `json:"ts"`
		Kind       string `json:"kind"`
		ElapsedMin int    `json:"elapsed_min"`
		Tools      int    `json:"tools"`
		LastTool   string `json:"last_tool"`
		API        int    `json:"api"`
		Phase      string `json:"phase"`
	}{Ts: "2026-05-13T07:29:00Z", Kind: "heartbeat", ElapsedMin: 7, Tools: 12, LastTool: "Bash", API: 4, Phase: "writing"}
	b, err := json.Marshal(src)
	require.NoError(t, err)
	writeRunFiles(t, runDir, logsDir, runID, now, string(b)+"\n")

	h := Routes(staticStub(), nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := mustGET(t, h, "/api/runs/"+runID+"/heartbeat")
	require.Equal(t, http.StatusOK, rec.Code)
	data := decode(t, rec)["data"].(map[string]any)
	assert.Equal(t, float64(7), data["elapsed_min"])
	assert.Equal(t, "Bash", data["last_tool"])
	assert.Equal(t, "writing", data["phase"])
}
