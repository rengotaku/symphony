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
