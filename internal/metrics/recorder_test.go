package metrics

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecorder_Record(t *testing.T) {
	tmpDir := t.TempDir()
	metricsDir := filepath.Join(tmpDir, "metrics")
	dbPath := filepath.Join(tmpDir, "metrics.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	rec := NewRecorder(metricsDir, store)
	ctx := context.Background()

	startedAt := time.Date(2025, 5, 4, 10, 0, 0, 0, time.Local)
	finishedAt := startedAt.Add(2 * time.Minute)

	rawResponse := []byte(`{
		"is_error": false,
		"result": "done",
		"usage": {
			"input_tokens": 1000,
			"output_tokens": 500,
			"cache_read_input_tokens": 200,
			"cache_creation_input_tokens": 100
		}
	}`)

	runRec := RunRecord{
		ItemID:      "item123",
		IssueURL:    "https://github.com/owner/repo/issues/1",
		Repo:        "owner/repo",
		IssueKind:   "feat",
		Model:       "claude-sonnet-4-6",
		RawResponse: rawResponse,
		ExitCode:    0,
		Status:      "In review",
		StartedAt:   startedAt,
		FinishedAt:  finishedAt,
	}

	if err := rec.Record(ctx, runRec); err != nil {
		t.Fatalf("Record: %v", err)
	}

	// JSON ファイルが作成されたことを確認
	ts := startedAt.Unix()
	expectedFile := filepath.Join(metricsDir, "item123-"+formatUnix(ts)+".json")
	data, err := os.ReadFile(expectedFile)
	if err != nil {
		t.Fatalf("JSON file not found: %v", err)
	}
	if !bytes.Equal(data, rawResponse) {
		t.Errorf("JSON content mismatch: got %q, want %q", data, rawResponse)
	}

	// SQLite 行が追加されたことを確認
	runs, err := store.RecentRuns(ctx, 10, Filter{})
	if err != nil {
		t.Fatalf("RecentRuns: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("expected 1 run, got %d", len(runs))
	}
	run := runs[0]
	if run.ItemID != "item123" {
		t.Errorf("ItemID = %q, want %q", run.ItemID, "item123")
	}
	if run.Repo != "owner/repo" {
		t.Errorf("Repo = %q, want %q", run.Repo, "owner/repo")
	}
	if run.Kind != "feat" {
		t.Errorf("Kind = %q, want %q", run.Kind, "feat")
	}
	if run.Status != "In review" {
		t.Errorf("Status = %q, want %q", run.Status, "In review")
	}
	// total_tokens = 1000 + 500 + 200 + 100 = 1800
	if run.TotalTokens != 1800 {
		t.Errorf("TotalTokens = %d, want 1800", run.TotalTokens)
	}
	// duration = 120 秒
	if run.DurationSec != 120 {
		t.Errorf("DurationSec = %d, want 120", run.DurationSec)
	}
}

func TestRecorder_Record_MultipleRuns(t *testing.T) {
	tmpDir := t.TempDir()
	metricsDir := filepath.Join(tmpDir, "metrics")
	dbPath := filepath.Join(tmpDir, "metrics.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	rec := NewRecorder(metricsDir, store)
	ctx := context.Background()

	rawResponse := []byte(`{"usage": {"input_tokens": 100, "output_tokens": 50}}`)

	// 同一 item_id で複数回記録（retry シナリオ）
	for i := 0; i < 3; i++ {
		startedAt := time.Date(2025, 5, 4, 10, i, 0, 0, time.Local)
		runRec := RunRecord{
			ItemID:      "item999",
			IssueURL:    "https://github.com/owner/repo/issues/99",
			Repo:        "owner/repo",
			IssueKind:   "fix",
			Model:       "claude-sonnet-4-6",
			RawResponse: rawResponse,
			ExitCode:    0,
			Status:      "In review",
			StartedAt:   startedAt,
			FinishedAt:  startedAt.Add(time.Minute),
		}
		if err := rec.Record(ctx, runRec); err != nil {
			t.Fatalf("Record[%d]: %v", i, err)
		}
	}

	runs, err := store.RecentRuns(ctx, 10, Filter{})
	if err != nil {
		t.Fatalf("RecentRuns: %v", err)
	}
	// 3行が積まれていること
	if len(runs) != 3 {
		t.Errorf("expected 3 runs, got %d", len(runs))
	}
}

func TestRecorder_Record_EmptyResponse(t *testing.T) {
	tmpDir := t.TempDir()
	metricsDir := filepath.Join(tmpDir, "metrics")
	dbPath := filepath.Join(tmpDir, "metrics.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	rec := NewRecorder(metricsDir, store)
	ctx := context.Background()

	startedAt := time.Date(2025, 5, 4, 10, 0, 0, 0, time.Local)
	runRec := RunRecord{
		ItemID:      "item404",
		IssueURL:    "https://github.com/owner/repo/issues/404",
		Repo:        "owner/repo",
		IssueKind:   "feat",
		Model:       "claude-sonnet-4-6",
		RawResponse: []byte{}, // 空レスポンス
		ExitCode:    1,
		Status:      "Failed",
		StartedAt:   startedAt,
		FinishedAt:  startedAt.Add(10 * time.Second),
	}

	// エラーにならないこと（best-effort）
	if err := rec.Record(ctx, runRec); err != nil {
		t.Fatalf("Record with empty response: %v", err)
	}

	runs, err := store.RecentRuns(ctx, 10, Filter{})
	if err != nil {
		t.Fatalf("RecentRuns: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("expected 1 run, got %d", len(runs))
	}
	if runs[0].TotalTokens != 0 {
		t.Errorf("TotalTokens = %d, want 0 for empty response", runs[0].TotalTokens)
	}
}

// formatUnix は unix タイムスタンプを文字列に変換する（テスト用）。
func formatUnix(ts int64) string {
	return itoa(ts)
}

// itoa は int64 を文字列に変換する。
func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	buf := make([]byte, 20)
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte(n%10) + '0'
		n /= 10
	}
	return string(buf[pos:])
}
