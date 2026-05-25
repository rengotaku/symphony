package metrics

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
	"time"
)

func seedRows(t *testing.T, s *Store, rows []Row) {
	t.Helper()
	ctx := context.Background()
	for i := range rows {
		if err := s.Insert(ctx, rows[i]); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}
}

func TestOpenReadOnly_NotExist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist.db")
	_, err := OpenReadOnly(path)
	if err == nil {
		t.Fatal("expected error for non-existent file")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist", err)
	}
}

func TestOpenReadOnly_RejectsWrites(t *testing.T) {
	// Seed a writable DB, then re-open read-only and confirm INSERT fails.
	path := filepath.Join(t.TempDir(), "metrics.db")
	w, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := w.Insert(context.Background(), sampleRow("seed", "owner/repo", "feat", "In review", 0, 100, 50)); err != nil {
		t.Fatalf("seed Insert: %v", err)
	}
	_ = w.Close()

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer func() { _ = ro.Close() }()

	err = ro.Insert(context.Background(), sampleRow("write-attempt", "owner/repo", "feat", "In review", 0, 1, 1))
	if err == nil {
		t.Fatal("Insert on read-only DB should fail")
	}
}

func TestListMetrics_Pagination(t *testing.T) {
	s := openMemoryStore(t)
	rows := make([]Row, 0, 5)
	for i := 0; i < 5; i++ {
		r := sampleRow("item"+string(rune('A'+i)), "owner/repo", "feat", "In review", 0, int64(100*(i+1)), 0)
		// stagger started_at so DESC ordering is deterministic.
		r.StartedAt = "2025-05-04T1" + string(rune('0'+i)) + ":00:00+09:00"
		rows = append(rows, r)
	}
	seedRows(t, s, rows)

	ctx := context.Background()

	// limit=2 → 2 most recent (itemE, itemD)
	out, err := s.ListMetrics(ctx, ListFilter{Limit: 2})
	if err != nil {
		t.Fatalf("ListMetrics: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("len=%d, want 2", len(out))
	}
	if out[0].ItemID != "itemE" || out[1].ItemID != "itemD" {
		t.Errorf("got %s,%s; want itemE,itemD", out[0].ItemID, out[1].ItemID)
	}

	// offset=2,limit=2 → itemC, itemB
	out, err = s.ListMetrics(ctx, ListFilter{Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("ListMetrics offset: %v", err)
	}
	if len(out) != 2 || out[0].ItemID != "itemC" || out[1].ItemID != "itemB" {
		t.Errorf("offset paging got %v", out)
	}

	// total via CountMetrics
	n, err := s.CountMetrics(ctx, ListFilter{Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("CountMetrics: %v", err)
	}
	if n != 5 {
		t.Errorf("CountMetrics=%d, want 5", n)
	}
}

// TestListMetrics_SortByLastAction verifies that ListMetrics orders by
// last action time DESC: finished_at when set, otherwise started_at.
// A run that started earlier but finished later should appear above a
// run that started later but finished earlier. A still-in-progress run
// (empty finished_at) falls back to started_at so it does not disappear
// to the bottom. Mirrors the Issues "最終アクション順" change (#171).
func TestListMetrics_SortByLastAction(t *testing.T) {
	s := openMemoryStore(t)
	// started earlier, finished latest → expected #1
	rA := sampleRow("itemA", "owner/repo", "feat", "In review", 0, 100, 0)
	rA.StartedAt = "2025-05-04T10:00:00+09:00"
	rA.FinishedAt = "2025-05-04T12:00:00+09:00"
	// started latest, finished middle → expected #2
	rB := sampleRow("itemB", "owner/repo", "feat", "In review", 0, 100, 0)
	rB.StartedAt = "2025-05-04T11:00:00+09:00"
	rB.FinishedAt = "2025-05-04T11:30:00+09:00"
	// in-flight (empty finished_at) but started even later than B's finish
	// → falls back to started_at = 11:45, between A's finish (12:00) and B's finish (11:30)
	rC := sampleRow("itemC", "owner/repo", "feat", "In review", 0, 100, 0)
	rC.StartedAt = "2025-05-04T11:45:00+09:00"
	rC.FinishedAt = ""
	seedRows(t, s, []Row{rA, rB, rC})

	out, err := s.ListMetrics(context.Background(), ListFilter{})
	if err != nil {
		t.Fatalf("ListMetrics: %v", err)
	}
	got := []string{out[0].ItemID, out[1].ItemID, out[2].ItemID}
	want := []string{"itemA", "itemC", "itemB"}
	if got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("order=%v, want %v", got, want)
	}
}

func TestListMetrics_Filters(t *testing.T) {
	s := openMemoryStore(t)
	rows := []Row{
		sampleRow("a", "owner/x", "feat", "In review", 0, 100, 0),
		sampleRow("b", "owner/x", "fix", "In review", 0, 100, 0),
		sampleRow("c", "owner/y", "feat", "In review", 0, 100, 0),
	}
	rows[2].Model = "claude-opus-4-7"
	rows[0].StartedAt = "2025-04-30T10:00:00+09:00"
	rows[1].StartedAt = "2025-05-04T10:00:00+09:00"
	rows[2].StartedAt = "2025-05-05T10:00:00+09:00"
	seedRows(t, s, rows)

	ctx := context.Background()
	cases := []struct {
		name string
		f    ListFilter
		want []string
	}{
		{"repo", ListFilter{Repo: "owner/x"}, []string{"b", "a"}},
		{"kind", ListFilter{IssueKind: "feat"}, []string{"c", "a"}},
		{"model", ListFilter{Model: "claude-opus-4-7"}, []string{"c"}},
		{"from", ListFilter{From: "2025-05-01T00:00:00+09:00"}, []string{"c", "b"}},
		{"to", ListFilter{To: "2025-05-05T00:00:00+09:00"}, []string{"b", "a"}},
		{"range", ListFilter{From: "2025-05-01T00:00:00+09:00", To: "2025-05-05T00:00:00+09:00"}, []string{"b"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := s.ListMetrics(ctx, c.f)
			if err != nil {
				t.Fatalf("ListMetrics: %v", err)
			}
			if len(out) != len(c.want) {
				t.Fatalf("len=%d, want %d (%v)", len(out), len(c.want), c.want)
			}
			for i, want := range c.want {
				if out[i].ItemID != want {
					t.Errorf("[%d] = %q, want %q", i, out[i].ItemID, want)
				}
			}
		})
	}
}

func TestGetMetric(t *testing.T) {
	s := openMemoryStore(t)
	r := sampleRow("item1", "owner/repo", "feat", "In review", 0, 1000, 500)
	r.CacheRead = 200
	seedRows(t, s, []Row{r})

	got, err := s.GetMetric(context.Background(), "item1")
	if err != nil {
		t.Fatalf("GetMetric: %v", err)
	}
	if got.ItemID != "item1" || got.InputTokens != 1000 || got.OutputTokens != 500 || got.CacheRead != 200 {
		t.Errorf("got %+v", got)
	}
}

func TestGetMetric_NoRows(t *testing.T) {
	s := openMemoryStore(t)
	_, err := s.GetMetric(context.Background(), "absent")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("err = %v, want sql.ErrNoRows", err)
	}
}

func TestAggregateByDay_SUM(t *testing.T) {
	s := openMemoryStore(t)
	// Two rows on day1, one on day2.
	r1 := sampleRow("a", "owner/r", "feat", "In review", 0, 1000, 500)
	r1.CacheRead = 100
	r1.CacheWrite = 50
	r1.StartedAt = "2025-05-04T08:00:00+09:00"

	r2 := sampleRow("b", "owner/r", "fix", "In review", 0, 200, 100)
	r2.StartedAt = "2025-05-04T09:00:00+09:00"

	r3 := sampleRow("c", "owner/r", "feat", "In review", 0, 300, 150)
	r3.CacheRead = 10
	r3.StartedAt = "2025-05-05T10:00:00+09:00"
	seedRows(t, s, []Row{r1, r2, r3})

	got, err := s.AggregateByDay(context.Background(), AggregateFilter{})
	if err != nil {
		t.Fatalf("AggregateByDay: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	// ORDER BY key ascending → 2025-05-04 first.
	day1, day2 := got[0], got[1]
	if day1.Key != "2025-05-04" || day1.Runs != 2 {
		t.Errorf("day1 = %+v", day1)
	}
	if day1.InputTokens != 1200 || day1.OutputTokens != 600 || day1.CacheRead != 100 || day1.CacheWrite != 50 {
		t.Errorf("day1 sums wrong: %+v", day1)
	}
	if day2.Key != "2025-05-05" || day2.Runs != 1 || day2.InputTokens != 300 || day2.OutputTokens != 150 {
		t.Errorf("day2 = %+v", day2)
	}
}

func TestAggregateByModel_AndRepo(t *testing.T) {
	s := openMemoryStore(t)
	r1 := sampleRow("a", "owner/x", "feat", "In review", 0, 100, 50)
	r2 := sampleRow("b", "owner/x", "fix", "In review", 0, 200, 100)
	r3 := sampleRow("c", "owner/y", "feat", "In review", 0, 300, 150)
	r3.Model = "claude-opus-4-7"
	seedRows(t, s, []Row{r1, r2, r3})

	byModel, err := s.AggregateByModel(context.Background(), AggregateFilter{})
	if err != nil {
		t.Fatalf("AggregateByModel: %v", err)
	}
	if len(byModel) != 2 {
		t.Fatalf("len=%d, want 2", len(byModel))
	}
	// keys sorted asc: claude-opus-4-7, claude-sonnet-4-6
	if byModel[0].Key != "claude-opus-4-7" || byModel[0].InputTokens != 300 {
		t.Errorf("opus row = %+v", byModel[0])
	}
	if byModel[1].Key != "claude-sonnet-4-6" || byModel[1].InputTokens != 300 {
		t.Errorf("sonnet row = %+v", byModel[1])
	}

	byRepo, err := s.AggregateByRepo(context.Background(), AggregateFilter{})
	if err != nil {
		t.Fatalf("AggregateByRepo: %v", err)
	}
	if len(byRepo) != 2 {
		t.Fatalf("len=%d, want 2", len(byRepo))
	}
	if byRepo[0].Key != "owner/x" || byRepo[0].InputTokens != 300 || byRepo[0].OutputTokens != 150 {
		t.Errorf("repo x = %+v", byRepo[0])
	}
}

func TestBulkLookupWorktreePaths_Hit(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	r1 := sampleRow("PVTI_aaa", "owner/repo", "feat", "success", 0, 100, 50)
	r1.WorktreePath = "/home/u/.symphony/symphony/symphony--feat-issue-9-abc123"
	r1.StartedAt = "2026-05-01T10:00:00Z"
	r2 := sampleRow("PVTI_bbb", "owner/repo", "feat", "success", 0, 100, 50)
	r2.WorktreePath = "/home/u/.symphony/symphony/symphony--feat-issue-10-def456"
	r2.StartedAt = "2026-05-01T11:00:00Z"
	seedRows(t, s, []Row{r1, r2})

	got, err := s.BulkLookupWorktreePaths(ctx, []string{"PVTI_aaa", "PVTI_bbb", "PVTI_notexist"})
	if err != nil {
		t.Fatalf("BulkLookupWorktreePaths: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	if got["PVTI_aaa"] != r1.WorktreePath {
		t.Errorf("PVTI_aaa = %q, want %q", got["PVTI_aaa"], r1.WorktreePath)
	}
	if got["PVTI_bbb"] != r2.WorktreePath {
		t.Errorf("PVTI_bbb = %q, want %q", got["PVTI_bbb"], r2.WorktreePath)
	}
	if _, ok := got["PVTI_notexist"]; ok {
		t.Error("PVTI_notexist should be absent from result")
	}
}

func TestBulkLookupWorktreePaths_ReturnsLatestPerItem(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	old := sampleRow("PVTI_aaa", "owner/repo", "feat", "success", 0, 100, 50)
	old.WorktreePath = "/home/u/.symphony/symphony/old-worktree"
	old.StartedAt = "2026-05-01T09:00:00Z"
	newer := sampleRow("PVTI_aaa", "owner/repo", "feat", "success", 0, 100, 50)
	newer.WorktreePath = "/home/u/.symphony/symphony/symphony--feat-issue-9-abc123"
	newer.StartedAt = "2026-05-01T10:00:00Z"
	seedRows(t, s, []Row{old, newer})

	got, err := s.BulkLookupWorktreePaths(ctx, []string{"PVTI_aaa"})
	if err != nil {
		t.Fatalf("BulkLookupWorktreePaths: %v", err)
	}
	if got["PVTI_aaa"] != newer.WorktreePath {
		t.Errorf("got %q, want most-recent %q", got["PVTI_aaa"], newer.WorktreePath)
	}
}

func TestBulkLookupWorktreePaths_SkipsEmptyPath(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	r := sampleRow("PVTI_empty", "owner/repo", "feat", "success", 0, 100, 50)
	r.WorktreePath = "" // explicitly empty
	seedRows(t, s, []Row{r})

	got, err := s.BulkLookupWorktreePaths(ctx, []string{"PVTI_empty"})
	if err != nil {
		t.Fatalf("BulkLookupWorktreePaths: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty map for row with empty worktree_path, got %v", got)
	}
}

func TestBulkLookupWorktreePaths_EmptyInput(t *testing.T) {
	s := openMemoryStore(t)
	got, err := s.BulkLookupWorktreePaths(context.Background(), []string{})
	if err != nil {
		t.Fatalf("BulkLookupWorktreePaths: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty map, got %v", got)
	}
}

func TestAggregate_Empty(t *testing.T) {
	s := openMemoryStore(t)
	got, err := s.AggregateByDay(context.Background(), AggregateFilter{})
	if err != nil {
		t.Fatalf("AggregateByDay: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("want non-nil empty slice, got %v", got)
	}
}

func TestListMetricsByItem_ThreeAttempts_DescOrder(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	base := sampleRow("PVTI_aaa", "owner/repo", "feat", "In review", 0, 100, 50)
	r1 := base
	r1.StartedAt = "2026-05-01T08:00:00Z"
	r1.Attempt = 1
	r2 := base
	r2.StartedAt = "2026-05-01T09:00:00Z"
	r2.Attempt = 2
	r2.Cause = "rate_limit"
	r3 := base
	r3.StartedAt = "2026-05-01T10:00:00Z"
	r3.Attempt = 3
	seedRows(t, s, []Row{r1, r2, r3})

	got, err := s.ListMetricsByItem(ctx, "PVTI_aaa", 0)
	if err != nil {
		t.Fatalf("ListMetricsByItem: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len=%d, want 3", len(got))
	}
	// Descending order: attempt 3 first.
	if got[0].Attempt != 3 || got[0].StartedAt != "2026-05-01T10:00:00Z" {
		t.Errorf("got[0] = %+v, want attempt=3", got[0])
	}
	if got[1].Attempt != 2 || got[1].Cause != "rate_limit" {
		t.Errorf("got[1] = %+v, want attempt=2, cause=rate_limit", got[1])
	}
	if got[2].Attempt != 1 {
		t.Errorf("got[2] = %+v, want attempt=1", got[2])
	}
}

func TestListMetricsByItem_LimitEnforced(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		r := sampleRow("PVTI_bbb", "owner/repo", "feat", "In review", 0, 100, 50)
		r.StartedAt = "2026-05-0" + string(rune('1'+i)) + "T10:00:00Z"
		r.Attempt = i + 1
		if err := s.Insert(ctx, r); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	got, err := s.ListMetricsByItem(ctx, "PVTI_bbb", 3)
	if err != nil {
		t.Fatalf("ListMetricsByItem: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len=%d, want 3 (limit enforced)", len(got))
	}
	// Most recent first.
	if got[0].Attempt != 5 {
		t.Errorf("got[0].Attempt=%d, want 5", got[0].Attempt)
	}
}

func TestListMetricsByItem_NotFound_ReturnsEmpty(t *testing.T) {
	s := openMemoryStore(t)
	got, err := s.ListMetricsByItem(context.Background(), "PVTI_absent", 0)
	if err != nil {
		t.Fatalf("ListMetricsByItem: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty slice for unknown item, got %d rows", len(got))
	}
}

func TestRecordGitHubAPICall_RoundTrip(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	call := GitHubAPICall{
		CalledAt:   mustParseTime(t, "2026-05-10T12:00:00Z"),
		Subcommand: "pr view",
		Endpoint:   "https://github.com/owner/repo/pull/1",
		Repo:       "owner/repo",
		ExitCode:   0,
		DurationMs: 123,
	}
	if err := s.RecordGitHubAPICall(ctx, call); err != nil {
		t.Fatalf("RecordGitHubAPICall: %v", err)
	}

	agg, err := s.AggregateGitHubAPICallsByDay(ctx, "", "")
	if err != nil {
		t.Fatalf("AggregateGitHubAPICallsByDay: %v", err)
	}
	if len(agg) != 1 {
		t.Fatalf("len=%d, want 1", len(agg))
	}
	if agg[0].Date != "2026-05-10" || agg[0].Count != 1 {
		t.Errorf("agg[0] = %+v", agg[0])
	}
}

func TestAggregateGitHubAPICallsByDay_MultipleRows(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	calls := []GitHubAPICall{
		{CalledAt: mustParseTime(t, "2026-05-10T08:00:00Z"), Subcommand: "pr view"},
		{CalledAt: mustParseTime(t, "2026-05-10T09:00:00Z"), Subcommand: "pr list"},
		{CalledAt: mustParseTime(t, "2026-05-11T10:00:00Z"), Subcommand: "pr close"},
		{CalledAt: mustParseTime(t, "2026-05-12T10:00:00Z"), Subcommand: "pr edit"},
	}
	for _, c := range calls {
		if err := s.RecordGitHubAPICall(ctx, c); err != nil {
			t.Fatalf("RecordGitHubAPICall: %v", err)
		}
	}

	// All days.
	got, err := s.AggregateGitHubAPICallsByDay(ctx, "", "")
	if err != nil {
		t.Fatalf("AggregateGitHubAPICallsByDay: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len=%d, want 3", len(got))
	}
	if got[0].Date != "2026-05-10" || got[0].Count != 2 {
		t.Errorf("day1=%+v", got[0])
	}
	if got[1].Date != "2026-05-11" || got[1].Count != 1 {
		t.Errorf("day2=%+v", got[1])
	}

	// Filter by from/to.
	ranged, err := s.AggregateGitHubAPICallsByDay(ctx, "2026-05-11T00:00:00Z", "2026-05-12T00:00:00Z")
	if err != nil {
		t.Fatalf("AggregateGitHubAPICallsByDay range: %v", err)
	}
	if len(ranged) != 1 || ranged[0].Date != "2026-05-11" {
		t.Errorf("ranged=%+v", ranged)
	}
}

func TestAggregateGitHubAPICallsByDay_Empty(t *testing.T) {
	s := openMemoryStore(t)
	got, err := s.AggregateGitHubAPICallsByDay(context.Background(), "", "")
	if err != nil {
		t.Fatalf("AggregateGitHubAPICallsByDay: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("want non-nil empty slice, got %v", got)
	}
}

func mustParseTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("mustParseTime(%q): %v", s, err)
	}
	return v
}

func TestListMetricsByItem_IssueURLIncluded(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	r := sampleRow("PVTI_ccc", "owner/repo", "feat", "In review", 0, 100, 50)
	r.IssueURL = "https://github.com/owner/repo/issues/42"
	seedRows(t, s, []Row{r})

	got, err := s.ListMetricsByItem(ctx, "PVTI_ccc", 0)
	if err != nil {
		t.Fatalf("ListMetricsByItem: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len=%d, want 1", len(got))
	}
	if got[0].IssueURL != "https://github.com/owner/repo/issues/42" {
		t.Errorf("IssueURL=%q, want https://github.com/owner/repo/issues/42", got[0].IssueURL)
	}
}
