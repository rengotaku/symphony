package metrics

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInsertDetectionEvent_FirstWins(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	github := time.Now().Add(-5 * time.Second)
	ev := DetectionEventInsert{
		Kind:            "reaction",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "react-1",
		GithubCreatedAt: github,
		Op:              "issues.FetchReactions",
		Attrs:           `{"content":"rocket","user_login":"alice"}`,
	}
	require.NoError(t, s.InsertDetectionEvent(ctx, ev))

	// Second insert of same (kind, external_id) must be silently ignored.
	ev2 := ev
	ev2.Op = "different.op"
	require.NoError(t, s.InsertDetectionEvent(ctx, ev2))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "issues.FetchReactions", rows[0].Op, "first detection op must be preserved")
}

func TestInsertDetectionEvent_LagMs(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	github := time.Now().Add(-10 * time.Second)
	ev := DetectionEventInsert{
		Kind:            "issue_comment",
		ThreadKey:       "owner/repo#2",
		ExternalID:      "comment-42",
		GithubCreatedAt: github,
		Op:              "issues.FetchComments",
		Attrs:           `{"user_login":"bob"}`,
	}
	require.NoError(t, s.InsertDetectionEvent(ctx, ev))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)

	// lag_ms should be at least 10000ms (10s).
	assert.GreaterOrEqual(t, rows[0].LagMs, int64(10_000))
}

func TestListDetectionEvents_FilterKind(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	now := time.Now()
	insertEv := func(kind, extID string) {
		t.Helper()
		require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
			Kind:            kind,
			ThreadKey:       "owner/repo#1",
			ExternalID:      extID,
			GithubCreatedAt: now.Add(-2 * time.Second),
			Op:              "test.op",
			Attrs:           "{}",
		}))
	}
	insertEv("reaction", "r1")
	insertEv("issue_comment", "c1")
	insertEv("issue_comment", "c2")

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Kind: "reaction", Limit: 10})
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, "reaction", rows[0].Kind)

	rows, err = s.ListDetectionEvents(ctx, DetectionEventsFilter{Kind: "issue_comment", Limit: 10})
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	rows, err = s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.Len(t, rows, 3)
}

func TestListDetectionEvents_FilterThreadKey(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	now := time.Now()
	entries := []struct {
		tk    string
		extID string
	}{
		{"owner/repo#1", "c1"},
		{"owner/repo#2", "c2"},
		{"owner/repo#1", "c3"},
	}
	for _, e := range entries {
		require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
			Kind:            "issue_comment",
			ThreadKey:       e.tk,
			ExternalID:      e.extID,
			GithubCreatedAt: now.Add(-1 * time.Second),
			Op:              "test.op",
			Attrs:           "{}",
		}))
	}

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{ThreadKey: "owner/repo#1", Limit: 10})
	require.NoError(t, err)
	assert.Len(t, rows, 2)
}

func TestListDetectionEvents_FilterMinLagMs(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	// Event with ~60s lag.
	require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
		Kind:            "reaction",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "r1",
		GithubCreatedAt: time.Now().Add(-60 * time.Second),
		Op:              "test.op",
		Attrs:           "{}",
	}))
	// Event with ~1s lag.
	require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
		Kind:            "reaction",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "r2",
		GithubCreatedAt: time.Now().Add(-1 * time.Second),
		Op:              "test.op",
		Attrs:           "{}",
	}))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{MinLagMs: 30_000, Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "r1", rows[0].ExternalID)
}

func TestCountDetectionEvents(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	for i := range 5 {
		require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
			Kind:            "issue_comment",
			ThreadKey:       "owner/repo#1",
			ExternalID:      "c" + string(rune('0'+i)),
			GithubCreatedAt: time.Now().Add(-time.Second),
			Op:              "test.op",
			Attrs:           "{}",
		}))
	}

	total, err := s.CountDetectionEvents(ctx, DetectionEventsFilter{})
	require.NoError(t, err)
	assert.Equal(t, int64(5), total)

	total, err = s.CountDetectionEvents(ctx, DetectionEventsFilter{Kind: "reaction"})
	require.NoError(t, err)
	assert.Equal(t, int64(0), total)
}

func TestListDetectionEvents_Pagination(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	for i := range 5 {
		require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
			Kind:            "reaction",
			ThreadKey:       "owner/repo#1",
			ExternalID:      "r" + string(rune('0'+i)),
			GithubCreatedAt: time.Now().Add(-time.Second),
			Op:              "test.op",
			Attrs:           "{}",
		}))
	}

	page1, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 2, Offset: 0})
	require.NoError(t, err)
	assert.Len(t, page1, 2)

	page2, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 2, Offset: 2})
	require.NoError(t, err)
	assert.Len(t, page2, 2)

	page3, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 2, Offset: 4})
	require.NoError(t, err)
	assert.Len(t, page3, 1)

	// No overlap between pages.
	ids := map[string]bool{}
	for _, row := range append(append(page1, page2...), page3...) {
		assert.False(t, ids[row.ExternalID], "duplicate across pages: %s", row.ExternalID)
		ids[row.ExternalID] = true
	}
}

