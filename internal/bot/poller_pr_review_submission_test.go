package bot

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// fakePRReviewBodyFetcher records FetchPRReviews calls and returns canned
// results keyed by "repo#prNumber". An exhausted queue returns an empty result
// so accidental over-polling does not crash tests.
type fakePRReviewBodyFetcher struct {
	mu      sync.Mutex
	results map[string][]PRReviewsFetchResult
	calls   []fakePRReviewBodyCall
}

type fakePRReviewBodyCall struct {
	Repo     string
	PRNumber int
}

func newFakePRReviewBodyFetcher() *fakePRReviewBodyFetcher {
	return &fakePRReviewBodyFetcher{results: map[string][]PRReviewsFetchResult{}}
}

func prReviewKey(repo string, prNumber int) string {
	return repo + "#" + string(rune('0'+prNumber)) // simple for small numbers
}

func (f *fakePRReviewBodyFetcher) queue(repo string, prNumber int, r PRReviewsFetchResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := prReviewKey(repo, prNumber)
	f.results[k] = append(f.results[k], r)
}

func (f *fakePRReviewBodyFetcher) FetchPRReviews(_ context.Context, repo string, prNumber int) (*PRReviewsFetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakePRReviewBodyCall{Repo: repo, PRNumber: prNumber})
	k := prReviewKey(repo, prNumber)
	rs := f.results[k]
	if len(rs) == 0 {
		return &PRReviewsFetchResult{}, nil
	}
	r := rs[0]
	f.results[k] = rs[1:]
	return &r, nil
}

func (f *fakePRReviewBodyFetcher) callsSnapshot() []fakePRReviewBodyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakePRReviewBodyCall, len(f.calls))
	copy(out, f.calls)
	return out
}

// prItem builds a projects.Item whose URL marks it as a PR (contains "/pull/").
// Uses config.StatusInReview so the item passes the FetchItems filter.
func prItem(thread ThreadKey) projects.Item {
	return projects.Item{
		ID:             "PVTI_PR_" + thread.String(),
		URL:            "https://github.com/" + thread.NameWithOwner + "/pull/" + itoa(thread.Number),
		Title:          "pr " + itoa(thread.Number),
		NameWithOwner:  thread.NameWithOwner,
		Number:         thread.Number,
		StatusOptionID: config.StatusInReview,
	}
}

func itoa(n int) string {
	if n < 0 {
		return "-" + itoa(-n)
	}
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// makeReview returns a PRReview suitable for test fixture use.
func makeReview(id int64, state, body, user string) PRReview {
	return PRReview{
		ID:          id,
		State:       state,
		Body:        body,
		HTMLURL:     "https://github.com/owner/repo/pull/101#pullrequestreview-" + itoa(int(id)),
		SubmittedAt: time.Now(),
		User:        &CommentUser{Login: user},
	}
}

// TestPoller_PRReviewBody_DispatchesMention verifies that a review submission
// body containing @symphony on the first line emits a SourceKindPRReviewBody
// MentionEvent with Thread = parent Issue and Source = PR.
func TestPoller_PRReviewBody_DispatchesMention(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	// Pre-seed the issue/comments and pulls/comments cursors (not under test).
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#pulls", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	// Pre-seed the reviews cursor to avoid first-poll seeding behaviour.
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

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, reviewer).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1)
	ev := events[0]
	assert.Equal(t, parent, ev.Thread, "state key must be the parent Issue")
	assert.Equal(t, pr, ev.Source, "source must be the PR")
	assert.Equal(t, SourceKindPRReviewBody, ev.SourceKind)
	assert.Equal(t, int64(4303839341), ev.CommentID)
	assert.Equal(t, "alice", ev.AuthorLogin)
	assert.Equal(t, "issue 42", ev.IssueTitle)
}

// TestPoller_PRReviewBody_SkipsPENDING verifies that reviews in PENDING state
// are silently skipped and never dispatched (#137 決定 B).
func TestPoller_PRReviewBody_SkipsPENDING(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{
			makeReview(100, "PENDING", "@symphony\ndraft mention", "alice"),
		},
	})

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, newFakeRepoCommenter(), sink).
		WithPRDirectMentions(resolver, newFakeReviewCommenter()).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "PENDING review must not be dispatched")
}

// TestPoller_PRReviewBody_SkipsEmptyBody verifies that reviews with an empty
// body are silently skipped (ParseMention rejects them automatically, #137 論点 4).
func TestPoller_PRReviewBody_SkipsEmptyBody(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{
			makeReview(200, "APPROVED", "", "alice"), // empty body
		},
	})

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, newFakeRepoCommenter(), sink).
		WithPRDirectMentions(resolver, newFakeReviewCommenter()).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "empty body review must not be dispatched")
}

