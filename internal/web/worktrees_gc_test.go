package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
	"symphony/internal/sysevent"
)

// fakeGCStore implements gcStore for tests.
type fakeGCStore struct {
	candidates []metrics.GCCandidate
	events     []metrics.SysEvent
	total      int64
	err        error
}

func (f *fakeGCStore) ListGCCandidates(_ context.Context) ([]metrics.GCCandidate, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.candidates, nil
}

func (f *fakeGCStore) ListGCHistoryEvents(_ context.Context, limit, offset int) ([]metrics.SysEvent, int64, error) {
	if f.err != nil {
		return nil, 0, f.err
	}
	total := f.total
	if total == 0 {
		total = int64(len(f.events))
	}
	if offset >= len(f.events) {
		return []metrics.SysEvent{}, total, nil
	}
	end := offset + limit
	if end > len(f.events) || limit <= 0 {
		end = len(f.events)
	}
	return f.events[offset:end], total, nil
}

func newGCHandler(api *WorktreesGCAPI) http.Handler {
	return Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, api, nil)
}

// writeMetaFile writes a .symphony-meta.json with the given created_by value.
func writeMetaFile(t *testing.T, dir, createdBy string) {
	t.Helper()
	data := `{"created_by":"` + createdBy + `"}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".symphony-meta.json"), []byte(data), 0o644))
}

// ── candidates ──────────────────────────────────────────────────────────────

func TestWorktreesGCAPI_Candidates_NilStore(t *testing.T) {
	h := newGCHandler(&WorktreesGCAPI{Store: nil})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/candidates", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []gcCandidateRow `json:"data"`
		Mode string           `json:"mode"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Empty(t, body.Data)
	assert.Equal(t, "dry_run", body.Mode)
}

func TestWorktreesGCAPI_Candidates_EmptyStore(t *testing.T) {
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/candidates", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []gcCandidateRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Empty(t, body.Data)
}

func TestWorktreesGCAPI_Candidates_BadgeSafe(t *testing.T) {
	// daemon-created candidate with no GC events → badge=safe
	dir := t.TempDir()
	writeMetaFile(t, dir, "daemon")
	store := &fakeGCStore{
		candidates: []metrics.GCCandidate{
			{ThreadKey: "owner/repo#1", Path: dir, Branch: "feat/issue-1-abc"},
		},
	}

	h := newGCHandler(&WorktreesGCAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/candidates", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []gcCandidateRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 1)
	assert.Equal(t, "safe", body.Data[0].Badge)
}

func TestWorktreesGCAPI_Candidates_BadgeGCCandidate_DryRun(t *testing.T) {
	// daemon candidate, latest event=gc_skipped reason=dry_run → badge=GC候補
	dir := t.TempDir()
	writeMetaFile(t, dir, "daemon")
	targetNum := int64(5)
	store := &fakeGCStore{
		candidates: []metrics.GCCandidate{
			{ThreadKey: "owner/repo#5", Path: dir, Branch: "feat/issue-5-xyz"},
		},
		events: []metrics.SysEvent{
			{
				Op:           sysevent.OpWorktreeGCSkipped,
				TargetRepo:   "owner/repo",
				TargetNumber: &targetNum,
				Attrs:        `{"reason":"dry_run"}`,
			},
		},
	}

	h := newGCHandler(&WorktreesGCAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/candidates", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []gcCandidateRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 1)
	assert.Equal(t, "GC候補", body.Data[0].Badge)
}

func TestWorktreesGCAPI_Candidates_BadgeStale(t *testing.T) {
	// daemon candidate, latest event=gc_skipped reason=pr_not_merged → badge=stale
	dir := t.TempDir()
	writeMetaFile(t, dir, "daemon")
	targetNum := int64(7)
	store := &fakeGCStore{
		candidates: []metrics.GCCandidate{
			{ThreadKey: "owner/repo#7", Path: dir, Branch: "feat/issue-7-abc"},
		},
		events: []metrics.SysEvent{
			{
				Op:           sysevent.OpWorktreeGCSkipped,
				TargetRepo:   "owner/repo",
				TargetNumber: &targetNum,
				Attrs:        `{"reason":"pr_not_merged"}`,
			},
		},
	}

	h := newGCHandler(&WorktreesGCAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/candidates", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []gcCandidateRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 1)
	assert.Equal(t, "stale", body.Data[0].Badge)
}

func TestWorktreesGCAPI_Candidates_BadgeProtected_ManualCreator(t *testing.T) {
	// created_by=manual → badge=保護 regardless of events
	dir := t.TempDir()
	writeMetaFile(t, dir, "manual")
	targetNum := int64(3)
	store := &fakeGCStore{
		candidates: []metrics.GCCandidate{
			{ThreadKey: "owner/repo#3", Path: dir, Branch: "feat/issue-3-abc"},
		},
		events: []metrics.SysEvent{
			{
				Op:           sysevent.OpWorktreeGCSkipped,
				TargetRepo:   "owner/repo",
				TargetNumber: &targetNum,
				Attrs:        `{"reason":"dry_run"}`,
			},
		},
	}

	h := newGCHandler(&WorktreesGCAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/candidates", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []gcCandidateRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 1)
	assert.Equal(t, "保護", body.Data[0].Badge)
}

func TestWorktreesGCAPI_Candidates_ModeAutoDelete(t *testing.T) {
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Mode: "auto_delete"})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/candidates", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Mode string `json:"mode"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "auto_delete", body.Mode)
}

func TestWorktreesGCAPI_Candidates_StoreError(t *testing.T) {
	store := &fakeGCStore{err: errors.New("db gone")}
	h := newGCHandler(&WorktreesGCAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/candidates", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// ── scan ─────────────────────────────────────────────────────────────────────

func TestWorktreesGCAPI_Scan_NilScanner(t *testing.T) {
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Scanner: nil})
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/scan", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		OK        bool   `json:"ok"`
		Triggered bool   `json:"triggered"`
		Message   string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.True(t, body.OK)
	assert.False(t, body.Triggered)
	assert.NotEmpty(t, body.Message)
}

func TestWorktreesGCAPI_Scan_WithScanner(t *testing.T) {
	called := false
	scanner := GCScannerFunc(func(_ context.Context) error {
		called = true
		return nil
	})
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Scanner: scanner})
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/scan", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		OK        bool `json:"ok"`
		Triggered bool `json:"triggered"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.True(t, body.OK)
	assert.True(t, body.Triggered)
	assert.True(t, called)
}

func TestWorktreesGCAPI_Scan_ScannerError(t *testing.T) {
	scanner := GCScannerFunc(func(_ context.Context) error {
		return errors.New("scan failed")
	})
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Scanner: scanner})
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/scan", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// ── history ───────────────────────────────────────────────────────────────────

func TestWorktreesGCAPI_History_NilStore(t *testing.T) {
	h := newGCHandler(&WorktreesGCAPI{Store: nil})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/history", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data  []gcHistoryRow `json:"data"`
		Total int64          `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Empty(t, body.Data)
	assert.Equal(t, int64(0), body.Total)
}

