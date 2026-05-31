package metrics

import (
	"context"
	"testing"
)

// TestStore_IssuePR_InsertAndList covers the round-trip for a single
// PR link: insert is idempotent (INSERT OR IGNORE), the list call
// returns the row, and an empty thread_key yields an empty slice.
func TestStore_IssuePR_InsertAndList(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	if err := s.RecordIssuePR(ctx, "o/r#1", 42, "https://github.com/o/r/pull/42"); err != nil {
		t.Fatalf("RecordIssuePR: %v", err)
	}
	// Idempotent: second insert must not error and must not duplicate.
	if err := s.RecordIssuePR(ctx, "o/r#1", 42, "https://github.com/o/r/pull/42-newer"); err != nil {
		t.Fatalf("RecordIssuePR (re-record): %v", err)
	}

	got, err := s.ListIssuePRs(ctx, "o/r#1")
	if err != nil {
		t.Fatalf("ListIssuePRs: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len=%d; want 1 (INSERT OR IGNORE must dedupe)", len(got))
	}
	if got[0].PRNumber != 42 {
		t.Errorf("pr_number = %d; want 42", got[0].PRNumber)
	}
	if got[0].PRURL != "https://github.com/o/r/pull/42" {
		t.Errorf("pr_url = %q; want original (IGNORE preserves first write)", got[0].PRURL)
	}

	empty, err := s.ListIssuePRs(ctx, "")
	if err != nil {
		t.Fatalf("ListIssuePRs(empty): %v", err)
	}
	if empty == nil {
		t.Error("ListIssuePRs(empty) returned nil; want empty slice")
	}
}

// TestStore_IssuePR_MultiplePRs verifies one issue can hold N PRs.
// Ordering is newest-first by pr_number.
func TestStore_IssuePR_MultiplePRs(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	for _, pr := range []int{10, 20, 15} {
		if err := s.RecordIssuePR(ctx, "o/r#5", pr, "irrelevant"); err != nil {
			t.Fatalf("RecordIssuePR(%d): %v", pr, err)
		}
	}
	got, err := s.ListIssuePRs(ctx, "o/r#5")
	if err != nil {
		t.Fatalf("ListIssuePRs: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len=%d; want 3", len(got))
	}
	wantOrder := []int{20, 15, 10}
	for i, w := range wantOrder {
		if got[i].PRNumber != w {
			t.Errorf("got[%d].pr_number = %d; want %d (desc by pr_number)", i, got[i].PRNumber, w)
		}
	}
}