func TestUpdateDetectionEventStarted(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
		Kind:            "issue_comment",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "c1",
		GithubCreatedAt: time.Now().Add(-time.Second),
		Op:              "test.op",
		Attrs:           "{}",
	}))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, rows[0].StartedAt, "started_at should be empty before update")

	require.NoError(t, s.UpdateDetectionEventStarted(ctx, "issue_comment", "c1"))

	rows, err = s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.NotEmpty(t, rows[0].StartedAt, "started_at should be set after update")
	assert.Empty(t, rows[0].CompletedAt, "completed_at should still be empty")
}

func TestUpdateDetectionEventCompleted(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
		Kind:            "reaction",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "r1",
		GithubCreatedAt: time.Now().Add(-time.Second),
		Op:              "test.op",
		Attrs:           "{}",
	}))

	require.NoError(t, s.UpdateDetectionEventStarted(ctx, "reaction", "r1"))
	require.NoError(t, s.UpdateDetectionEventCompleted(ctx, "reaction", "r1"))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.NotEmpty(t, rows[0].StartedAt, "started_at should be set")
	assert.NotEmpty(t, rows[0].CompletedAt, "completed_at should be set")
}

func TestUpdateDetectionEventStarted_IdempotentGuard(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
		Kind:            "issue_comment",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "c1",
		GithubCreatedAt: time.Now().Add(-time.Second),
		Op:              "test.op",
		Attrs:           "{}",
	}))

	require.NoError(t, s.UpdateDetectionEventStarted(ctx, "issue_comment", "c1"))
	first, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	firstStarted := first[0].StartedAt

	// Second call must not overwrite the first timestamp.
	require.NoError(t, s.UpdateDetectionEventStarted(ctx, "issue_comment", "c1"))
	second, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, firstStarted, second[0].StartedAt, "started_at must not be overwritten")
}

func TestUpdateDetectionEvent_NoMatchIsNoOp(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	// Updates on a non-existent row must not error.
	require.NoError(t, s.UpdateDetectionEventStarted(ctx, "issue_comment", "nonexistent"))
	require.NoError(t, s.UpdateDetectionEventCompleted(ctx, "issue_comment", "nonexistent"))
}

func TestInsertDetectionEvent_WithSkipReason(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	ev := DetectionEventInsert{
		Kind:            "reaction",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "r1",
		GithubCreatedAt: time.Now().Add(-2 * time.Second),
		Op:              "test.op",
		Attrs:           "{}",
		SkipReason:      "not_rocket_reaction",
	}
	require.NoError(t, s.InsertDetectionEvent(ctx, ev))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "not_rocket_reaction", rows[0].SkipReason)
}

func TestInsertDetectionEvent_SkipReasonEmptyIsNull(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	ev := DetectionEventInsert{
		Kind:            "issue_comment",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "c1",
		GithubCreatedAt: time.Now().Add(-2 * time.Second),
		Op:              "test.op",
		Attrs:           "{}",
		SkipReason:      "",
	}
	require.NoError(t, s.InsertDetectionEvent(ctx, ev))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Empty(t, rows[0].SkipReason)
}

func TestUpdateDetectionEventSkipReason(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
		Kind:            "issue_comment",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "c1",
		GithubCreatedAt: time.Now().Add(-time.Second),
		Op:              "test.op",
		Attrs:           "{}",
	}))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, rows[0].SkipReason, "skip_reason should be empty before update")

	require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", "c1", "no_mention"))

	rows, err = s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, "no_mention", rows[0].SkipReason)
}

func TestUpdateDetectionEventSkipReason_FirstWriteWins(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
		Kind:            "issue_comment",
		ThreadKey:       "owner/repo#1",
		ExternalID:      "c1",
		GithubCreatedAt: time.Now().Add(-time.Second),
		Op:              "test.op",
		Attrs:           "{}",
	}))

	require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", "c1", "no_mention"))
	require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", "c1", "other_reason"))

	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, "no_mention", rows[0].SkipReason, "first write must win")
}

func TestUpdateDetectionEventSkipReason_NoMatchIsNoOp(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()

	// Must not error when no row matches.
	require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", "nonexistent", "no_mention"))
}

