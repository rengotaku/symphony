package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestStore_BotQuota_MigrationIdempotent guards #60's schema migration.
// Opening the same file twice must succeed (CREATE TABLE IF NOT EXISTS),
// preserve any rows that already lived in bot_quota, and end with the
// composite primary key (thread_key, mode) intact.
func TestStore_BotQuota_MigrationIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")

	// First Open creates the schema.
	s1, err := Open(path)
	if err != nil {
		t.Fatalf("Open #1: %v", err)
	}
	// Seed a row so we can confirm reopen does not blow it away.
	_, err = s1.StateDB().Exec(`INSERT INTO bot_quota (thread_key, mode, turns_in_window) VALUES (?, ?, ?)`,
		"o/r#1", "issue_ops", 3)
	if err != nil {
		t.Fatalf("seed bot_quota: %v", err)
	}
	_ = s1.Close()

	// Second Open must not error and must preserve the row.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("Open #2 (idempotency): %v", err)
	}
	defer func() { _ = s2.Close() }()

	var turns int
	row := s2.StateDB().QueryRow(`SELECT turns_in_window FROM bot_quota WHERE thread_key = ? AND mode = ?`,
		"o/r#1", "issue_ops")
	if err := row.Scan(&turns); err != nil {
		t.Fatalf("read seeded row: %v", err)
	}
	if turns != 3 {
		t.Errorf("turns_in_window = %d, want 3 (reopen must preserve rows)", turns)
	}

	// The composite primary key must reject a duplicate (thread_key, mode).
	_, err = s2.StateDB().Exec(`INSERT INTO bot_quota (thread_key, mode, turns_in_window) VALUES (?, ?, ?)`,
		"o/r#1", "issue_ops", 99)
	if err == nil {
		t.Fatal("expected primary key conflict on duplicate (thread_key, mode); got nil")
	}

	// A different mode for the same thread must coexist (independent buckets).
	if _, err := s2.StateDB().Exec(`INSERT INTO bot_quota (thread_key, mode, turns_in_window) VALUES (?, ?, ?)`,
		"o/r#1", "pr_ops", 5); err != nil {
		t.Fatalf("insert pr_ops bucket for same thread: %v", err)
	}
}

// openMemoryStore は :memory: SQLite でテスト用 Store を開く。
func openMemoryStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:): %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestStore_Open_AppliesWriterPragmas verifies that the writer-side knobs from
// #372 are actually in effect on a freshly opened on-disk DB:
//
//   - busy_timeout = 10s (was 5s before #372)
//   - journal_size_limit = walJournalSizeLimitBytes
//   - SetMaxOpenConns(1) so writes physically serialize through one connection
//
// Read-only consumers go through OpenReadOnly() with their own *sql.DB so this
// has no effect on dashboard reads.
func TestStore_Open_AppliesWriterPragmas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()

	dbs := []struct {
		name string
		db   *sql.DB
	}{
		{"state", s.StateDB()},
		{"metrics", s.MetricsDB()},
	}
	for _, d := range dbs {
		var busyTimeout int
		if err := d.db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
			t.Fatalf("[%s] read busy_timeout: %v", d.name, err)
		}
		if busyTimeout != 10000 {
			t.Errorf("[%s] busy_timeout = %d, want 10000 (10s)", d.name, busyTimeout)
		}

		var journalSizeLimit int64
		if err := d.db.QueryRow("PRAGMA journal_size_limit").Scan(&journalSizeLimit); err != nil {
			t.Fatalf("[%s] read journal_size_limit: %v", d.name, err)
		}
		if journalSizeLimit != walJournalSizeLimitBytes {
			t.Errorf("[%s] journal_size_limit = %d, want %d", d.name, journalSizeLimit, walJournalSizeLimitBytes)
		}

		if got := d.db.Stats().MaxOpenConnections; got != 1 {
			t.Errorf("[%s] MaxOpenConnections = %d, want 1 (#372 writer serialization)", d.name, got)
		}
	}
}

// TestStore_Close_StopsCheckpointGoroutine verifies that Close() shuts down
// the housekeeping goroutine started by Open() without deadlocking. A leaked
// goroutine would keep the *sql.DB referenced and surface as a CI flake under
// `go test -race` over time.
func TestStore_Close_StopsCheckpointGoroutine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return within 5s; checkpoint goroutine likely leaked")
	}
}

func sampleRow(itemID, repo, kind, status string, exitCode int, inputTokens, outputTokens int64) Row {
	return Row{
		ItemID:       itemID,
		IssueURL:     "https://github.com/" + repo + "/issues/1",
		Repo:         repo,
		IssueKind:    kind,
		Model:        "claude-sonnet-4-6",
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
		CacheRead:    0,
		CacheWrite:   0,
		DurationSec:  60,
		ExitCode:     exitCode,
		Status:       status,
		StartedAt:    "2025-05-04T10:00:00+09:00",
		FinishedAt:   "2025-05-04T10:01:00+09:00",
	}
}