// TestStore_ListLatestIssuePRsByThreadKeys covers the bulk lookup used by the
// Issues list endpoint: multiple thread keys in one query, each returning the
// highest-pr_number row, with absent keys yielding no entry in the map.
func TestStore_ListLatestIssuePRsByThreadKeys(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	// Seed: o/r#1 has PRs 10 and 20; o/r#2 has PR 5; o/r#3 has none.
	for _, args := range [][3]interface{}{
		{"o/r#1", 10, "https://github.com/o/r/pull/10"},
		{"o/r#1", 20, "https://github.com/o/r/pull/20"},
		{"o/r#2", 5, "https://github.com/o/r/pull/5"},
	} {
		if err := s.RecordIssuePR(ctx, args[0].(string), args[1].(int), args[2].(string)); err != nil {
			t.Fatalf("RecordIssuePR: %v", err)
		}
	}

	got, err := s.ListLatestIssuePRsByThreadKeys(ctx, []string{"o/r#1", "o/r#2", "o/r#3"})
	if err != nil {
		t.Fatalf("ListLatestIssuePRsByThreadKeys: %v", err)
	}

	// o/r#1: highest pr is 20
	pr1, ok := got["o/r#1"]
	if !ok {
		t.Fatal("o/r#1 missing from result")
	}
	if pr1.PRNumber != 20 {
		t.Errorf("o/r#1 pr_number = %d; want 20", pr1.PRNumber)
	}
	if pr1.PRURL != "https://github.com/o/r/pull/20" {
		t.Errorf("o/r#1 pr_url = %q; want https://github.com/o/r/pull/20", pr1.PRURL)
	}

	// o/r#2: only PR is 5
	pr2, ok := got["o/r#2"]
	if !ok {
		t.Fatal("o/r#2 missing from result")
	}
	if pr2.PRNumber != 5 {
		t.Errorf("o/r#2 pr_number = %d; want 5", pr2.PRNumber)
	}

	// o/r#3: no rows → absent from map
	if _, ok := got["o/r#3"]; ok {
		t.Error("o/r#3 should not appear in result (no PRs)")
	}

	// Empty input returns empty map without DB round-trip.
	empty, err := s.ListLatestIssuePRsByThreadKeys(ctx, nil)
	if err != nil {
		t.Fatalf("ListLatestIssuePRsByThreadKeys(nil): %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("nil input: len=%d; want 0", len(empty))
	}
}

// TestStore_ListLatestIssuePRsByThreadKeys_LegacyEmptyURL verifies that rows
// with an empty pr_url are still returned (the web layer applies the
// buildPRURL fallback).
func TestStore_ListLatestIssuePRsByThreadKeys_LegacyEmptyURL(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	if err := s.RecordIssuePR(ctx, "o/r#7", 99, ""); err != nil {
		t.Fatalf("RecordIssuePR: %v", err)
	}

	got, err := s.ListLatestIssuePRsByThreadKeys(ctx, []string{"o/r#7"})
	if err != nil {
		t.Fatalf("ListLatestIssuePRsByThreadKeys: %v", err)
	}
	pr, ok := got["o/r#7"]
	if !ok {
		t.Fatal("o/r#7 missing from result")
	}
	if pr.PRNumber != 99 {
		t.Errorf("pr_number = %d; want 99", pr.PRNumber)
	}
	if pr.PRURL != "" {
		t.Errorf("pr_url = %q; want empty (legacy row, fallback applied in web layer)", pr.PRURL)
	}
}

// TestStore_IssuePR_Validation rejects empty thread_key and non-positive pr_number.
func TestStore_IssuePR_Validation(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	if err := s.RecordIssuePR(ctx, "", 1, "u"); err == nil {
		t.Error("empty thread_key must error")
	}
	if err := s.RecordIssuePR(ctx, "o/r#1", 0, "u"); err == nil {
		t.Error("pr_number=0 must error")
	}
	if err := s.RecordIssuePR(ctx, "o/r#1", -1, "u"); err == nil {
		t.Error("pr_number<0 must error")
	}
}

// TestStore_IssueWorktree_RoundTrip records a worktree, lists it, marks
// it removed, and confirms activeOnly filtering.
func TestStore_IssueWorktree_RoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	if err := s.RecordIssueWorktree(ctx, "o/r#7",
		"/wt/o/r--feat-issue-7-abc",
		"feat/issue-7-abc",
		"deadbeef",
	); err != nil {
		t.Fatalf("RecordIssueWorktree: %v", err)
	}

	active, err := s.ListIssueWorktrees(ctx, "o/r#7", true)
	if err != nil {
		t.Fatalf("ListIssueWorktrees(active): %v", err)
	}
	if len(active) != 1 {
		t.Fatalf("active len=%d; want 1", len(active))
	}
	if active[0].Branch != "feat/issue-7-abc" {
		t.Errorf("branch = %q; want feat/issue-7-abc", active[0].Branch)
	}
	if active[0].RemovedAt != "" {
		t.Errorf("removed_at = %q; want empty on fresh insert", active[0].RemovedAt)
	}

	// Soft-delete.
	if err := s.MarkIssueWorktreeRemoved(ctx, "o/r#7", "/wt/o/r--feat-issue-7-abc"); err != nil {
		t.Fatalf("MarkIssueWorktreeRemoved: %v", err)
	}

	active2, err := s.ListIssueWorktrees(ctx, "o/r#7", true)
	if err != nil {
		t.Fatalf("ListIssueWorktrees(active2): %v", err)
	}
	if len(active2) != 0 {
		t.Errorf("after soft-delete activeOnly len=%d; want 0", len(active2))
	}

	all, err := s.ListIssueWorktrees(ctx, "o/r#7", false)
	if err != nil {
		t.Fatalf("ListIssueWorktrees(all): %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("all len=%d; want 1", len(all))
	}
	if all[0].RemovedAt == "" {
		t.Error("removed_at is still empty after MarkIssueWorktreeRemoved")
	}
}

// TestStore_IssueWorktree_MultipleWorktrees ensures a single thread can
// hold N rows (one per path) and INSERT OR IGNORE dedupes by (thread, path).
func TestStore_IssueWorktree_MultipleWorktrees(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	paths := []string{"/wt/a", "/wt/b", "/wt/c"}
	for _, p := range paths {
		if err := s.RecordIssueWorktree(ctx, "o/r#3", p, "feat/issue-3-x", ""); err != nil {
			t.Fatalf("RecordIssueWorktree(%s): %v", p, err)
		}
	}
	// Re-record one of the paths — must not duplicate.
	if err := s.RecordIssueWorktree(ctx, "o/r#3", "/wt/b", "feat/issue-3-x", ""); err != nil {
		t.Fatalf("RecordIssueWorktree(dup): %v", err)
	}

	got, err := s.ListIssueWorktrees(ctx, "o/r#3", true)
	if err != nil {
		t.Fatalf("ListIssueWorktrees: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len=%d; want 3", len(got))
	}
}

// TestStore_IssueWorktree_MarkRemoved_NoRow is a no-op when no row
// matches — protects against duplicate `worktree.invalidated` events
// that race after a manual rm.
func TestStore_IssueWorktree_MarkRemoved_NoRow(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)
	if err := s.MarkIssueWorktreeRemoved(ctx, "o/r#9", "/wt/missing"); err != nil {
		t.Errorf("MarkIssueWorktreeRemoved on missing row must not error; got %v", err)
	}
}

