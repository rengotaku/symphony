package metrics

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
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
	_, err = s1.DB().Exec(`INSERT INTO bot_quota (thread_key, mode, turns_in_window) VALUES (?, ?, ?)`,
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
	row := s2.DB().QueryRow(`SELECT turns_in_window FROM bot_quota WHERE thread_key = ? AND mode = ?`,
		"o/r#1", "issue_ops")
	if err := row.Scan(&turns); err != nil {
		t.Fatalf("read seeded row: %v", err)
	}
	if turns != 3 {
		t.Errorf("turns_in_window = %d, want 3 (reopen must preserve rows)", turns)
	}

	// The composite primary key must reject a duplicate (thread_key, mode).
	_, err = s2.DB().Exec(`INSERT INTO bot_quota (thread_key, mode, turns_in_window) VALUES (?, ?, ?)`,
		"o/r#1", "issue_ops", 99)
	if err == nil {
		t.Fatal("expected primary key conflict on duplicate (thread_key, mode); got nil")
	}

	// A different mode for the same thread must coexist (independent buckets).
	if _, err := s2.DB().Exec(`INSERT INTO bot_quota (thread_key, mode, turns_in_window) VALUES (?, ?, ?)`,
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
	db := s.DB()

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

	summaries, err := s.ListThreadSummaries(ctx, 0)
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
	db := s.DB()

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

// sampleImplRow returns a Row that represents an impl run (non-Q&A kind).
func sampleImplRow(itemID, threadKey, issueKind string, inputTokens, outputTokens int64) Row {
	// Derive the repo part from the thread key ("owner/repo#N" → "owner/repo")
	repo, _, _ := strings.Cut(threadKey, "#")
	issueURL, _ := threadKeyToIssueURL(threadKey)
	return Row{
		ItemID:       itemID,
		IssueURL:     issueURL,
		Repo:         repo,
		IssueKind:    issueKind,
		Model:        "claude-sonnet-4-6",
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
		DurationSec:  60,
		ExitCode:     0,
		Status:       "success",
		StartedAt:    "2026-05-14T10:00:00Z",
		FinishedAt:   "2026-05-14T10:01:00Z",
	}
}

// TestStore_ListThreadSummaries_AggregatesImplTokens verifies that
// ListThreadSummaries adds impl-run tokens from the metrics table on top of
// bot_quota Q&A tokens, and that Total* equals the sum.
func TestStore_ListThreadSummaries_AggregatesImplTokens(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	db := s.DB()

	// Seed bot_threads row.
	_, err := db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, updated_at)
		VALUES (?, ?)`, "owner/repo#1", "2026-05-14T10:00:00Z")
	if err != nil {
		t.Fatalf("insert bot_threads: %v", err)
	}

	// Seed bot_quota Q&A rows (issue_ops + pr_ops).
	_, err = db.ExecContext(ctx,
		`INSERT INTO bot_quota (thread_key, mode, total_input_tokens, total_output_tokens)
		 VALUES (?, ?, ?, ?)`, "owner/repo#1", "issue_ops", 100, 200)
	if err != nil {
		t.Fatalf("insert issue_ops: %v", err)
	}
	_, err = db.ExecContext(ctx,
		`INSERT INTO bot_quota (thread_key, mode, total_input_tokens, total_output_tokens)
		 VALUES (?, ?, ?, ?)`, "owner/repo#1", "pr_ops", 50, 75)
	if err != nil {
		t.Fatalf("insert pr_ops: %v", err)
	}

	// Seed metrics impl runs (two runs).
	for _, r := range []Row{
		sampleImplRow("item-a", "owner/repo#1", "feat", 300, 600),
		sampleImplRow("item-b", "owner/repo#1", "fix", 200, 400),
	} {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert metrics: %v", err)
		}
	}

	summaries, err := s.ListThreadSummaries(ctx, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len = %d, want 1", len(summaries))
	}
	got := summaries[0]

	// Q&A: issue_ops(100,200) + pr_ops(50,75)
	if got.QAInputTokens != 150 {
		t.Errorf("QAInputTokens = %d, want 150", got.QAInputTokens)
	}
	if got.QAOutputTokens != 275 {
		t.Errorf("QAOutputTokens = %d, want 275", got.QAOutputTokens)
	}
	// Impl: feat(300,600) + fix(200,400)
	if got.ImplInputTokens != 500 {
		t.Errorf("ImplInputTokens = %d, want 500", got.ImplInputTokens)
	}
	if got.ImplOutputTokens != 1000 {
		t.Errorf("ImplOutputTokens = %d, want 1000", got.ImplOutputTokens)
	}
	// Total = QA + Impl
	if got.TotalInputTokens != 650 {
		t.Errorf("TotalInputTokens = %d, want 650 (150+500)", got.TotalInputTokens)
	}
	if got.TotalOutputTokens != 1275 {
		t.Errorf("TotalOutputTokens = %d, want 1275 (275+1000)", got.TotalOutputTokens)
	}
}

// TestStore_GetThreadSummary_AggregatesImplTokens verifies the single-thread
// variant aggregates Q&A + impl tokens and exposes the breakdown.
func TestStore_GetThreadSummary_AggregatesImplTokens(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	db := s.DB()

	_, err := db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, updated_at)
		VALUES (?, ?)`, "owner/repo#2", "2026-05-14T10:00:00Z")
	if err != nil {
		t.Fatalf("insert bot_threads: %v", err)
	}

	_, err = db.ExecContext(ctx,
		`INSERT INTO bot_quota (thread_key, mode, total_input_tokens, total_output_tokens)
		 VALUES (?, ?, ?, ?)`, "owner/repo#2", "issue_ops", 70, 500)
	if err != nil {
		t.Fatalf("insert bot_quota: %v", err)
	}

	if err := s.Insert(ctx, sampleImplRow("item-c", "owner/repo#2", "feat", 150, 300)); err != nil {
		t.Fatalf("Insert metrics: %v", err)
	}

	ts, ok, err := s.GetThreadSummary(ctx, "owner/repo#2")
	if err != nil {
		t.Fatalf("GetThreadSummary: %v", err)
	}
	if !ok {
		t.Fatal("expected ok=true")
	}

	if ts.QAInputTokens != 70 {
		t.Errorf("QAInputTokens = %d, want 70", ts.QAInputTokens)
	}
	if ts.QAOutputTokens != 500 {
		t.Errorf("QAOutputTokens = %d, want 500", ts.QAOutputTokens)
	}
	if ts.ImplInputTokens != 150 {
		t.Errorf("ImplInputTokens = %d, want 150", ts.ImplInputTokens)
	}
	if ts.ImplOutputTokens != 300 {
		t.Errorf("ImplOutputTokens = %d, want 300", ts.ImplOutputTokens)
	}
	if ts.TotalInputTokens != 220 {
		t.Errorf("TotalInputTokens = %d, want 220 (70+150)", ts.TotalInputTokens)
	}
	if ts.TotalOutputTokens != 800 {
		t.Errorf("TotalOutputTokens = %d, want 800 (500+300)", ts.TotalOutputTokens)
	}
}

