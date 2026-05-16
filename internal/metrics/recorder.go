package metrics

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

var itemIDSafe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// Recorder はJSON ファイル書き込みと SQLite 行追加を行う。
type Recorder struct {
	metricsDir string
	store      *Store
}

// NewRecorder は Recorder を作成する。
func NewRecorder(metricsDir string, store *Store) *Recorder {
	return &Recorder{
		metricsDir: metricsDir,
		store:      store,
	}
}

// RunRecord は1回の claude 実行結果を表す。
type RunRecord struct {
	ItemID       string
	IssueURL     string
	Repo         string
	IssueKind    string
	Model        string
	RawResponse  []byte
	ExitCode     int
	Status       string
	StartedAt    time.Time
	FinishedAt   time.Time
	WorktreePath string
}

// Record はSQLite 行を追加してから、フル JSON を <metricsDir>/<item-id>-<unix-ts>.json に保存する。
// SQLite 挿入が失敗した場合はエラーを返す（JSON は書かない）。
// JSON 書き込み失敗は非致命的なため、エラーを返すが SQLite レコードは保全される。
func (r *Recorder) Record(ctx context.Context, rec RunRecord) error {
	if err := os.MkdirAll(r.metricsDir, 0o700); err != nil {
		return fmt.Errorf("mkdir metrics dir: %w", err)
	}

	usage := ParseUsage(rec.RawResponse)
	durationSec := int64(rec.FinishedAt.Sub(rec.StartedAt).Seconds())

	row := Row{
		ItemID:       rec.ItemID,
		IssueURL:     rec.IssueURL,
		Repo:         rec.Repo,
		IssueKind:    rec.IssueKind,
		Model:        rec.Model,
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		CacheRead:    usage.CacheReadInputTokens,
		CacheWrite:   usage.CacheCreationInputTokens,
		DurationSec:  durationSec,
		ExitCode:     rec.ExitCode,
		Status:       rec.Status,
		StartedAt:    rec.StartedAt.Format(time.RFC3339),
		FinishedAt:   rec.FinishedAt.Format(time.RFC3339),
		WorktreePath: rec.WorktreePath,
	}

	if err := r.store.Insert(ctx, row); err != nil {
		return fmt.Errorf("insert metrics row: %w", err)
	}

	// SQLite 挿入成功後に JSON を保存。ItemID のパス区切り文字を除去してファイル名を安全にする。
	safeID := itemIDSafe.ReplaceAllString(rec.ItemID, "_")
	ts := strconv.FormatInt(rec.StartedAt.Unix(), 10)
	jsonPath := filepath.Join(r.metricsDir, safeID+"-"+ts+".json")
	if err := os.WriteFile(jsonPath, rec.RawResponse, 0o600); err != nil {
		return fmt.Errorf("write metrics json: %w", err)
	}

	return nil
}
