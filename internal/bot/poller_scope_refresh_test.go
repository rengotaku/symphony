package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/projects"
)

// #549 regression tests. PR #316 split item-fetch and comment-polling into
// independent goroutines, so a just-added Issue's @-mention can be polled
// before tickFetchItems writes the item into bot_project_items. The
// DB-derived scope is then missing the Issue: resolveTopic returns
// "scope_missing", the mention is silent-dropped, AND the cursor advances
// past the comment — losing it permanently.
//
// These tests drive the DB-backed comment-polling path (tickCommentPolling)
// where the bug lives. The DB store is seeded with an unrelated in-scope
// decoy Issue (so runCommentPolling actually polls the repo, as it does in
// production where the board always has other in-scope items) but NOT the
// raced Issue. The project client's fresh FetchItems is what may or may not
// return the raced Issue in scope.

// raceDecoyThread is an unrelated Issue that is genuinely in scope (present
// in the DB) so the DB-derived scope is non-empty and runCommentPolling
// polls the repo. Comments under test are queued against the *other* raced
// thread, which is what is missing from the DB snapshot.
var raceDecoyThread = ThreadKey{NameWithOwner: "owner/repo", Number: 1}

// newRacePoller builds a poller wired for the DB-backed comment path. The
// item store is seeded ONLY with the decoy in-scope Issue (so the repo is
// polled) but NOT the raced Issue (simulating the #316 race). `fresh` is
// what the on-demand FetchItems refresh returns.
func newRacePoller(t *testing.T, fresh []projects.Item, repos *memRepoStore, commenter *fakeRepoCommenter, sink *captureSink, store *fakeSilentDropStore, poster *fakeSilentDropPoster) (*Poller, *fakeProjectClient, *inMemoryProjectItemStore) {
	t.Helper()
	pc := &fakeProjectClient{all: fresh}
	itemStore := newInMemoryProjectItemStore()
	itemStore.seed(projectItemToBotItem(backlogItem(raceDecoyThread))) // decoy in-scope item → repo gets polled
	cfg := botTestConfig()
	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithProjectItemStore(itemStore)
	if store != nil && poster != nil {
		p.WithSilentDropNotice(store, poster)
	}
	return p, pc, itemStore
}

// TestSilentDropNoticeBodies_NoFirstThing verifies #549 secondary fix:
// FirstThing was removed from the scope filter in #410, so the user-facing
// silent-drop notice strings must no longer list it.
func TestSilentDropNoticeBodies_NoFirstThing(t *testing.T) {
	for reason, body := range silentDropNoticeBodies {
		assert.NotContains(t, body, "FirstThing",
			"silent-drop notice for %q must not mention the removed FirstThing status", reason)
	}
}

// TestPoller_549_RaceRecovery_FreshFetchDispatches verifies path (a): a
// comment that is scope_missing against the DB snapshot but whose Issue IS
// returned by the fresh FetchItems is dispatched in the same tick, NO
// silent-drop notice is posted, and the cursor advances normally.
func TestPoller_549_RaceRecovery_FreshFetchDispatches(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo",
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastSeenCommentID: 100,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e9"`,
		Comments: []Comment{
			{
				ID:        200,
				Body:      "@symphony\nplease look",
				IssueURL:  issueAPIURL(thread),
				HTMLURL:   "https://github.com/owner/repo/issues/9#issuecomment-200",
				CreatedAt: time.Now(),
				User:      &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}

	// Fresh fetch returns the raced Issue in Backlog scope (it "just
	// appeared") alongside the decoy.
	p, pc, itemStore := newRacePoller(t,
		[]projects.Item{backlogItem(raceDecoyThread), backlogItem(thread)},
		repos, commenter, sink, store, poster)

	p.tickCommentPolling(context.Background())

	events := sink.snapshot()
	require.Len(t, events, 1, "scope recovered via fresh fetch must dispatch the mention")
	assert.Equal(t, int64(200), events[0].CommentID)
	assert.Equal(t, thread, events[0].Thread)

	assert.Empty(t, poster.posts, "no silent-drop notice when the mention is recovered")

	c, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(200), c.LastSeenCommentID, "cursor must advance past a recovered comment")

	// Exactly one on-demand fresh fetch occurred.
	assert.Equal(t, 1, pc.fetchCountSnapshot(), "exactly one on-demand fresh fetch")

	// The freshly-fetched raced item must be persisted to the DB for the
	// next tick (alongside the pre-seeded decoy).
	got, err := itemStore.SelectByStatuses(context.Background(), p.allConfiguredStatusIDs())
	require.NoError(t, err)
	threads := make(map[ThreadKey]bool, len(got))
	for _, it := range got {
		threads[it.Thread] = true
	}
	assert.True(t, threads[thread], "freshly-fetched raced item must be persisted to bot_project_items")
}

