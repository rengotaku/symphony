package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/detectionevent"
	"symphony/internal/metrics"
)

// openDetectionStore returns an in-memory metrics.Store suitable for test.
func openDetectionStore(t *testing.T) *metrics.Store {
	t.Helper()
	s, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestPoller_PRReviewLine_RecordComment_OnMention verifies that pollPRReviewStream
// inserts a detection_events row for a review-line comment containing a @mention,
// before the mention is dispatched (#434).
func TestPoller_PRReviewLine_RecordComment_OnMention(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	pc := botProjectClient(backlogItem(parent))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#pulls", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	commentTime := time.Now().Add(-5 * time.Second)
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{NotModified: true})
	reviewer := newFakeReviewCommenter()
	reviewer.queue("owner/repo", ReviewFetchResult{
		StatusCode: 200,
		Comments: []ReviewComment{
			{
				ID:             900,
				Body:           "@symphony\nwhy is this nil-checked twice?",
				PullRequestURL: pullsAPIURL("owner/repo", pr.Number),
				HTMLURL:        "https://github.com/owner/repo/pull/101#discussion_r900",
				CreatedAt:      commentTime,
				User:           &CommentUser{Login: "reviewer"},
			},
		},
	})
	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)
	sink := &captureSink{}
	cfg := botTestConfig()

	store := openDetectionStore(t)
	rec := detectionevent.NewRecorder(store)

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, reviewer).
		WithDetectionRecorder(rec)
	require.NoError(t, p.tick(context.Background()))

	rows, err := store.ListDetectionEvents(context.Background(), metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1, "one detection_events row must be inserted for the review-line comment")

	row := rows[0]
	assert.Equal(t, "issue_comment", row.Kind)
	assert.Equal(t, "owner/repo#101", row.ThreadKey)
	assert.Equal(t, "900", row.ExternalID)
	assert.Equal(t, "pullsComments.FetchPRReviewStream", row.Op)
	assert.NotEmpty(t, row.DetectedAt, "detected_at must be set")
	// worker pool runs the work item synchronously before tick() returns,
	// so started_at/completed_at are set when the mention is dispatched.
	assert.NotEmpty(t, row.StartedAt, "started_at must be set after dispatch")
	assert.NotEmpty(t, row.CompletedAt, "completed_at must be set after dispatch")
}

// TestPoller_PRReviewLine_RecordComment_OnNoMention verifies that pollPRReviewStream
// inserts a detection_events row even for review-line comments that do NOT contain
// a @mention — matching the pollRepo behaviour (#434).
func TestPoller_PRReviewLine_RecordComment_OnNoMention(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	pc := botProjectClient(backlogItem(parent))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#pulls", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	commentTime := time.Now().Add(-5 * time.Second)
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{NotModified: true})
	reviewer := newFakeReviewCommenter()
	reviewer.queue("owner/repo", ReviewFetchResult{
		StatusCode: 200,
		Comments: []ReviewComment{
			{
				ID:             901,
				Body:           "LGTM, no mention here",
				PullRequestURL: pullsAPIURL("owner/repo", pr.Number),
				HTMLURL:        "https://github.com/owner/repo/pull/101#discussion_r901",
				CreatedAt:      commentTime,
				User:           &CommentUser{Login: "reviewer"},
			},
		},
	})
	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)
	sink := &captureSink{}
	cfg := botTestConfig()

	store := openDetectionStore(t)
	rec := detectionevent.NewRecorder(store)

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, reviewer).
		WithDetectionRecorder(rec)
	require.NoError(t, p.tick(context.Background()))

	// No dispatch — no mention.
	assert.Empty(t, sink.snapshot(), "non-mention review-line must not be dispatched")

	rows, err := store.ListDetectionEvents(context.Background(), metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1, "detection_events row must be inserted even for non-mention review-line comment")

	row := rows[0]
	assert.Equal(t, "issue_comment", row.Kind)
	assert.Equal(t, "owner/repo#101", row.ThreadKey)
	assert.Equal(t, "901", row.ExternalID)
	assert.NotEmpty(t, row.DetectedAt, "detected_at must be set")
	assert.Empty(t, row.StartedAt, "started_at must be NULL — no @mention so work item never ran")
	assert.Empty(t, row.CompletedAt, "completed_at must be NULL")
}

// TestPoller_PRReviewBody_RecordComment_OnMention verifies that
// pollPRReviewSubmissionStream inserts a detection_events row for a review
// submission body containing a @mention (#434).
func TestPoller_PRReviewBody_RecordComment_OnMention(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#pulls", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{
			makeReview(4303839341, "COMMENTED", "@symphony\nplease rebase", "alice"),
		},
	})

	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{NotModified: true})
	reviewer := newFakeReviewCommenter()

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	sink := &captureSink{}
	cfg := botTestConfig()

	store := openDetectionStore(t)
	rec := detectionevent.NewRecorder(store)

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, reviewer).
		WithPRReviewBodyMentions(fetcher).
		WithDetectionRecorder(rec)
	require.NoError(t, p.tick(context.Background()))

	rows, err := store.ListDetectionEvents(context.Background(), metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1, "one detection_events row must be inserted for the review submission body")

	row := rows[0]
	assert.Equal(t, "issue_comment", row.Kind)
	assert.Equal(t, "owner/repo#101", row.ThreadKey)
	assert.Equal(t, "4303839341", row.ExternalID)
	assert.Equal(t, "pulls.FetchPRReviews", row.Op)
	assert.NotEmpty(t, row.DetectedAt, "detected_at must be set")
	// worker pool runs the work item synchronously before tick() returns,
	// so started_at/completed_at are set when the mention is dispatched.
	assert.NotEmpty(t, row.StartedAt, "started_at must be set after dispatch")
	assert.NotEmpty(t, row.CompletedAt, "completed_at must be set after dispatch")
}

// TestPoller_PRReviewBody_RecordComment_OnNoMention verifies that
// pollPRReviewSubmissionStream inserts a detection_events row even for review
// submissions that do NOT contain a @mention (#434).
func TestPoller_PRReviewBody_RecordComment_OnNoMention(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#pulls", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{
			makeReview(555, "APPROVED", "LGTM, no mention here", "alice"),
		},
	})

	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{NotModified: true})
	reviewer := newFakeReviewCommenter()

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	sink := &captureSink{}
	cfg := botTestConfig()

	store := openDetectionStore(t)
	rec := detectionevent.NewRecorder(store)

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, reviewer).
		WithPRReviewBodyMentions(fetcher).
		WithDetectionRecorder(rec)
	require.NoError(t, p.tick(context.Background()))

	// No dispatch — no mention.
	assert.Empty(t, sink.snapshot(), "non-mention review body must not be dispatched")

	rows, err := store.ListDetectionEvents(context.Background(), metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1, "detection_events row must be inserted even for non-mention review submission")

	row := rows[0]
	assert.Equal(t, "issue_comment", row.Kind)
	assert.Equal(t, "owner/repo#101", row.ThreadKey)
	assert.Equal(t, "555", row.ExternalID)
	assert.NotEmpty(t, row.DetectedAt, "detected_at must be set")
	assert.Empty(t, row.StartedAt, "started_at must be NULL — no @mention so work item never ran")
	assert.Empty(t, row.CompletedAt, "completed_at must be NULL")
}
