package detectionevent_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/detectionevent"
	"symphony/internal/metrics"
)

func openStore(t *testing.T) *metrics.Store {
	t.Helper()
	s, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRecorder_NilSafe(t *testing.T) {
	var r *detectionevent.Recorder
	// nil receiver must not panic.
	r.RecordReaction(context.Background(), "owner/repo#1", "42", time.Now().Add(-5*time.Second), "test.op", "rocket", "alice")
	r.RecordComment(context.Background(), "owner/repo#1", "99", time.Now().Add(-5*time.Second), "test.op", "bob")
	r.RecordSynthetic(context.Background(), "owner/repo#1", "synthetic-owner_repo#1-1000", time.Now().Add(-5*time.Second), "bot.in_review_ci.inject", "ci.pass")
	r.RecordStarted(context.Background(), "issue_comment", "99")
	r.RecordCompleted(context.Background(), "issue_comment", "99")
}

func TestRecorder_RecordReaction(t *testing.T) {
	s := openStore(t)
	r := detectionevent.NewRecorder(s)
	ctx := context.Background()

	github := time.Now().Add(-3 * time.Second)
	r.RecordReaction(ctx, "owner/repo#5", "react-10", github, "issues.FetchReactions", "rocket", "alice")

	rows, err := s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)

	row := rows[0]
	assert.Equal(t, "reaction", row.Kind)
	assert.Equal(t, "owner/repo#5", row.ThreadKey)
	assert.Equal(t, "react-10", row.ExternalID)
	assert.Equal(t, "issues.FetchReactions", row.Op)
	assert.GreaterOrEqual(t, row.LagMs, int64(3000))
	assert.Contains(t, row.Attrs, "rocket")
	assert.Contains(t, row.Attrs, "alice")
}

func TestRecorder_RecordComment(t *testing.T) {
	s := openStore(t)
	r := detectionevent.NewRecorder(s)
	ctx := context.Background()

	github := time.Now().Add(-10 * time.Second)
	r.RecordComment(ctx, "owner/repo#7", "comment-55", github, "issues.FetchComments", "bob")

	rows, err := s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)

	row := rows[0]
	assert.Equal(t, "issue_comment", row.Kind)
	assert.Equal(t, "owner/repo#7", row.ThreadKey)
	assert.Equal(t, "comment-55", row.ExternalID)
	assert.Equal(t, "issues.FetchComments", row.Op)
	assert.GreaterOrEqual(t, row.LagMs, int64(10000))
	assert.Contains(t, row.Attrs, "bob")
}

func TestRecorder_RecordStartedCompleted(t *testing.T) {
	s := openStore(t)
	r := detectionevent.NewRecorder(s)
	ctx := context.Background()

	github := time.Now().Add(-5 * time.Second)
	r.RecordComment(ctx, "owner/repo#1", "c1", github, "issues.FetchComments", "alice")

	rows, err := s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Empty(t, rows[0].StartedAt, "started_at should be empty before RecordStarted")
	assert.Empty(t, rows[0].CompletedAt, "completed_at should be empty before RecordCompleted")

	r.RecordStarted(ctx, "issue_comment", "c1")
	rows, err = s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.NotEmpty(t, rows[0].StartedAt, "started_at should be set after RecordStarted")
	assert.Empty(t, rows[0].CompletedAt, "completed_at should still be empty")

	r.RecordCompleted(ctx, "issue_comment", "c1")
	rows, err = s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.NotEmpty(t, rows[0].StartedAt)
	assert.NotEmpty(t, rows[0].CompletedAt, "completed_at should be set after RecordCompleted")
}

func TestRecorder_RecordSkipReason_NilSafe(t *testing.T) {
	var r *detectionevent.Recorder
	// nil receiver must not panic.
	r.RecordSkipReason(context.Background(), "issue_comment", "99", "no_mention")
}

func TestRecorder_RecordSkipReason(t *testing.T) {
	s := openStore(t)
	r := detectionevent.NewRecorder(s)
	ctx := context.Background()

	github := time.Now().Add(-5 * time.Second)
	r.RecordComment(ctx, "owner/repo#1", "c10", github, "issues.FetchComments", "alice")

	rows, err := s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Empty(t, rows[0].SkipReason, "skip_reason should be empty before RecordSkipReason")

	r.RecordSkipReason(ctx, "issue_comment", "c10", "no_mention")

	rows, err = s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, "no_mention", rows[0].SkipReason)
}

func TestRecorder_RecordSkipReason_EmptyIsNoOp(t *testing.T) {
	s := openStore(t)
	r := detectionevent.NewRecorder(s)
	ctx := context.Background()

	github := time.Now().Add(-5 * time.Second)
	r.RecordComment(ctx, "owner/repo#1", "c11", github, "issues.FetchComments", "alice")
	// Empty skipReason must be a no-op (not write empty string to DB).
	r.RecordSkipReason(ctx, "issue_comment", "c11", "")

	rows, err := s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Empty(t, rows[0].SkipReason, "empty skip_reason must remain NULL")
}

func TestRecorder_RecordSynthetic(t *testing.T) {
	s := openStore(t)
	r := detectionevent.NewRecorder(s)
	ctx := context.Background()

	github := time.Now().Add(-2 * time.Second)
	r.RecordSynthetic(ctx, "owner/repo#42", "synthetic-owner_repo_42-12345", github, "bot.in_review_ci.inject", "ci.pass")

	rows, err := s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)

	row := rows[0]
	assert.Equal(t, "synthetic", row.Kind)
	assert.Equal(t, "owner/repo#42", row.ThreadKey)
	assert.Equal(t, "synthetic-owner_repo_42-12345", row.ExternalID)
	assert.Equal(t, "bot.in_review_ci.inject", row.Op)
	assert.GreaterOrEqual(t, row.LagMs, int64(2000))
	assert.Contains(t, row.Attrs, "ci.pass")
	assert.Contains(t, row.Attrs, "system")
}

func TestRecorder_RecordSynthetic_StartedCompleted(t *testing.T) {
	s := openStore(t)
	r := detectionevent.NewRecorder(s)
	ctx := context.Background()

	github := time.Now().Add(-1 * time.Second)
	externalID := "synthetic-owner_repo_42-99999"
	r.RecordSynthetic(ctx, "owner/repo#42", externalID, github, "bot.in_review_ci.inject", "ci.pass")

	r.RecordStarted(ctx, "synthetic", externalID)
	r.RecordCompleted(ctx, "synthetic", externalID)

	rows, err := s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.NotEmpty(t, rows[0].StartedAt)
	assert.NotEmpty(t, rows[0].CompletedAt)
}

func TestRecorder_FirstDetectionWins(t *testing.T) {
	s := openStore(t)
	r := detectionevent.NewRecorder(s)
	ctx := context.Background()

	github := time.Now().Add(-5 * time.Second)
	r.RecordReaction(ctx, "owner/repo#1", "r1", github, "first.op", "rocket", "alice")
	r.RecordReaction(ctx, "owner/repo#1", "r1", github, "second.op", "rocket", "alice")

	rows, err := s.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "first.op", rows[0].Op)
}