// TestPoller_549_Hold_RecentStillMissing_DoesNotAdvance verifies path (b):
// a recent comment that is STILL scope_missing after the fresh fetch is held
// — the cursor is NOT advanced past it (so it is retried next tick) and no
// silent-drop notice is posted this tick.
func TestPoller_549_Hold_RecentStillMissing_DoesNotAdvance(t *testing.T) {
	outOfScope := ThreadKey{NameWithOwner: "owner/repo", Number: 99}
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo",
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastSeenCommentID: 100,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e9"`,
		Comments: []Comment{
			{
				ID:        205,
				Body:      "@symphony\nrecent but missing",
				IssueURL:  issueAPIURL(outOfScope),
				HTMLURL:   "https://github.com/owner/repo/issues/99#issuecomment-205",
				CreatedAt: time.Now(), // recent → within grace window
				User:      &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}

	// Fresh fetch still does NOT contain the raced Issue (only the decoy).
	p, _, _ := newRacePoller(t, []projects.Item{backlogItem(raceDecoyThread)}, repos, commenter, sink, store, poster)

	p.tickCommentPolling(context.Background())

	assert.Empty(t, sink.snapshot(), "still-missing mention must not dispatch")
	assert.Empty(t, poster.posts, "held comment must NOT trigger a silent-drop notice (it will be retried)")

	c, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Less(t, c.LastSeenCommentID, int64(205),
		"cursor must be held below the recent still-missing comment so it is retried next tick")
}

// TestPoller_549_OldStillMissing_AdvancesAndNotifies verifies the unchanged
// (#270) behaviour: a comment that is still scope_missing after the fresh
// fetch and is OLDER than the grace window is genuinely out of scope — the
// silent-drop notice is posted and the cursor advances past it.
func TestPoller_549_OldStillMissing_AdvancesAndNotifies(t *testing.T) {
	outOfScope := ThreadKey{NameWithOwner: "owner/repo", Number: 99}
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo",
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastSeenCommentID: 100,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e9"`,
		Comments: []Comment{
			{
				ID:        210,
				Body:      "@symphony\nold and out of scope",
				IssueURL:  issueAPIURL(outOfScope),
				HTMLURL:   "https://github.com/owner/repo/issues/99#issuecomment-210",
				CreatedAt: time.Now().Add(-24 * time.Hour), // far outside grace window
				User:      &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}

	p, _, _ := newRacePoller(t, []projects.Item{backlogItem(raceDecoyThread)}, repos, commenter, sink, store, poster)

	p.tickCommentPolling(context.Background())

	assert.Empty(t, sink.snapshot(), "out-of-scope mention must not dispatch")
	require.Len(t, poster.posts, 1, "old out-of-scope mention must trigger a silent-drop notice")
	assert.Equal(t, outOfScope, poster.posts[0].thread)

	c, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(210), c.LastSeenCommentID,
		"cursor must advance past a genuinely out-of-scope (old) comment")
}

// TestPoller_549_FreshFetchAtMostOncePerTick verifies the lazy cache: with
// multiple scope_missing comments in one tick, the on-demand fresh fetch
// runs at most once. tickCommentPolling itself does NOT call FetchItems
// (it reads the DB), so the only FetchItems call must be the single
// on-demand refresh.
func TestPoller_549_FreshFetchAtMostOncePerTick(t *testing.T) {
	missingA := ThreadKey{NameWithOwner: "owner/repo", Number: 91}
	missingB := ThreadKey{NameWithOwner: "owner/repo", Number: 92}
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo",
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastSeenCommentID: 100,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e9"`,
		Comments: []Comment{
			{
				ID:        301,
				Body:      "@symphony\nmiss A",
				IssueURL:  issueAPIURL(missingA),
				HTMLURL:   "https://github.com/owner/repo/issues/91#issuecomment-301",
				CreatedAt: time.Now().Add(-24 * time.Hour), // old → no hold, takes notice path
				User:      &CommentUser{Login: "alice"},
			},
			{
				ID:        302,
				Body:      "@symphony\nmiss B",
				IssueURL:  issueAPIURL(missingB),
				HTMLURL:   "https://github.com/owner/repo/issues/92#issuecomment-302",
				CreatedAt: time.Now().Add(-24 * time.Hour),
				User:      &CommentUser{Login: "bob"},
			},
		},
	})
	sink := &captureSink{}
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}

	// Fresh fetch returns only the decoy — neither raced Issue is in scope.
	p, pc, _ := newRacePoller(t, []projects.Item{backlogItem(raceDecoyThread)}, repos, commenter, sink, store, poster)

	p.tickCommentPolling(context.Background())

	assert.Equal(t, 1, pc.fetchCountSnapshot(),
		"the on-demand scope refresh must fetch at most once per tick even with multiple scope_missing comments")
}

// TestPoller_549_FreshFetchObservesNewlyAppearedItem exercises the
// item-appears-between-snapshots scenario using the fake client's nextAll:
// the DB snapshot lacks the raced Issue, the first FetchItems still lacks it,
// but the on-demand refresh (the swap to nextAll) returns it — and the
// comment is dispatched.
func TestPoller_549_FreshFetchObservesNewlyAppearedItem(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo",
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastSeenCommentID: 100,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		Comments: []Comment{
			{
				ID:        200,
				Body:      "@symphony\nping",
				IssueURL:  issueAPIURL(thread),
				HTMLURL:   "https://github.com/owner/repo/issues/9#issuecomment-200",
				CreatedAt: time.Now(),
				User:      &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}

	// First FetchItems returns just the decoy; nextAll swaps in the raced
	// Issue for the SECOND call (the on-demand refresh) — modelling the item
	// appearing between the DB snapshot and the fresh re-fetch.
	pc := &fakeProjectClient{
		all:     []projects.Item{backlogItem(raceDecoyThread)},
		nextAll: []projects.Item{backlogItem(raceDecoyThread), backlogItem(thread)},
	}
	itemStore := newInMemoryProjectItemStore()
	itemStore.seed(projectItemToBotItem(backlogItem(raceDecoyThread)))
	cfg := botTestConfig()
	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithProjectItemStore(itemStore)

	// Prime the "first" fetch so nextAll swaps in for the on-demand refresh.
	_, _ = pc.FetchItems(context.Background(), "proj")

	p.tickCommentPolling(context.Background())

	events := sink.snapshot()
	require.Len(t, events, 1, "item that appeared on the refresh must be dispatched")
	assert.Equal(t, int64(200), events[0].CommentID)
}