func TestStore_Insert(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	row := sampleRow("item1", "owner/repo", "feat", "In review", 0, 1000, 500)
	if err := s.Insert(ctx, row); err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestStore_MonthlyStats(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	rows := []Row{
		sampleRow("item1", "owner/repo", "feat", "In review", 0, 1000, 500),
		sampleRow("item2", "owner/repo", "fix", "Failed", 1, 200, 100),
	}
	for _, r := range rows {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	stats, err := s.MonthlyStats(ctx, Filter{})
	if err != nil {
		t.Fatalf("MonthlyStats: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("expected 1 month, got %d", len(stats))
	}
	st := stats[0]
	if st.Month != "2025-05" {
		t.Errorf("Month = %q, want %q", st.Month, "2025-05")
	}
	if st.Runs != 2 {
		t.Errorf("Runs = %d, want 2", st.Runs)
	}
	if st.Failures != 1 {
		t.Errorf("Failures = %d, want 1", st.Failures)
	}
	// total_tokens = (1000+500) + (200+100) = 1800
	if st.TotalTokens != 1800 {
		t.Errorf("TotalTokens = %d, want 1800", st.TotalTokens)
	}
}

func TestStore_MonthlyStats_FilterByMonth(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	r1 := sampleRow("item1", "owner/repo", "feat", "In review", 0, 1000, 500)
	r1.StartedAt = "2025-04-01T10:00:00+09:00"
	r1.FinishedAt = "2025-04-01T10:01:00+09:00"

	r2 := sampleRow("item2", "owner/repo", "fix", "In review", 0, 200, 100)

	for _, r := range []Row{r1, r2} {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	stats, err := s.MonthlyStats(ctx, Filter{Month: "2025-05"})
	if err != nil {
		t.Fatalf("MonthlyStats: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("expected 1 month, got %d", len(stats))
	}
	if stats[0].Runs != 1 {
		t.Errorf("Runs = %d, want 1", stats[0].Runs)
	}
}

func TestStore_KindStats(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	rows := []Row{
		sampleRow("item1", "owner/repo", "feat", "In review", 0, 1000, 0),
		sampleRow("item2", "owner/repo", "feat", "In review", 0, 2000, 0),
		sampleRow("item3", "owner/repo", "fix", "In review", 0, 500, 0),
	}
	for _, r := range rows {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	stats, err := s.KindStats(ctx, Filter{})
	if err != nil {
		t.Fatalf("KindStats: %v", err)
	}
	if len(stats) != 2 {
		t.Fatalf("expected 2 kinds, got %d", len(stats))
	}

	var feat, fix KindStat
	for _, st := range stats {
		switch st.Kind {
		case "feat":
			feat = st
		case "fix":
			fix = st
		}
	}

	if feat.Runs != 2 {
		t.Errorf("feat Runs = %d, want 2", feat.Runs)
	}
	// avg = (1000 + 2000) / 2 = 1500
	if feat.AvgTokens != 1500 {
		t.Errorf("feat AvgTokens = %.0f, want 1500", feat.AvgTokens)
	}
	if fix.Runs != 1 {
		t.Errorf("fix Runs = %d, want 1", fix.Runs)
	}
	if fix.AvgTokens != 500 {
		t.Errorf("fix AvgTokens = %.0f, want 500", fix.AvgTokens)
	}
}

func TestStore_RepoStats(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	rows := []Row{
		sampleRow("item1", "owner/repoA", "feat", "In review", 0, 1000, 0),
		sampleRow("item2", "owner/repoA", "fix", "Failed", 1, 500, 0),
		sampleRow("item3", "owner/repoB", "feat", "In review", 0, 2000, 0),
	}
	for _, r := range rows {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	stats, err := s.RepoStats(ctx, Filter{})
	if err != nil {
		t.Fatalf("RepoStats: %v", err)
	}
	if len(stats) != 2 {
		t.Fatalf("expected 2 repos, got %d", len(stats))
	}

	var repoA, repoB RepoStat
	for _, st := range stats {
		switch st.Repo {
		case "owner/repoA":
			repoA = st
		case "owner/repoB":
			repoB = st
		}
	}

	if repoA.Runs != 2 {
		t.Errorf("repoA Runs = %d, want 2", repoA.Runs)
	}
	if repoA.Failures != 1 {
		t.Errorf("repoA Failures = %d, want 1", repoA.Failures)
	}
	if repoA.FailureRate != 50.0 {
		t.Errorf("repoA FailureRate = %.1f, want 50.0", repoA.FailureRate)
	}
	// avg = (1000 + 500) / 2 = 750
	if repoA.AvgTokens != 750 {
		t.Errorf("repoA AvgTokens = %.0f, want 750", repoA.AvgTokens)
	}

	if repoB.Runs != 1 {
		t.Errorf("repoB Runs = %d, want 1", repoB.Runs)
	}
	if repoB.FailureRate != 0 {
		t.Errorf("repoB FailureRate = %.1f, want 0", repoB.FailureRate)
	}
}

func TestStore_RecentRuns(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	rows := []Row{
		sampleRow("item1", "owner/repo", "feat", "In review", 0, 1000, 0),
		sampleRow("item2", "owner/repo", "fix", "Failed", 1, 500, 0),
		sampleRow("item3", "owner/repo", "docs", "In review", 0, 200, 0),
	}
	// 異なる started_at を設定して順序を確認
	rows[0].StartedAt = "2025-05-04T08:00:00+09:00"
	rows[1].StartedAt = "2025-05-04T09:00:00+09:00"
	rows[2].StartedAt = "2025-05-04T10:00:00+09:00"

	for _, r := range rows {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	// 直近2件を取得
	stats, err := s.RecentRuns(ctx, 2, Filter{})
	if err != nil {
		t.Fatalf("RecentRuns: %v", err)
	}
	if len(stats) != 2 {
		t.Fatalf("expected 2 runs, got %d", len(stats))
	}
	// DESC 順なので最新が先頭
	if stats[0].ItemID != "item3" {
		t.Errorf("stats[0].ItemID = %q, want %q", stats[0].ItemID, "item3")
	}
	if stats[1].ItemID != "item2" {
		t.Errorf("stats[1].ItemID = %q, want %q", stats[1].ItemID, "item2")
	}
}

func TestStore_RecentRuns_FilterByKind(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	rows := []Row{
		sampleRow("item1", "owner/repo", "feat", "In review", 0, 1000, 0),
		sampleRow("item2", "owner/repo", "fix", "In review", 0, 500, 0),
	}
	for _, r := range rows {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	stats, err := s.RecentRuns(ctx, 10, Filter{Kind: "feat"})
	if err != nil {
		t.Fatalf("RecentRuns: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("expected 1 run, got %d", len(stats))
	}
	if stats[0].Kind != "feat" {
		t.Errorf("Kind = %q, want %q", stats[0].Kind, "feat")
	}
}

func TestStore_Empty(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	monthly, err := s.MonthlyStats(ctx, Filter{})
	if err != nil {
		t.Fatalf("MonthlyStats: %v", err)
	}
	if len(monthly) != 0 {
		t.Errorf("expected 0 monthly stats, got %d", len(monthly))
	}

	kinds, err := s.KindStats(ctx, Filter{})
	if err != nil {
		t.Fatalf("KindStats: %v", err)
	}
	if len(kinds) != 0 {
		t.Errorf("expected 0 kind stats, got %d", len(kinds))
	}

	repos, err := s.RepoStats(ctx, Filter{})
	if err != nil {
		t.Fatalf("RepoStats: %v", err)
	}
	if len(repos) != 0 {
		t.Errorf("expected 0 repo stats, got %d", len(repos))
	}

	recent, err := s.RecentRuns(ctx, 10, Filter{})
	if err != nil {
		t.Fatalf("RecentRuns: %v", err)
	}
	if len(recent) != 0 {
		t.Errorf("expected 0 recent runs, got %d", len(recent))
	}
}

func TestStore_RepoFilter(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	rows := []Row{
		sampleRow("item1", "owner/repoA", "feat", "In review", 0, 1000, 0),
		sampleRow("item2", "owner/repoB", "fix", "In review", 0, 500, 0),
	}
	for _, r := range rows {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	stats, err := s.RepoStats(ctx, Filter{Repo: "owner/repoA"})
	if err != nil {
		t.Fatalf("RepoStats: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("expected 1 repo, got %d", len(stats))
	}
	if stats[0].Repo != "owner/repoA" {
		t.Errorf("Repo = %q, want %q", stats[0].Repo, "owner/repoA")
	}
}

// TestStore_HasFirstThingRun_FalseWhenNoRow verifies that HasFirstThingRun
// returns false when no first_thing row exists for the given itemID.
func TestStore_HasFirstThingRun_FalseWhenNoRow(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	ran, err := s.HasFirstThingRun(ctx, "item-xyz")
	if err != nil {
		t.Fatalf("HasFirstThingRun: %v", err)
	}
	if ran {
		t.Error("expected false for unknown item, got true")
	}
}

// TestStore_HasFirstThingRun_TrueAfterInsert verifies the cap fires after a
// first_thing row is inserted.
func TestStore_HasFirstThingRun_TrueAfterInsert(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	row := sampleRow("item-ft-1", "owner/repo", "first_thing", "success", 0, 500, 200)
	if err := s.Insert(ctx, row); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	ran, err := s.HasFirstThingRun(ctx, "item-ft-1")
	if err != nil {
		t.Fatalf("HasFirstThingRun: %v", err)
	}
	if !ran {
		t.Error("expected true after insert, got false")
	}
}

// TestStore_HasFirstThingRun_OtherKindDoesNotTrigger verifies that a row with
// a different issue_kind (e.g. "feat") does not count as a first_thing run.
func TestStore_HasFirstThingRun_OtherKindDoesNotTrigger(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	row := sampleRow("item-ft-2", "owner/repo", "feat", "success", 0, 1000, 500)
	if err := s.Insert(ctx, row); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	ran, err := s.HasFirstThingRun(ctx, "item-ft-2")
	if err != nil {
		t.Fatalf("HasFirstThingRun: %v", err)
	}
	if ran {
		t.Error("expected false for non-first_thing kind, got true")
	}
}

// TestStore_HasFirstThingRun_FalseForErrorStatus verifies that an error row
// does not trigger the cap — re-flip after failure must allow re-verification.
func TestStore_HasFirstThingRun_FalseForErrorStatus(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	row := sampleRow("item-ft-err", "owner/repo", "first_thing", "error", 1, 500, 200)
	if err := s.Insert(ctx, row); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	ran, err := s.HasFirstThingRun(ctx, "item-ft-err")
	if err != nil {
		t.Fatalf("HasFirstThingRun: %v", err)
	}
	if ran {
		t.Error("expected false for error-status row, got true (re-flip after failure must allow re-verification)")
	}
}

// TestStore_HasFirstThingRun_TrueOnlyAfterSuccess verifies that the cap fires
// when a success row exists even if a prior error row also exists.
func TestStore_HasFirstThingRun_TrueOnlyAfterSuccess(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	errRow := sampleRow("item-ft-mixed", "owner/repo", "first_thing", "error", 1, 500, 200)
	errRow.StartedAt = "2025-05-04T10:00:00+09:00"
	errRow.FinishedAt = "2025-05-04T10:01:00+09:00"
	if err := s.Insert(ctx, errRow); err != nil {
		t.Fatalf("Insert error row: %v", err)
	}

	// Before success: cap must not fire.
	ran, err := s.HasFirstThingRun(ctx, "item-ft-mixed")
	if err != nil {
		t.Fatalf("HasFirstThingRun after error: %v", err)
	}
	if ran {
		t.Error("expected false after only error row, got true")
	}

	successRow := sampleRow("item-ft-mixed", "owner/repo", "first_thing", "success", 0, 600, 300)
	successRow.StartedAt = "2025-05-04T11:00:00+09:00"
	successRow.FinishedAt = "2025-05-04T11:01:00+09:00"
	if err := s.Insert(ctx, successRow); err != nil {
		t.Fatalf("Insert success row: %v", err)
	}

	// After success: cap must fire.
	ran, err = s.HasFirstThingRun(ctx, "item-ft-mixed")
	if err != nil {
		t.Fatalf("HasFirstThingRun after success: %v", err)
	}
	if !ran {
		t.Error("expected true after success row, got false")
	}
}

// TestStore_HasFirstThingRun_IsolatedByItemID verifies that a first_thing run
// for one item does not affect another item's cap.
func TestStore_HasFirstThingRun_IsolatedByItemID(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	row := sampleRow("item-ft-3", "owner/repo", "first_thing", "success", 0, 500, 200)
	if err := s.Insert(ctx, row); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	ran, err := s.HasFirstThingRun(ctx, "item-ft-4")
	if err != nil {
		t.Fatalf("HasFirstThingRun: %v", err)
	}
	if ran {
		t.Error("expected false for different itemID, got true")
	}
}

// TestStore_InsertBotEvent_Validation rejects empty thread_key/event so
// callers cannot accidentally write rows that the detail UI cannot
// resolve back to an issue.
func TestStore_InsertBotEvent_Validation(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	cases := []BotEventInsert{
		{ThreadKey: "", Event: "x"},
		{ThreadKey: "o/r#1", Event: ""},
	}
	for _, ev := range cases {
		if err := s.InsertBotEvent(ctx, ev); err == nil {
			t.Errorf("InsertBotEvent(%+v) returned nil, want validation error", ev)
		}
	}
}

// TestStore_InsertBotEvent_BodyTruncation ensures a noisy body is capped
// at BotEventBodyMaxBytes with a `…` tail so an oversized comment
// payload cannot blow up the DB file.
func TestStore_InsertBotEvent_BodyTruncation(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	huge := make([]byte, BotEventBodyMaxBytes+2048)
	for i := range huge {
		huge[i] = 'x'
	}
	if err := s.InsertBotEvent(ctx, BotEventInsert{
		ThreadKey: "o/r#1",
		Event:     "bot.dispatch.replied",
		Body:      string(huge),
	}); err != nil {
		t.Fatalf("InsertBotEvent: %v", err)
	}

	rows, err := s.ListBotEvents(ctx, "o/r#1", 0)
	if err != nil {
		t.Fatalf("ListBotEvents: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want 1", len(rows))
	}
	if len(rows[0].Body) != BotEventBodyMaxBytes {
		t.Errorf("len(body) = %d, want %d", len(rows[0].Body), BotEventBodyMaxBytes)
	}
	if rows[0].Body[len(rows[0].Body)-len("…"):] != "…" {
		t.Errorf("body does not end with '…': %q", rows[0].Body[len(rows[0].Body)-8:])
	}
}

// TestStore_ListBotEvents_OrdersByAtDesc verifies that ListBotEvents
// returns the most-recent event first (the timeline UI renders top→bottom
// newest-first).
func TestStore_ListBotEvents_OrdersByAtDesc(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	events := []BotEventInsert{
		{ThreadKey: "o/r#1", Event: "bot.dispatch.received", At: "2026-05-01T10:00:00Z"},
		{ThreadKey: "o/r#1", Event: "bot.dispatch.replied", At: "2026-05-01T10:00:02Z"},
		{ThreadKey: "o/r#1", Event: "status.transition", At: "2026-05-01T10:00:01Z"},
	}
	for _, ev := range events {
		if err := s.InsertBotEvent(ctx, ev); err != nil {
			t.Fatalf("InsertBotEvent(%s): %v", ev.Event, err)
		}
	}

	rows, err := s.ListBotEvents(ctx, "o/r#1", 0)
	if err != nil {
		t.Fatalf("ListBotEvents: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("len(rows) = %d, want 3", len(rows))
	}
	if rows[0].Event != "bot.dispatch.replied" {
		t.Errorf("rows[0].Event = %q, want bot.dispatch.replied (latest first)", rows[0].Event)
	}
	if rows[2].Event != "bot.dispatch.received" {
		t.Errorf("rows[2].Event = %q, want bot.dispatch.received (oldest last)", rows[2].Event)
	}
}

// TestStore_ListBotEvents_FiltersByThreadKey checks one thread does not
// see another thread's events.
func TestStore_ListBotEvents_FiltersByThreadKey(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	for _, ev := range []BotEventInsert{
		{ThreadKey: "o/r#1", Event: "bot.dispatch.received"},
		{ThreadKey: "o/r#2", Event: "bot.dispatch.received"},
	} {
		if err := s.InsertBotEvent(ctx, ev); err != nil {
			t.Fatalf("InsertBotEvent: %v", err)
		}
	}

	rows, err := s.ListBotEvents(ctx, "o/r#1", 0)
	if err != nil {
		t.Fatalf("ListBotEvents: %v", err)
	}
	if len(rows) != 1 || rows[0].ThreadKey != "o/r#1" {
		t.Errorf("got %d rows for o/r#1; want exactly 1 with thread o/r#1", len(rows))
	}
}

// TestStore_HasBotEventOfType verifies that HasBotEventOfType returns true only
// when a row exists with the exact event type for the given thread (#359).
func TestStore_HasBotEventOfType(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	for _, ev := range []BotEventInsert{
		{ThreadKey: "o/r#1", Event: "bot.backlog_rocket.marker_added"},
		{ThreadKey: "o/r#1", Event: "bot.backlog_rocket.flip"},
		{ThreadKey: "o/r#2", Event: "bot.backlog_rocket.marker_added"},
	} {
		if err := s.InsertBotEvent(ctx, ev); err != nil {
			t.Fatalf("InsertBotEvent: %v", err)
		}
	}

	t.Run("match thread and event", func(t *testing.T) {
		ok, err := s.HasBotEventOfType(ctx, "o/r#1", "bot.backlog_rocket.flip")
		if err != nil {
			t.Fatalf("HasBotEventOfType: %v", err)
		}
		if !ok {
			t.Error("got false, want true for existing event type")
		}
	})
	t.Run("event type missing for thread", func(t *testing.T) {
		ok, err := s.HasBotEventOfType(ctx, "o/r#2", "bot.backlog_rocket.flip")
		if err != nil {
			t.Fatalf("HasBotEventOfType: %v", err)
		}
		if ok {
			t.Error("got true, want false: flip not recorded for o/r#2")
		}
	})
	t.Run("thread not found", func(t *testing.T) {
		ok, err := s.HasBotEventOfType(ctx, "o/r#99", "bot.backlog_rocket.flip")
		if err != nil {
			t.Fatalf("HasBotEventOfType: %v", err)
		}
		if ok {
			t.Error("got true, want false for unknown thread")
		}
	})
	t.Run("empty threadKey returns false", func(t *testing.T) {
		ok, err := s.HasBotEventOfType(ctx, "", "bot.backlog_rocket.flip")
		if err != nil {
			t.Fatalf("HasBotEventOfType: %v", err)
		}
		if ok {
			t.Error("got true, want false for empty threadKey")
		}
	})
}

// TestStore_GetThreadSummary_NotFound returns ok=false (not an error)
// when the row does not exist so the API layer can map it to 404.
func TestStore_GetThreadSummary_NotFound(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	_, ok, err := s.GetThreadSummary(ctx, "missing/repo#42")
	if err != nil {
		t.Fatalf("GetThreadSummary: %v", err)
	}
	if ok {
		t.Error("ok = true on missing row, want false")
	}
}

// TestStore_ListThreadSummaries_OrdersByLastActionAt verifies that threads are
// ordered by MAX(bot_events.at) rather than last_response_at, so a thread with
// a recent status-transition event appears before a thread whose last_response_at
// is older — even when the latter's last_response_at is more recent.
func TestStore_ListThreadSummaries_OrdersByLastActionAt(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	db := s.StateDB()

	// thread A: old last_response_at, but will get a very recent bot_event
	_, err := db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, last_response_at, updated_at)
		VALUES (?, ?, ?)`, "o/r#1", "2026-05-01T10:00:00Z", "2026-05-01T10:00:00Z")
	if err != nil {
		t.Fatalf("insert o/r#1: %v", err)
	}
	// thread B: newer last_response_at, but no bot_events
	_, err = db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, last_response_at, updated_at)
		VALUES (?, ?, ?)`, "o/r#2", "2026-05-02T10:00:00Z", "2026-05-02T10:00:00Z")
	if err != nil {
		t.Fatalf("insert o/r#2: %v", err)
	}

	// Add a more-recent event for thread A so its last_action_at beats B.
	if err := s.InsertBotEvent(ctx, BotEventInsert{
		ThreadKey: "o/r#1",
		Event:     "status.transition",
		At:        "2026-05-03T12:00:00Z",
	}); err != nil {
		t.Fatalf("InsertBotEvent: %v", err)
	}

	summaries, err := s.ListThreadSummaries(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("len(summaries) = %d, want 2", len(summaries))
	}
	if summaries[0].ThreadKey != "o/r#1" {
		t.Errorf("summaries[0].ThreadKey = %q, want o/r#1 (thread A has more recent event)",
			summaries[0].ThreadKey)
	}
	if summaries[0].LastActionAt != "2026-05-03T12:00:00Z" {
		t.Errorf("summaries[0].LastActionAt = %q, want 2026-05-03T12:00:00Z",
			summaries[0].LastActionAt)
	}
	// thread B has no events; last_action_at should fall back to its updated_at
	if summaries[1].LastActionAt == "" {
		t.Errorf("summaries[1].LastActionAt is empty, want updated_at fallback")
	}
}

// TestStore_GetThreadSummary_LastActionAt verifies that LastActionAt is set
// from the most-recent bot_events.at when events exist, and falls back to
// updated_at when no events are present.
func TestStore_GetThreadSummary_LastActionAt(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	db := s.StateDB()

	_, err := db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, updated_at)
		VALUES (?, ?)`, "o/r#10", "2026-05-01T08:00:00Z")
	if err != nil {
		t.Fatalf("insert: %v", err)
	}

	// No events yet — should fall back to updated_at.
	ts, ok, err := s.GetThreadSummary(ctx, "o/r#10")
	if err != nil {
		t.Fatalf("GetThreadSummary (no events): %v", err)
	}
	if !ok {
		t.Fatal("expected ok=true")
	}
	if ts.LastActionAt != "2026-05-01T08:00:00Z" {
		t.Errorf("LastActionAt = %q, want 2026-05-01T08:00:00Z (fallback to updated_at)", ts.LastActionAt)
	}

	// Insert two events; LastActionAt must be the later one.
	if err := s.InsertBotEvent(ctx, BotEventInsert{
		ThreadKey: "o/r#10", Event: "status.transition", At: "2026-05-02T10:00:00Z",
	}); err != nil {
		t.Fatalf("InsertBotEvent early: %v", err)
	}
	if err := s.InsertBotEvent(ctx, BotEventInsert{
		ThreadKey: "o/r#10", Event: "status.transition", At: "2026-05-02T12:00:00Z",
	}); err != nil {
		t.Fatalf("InsertBotEvent late: %v", err)
	}

	ts, ok, err = s.GetThreadSummary(ctx, "o/r#10")
	if err != nil {
		t.Fatalf("GetThreadSummary (with events): %v", err)
	}
	if !ok {
		t.Fatal("expected ok=true")
	}
	if ts.LastActionAt != "2026-05-02T12:00:00Z" {
		t.Errorf("LastActionAt = %q, want 2026-05-02T12:00:00Z (MAX of bot_events.at)", ts.LastActionAt)
	}
}

// seedBotThread inserts a minimal bot_threads row for testing.
func seedBotThread(t *testing.T, s *Store, threadKey string) {
	t.Helper()
	_, err := s.StateDB().Exec(
		`INSERT INTO bot_threads (thread_key, updated_at) VALUES (?, ?)`,
		threadKey, "2026-05-01T00:00:00Z",
	)
	if err != nil {
		t.Fatalf("seedBotThread %q: %v", threadKey, err)
	}
}

// seedBotQuota inserts a bot_quota row for testing.
func seedBotQuota(t *testing.T, s *Store, threadKey, mode string, inputTokens, outputTokens int64) {
	t.Helper()
	_, err := s.StateDB().Exec(
		`INSERT INTO bot_quota (thread_key, mode, total_input_tokens, total_output_tokens) VALUES (?, ?, ?, ?)`,
		threadKey, mode, inputTokens, outputTokens,
	)
	if err != nil {
		t.Fatalf("seedBotQuota %q mode=%q: %v", threadKey, mode, err)
	}
}

// seedMetricsRow inserts a metrics row for testing.
func seedMetricsRow(t *testing.T, s *Store, issueURL string, inputTokens, outputTokens int64) {
	t.Helper()
	_, err := s.MetricsDB().Exec(
		`INSERT INTO metrics (item_id, issue_url, repo, issue_kind, model,
		  input_tokens, output_tokens, cache_read, cache_write,
		  duration_sec, exit_code, status, started_at, finished_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, 60, 0, 'success', '2026-05-01T00:00:00Z', '2026-05-01T00:01:00Z')`,
		"PVTI_test", issueURL, "owner/repo", "feat", "claude-sonnet-4-6",
		inputTokens, outputTokens,
	)
	if err != nil {
		t.Fatalf("seedMetricsRow %q: %v", issueURL, err)
	}
}

// TestStore_ListThreadSummaries_AggregatesImplTokens verifies that both
// bot_quota (Q&A) and metrics (impl) tokens are summed into the result.
func TestStore_ListThreadSummaries_AggregatesImplTokens(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	seedBotThread(t, s, "owner/repo#1")
	// Q&A tokens: issue_ops + pr_ops modes
	seedBotQuota(t, s, "owner/repo#1", "issue_ops", 100, 200)
	seedBotQuota(t, s, "owner/repo#1", "pr_ops", 50, 100)
	// impl run tokens in metrics
	seedMetricsRow(t, s, "https://github.com/owner/repo/issues/1", 300, 600)
	seedMetricsRow(t, s, "https://github.com/owner/repo/issues/1", 150, 300)

	summaries, err := s.ListThreadSummaries(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len(summaries) = %d, want 1", len(summaries))
	}
	ts := summaries[0]

	wantQAIn := int64(150)    // 100 + 50
	wantQAOut := int64(300)   // 200 + 100
	wantImplIn := int64(450)  // 300 + 150
	wantImplOut := int64(900) // 600 + 300

	if ts.QAInputTokens != wantQAIn {
		t.Errorf("QAInputTokens = %d, want %d", ts.QAInputTokens, wantQAIn)
	}
	if ts.QAOutputTokens != wantQAOut {
		t.Errorf("QAOutputTokens = %d, want %d", ts.QAOutputTokens, wantQAOut)
	}
	if ts.ImplInputTokens != wantImplIn {
		t.Errorf("ImplInputTokens = %d, want %d", ts.ImplInputTokens, wantImplIn)
	}
	if ts.ImplOutputTokens != wantImplOut {
		t.Errorf("ImplOutputTokens = %d, want %d", ts.ImplOutputTokens, wantImplOut)
	}
	wantTotalIn := wantQAIn + wantImplIn
	wantTotalOut := wantQAOut + wantImplOut
	if ts.TotalInputTokens != wantTotalIn {
		t.Errorf("TotalInputTokens = %d, want %d", ts.TotalInputTokens, wantTotalIn)
	}
	if ts.TotalOutputTokens != wantTotalOut {
		t.Errorf("TotalOutputTokens = %d, want %d", ts.TotalOutputTokens, wantTotalOut)
	}
}

// TestStore_GetThreadSummary_AggregatesImplTokens verifies the single-thread
// version of the aggregation.
func TestStore_GetThreadSummary_AggregatesImplTokens(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	seedBotThread(t, s, "owner/repo#2")
	seedBotQuota(t, s, "owner/repo#2", "issue_ops", 67, 50778)
	seedMetricsRow(t, s, "https://github.com/owner/repo/issues/2", 156, 67932)

	ts, ok, err := s.GetThreadSummary(ctx, "owner/repo#2")
	if err != nil {
		t.Fatalf("GetThreadSummary: %v", err)
	}
	if !ok {
		t.Fatal("expected ok=true")
	}

	if ts.QAInputTokens != 67 || ts.QAOutputTokens != 50778 {
		t.Errorf("QA tokens = %d/%d, want 67/50778", ts.QAInputTokens, ts.QAOutputTokens)
	}
	if ts.ImplInputTokens != 156 || ts.ImplOutputTokens != 67932 {
		t.Errorf("Impl tokens = %d/%d, want 156/67932", ts.ImplInputTokens, ts.ImplOutputTokens)
	}
	if ts.TotalInputTokens != 223 || ts.TotalOutputTokens != 118710 {
		t.Errorf("Total tokens = %d/%d, want 223/118710", ts.TotalInputTokens, ts.TotalOutputTokens)
	}
}

// TestStore_ListThreadSummaries_ZeroImplWhenNoMetrics verifies that a thread
// with only Q&A tokens (no metrics rows) returns the Q&A values correctly
// without zeroing anything out.
func TestStore_ListThreadSummaries_ZeroImplWhenNoMetrics(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	seedBotThread(t, s, "owner/repo#3")
	seedBotQuota(t, s, "owner/repo#3", "issue_ops", 10, 4229)

	summaries, err := s.ListThreadSummaries(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len(summaries) = %d, want 1", len(summaries))
	}
	ts := summaries[0]
	if ts.QAInputTokens != 10 || ts.QAOutputTokens != 4229 {
		t.Errorf("QA tokens = %d/%d, want 10/4229", ts.QAInputTokens, ts.QAOutputTokens)
	}
	if ts.ImplInputTokens != 0 || ts.ImplOutputTokens != 0 {
		t.Errorf("Impl tokens = %d/%d, want 0/0 (no metrics rows)", ts.ImplInputTokens, ts.ImplOutputTokens)
	}
	if ts.TotalInputTokens != 10 || ts.TotalOutputTokens != 4229 {
		t.Errorf("Total tokens = %d/%d, want 10/4229", ts.TotalInputTokens, ts.TotalOutputTokens)
	}
}

// TestStore_ListThreadSummaries_QAModeExclusiveFilter verifies that impl-run
// tokens accidentally written to bot_quota under a non-QA mode are NOT
// double-counted (only issue_ops and pr_ops are summed as Q&A).
func TestStore_ListThreadSummaries_QAModeExclusiveFilter(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	seedBotThread(t, s, "owner/repo#4")
	// Legitimate Q&A bucket
	seedBotQuota(t, s, "owner/repo#4", "issue_ops", 100, 200)
	// Hypothetical impl-run row that landed in bot_quota under a different mode
	seedBotQuota(t, s, "owner/repo#4", "qa", 9999, 9999)
	// Actual impl tokens in metrics
	seedMetricsRow(t, s, "https://github.com/owner/repo/issues/4", 300, 600)

	summaries, err := s.ListThreadSummaries(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len(summaries) = %d, want 1", len(summaries))
	}
	ts := summaries[0]
	// Only issue_ops counts as Q&A (qa mode is excluded)
	if ts.QAInputTokens != 100 || ts.QAOutputTokens != 200 {
		t.Errorf("QA tokens = %d/%d, want 100/200 (qa mode must be excluded)", ts.QAInputTokens, ts.QAOutputTokens)
	}
	// Impl comes from metrics only
	if ts.ImplInputTokens != 300 || ts.ImplOutputTokens != 600 {
		t.Errorf("Impl tokens = %d/%d, want 300/600", ts.ImplInputTokens, ts.ImplOutputTokens)
	}
}

// TestStore_ListThreadSummaries_UnknownIssueURL verifies that a metrics row
// with a non-GitHub issue_url is silently skipped (not included in any thread)
// and does not cause an error.
func TestStore_ListThreadSummaries_UnknownIssueURL(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	seedBotThread(t, s, "owner/repo#5")
	seedBotQuota(t, s, "owner/repo#5", "issue_ops", 10, 20)
	// Insert a metrics row with a malformed issue_url that cannot be converted
	_, err := s.MetricsDB().Exec(
		`INSERT INTO metrics (item_id, issue_url, repo, issue_kind, model,
		  input_tokens, output_tokens, cache_read, cache_write,
		  duration_sec, exit_code, status, started_at, finished_at)
		 VALUES ('x', 'not-a-github-url', 'r', 'feat', 'm', 999, 999, 0, 0, 1, 0, 'ok', '2026-05-01T00:00:00Z', '2026-05-01T00:01:00Z')`,
	)
	if err != nil {
		t.Fatalf("seed bad metrics row: %v", err)
	}

	summaries, err := s.ListThreadSummaries(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries must not error on unknown issue_url: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len(summaries) = %d, want 1", len(summaries))
	}
	ts := summaries[0]
	// Unknown URL must not bleed into any thread's impl tokens
	if ts.ImplInputTokens != 0 {
		t.Errorf("ImplInputTokens = %d, want 0 (unknown URL must be skipped)", ts.ImplInputTokens)
	}
}

// TestStore_APIResponseTotalsEqualBreakdownSum verifies the invariant
// total_* == qa_* + impl_* for both list and detail queries.
func TestStore_APIResponseTotalsEqualBreakdownSum(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	seedBotThread(t, s, "owner/repo#6")
	seedBotQuota(t, s, "owner/repo#6", "issue_ops", 100, 200)
	seedBotQuota(t, s, "owner/repo#6", "pr_ops", 50, 100)
	seedMetricsRow(t, s, "https://github.com/owner/repo/issues/6", 300, 600)

	// Test via ListThreadSummaries
	summaries, err := s.ListThreadSummaries(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len(summaries) = %d, want 1", len(summaries))
	}
	ts := summaries[0]
	if ts.TotalInputTokens != ts.QAInputTokens+ts.ImplInputTokens {
		t.Errorf("TotalInput %d != QAInput %d + ImplInput %d",
			ts.TotalInputTokens, ts.QAInputTokens, ts.ImplInputTokens)
	}
	if ts.TotalOutputTokens != ts.QAOutputTokens+ts.ImplOutputTokens {
		t.Errorf("TotalOutput %d != QAOutput %d + ImplOutput %d",
			ts.TotalOutputTokens, ts.QAOutputTokens, ts.ImplOutputTokens)
	}

	// Test via GetThreadSummary
	detail, ok, err := s.GetThreadSummary(ctx, "owner/repo#6")
	if err != nil {
		t.Fatalf("GetThreadSummary: %v", err)
	}
	if !ok {
		t.Fatal("expected ok=true")
	}
	if detail.TotalInputTokens != detail.QAInputTokens+detail.ImplInputTokens {
		t.Errorf("detail TotalInput %d != QAInput %d + ImplInput %d",
			detail.TotalInputTokens, detail.QAInputTokens, detail.ImplInputTokens)
	}
	if detail.TotalOutputTokens != detail.QAOutputTokens+detail.ImplOutputTokens {
		t.Errorf("detail TotalOutput %d != QAOutput %d + ImplOutput %d",
			detail.TotalOutputTokens, detail.QAOutputTokens, detail.ImplOutputTokens)
	}
}

// TestStore_StaleSchemaVersion_Detection verifies that after a "newer binary"
// writes a higher user_version, the stale condition (dbVer > BinarySchemaVersion)
// is detectable for the warning in cmd/daemon.go.
func TestStore_StaleSchemaVersion_Detection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")

	// First open: simulates a newer binary that wrote a higher schema version.
	s1, err := Open(path)
	if err != nil {
		t.Fatalf("Open #1: %v", err)
	}
	newerVer := BinarySchemaVersion + 1
	if _, execErr := s1.MetricsDB().Exec(fmt.Sprintf("PRAGMA user_version = %d", newerVer)); execErr != nil {
		t.Fatalf("set user_version: %v", execErr)
	}
	_ = s1.Close()

	// Second open: simulates the current (older) binary seeing the newer DB.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("Open #2: %v", err)
	}
	defer func() { _ = s2.Close() }()

	dbVer, err := s2.SchemaVersion()
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	// The stale condition must be detectable
	if dbVer <= BinarySchemaVersion {
		t.Errorf("dbVer = %d, want > BinarySchemaVersion (%d) to simulate stale binary detection",
			dbVer, BinarySchemaVersion)
	}
}

func TestStore_GitHubRateLimits_UpsertAndList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	reset := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	if err := s.UpsertGitHubRateLimit(ctx, "graphql", 5000, 4523, reset); err != nil {
		t.Fatalf("UpsertGitHubRateLimit graphql: %v", err)
	}
	if err := s.UpsertGitHubRateLimit(ctx, "core", 5000, 189, reset); err != nil {
		t.Fatalf("UpsertGitHubRateLimit core: %v", err)
	}

	rows, err := s.ListGitHubRateLimits(ctx)
	if err != nil {
		t.Fatalf("ListGitHubRateLimits: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("len = %d, want 2", len(rows))
	}
	// Ordered by resource name: core < graphql
	if rows[0].Resource != "core" {
		t.Errorf("rows[0].Resource = %q, want %q", rows[0].Resource, "core")
	}
	if rows[1].Resource != "graphql" {
		t.Errorf("rows[1].Resource = %q, want %q", rows[1].Resource, "graphql")
	}
	if rows[1].Limit != 5000 || rows[1].Remaining != 4523 {
		t.Errorf("graphql row: limit=%d remaining=%d, want 5000/4523", rows[1].Limit, rows[1].Remaining)
	}

	// Upsert overwrites existing row
	if err := s.UpsertGitHubRateLimit(ctx, "graphql", 5000, 1, reset); err != nil {
		t.Fatalf("UpsertGitHubRateLimit (overwrite): %v", err)
	}
	rows2, _ := s.ListGitHubRateLimits(ctx)
	for _, r := range rows2 {
		if r.Resource == "graphql" && r.Remaining != 1 {
			t.Errorf("after overwrite: remaining = %d, want 1", r.Remaining)
		}
	}
}

// TestStore_Open_PRAGMASettings verifies that a file-backed DB opened with Open()
// has WAL journal mode and a positive busy_timeout on every connection so that
// concurrent goroutines cannot immediately receive SQLITE_BUSY (issue #360).
func TestStore_Open_PRAGMASettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()

	// Both DBs (state.db, metrics.db) must have WAL and busy_timeout because
	// the writer/reader contention happens on both files independently after
	// the #378 split — checking only one would let a regression on the other
	// reproduce #360 silently.
	for _, c := range []struct {
		name string
		db   *sql.DB
	}{
		{"metrics", s.MetricsDB()},
		{"state", s.StateDB()},
	} {
		var mode string
		if err := c.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
			t.Fatalf("%s: query journal_mode: %v", c.name, err)
		}
		if mode != "wal" {
			t.Errorf("%s: journal_mode = %q, want %q", c.name, mode, "wal")
		}

		var timeout int
		if err := c.db.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil {
			t.Fatalf("%s: query busy_timeout: %v", c.name, err)
		}
		if timeout <= 0 {
			t.Errorf("%s: busy_timeout = %d, want > 0 (needed to survive concurrent writes)", c.name, timeout)
		}
	}
}

// TestStore_ConcurrentWrites_NoBusyError reproduces the SQLITE_BUSY race from
// issue #360: a long write transaction (tickFetchItems Upsert) and a concurrent
// single-row write (recordNonTasksStatus SetLastSeenStatus) must not fail.
// Without busy_timeout the second writer gets SQLITE_BUSY immediately.
func TestStore_ConcurrentWrites_NoBusyError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()

	db := s.StateDB()
	ctx := context.Background()

	// Goroutine A: holds an open write transaction for 100 ms (simulates a
	// large Upsert from tickFetchItems keeping the write lock for a while).
	txReady := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tx, txErr := db.BeginTx(ctx, nil)
		if txErr != nil {
			txReady <- txErr
			return
		}
		// Execute a write to promote the deferred tx to a write transaction.
		_, txErr = tx.ExecContext(ctx, `INSERT OR IGNORE INTO bot_threads
			(thread_key, created_at, updated_at)
			VALUES ('holder', strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`)
		if txErr != nil {
			_ = tx.Rollback()
			txReady <- txErr
			return
		}
		txReady <- nil // signal: write lock is now held
		time.Sleep(100 * time.Millisecond)
		_ = tx.Rollback()
	}()

	if err := <-txReady; err != nil {
		t.Fatalf("goroutine A write setup: %v", err)
	}

	// Goroutine B (main): write while A holds the write lock. Without
	// busy_timeout this returns SQLITE_BUSY immediately (error code 5).
	_, err = db.ExecContext(ctx, `INSERT OR IGNORE INTO bot_threads
		(thread_key, created_at, updated_at)
		VALUES ('contender', strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`)
	if err != nil {
		t.Errorf("concurrent write failed (SQLITE_BUSY?): %v", err)
	}

	wg.Wait()
}

func TestStore_SummarizeGitHubAPICalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()
	past := now.Add(-30 * time.Minute) // within 1h window
	old := now.Add(-90 * time.Minute)  // outside 1h window

	insertEvent := func(op, phase, level, ts string) {
		t.Helper()
		_, execErr := s.stateDB.ExecContext(ctx,
			`INSERT INTO sys_events (op, phase, op_id, scope, level, ts) VALUES (?, ?, ?, ?, ?, ?)`,
			op, phase, "test-id", "daemon", level, ts,
		)
		if execErr != nil {
			t.Fatalf("insert sys_event: %v", execErr)
		}
	}

	// Within window: 3 FetchItems ok, 1 FetchItems error, 2 PostComment ok
	insertEvent("projects.FetchItems", "ok", "INFO", past.Format(time.RFC3339Nano))
	insertEvent("projects.FetchItems", "ok", "INFO", past.Format(time.RFC3339Nano))
	insertEvent("projects.FetchItems", "ok", "INFO", past.Format(time.RFC3339Nano))
	insertEvent("projects.FetchItems", "error", "ERROR", past.Format(time.RFC3339Nano))
	insertEvent("issues.PostComment", "ok", "INFO", past.Format(time.RFC3339Nano))
	insertEvent("issues.PostComment", "ok", "INFO", past.Format(time.RFC3339Nano))

	// Outside window: must not appear
	insertEvent("projects.FetchItems", "ok", "INFO", old.Format(time.RFC3339Nano))

	// Non-GitHub op: must not appear
	insertEvent("runner.Run", "ok", "INFO", past.Format(time.RFC3339Nano))

	since := now.Add(-time.Hour)
	stats, err := s.SummarizeGitHubAPICalls(ctx, since)
	if err != nil {
		t.Fatalf("SummarizeGitHubAPICalls: %v", err)
	}

	statMap := make(map[string]GitHubAPICallStat)
	for _, st := range stats {
		statMap[st.Op] = st
	}

	fi, ok := statMap["projects.FetchItems"]
	if !ok {
		t.Fatal("projects.FetchItems not in result")
	}
	if fi.Count != 4 {
		t.Errorf("FetchItems count = %d, want 4", fi.Count)
	}
	if fi.ErrorCount != 1 {
		t.Errorf("FetchItems error_count = %d, want 1", fi.ErrorCount)
	}

	pc, ok := statMap["issues.PostComment"]
	if !ok {
		t.Fatal("issues.PostComment not in result")
	}
	if pc.Count != 2 {
		t.Errorf("PostComment count = %d, want 2", pc.Count)
	}
	if pc.ErrorCount != 0 {
		t.Errorf("PostComment error_count = %d, want 0", pc.ErrorCount)
	}

	if _, ok := statMap["runner.Run"]; ok {
		t.Error("runner.Run must not appear in summary (not a GitHub API op)")
	}
}