// TestStore_CountIssueWorktrees feeds the backfill no-op guard (#274 D).
func TestStore_CountIssueWorktrees(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	n0, err := s.CountIssueWorktrees(ctx)
	if err != nil {
		t.Fatalf("CountIssueWorktrees (empty): %v", err)
	}
	if n0 != 0 {
		t.Errorf("count on empty DB = %d; want 0", n0)
	}

	_ = s.RecordIssueWorktree(ctx, "o/r#1", "/wt/a", "b", "")
	_ = s.RecordIssueWorktree(ctx, "o/r#1", "/wt/b", "b", "")
	_ = s.RecordIssueWorktree(ctx, "o/r#2", "/wt/c", "b", "")
	n3, err := s.CountIssueWorktrees(ctx)
	if err != nil {
		t.Fatalf("CountIssueWorktrees (seeded): %v", err)
	}
	if n3 != 3 {
		t.Errorf("count = %d; want 3", n3)
	}
}

// TestStore_BotSession_UpsertAndList verifies the round-trip for a single
// bot_sessions row: upsert creates the row, list returns the mapping, and
// a second upsert with a different session_id updates in-place.
func TestStore_BotSession_UpsertAndList(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	if err := s.UpsertBotSession(ctx, "o/r#1", "/wt/a", "sess-111"); err != nil {
		t.Fatalf("UpsertBotSession (insert): %v", err)
	}

	got, err := s.ListBotSessionsByThread(ctx, "o/r#1")
	if err != nil {
		t.Fatalf("ListBotSessionsByThread: %v", err)
	}
	if got["/wt/a"] != "sess-111" {
		t.Errorf("session_id = %q; want sess-111", got["/wt/a"])
	}

	// Update same worktree with a new session.
	if err := s.UpsertBotSession(ctx, "o/r#1", "/wt/a", "sess-222"); err != nil {
		t.Fatalf("UpsertBotSession (update): %v", err)
	}

	got2, err := s.ListBotSessionsByThread(ctx, "o/r#1")
	if err != nil {
		t.Fatalf("ListBotSessionsByThread (after update): %v", err)
	}
	if got2["/wt/a"] != "sess-222" {
		t.Errorf("session_id after update = %q; want sess-222", got2["/wt/a"])
	}
	if len(got2) != 1 {
		t.Errorf("map len = %d; want 1 (upsert must not duplicate)", len(got2))
	}
}

// TestStore_BotSession_MultipleWorktrees verifies that a single thread can
// hold multiple worktree→session_id mappings without cross-contamination.
func TestStore_BotSession_MultipleWorktrees(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	pairs := [][2]string{
		{"/wt/a", "sess-aaa"},
		{"/wt/b", "sess-bbb"},
		{"/wt/c", "sess-ccc"},
	}
	for _, p := range pairs {
		if err := s.UpsertBotSession(ctx, "o/r#2", p[0], p[1]); err != nil {
			t.Fatalf("UpsertBotSession(%s): %v", p[0], err)
		}
	}

	got, err := s.ListBotSessionsByThread(ctx, "o/r#2")
	if err != nil {
		t.Fatalf("ListBotSessionsByThread: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len = %d; want 3", len(got))
	}
	for _, p := range pairs {
		if got[p[0]] != p[1] {
			t.Errorf("%s → %q; want %q", p[0], got[p[0]], p[1])
		}
	}
}

// TestStore_BotSession_IsolatedByThread confirms that sessions for different
// threads do not bleed into each other.
func TestStore_BotSession_IsolatedByThread(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	_ = s.UpsertBotSession(ctx, "o/r#10", "/wt/x", "sess-x")
	_ = s.UpsertBotSession(ctx, "o/r#11", "/wt/y", "sess-y")

	got10, _ := s.ListBotSessionsByThread(ctx, "o/r#10")
	got11, _ := s.ListBotSessionsByThread(ctx, "o/r#11")

	if _, ok := got10["/wt/y"]; ok {
		t.Error("thread o/r#10 must not see session for o/r#11")
	}
	if _, ok := got11["/wt/x"]; ok {
		t.Error("thread o/r#11 must not see session for o/r#10")
	}
	if got10["/wt/x"] != "sess-x" {
		t.Errorf("o/r#10 /wt/x = %q; want sess-x", got10["/wt/x"])
	}
	if got11["/wt/y"] != "sess-y" {
		t.Errorf("o/r#11 /wt/y = %q; want sess-y", got11["/wt/y"])
	}
}

// TestStore_BotSession_EmptyThreadKey returns an empty map without error.
func TestStore_BotSession_EmptyThreadKey(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	got, err := s.ListBotSessionsByThread(ctx, "")
	if err != nil {
		t.Fatalf("ListBotSessionsByThread(empty): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty map; got %v", got)
	}
}

// TestStore_BotSession_Validation rejects empty thread_key or worktree_path.
func TestStore_BotSession_Validation(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	if err := s.UpsertBotSession(ctx, "", "/wt/a", "sess"); err == nil {
		t.Error("empty thread_key must error")
	}
	if err := s.UpsertBotSession(ctx, "o/r#1", "", "sess"); err == nil {
		t.Error("empty worktree_path must error")
	}
}