func TestWorktreesGCAPI_History_ReturnsEvents(t *testing.T) {
	targetNum := int64(9)
	store := &fakeGCStore{
		events: []metrics.SysEvent{
			{
				Ts:           "2026-06-01T10:00:00Z",
				Op:           sysevent.OpWorktreeGCRemoved,
				TargetRepo:   "owner/repo",
				TargetNumber: &targetNum,
				Attrs:        `{"path":"/ws/repo/wt","branch":"feat/issue-9-abc"}`,
			},
			{
				Ts:         "2026-06-01T09:00:00Z",
				Op:         sysevent.OpWorktreeGCSkipped,
				TargetRepo: "owner/repo",
				Attrs:      `{"reason":"issue_open"}`,
			},
		},
		total: 2,
	}
	h := newGCHandler(&WorktreesGCAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/history", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data  []gcHistoryRow `json:"data"`
		Total int64          `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, int64(2), body.Total)
	require.Len(t, body.Data, 2)
	assert.Equal(t, sysevent.OpWorktreeGCRemoved, body.Data[0].Op)
	assert.Equal(t, sysevent.OpWorktreeGCSkipped, body.Data[1].Op)
}

func TestWorktreesGCAPI_History_InvalidLimit(t *testing.T) {
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/history?limit=bad", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestWorktreesGCAPI_History_InvalidOffset(t *testing.T) {
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/history?offset=-1", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestWorktreesGCAPI_History_StoreError(t *testing.T) {
	store := &fakeGCStore{err: errors.New("read failed")}
	h := newGCHandler(&WorktreesGCAPI{Store: store})
	req := httptest.NewRequest(http.MethodGet, "/api/worktrees/gc/history", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// ── gcBadgeFor unit tests ─────────────────────────────────────────────────────

func TestGCBadgeFor_ManualCreator(t *testing.T) {
	badge, _ := gcBadgeFor("manual", nil)
	assert.Equal(t, "保護", badge)
}

func TestGCBadgeFor_EmptyCreatedBy(t *testing.T) {
	badge, _ := gcBadgeFor("", nil)
	assert.Equal(t, "保護", badge)
}

func TestGCBadgeFor_DaemonNoEvent(t *testing.T) {
	badge, reason := gcBadgeFor("daemon", nil)
	assert.Equal(t, "safe", badge)
	assert.Equal(t, "no_scan", reason)
}

func TestGCBadgeFor_DaemonRemoved(t *testing.T) {
	ev := &metrics.SysEvent{Op: sysevent.OpWorktreeGCRemoved, Attrs: "{}"}
	badge, _ := gcBadgeFor("daemon", ev)
	assert.Equal(t, "GC候補", badge)
}

func TestGCBadgeFor_DaemonDryRun(t *testing.T) {
	ev := &metrics.SysEvent{Op: sysevent.OpWorktreeGCSkipped, Attrs: `{"reason":"dry_run"}`}
	badge, _ := gcBadgeFor("daemon", ev)
	assert.Equal(t, "GC候補", badge)
}

func TestGCBadgeFor_DaemonPRNotMerged(t *testing.T) {
	ev := &metrics.SysEvent{Op: sysevent.OpWorktreeGCSkipped, Attrs: `{"reason":"pr_not_merged"}`}
	badge, _ := gcBadgeFor("daemon", ev)
	assert.Equal(t, "stale", badge)
}

func TestGCBadgeFor_DaemonIssueOpen(t *testing.T) {
	ev := &metrics.SysEvent{Op: sysevent.OpWorktreeGCSkipped, Attrs: `{"reason":"issue_open"}`}
	badge, _ := gcBadgeFor("daemon", ev)
	assert.Equal(t, "safe", badge)
}

// ── remove-all ────────────────────────────────────────────────────────────────

func TestWorktreesGCAPI_RemoveAll_DryRunMode(t *testing.T) {
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Mode: "dry_run"})
	body := `{"paths":["/some/path"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/remove-all", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), ErrCodeAutoDeleteRequired)
}

func TestWorktreesGCAPI_RemoveAll_DefaultMode_IsNotAutoDelete(t *testing.T) {
	// Mode="" defaults to dry_run.
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Mode: ""})
	body := `{"paths":["/some/path"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/remove-all", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code)
}

func TestWorktreesGCAPI_RemoveAll_EmptyPaths(t *testing.T) {
	ws := t.TempDir()
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Mode: "auto_delete", WorkspaceDir: ws})
	body := `{"paths":[]}`
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/remove-all", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), ErrCodeInvalidBody)
}

func TestWorktreesGCAPI_RemoveAll_InvalidBody(t *testing.T) {
	ws := t.TempDir()
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Mode: "auto_delete", WorkspaceDir: ws})
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/remove-all", strings.NewReader("not-json"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestWorktreesGCAPI_RemoveAll_PathOutsideWorkspace(t *testing.T) {
	ws := t.TempDir()
	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Mode: "auto_delete", WorkspaceDir: ws})
	outsidePath := t.TempDir() // a completely different temp dir
	body := `{"paths":["` + outsidePath + `"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/remove-all", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp struct {
		Removed []gcBulkRemoveRemovedItem `json:"removed"`
		Failed  []gcBulkRemoveFailedItem  `json:"failed"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Empty(t, resp.Removed)
	require.Len(t, resp.Failed, 1)
	assert.Equal(t, outsidePath, resp.Failed[0].Path)
	assert.NotEmpty(t, resp.Failed[0].Error)
}

func TestWorktreesGCAPI_RemoveAll_FailedRemoveStillReturns200(t *testing.T) {
	ws := t.TempDir()
	// Create a path inside workspace that is not a git worktree → worktree.Remove will fail.
	notAWorktree := filepath.Join(ws, "repo", "feat-issue-1-abc")
	require.NoError(t, os.MkdirAll(notAWorktree, 0o755))

	h := newGCHandler(&WorktreesGCAPI{Store: &fakeGCStore{}, Mode: "auto_delete", WorkspaceDir: ws})
	body := `{"paths":["` + notAWorktree + `"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/gc/remove-all", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp struct {
		Removed []gcBulkRemoveRemovedItem `json:"removed"`
		Failed  []gcBulkRemoveFailedItem  `json:"failed"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	// worktree.Remove fails because the path is not a git worktree.
	assert.Empty(t, resp.Removed)
	require.Len(t, resp.Failed, 1)
	assert.Equal(t, notAWorktree, resp.Failed[0].Path)
}