// TestPoller_PRReviewBody_AllDispatchStates verifies that reviews in each of
// the four dispatchable states (APPROVED, CHANGES_REQUESTED, COMMENTED,
// DISMISSED) all produce a MentionEvent when the body contains a mention.
func TestPoller_PRReviewBody_AllDispatchStates(t *testing.T) {
	states := []string{"APPROVED", "CHANGES_REQUESTED", "COMMENTED", "DISMISSED"}

	for i, state := range states {
		t.Run(state, func(t *testing.T) {
			parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
			pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

			pc := botProjectClient(backlogItem(parent), prItem(pr))
			repos := newMemRepoStore()
			require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
				Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
			}))
			require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
				Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
			}))

			fetcher := newFakePRReviewBodyFetcher()
			fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
				Reviews: []PRReview{
					makeReview(int64(1000+i), state, "@symphony\ncheck this", "alice"),
				},
			})

			resolver := newFakePRResolver()
			resolver.set(pr.Number, parent.Number)

			sink := &captureSink{}
			cfg := botTestConfig()

			p := NewPoller(pc, cfg).
				WithCommentPolling(repos, newFakeRepoCommenter(), sink).
				WithPRDirectMentions(resolver, newFakeReviewCommenter()).
				WithPRReviewBodyMentions(fetcher)
			require.NoError(t, p.tick(context.Background()))

			events := sink.snapshot()
			assert.Len(t, events, 1, "state %s must dispatch a mention", state)
			if len(events) > 0 {
				assert.Equal(t, SourceKindPRReviewBody, events[0].SourceKind)
			}
		})
	}
}

// TestPoller_PRReviewBody_NoMentionIsNotDispatched verifies that a review body
// that does not match ParseMention produces no MentionEvent.
func TestPoller_PRReviewBody_NoMentionIsNotDispatched(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{
			makeReview(300, "APPROVED", "LGTM, no mention here", "alice"),
		},
	})

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, newFakeRepoCommenter(), sink).
		WithPRDirectMentions(resolver, newFakeReviewCommenter()).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "review without mention must not be dispatched")
}

// TestPoller_PRReviewBody_FirstPollSeedsCursor verifies that on the very first
// tick (no prior cursor row) existing reviews are NOT dispatched — the cursor
// is seeded with the max review ID so subsequent ticks only see new reviews.
func TestPoller_PRReviewBody_FirstPollSeedsCursor(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	// No reviews cursor row — simulates a fresh installation.
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{
			makeReview(9999, "APPROVED", "@symphony\nold review", "alice"),
		},
	})

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, newFakeRepoCommenter(), sink).
		WithPRDirectMentions(resolver, newFakeReviewCommenter()).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	// No dispatch on first poll.
	assert.Empty(t, sink.snapshot(), "first poll must not dispatch historical reviews")

	// Cursor must be seeded with the max review ID so the next tick skips it.
	cur, ok, err := repos.Get(context.Background(), "owner/repo#reviews")
	require.NoError(t, err)
	require.True(t, ok, "reviews cursor must be written on first poll")
	assert.Equal(t, int64(9999), cur.LastSeenCommentID, "cursor must be seeded with max review ID")
	assert.False(t, cur.LastPolledAt.IsZero(), "LastPolledAt must be set after first poll")
}

// TestPoller_PRReviewBody_CursorIsolatedFromOtherStreams verifies that the
// reviews cursor lives under a distinct "#reviews" namespaced key and does
// not collide with the /issues/comments or /pulls/comments cursors.
func TestPoller_PRReviewBody_CursorIsolatedFromOtherStreams(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 5}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()

	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{StatusCode: 200, NewETag: `W/"conv"`})
	reviewer := newFakeReviewCommenter()
	reviewer.queue("owner/repo", ReviewFetchResult{StatusCode: 200, NewETag: `W/"pulls"`})
	fetcher := newFakePRReviewBodyFetcher()

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	cfg := botTestConfig()
	sink := &captureSink{}

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, reviewer).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	// Each stream must have its own cursor key.
	conv, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `W/"conv"`, conv.LastETag, "issues/comments cursor must be under plain repo key")

	pulls, ok, err := repos.Get(context.Background(), "owner/repo#pulls")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `W/"pulls"`, pulls.LastETag, "pulls/comments cursor must be under #pulls key")

	reviews, ok, err := repos.Get(context.Background(), "owner/repo#reviews")
	require.NoError(t, err)
	require.True(t, ok, "reviews cursor must be written even when there are no reviews")
	assert.False(t, reviews.LastPolledAt.IsZero(), "reviews cursor LastPolledAt must be set")
}

// TestPoller_PRReviewBody_OnlyFetchesPRsInScope verifies that the poller only
// calls FetchPRReviews for items whose URL contains "/pull/" — pure Issue
// items do not get review fetch calls.
func TestPoller_PRReviewBody_OnlyFetchesPRsInScope(t *testing.T) {
	issueItem := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	prItem2 := ThreadKey{NameWithOwner: "owner/repo", Number: 5}

	pc := botProjectClient(backlogItem(issueItem), prItem(prItem2))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	resolver := newFakePRResolver()
	cfg := botTestConfig()
	sink := &captureSink{}

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, newFakeRepoCommenter(), sink).
		WithPRDirectMentions(resolver, newFakeReviewCommenter()).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	calls := fetcher.callsSnapshot()
	// Only the PR item (number 5) should have been fetched; the issue (number 1) must not.
	require.Len(t, calls, 1)
	assert.Equal(t, prItem2.Number, calls[0].PRNumber)
	assert.Equal(t, "owner/repo", calls[0].Repo)
}