// TestListDetectionEvents_SkipReasonFilter_None verifies that
// SkipReasonFilter="__none__" returns only rows without a skip_reason (#517).
func TestListDetectionEvents_SkipReasonFilter_None(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	now := time.Now()

	insert := func(extID, skipReason string) {
		require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
			Kind:            "issue_comment",
			ThreadKey:       "owner/repo#1",
			ExternalID:      extID,
			GithubCreatedAt: now.Add(-time.Second),
			Op:              "test.op",
			Attrs:           "{}",
		}))
		if skipReason != "" {
			require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", extID, skipReason))
		}
	}

	insert("c-real", "") // genuine completion — no skip_reason
	insert("c-throttle", "throttle_skipped")
	insert("c-session", "session_limit_only")

	// "__none__" should return only the row without skip_reason.
	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{SkipReasonFilter: "__none__", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "c-real", rows[0].ExternalID)

	// "throttle_skipped" should return only that row.
	rows, err = s.ListDetectionEvents(ctx, DetectionEventsFilter{SkipReasonFilter: "throttle_skipped", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "c-throttle", rows[0].ExternalID)
	assert.Equal(t, "throttle_skipped", rows[0].SkipReason)

	// "session_limit_only" should return only that row.
	rows, err = s.ListDetectionEvents(ctx, DetectionEventsFilter{SkipReasonFilter: "session_limit_only", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "c-session", rows[0].ExternalID)
	assert.Equal(t, "session_limit_only", rows[0].SkipReason)

	// "" (empty) should return all three rows.
	rows, err = s.ListDetectionEvents(ctx, DetectionEventsFilter{SkipReasonFilter: "", Limit: 10})
	require.NoError(t, err)
	assert.Len(t, rows, 3)
}

// TestListDetectionEvents_ExcludeNoMention verifies that ExcludeNoMention=true
// hides rows with skip_reason="no_mention" (#579).
func TestListDetectionEvents_ExcludeNoMention(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	now := time.Now()

	insert := func(extID, skipReason string) {
		t.Helper()
		require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
			Kind: "issue_comment", ThreadKey: "owner/repo#1", ExternalID: extID,
			GithubCreatedAt: now.Add(-time.Second), Op: "test.op", Attrs: "{}",
		}))
		if skipReason != "" {
			require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", extID, skipReason))
		}
	}

	insert("c-real", "") // skip_reason IS NULL (genuine completion)
	insert("c-no-mention", "no_mention")
	insert("c-other", "throttle_skipped")

	// ExcludeNoMention=true must hide no_mention rows but keep others.
	rows, err := s.ListDetectionEvents(ctx, DetectionEventsFilter{ExcludeNoMention: true, Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 2, "no_mention row must be excluded")
	for _, r := range rows {
		assert.NotEqual(t, "no_mention", r.SkipReason)
	}

	// Default (ExcludeNoMention=false) must return all rows.
	rows, err = s.ListDetectionEvents(ctx, DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.Len(t, rows, 3)
}

// TestCountDetectionEvents_ExcludeNoMention verifies that CountDetectionEvents
// respects ExcludeNoMention the same way ListDetectionEvents does (#579).
func TestCountDetectionEvents_ExcludeNoMention(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	now := time.Now()

	for _, pair := range []struct{ id, reason string }{
		{"c1", ""},
		{"c2", "no_mention"},
		{"c3", "no_mention"},
		{"c4", "throttle_skipped"},
	} {
		require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
			Kind: "issue_comment", ThreadKey: "owner/repo#1", ExternalID: pair.id,
			GithubCreatedAt: now.Add(-time.Second), Op: "test.op", Attrs: "{}",
		}))
		if pair.reason != "" {
			require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", pair.id, pair.reason))
		}
	}

	n, err := s.CountDetectionEvents(ctx, DetectionEventsFilter{ExcludeNoMention: true})
	require.NoError(t, err)
	assert.Equal(t, int64(2), n, "ExcludeNoMention must exclude both no_mention rows")

	n, err = s.CountDetectionEvents(ctx, DetectionEventsFilter{})
	require.NoError(t, err)
	assert.Equal(t, int64(4), n, "default must count all rows")
}

// TestCountDetectionEvents_SkipReasonFilter verifies that CountDetectionEvents
// respects SkipReasonFilter the same way ListDetectionEvents does (#517).
func TestCountDetectionEvents_SkipReasonFilter(t *testing.T) {
	s := openMemoryStore(t)
	ctx := context.Background()
	now := time.Now()

	for _, extID := range []string{"c1", "c2", "c3"} {
		require.NoError(t, s.InsertDetectionEvent(ctx, DetectionEventInsert{
			Kind: "issue_comment", ThreadKey: "owner/repo#1", ExternalID: extID,
			GithubCreatedAt: now.Add(-time.Second), Op: "test.op", Attrs: "{}",
		}))
	}
	// c1 stays nil (genuine), c2 gets throttle_skipped, c3 gets session_limit_only.
	require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", "c2", "throttle_skipped"))
	require.NoError(t, s.UpdateDetectionEventSkipReason(ctx, "issue_comment", "c3", "session_limit_only"))

	n, err := s.CountDetectionEvents(ctx, DetectionEventsFilter{SkipReasonFilter: "__none__"})
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "__none__ must count only rows without skip_reason")

	n, err = s.CountDetectionEvents(ctx, DetectionEventsFilter{SkipReasonFilter: "throttle_skipped"})
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	n, err = s.CountDetectionEvents(ctx, DetectionEventsFilter{SkipReasonFilter: ""})
	require.NoError(t, err)
	assert.Equal(t, int64(3), n, "empty filter must count all rows")
}