// TestStore_ListThreadSummaries_ZeroImplTokensForMissingMetrics verifies that
// a thread with no metrics rows gets ImplInputTokens=0, ImplOutputTokens=0.
func TestStore_ListThreadSummaries_ZeroImplTokensForMissingMetrics(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	db := s.DB()

	_, err := db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, updated_at)
		VALUES (?, ?)`, "owner/repo#3", "2026-05-14T10:00:00Z")
	if err != nil {
		t.Fatalf("insert bot_threads: %v", err)
	}

	summaries, err := s.ListThreadSummaries(ctx, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len = %d, want 1", len(summaries))
	}
	got := summaries[0]
	if got.ImplInputTokens != 0 || got.ImplOutputTokens != 0 {
		t.Errorf("impl tokens = (%d, %d), want (0, 0) for thread with no metrics",
			got.ImplInputTokens, got.ImplOutputTokens)
	}
	if got.TotalInputTokens != 0 || got.TotalOutputTokens != 0 {
		t.Errorf("total tokens = (%d, %d), want (0, 0)", got.TotalInputTokens, got.TotalOutputTokens)
	}
}

// TestStore_ListThreadSummaries_ExcludesNonImplMetrics verifies the op_kind
// exclusion filter: first_thing, tasks, ready_flip rows must not be counted
// as impl tokens, even if they share the same issue_url.
func TestStore_ListThreadSummaries_ExcludesNonImplMetrics(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	db := s.DB()

	_, err := db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, updated_at)
		VALUES (?, ?)`, "owner/repo#4", "2026-05-14T10:00:00Z")
	if err != nil {
		t.Fatalf("insert bot_threads: %v", err)
	}

	// Non-impl rows that must be excluded.
	for _, r := range []Row{
		sampleImplRow("ft-1", "owner/repo#4", "first_thing", 999, 999),
		sampleImplRow("t-1", "owner/repo#4", "tasks", 888, 888),
		sampleImplRow("rf-1", "owner/repo#4", "ready_flip", 777, 777),
	} {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert non-impl: %v", err)
		}
	}

	// One real impl run.
	if err := s.Insert(ctx, sampleImplRow("impl-1", "owner/repo#4", "feat", 100, 200)); err != nil {
		t.Fatalf("Insert impl: %v", err)
	}

	summaries, err := s.ListThreadSummaries(ctx, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len = %d, want 1", len(summaries))
	}
	got := summaries[0]
	if got.ImplInputTokens != 100 {
		t.Errorf("ImplInputTokens = %d, want 100 (non-impl kinds must be excluded)", got.ImplInputTokens)
	}
	if got.ImplOutputTokens != 200 {
		t.Errorf("ImplOutputTokens = %d, want 200", got.ImplOutputTokens)
	}
}

