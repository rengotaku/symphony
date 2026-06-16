package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeJournalReader is a test double for journalReader.
type fakeJournalReader struct {
	entries []JournalEntry
	warning string
	err     error
}

func (f *fakeJournalReader) ReadEntries(_ context.Context, _, _ string, _ int) ([]JournalEntry, string, error) {
	return f.entries, f.warning, f.err
}

func newJournalHandler(api *JournalAPI) http.Handler {
	return Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, nil, nil, api, nil, nil, nil)
}

// --- /api/journal/crashes ---

func TestJournalAPI_CrashesNilReader(t *testing.T) {
	h := newJournalHandler(&JournalAPI{Reader: nil})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/crashes", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	data, ok := body["data"].([]any)
	require.True(t, ok)
	assert.Empty(t, data)
	assert.Nil(t, body["warning"])
}

func TestJournalAPI_CrashesEmpty(t *testing.T) {
	h := newJournalHandler(&JournalAPI{Reader: &fakeJournalReader{}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/crashes", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data    []CrashEvent `json:"data"`
		Warning any          `json:"warning"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Empty(t, body.Data)
	assert.Nil(t, body.Warning)
}

func TestJournalAPI_CrashesDetectsMarkers(t *testing.T) {
	reader := &fakeJournalReader{
		entries: []JournalEntry{
			{Ts: "2026-05-30T10:00:00Z", Message: "normal log message", Priority: 6},
			{Ts: "2026-05-30T10:01:00Z", Message: "panic: runtime error: index out of range", Priority: 3},
			{Ts: "2026-05-30T10:02:00Z", Message: "goroutine 1 [running]:", Priority: 3},
			{Ts: "2026-05-30T10:03:00Z", Message: "Main process exited, code=killed", Priority: 5},
		},
	}
	h := newJournalHandler(&JournalAPI{Reader: reader})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/crashes", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []CrashEvent `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 3)
	assert.Equal(t, markerPanic, body.Data[0].Kind)
	assert.Equal(t, markerGoroutineStack, body.Data[1].Kind)
	assert.Equal(t, markerMainProcessExited, body.Data[2].Kind)
}

func TestJournalAPI_CrashesWithWarning(t *testing.T) {
	reader := &fakeJournalReader{warning: "journalctl not found (non-systemd environment)"}
	h := newJournalHandler(&JournalAPI{Reader: reader})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/crashes", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "journalctl not found (non-systemd environment)", body["warning"])
}

func TestJournalAPI_CrashesReaderError(t *testing.T) {
	reader := &fakeJournalReader{err: assert.AnError}
	h := newJournalHandler(&JournalAPI{Reader: reader})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/crashes", http.NoBody))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// --- /api/journal/window ---

func TestJournalAPI_WindowNilReader(t *testing.T) {
	h := newJournalHandler(&JournalAPI{Reader: nil})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/window?around=2026-05-30T10:00:00Z", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	data, ok := body["data"].([]any)
	require.True(t, ok)
	assert.Empty(t, data)
}

func TestJournalAPI_WindowMissingAround(t *testing.T) {
	h := newJournalHandler(&JournalAPI{Reader: &fakeJournalReader{}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/window", http.NoBody))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestJournalAPI_WindowInvalidAround(t *testing.T) {
	h := newJournalHandler(&JournalAPI{Reader: &fakeJournalReader{}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/window?around=not-a-date", http.NoBody))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestJournalAPI_WindowInvalidMinutes(t *testing.T) {
	h := newJournalHandler(&JournalAPI{Reader: &fakeJournalReader{}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/window?around=2026-05-30T10:00:00Z&minutes=bad", http.NoBody))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestJournalAPI_WindowData(t *testing.T) {
	reader := &fakeJournalReader{
		entries: []JournalEntry{
			{Ts: "2026-05-30T09:58:00Z", Message: "normal startup", Priority: 6},
			{Ts: "2026-05-30T10:00:01Z", Message: "panic: something failed", Priority: 3},
		},
	}
	h := newJournalHandler(&JournalAPI{Reader: reader})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/window?around=2026-05-30T10:00:00Z&minutes=5", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []JournalWindowEntry `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 2)
	assert.False(t, body.Data[0].IsCrashMarker)
	assert.True(t, body.Data[1].IsCrashMarker)
	assert.Equal(t, markerPanic, body.Data[1].MarkerKind)
}

// --- /api/journal/segments ---

func TestJournalAPI_SegmentsNilReader(t *testing.T) {
	h := newJournalHandler(&JournalAPI{Reader: nil})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/segments", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	data, ok := body["data"].([]any)
	require.True(t, ok)
	assert.Empty(t, data)
}

func TestJournalAPI_SegmentsExtractsLifecycle(t *testing.T) {
	reader := &fakeJournalReader{
		entries: []JournalEntry{
			{Ts: "2026-05-30T09:00:00Z", Message: "Started symphony-daemon.service - Symphony Daemon.", Priority: 6},
			{Ts: "2026-05-30T09:30:00Z", Message: "panic: config load failed", Priority: 3},
			{Ts: "2026-05-30T09:31:00Z", Message: "Stopped symphony-daemon.service - Symphony Daemon.", Priority: 6},
			{Ts: "2026-05-30T09:31:05Z", Message: "Scheduled restart job for symphony-daemon.service, restart counter is at 1.", Priority: 6},
			{Ts: "2026-05-30T09:31:10Z", Message: "Started symphony-daemon.service - Symphony Daemon.", Priority: 6},
		},
	}
	h := newJournalHandler(&JournalAPI{Reader: reader})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/journal/segments", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []JournalSegment `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 2)

	// First segment: restart_counter=0, has panic marker, was stopped.
	s0 := body.Data[0]
	assert.Equal(t, 0, s0.RestartCounter)
	assert.Equal(t, "2026-05-30T09:00:00Z", s0.StartedAt)
	assert.Equal(t, "2026-05-30T09:31:00Z", s0.StoppedAt)
	assert.Contains(t, s0.CrashKinds, markerPanic)

	// Second segment: restart_counter=1, still running (no stop event).
	s1 := body.Data[1]
	assert.Equal(t, 1, s1.RestartCounter)
	assert.Equal(t, "2026-05-30T09:31:10Z", s1.StartedAt)
	assert.Empty(t, s1.StoppedAt)
	assert.Empty(t, s1.CrashKinds)
}

// --- detectMarkerKind unit tests ---

func TestDetectMarkerKind(t *testing.T) {
	tests := []struct {
		msg  string
		want string
	}{
		{"panic: runtime error: nil pointer dereference", markerPanic},
		{"goroutine 1 [running]:", markerGoroutineStack},
		{"goroutine 42 [chan receive]:", markerGoroutineStack},
		{"signal SIGSEGV: segmentation violation", markerSIGSEGV},
		{"fatal error: out of memory", markerOOM},
		{"Out of memory: Kill process 1234", markerOOM},
		{"signal: killed", markerSignalKilled},
		{"Main process exited, code=killed, status=9/KILL", markerMainProcessExited},
		{"symphony-daemon.service: Failed with result 'start-limit-hit'.", markerStartLimitHit},
		{"symphony-daemon.service: start-limit reached", markerStartLimitHit},
		{"Started symphony-daemon.service - Symphony Daemon.", ""},
		{"Stopped symphony-daemon.service.", ""},
		{"normal operational log entry", ""},
	}
	for _, tc := range tests {
		got := detectMarkerKind(tc.msg)
		assert.Equal(t, tc.want, got, "msg=%q", tc.msg)
	}
}

// --- buildCrashesAndSegments unit tests ---

func TestBuildCrashesAndSegments_Empty(t *testing.T) {
	crashes, segs := buildCrashesAndSegments(nil)
	assert.Empty(t, crashes)
	assert.Empty(t, segs)
}

func TestBuildCrashesAndSegments_RestartCounter(t *testing.T) {
	entries := []JournalEntry{
		{Ts: "2026-05-30T10:00:00Z", Message: "Scheduled restart job for symphony-daemon.service, restart counter is at 3."},
		{Ts: "2026-05-30T10:00:05Z", Message: "Started symphony-daemon.service."},
		{Ts: "2026-05-30T10:01:00Z", Message: "panic: test"},
	}
	crashes, _ := buildCrashesAndSegments(entries)
	require.Len(t, crashes, 1)
	assert.Equal(t, 3, crashes[0].RestartCounter)
}

func TestBuildCrashesAndSegments_MultipleSegmentsSameCrashKind(t *testing.T) {
	// Two panics in the same segment → only one unique kind entry.
	entries := []JournalEntry{
		{Ts: "2026-05-30T10:00:00Z", Message: "Started symphony-daemon.service."},
		{Ts: "2026-05-30T10:01:00Z", Message: "panic: error 1"},
		{Ts: "2026-05-30T10:02:00Z", Message: "panic: error 2"},
		{Ts: "2026-05-30T10:03:00Z", Message: "Stopped symphony-daemon.service."},
	}
	_, segs := buildCrashesAndSegments(entries)
	require.Len(t, segs, 1)
	assert.Equal(t, []string{markerPanic}, segs[0].CrashKinds)
}

// --- parseJournalctlOutput unit tests ---

func TestParseJournalctlOutput_String(t *testing.T) {
	// journalctl JSON with string MESSAGE.
	line := `{"__REALTIME_TIMESTAMP":"1748602800000000","MESSAGE":"hello world","PRIORITY":"6","_PID":"1234"}`
	entries, err := parseJournalctlOutput([]byte(line))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "hello world", entries[0].Message)
	assert.Equal(t, "1234", entries[0].PID)
	assert.Equal(t, 6, entries[0].Priority)
	assert.NotEmpty(t, entries[0].Ts)
}

func TestParseJournalctlOutput_BinaryMessage(t *testing.T) {
	// journalctl JSON with byte-array MESSAGE (binary data from kernel).
	line := `{"__REALTIME_TIMESTAMP":"1748602800000000","MESSAGE":[112,97,110,105,99],"PRIORITY":"3"}`
	entries, err := parseJournalctlOutput([]byte(line))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "panic", entries[0].Message) // bytes 112 97 110 105 99 = "panic"
}

func TestParseJournalctlOutput_SkipsMalformed(t *testing.T) {
	data := []byte(`{"__REALTIME_TIMESTAMP":"1748602800000000","MESSAGE":"valid","PRIORITY":"6"}` + "\n" +
		`not valid json` + "\n" +
		`{"__REALTIME_TIMESTAMP":"1748602801000000","MESSAGE":"also valid","PRIORITY":"6"}`)
	entries, err := parseJournalctlOutput(data)
	require.NoError(t, err)
	assert.Len(t, entries, 2)
}

func TestParseJournalctlOutput_Empty(t *testing.T) {
	entries, err := parseJournalctlOutput([]byte{})
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestToJournalctlTime(t *testing.T) {
	got := toJournalctlTime("2026-05-30T10:00:00Z")
	assert.Equal(t, "2026-05-30 10:00:00 UTC", got)
}

func TestToJournalctlTimeInvalid(t *testing.T) {
	// Invalid input is returned as-is to let journalctl report the error.
	got := toJournalctlTime("not-a-timestamp")
	assert.Equal(t, "not-a-timestamp", got)
}