// TestPoller_PRReviewBody_CursorDeduplicatesAlreadySeenReviews verifies that
// a review whose ID is <= the persisted cursor is not dispatched again.
func TestPoller_PRReviewBody_CursorDeduplicatesAlreadySeenReviews(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	// Cursor already at review ID 4303839341 — the existing review should be skipped.
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo#reviews",
		LastSeenCommentID: 4303839341,
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{
			makeReview(4303839341, "COMMENTED", "@symphony\nalready seen", "alice"),
		},
	})

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, newFakeRepoCommenter(), sink).
		WithPRDirectMentions(resolver, newFakeReviewCommenter()).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "review with ID <= cursor must not be re-dispatched")
}

// TestPoller_PRReviewBody_SkipsParentIssueOutOfScope verifies that a review
// on a PR whose parent Issue is not in scope is silently dropped, consistent
// with the PR-conversation behaviour in resolveTopic.
func TestPoller_PRReviewBody_SkipsParentIssueOutOfScope(t *testing.T) {
	// Issue #5 is in scope; PR #101 is linked to Issue #99 (NOT in scope).
	inScope := ThreadKey{NameWithOwner: "owner/repo", Number: 5}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(inScope), prItem(pr))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{
			makeReview(400, "CHANGES_REQUESTED", "@symphony\nfix this", "alice"),
		},
	})

	resolver := newFakePRResolver()
	resolver.set(pr.Number, 99) // parent Issue #99 NOT in scope

	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, newFakeRepoCommenter(), sink).
		WithPRDirectMentions(resolver, newFakeReviewCommenter()).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "review whose parent Issue is out of scope must be silently dropped")
}

// TestPoller_PRReviewBody_BotReviewIsSkipped verifies that review submissions
// authored by bot accounts are never dispatched.
func TestPoller_PRReviewBody_BotReviewIsSkipped(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}

	pc := botProjectClient(backlogItem(parent), prItem(pr))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#reviews", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))

	fetcher := newFakePRReviewBodyFetcher()
	fetcher.queue("owner/repo", pr.Number, PRReviewsFetchResult{
		Reviews: []PRReview{{
			ID:    500,
			State: "COMMENTED",
			Body:  "@symphony\nbot self-review",
			User:  &CommentUser{Login: "symphony-bot-rengotaku[bot]", Type: "Bot"},
		}},
	})

	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)

	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, newFakeRepoCommenter(), sink).
		WithPRDirectMentions(resolver, newFakeReviewCommenter()).
		WithPRReviewBodyMentions(fetcher)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "bot-authored review must not be dispatched")
}

// TestCollectPRNumbersFromScope verifies the helper that identifies PR items
// within a scope map.
func TestCollectPRNumbersFromScope(t *testing.T) {
	scope := map[ThreadKey]Item{
		{NameWithOwner: "owner/repo", Number: 1}: {
			URL: "https://github.com/owner/repo/issues/1",
		},
		{NameWithOwner: "owner/repo", Number: 5}: {
			URL: "https://github.com/owner/repo/pull/5",
		},
		{NameWithOwner: "owner/repo", Number: 9}: {
			URL: "https://github.com/owner/repo/pull/9",
		},
		{NameWithOwner: "other/repo", Number: 3}: {
			URL: "https://github.com/other/repo/pull/3",
		},
	}

	prs := collectPRNumbersFromScope("owner/repo", scope)

	assert.Equal(t, []int{5, 9}, prs, "must return sorted PR numbers for the given repo only")
}

// TestPRReview_IsBot verifies bot detection on review submissions.
func TestPRReview_IsBot(t *testing.T) {
	tests := []struct {
		name   string
		review PRReview
		want   bool
	}{
		{"bot type", PRReview{User: &CommentUser{Type: "Bot"}}, true},
		{"bot login suffix", PRReview{User: &CommentUser{Login: "app[bot]"}}, true},
		{"human", PRReview{User: &CommentUser{Login: "alice", Type: "User"}}, false},
		{"nil user", PRReview{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.review.IsBot())
		})
	}
}

// TestPRReview_IsPending verifies PENDING state detection.
func TestPRReview_IsPending(t *testing.T) {
	assert.True(t, (&PRReview{State: "PENDING"}).IsPending())
	assert.False(t, (&PRReview{State: "APPROVED"}).IsPending())
	assert.False(t, (&PRReview{State: "COMMENTED"}).IsPending())
	assert.False(t, (*PRReview)(nil).IsPending())
}