// TestStore_ListThreadSummaries_ExcludesNonQABotQuota verifies that a
// hypothetical non-Q&A mode in bot_quota is not counted in QA totals
// (decision #3: mode filter IN ('issue_ops', 'pr_ops')).
func TestStore_ListThreadSummaries_ExcludesNonQABotQuota(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	db := s.DB()

	_, err := db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, updated_at)
		VALUES (?, ?)`, "owner/repo#5", "2026-05-14T10:00:00Z")
	if err != nil {
		t.Fatalf("insert bot_threads: %v", err)
	}

	// A legitimate Q&A row.
	_, err = db.ExecContext(ctx,
		`INSERT INTO bot_quota (thread_key, mode, total_input_tokens, total_output_tokens)
		 VALUES (?, ?, ?, ?)`, "owner/repo#5", "issue_ops", 50, 100)
	if err != nil {
		t.Fatalf("insert issue_ops: %v", err)
	}

	// A non-Q&A mode that must be excluded.
	_, err = db.ExecContext(ctx,
		`INSERT INTO bot_quota (thread_key, mode, total_input_tokens, total_output_tokens)
		 VALUES (?, ?, ?, ?)`, "owner/repo#5", "impl_run", 9999, 9999)
	if err != nil {
		t.Fatalf("insert impl_run mode: %v", err)
	}

	summaries, err := s.ListThreadSummaries(ctx, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len = %d, want 1", len(summaries))
	}
	got := summaries[0]
	if got.QAInputTokens != 50 {
		t.Errorf("QAInputTokens = %d, want 50 (impl_run mode must not be counted as Q&A)", got.QAInputTokens)
	}
	if got.QAOutputTokens != 100 {
		t.Errorf("QAOutputTokens = %d, want 100", got.QAOutputTokens)
	}
}

// TestStore_issueURLToThreadKey covers the URL→thread_key conversion helper.
func TestStore_issueURLToThreadKey(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantOK  bool
	}{
		{"https://github.com/owner/repo/issues/1", "owner/repo#1", true},
		{"https://github.com/rengotaku/symphony/issues/146", "rengotaku/symphony#146", true},
		{"https://github.com/owner/repo/issues/0", "", false},      // zero number
		{"https://github.com/owner/repo/issues/abc", "", false},    // non-numeric
		{"https://github.com/owner/repo/issues/1/extra", "", false}, // trailing path
		{"https://github.com/owner/repo/pull/1", "", false},        // PR URL, no /issues/
		{"http://github.com/owner/repo/issues/1", "", false},       // wrong scheme
		{"", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, ok := issueURLToThreadKey(tc.in)
			if ok != tc.wantOK {
				t.Errorf("ok = %v, want %v", ok, tc.wantOK)
			}
			if got != tc.want {
				t.Errorf("got = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStore_threadKeyToIssueURL covers the thread_key→URL conversion helper.
func TestStore_threadKeyToIssueURL(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"owner/repo#1", "https://github.com/owner/repo/issues/1", true},
		{"rengotaku/symphony#146", "https://github.com/rengotaku/symphony/issues/146", true},
		{"nohash", "", false},
		{"owner/repo#0", "", false},
		{"noslash#1", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, ok := threadKeyToIssueURL(tc.in)
			if ok != tc.wantOK {
				t.Errorf("ok = %v, want %v", ok, tc.wantOK)
			}
			if got != tc.want {
				t.Errorf("got = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStore_implTokensByThreadKey_UnknownURL_Warns verifies that an
// issue_url that cannot be converted to a thread_key is skipped and a
// slog.Warn is emitted (unknown-bucket policy — decision #4).
func TestStore_implTokensByThreadKey_UnknownURL_Warns(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	// Insert a metrics row whose issue_url cannot be parsed (non-github host).
	badURL := "https://not-github.com/owner/repo/issues/1"
	_, err := s.DB().ExecContext(ctx,
		`INSERT INTO metrics (item_id, issue_url, repo, issue_kind, model,
		                      input_tokens, output_tokens, cache_read, cache_write,
		                      duration_sec, exit_code, status, started_at, finished_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, 60, 0, 'success', '2026-05-14T10:00:00Z', '2026-05-14T10:01:00Z')`,
		"bad-item", badURL, "owner/repo", "feat", "claude-sonnet-4-6", 100, 200)
	if err != nil {
		t.Fatalf("insert bad metrics row: %v", err)
	}

	// Redirect global slog to a buffer so we can inspect Warn output.
	var buf bytes.Buffer
	testLogger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	orig := slog.Default()
	slog.SetDefault(testLogger)
	defer slog.SetDefault(orig)

	m, err := s.implTokensByThreadKey(ctx)
	if err != nil {
		t.Fatalf("implTokensByThreadKey: %v", err)
	}
	if len(m) != 0 {
		t.Errorf("map len = %d, want 0 (bad URL must be skipped)", len(m))
	}
	if !strings.Contains(buf.String(), "unknown thread_key in metrics") {
		t.Errorf("expected slog.Warn for unknown thread_key, got log output: %s", buf.String())
	}
}

// TestStore_DBSchemaVersion_MatchesBinaryVersion verifies that a freshly
// opened store reports a DB schema version equal to the binary's expected
// version (no warning should fire at daemon startup for a current binary).
func TestStore_DBSchemaVersion_MatchesBinaryVersion(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	v, err := s.DBSchemaVersion(ctx)
	if err != nil {
		t.Fatalf("DBSchemaVersion: %v", err)
	}
	if v != SchemaVersion {
		t.Errorf("DBSchemaVersion = %d, want %d (binary SchemaVersion)", v, SchemaVersion)
	}
}

// TestStore_DBSchemaVersion_DetectsStaleBinary simulates the stale-binary
// scenario: a DB whose user_version is higher than the binary's expected
// version. In production this triggers a slog.Warn; here we only verify
// that DBSchemaVersion returns a value > SchemaVersion so the caller can
// decide to warn.
func TestStore_DBSchemaVersion_DetectsStaleBinary(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	// Simulate a newer binary having migrated the DB to a higher version.
	futureVersion := SchemaVersion + 1
	if _, err := s.DB().ExecContext(ctx,
		fmt.Sprintf("PRAGMA user_version = %d", futureVersion)); err != nil {
		t.Fatalf("set future user_version: %v", err)
	}

	v, err := s.DBSchemaVersion(ctx)
	if err != nil {
		t.Fatalf("DBSchemaVersion: %v", err)
	}
	if v <= SchemaVersion {
		t.Errorf("DBSchemaVersion = %d, want > %d (stale binary should see a higher DB version)",
			v, SchemaVersion)
	}
}

// TestStore_CheckSchemaCompatibility_WarnsStaleBinary simulates the stale-
// binary scenario at the daemon layer: the DB user_version is higher than
// the binary's expected SchemaVersion, so CheckSchemaCompatibility must
// emit a slog.Warn and return false (DoD: PR-B).
func TestStore_CheckSchemaCompatibility_WarnsStaleBinary(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	// Simulate a newer binary having migrated the DB.
	if _, err := s.DB().ExecContext(ctx,
		fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion+1)); err != nil {
		t.Fatalf("set future user_version: %v", err)
	}

	var buf bytes.Buffer
	testLogger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	orig := slog.Default()
	slog.SetDefault(testLogger)
	defer slog.SetDefault(orig)

	compat := s.CheckSchemaCompatibility(ctx)
	if compat {
		t.Error("CheckSchemaCompatibility = true, want false (DB is newer than binary)")
	}
	if !strings.Contains(buf.String(), "daemon binary may be older than DB schema") {
		t.Errorf("expected stale-binary warn log, got: %q", buf.String())
	}
}

// TestStore_CheckSchemaCompatibility_PassesCurrentBinary verifies that a
// freshly opened store (DB version == binary version) returns true without
// emitting any warnings.
func TestStore_CheckSchemaCompatibility_PassesCurrentBinary(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	var buf bytes.Buffer
	testLogger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	orig := slog.Default()
	slog.SetDefault(testLogger)
	defer slog.SetDefault(orig)

	compat := s.CheckSchemaCompatibility(ctx)
	if !compat {
		t.Errorf("CheckSchemaCompatibility = false, want true (DB and binary are in sync), log: %q", buf.String())
	}
	if buf.Len() != 0 {
		t.Errorf("expected no warnings for current binary, got: %q", buf.String())
	}
}

// TestStore_ThreadSummary_TotalsEqualQAPlusImpl verifies the arithmetic
// invariant: Total* == QA* + Impl* for both List and Get.
func TestStore_ThreadSummary_TotalsEqualQAPlusImpl(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	db := s.DB()

	_, err := db.ExecContext(ctx, `INSERT INTO bot_threads (thread_key, updated_at)
		VALUES (?, ?)`, "owner/repo#6", "2026-05-14T10:00:00Z")
	if err != nil {
		t.Fatalf("insert bot_threads: %v", err)
	}
	_, err = db.ExecContext(ctx,
		`INSERT INTO bot_quota (thread_key, mode, total_input_tokens, total_output_tokens)
		 VALUES (?, ?, ?, ?)`, "owner/repo#6", "issue_ops", 67, 50778)
	if err != nil {
		t.Fatalf("insert bot_quota: %v", err)
	}
	if err := s.Insert(ctx, sampleImplRow("impl-x", "owner/repo#6", "feat", 156, 67932)); err != nil {
		t.Fatalf("Insert metrics: %v", err)
	}

	// via List
	summaries, err := s.ListThreadSummaries(ctx, 0)
	if err != nil {
		t.Fatalf("ListThreadSummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("len = %d, want 1", len(summaries))
	}
	ts := summaries[0]
	if ts.TotalInputTokens != ts.QAInputTokens+ts.ImplInputTokens {
		t.Errorf("List: TotalInput %d != QAInput %d + ImplInput %d",
			ts.TotalInputTokens, ts.QAInputTokens, ts.ImplInputTokens)
	}
	if ts.TotalOutputTokens != ts.QAOutputTokens+ts.ImplOutputTokens {
		t.Errorf("List: TotalOutput %d != QAOutput %d + ImplOutput %d",
			ts.TotalOutputTokens, ts.QAOutputTokens, ts.ImplOutputTokens)
	}

	// via Get
	ts2, ok, err := s.GetThreadSummary(ctx, "owner/repo#6")
	if err != nil {
		t.Fatalf("GetThreadSummary: %v", err)
	}
	if !ok {
		t.Fatal("expected ok=true")
	}
	if ts2.TotalInputTokens != ts2.QAInputTokens+ts2.ImplInputTokens {
		t.Errorf("Get: TotalInput %d != QAInput %d + ImplInput %d",
			ts2.TotalInputTokens, ts2.QAInputTokens, ts2.ImplInputTokens)
	}
	if ts2.TotalOutputTokens != ts2.QAOutputTokens+ts2.ImplOutputTokens {
		t.Errorf("Get: TotalOutput %d != QAOutput %d + ImplOutput %d",
			ts2.TotalOutputTokens, ts2.QAOutputTokens, ts2.ImplOutputTokens)
	}
}
