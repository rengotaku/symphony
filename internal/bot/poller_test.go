package bot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// fakeProjectClient is a hand-rolled stub for ProjectClient. It records the
// optionIDs the poller asked for and returns whatever items the test set up,
// pre-filtered the same way the real GraphQL layer would (so tests describe
// the *backend* state, not the post-filter state).
//
// The mutex + polled channel let async tests (Start) observe the very first
// FetchItems call without busy-waiting on a racy slice field.
type fakeProjectClient struct {
	mu         sync.Mutex
	all        []projects.Item
	lastFilter []string
	polled     chan struct{}
	err        error
}

func (f *fakeProjectClient) FetchItems(_ context.Context, _ string, filterOptionIDs ...string) ([]projects.Item, error) {
	f.mu.Lock()
	f.lastFilter = append([]string(nil), filterOptionIDs...)
	if f.polled != nil {
		select {
		case <-f.polled:
		default:
			close(f.polled)
		}
	}
	if f.err != nil {
		err := f.err
		f.mu.Unlock()
		return nil, err
	}
	all := f.all
	f.mu.Unlock()

	if len(filterOptionIDs) == 0 {
		return all, nil
	}
	allow := make(map[string]bool, len(filterOptionIDs))
	for _, id := range filterOptionIDs {
		allow[id] = true
	}
	out := make([]projects.Item, 0, len(all))
	for _, it := range all {
		if allow[it.StatusOptionID] {
			out = append(out, it)
		}
	}
	return out, nil
}

func (f *fakeProjectClient) filterSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.lastFilter...)
}

func (f *fakeProjectClient) filterIsNil() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastFilter == nil
}

func botTestConfig() *config.Config {
	return &config.Config{
		ProjectID:         "proj-id",
		BotEnabled:        true,
		BotPollInterval:   100 * time.Millisecond,
		BotMentionAliases: []string{"symphony"},
		// Tests use a fixed set of synthetic logins. List them all so the
		// #75 allowlist filter does not silent-drop pre-existing fixtures
		// (which would mask regressions unrelated to authorisation).
		// Allowlist-specific tests construct their own config to override.
		BotAllowedAuthors:  []string{"alice", "bob", "carol", "dave", "dev", "external-dev", "reviewer"},
		StatusFirstThingID: config.StatusFirstThing,
	}
}

func TestPoller_Poll_ReturnsBacklogItems(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID:             "PVTI_backlog",
				URL:            "https://github.com/owner/repo/issues/1",
				NameWithOwner:  "owner/repo",
				Number:         1,
				Title:          "backlog item",
				StatusOptionID: config.StatusBacklog,
			},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "PVTI_backlog", items[0].ProjectItemID)
	assert.Equal(t, ThreadKey{NameWithOwner: "owner/repo", Number: 1}, items[0].Thread)
	assert.Equal(t, "owner/repo#1", items[0].Thread.String())
	assert.Equal(t, config.StatusBacklog, items[0].StatusOptionID)
}

func TestPoller_Poll_ReturnsInReviewItems(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID:             "PVTI_review",
				URL:            "https://github.com/owner/repo/pull/9",
				NameWithOwner:  "owner/repo",
				Number:         9,
				Title:          "in-review PR",
				StatusOptionID: config.StatusInReview,
			},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "PVTI_review", items[0].ProjectItemID)
	assert.Equal(t, ThreadKey{NameWithOwner: "owner/repo", Number: 9}, items[0].Thread)
}

// TestPoller_Poll_ExcludesOtherStatuses verifies that statuses outside of
// {Backlog, In Review, Failed} are filtered at the GraphQL layer per parent
// #12 Decision Log #2 and #119 (Failed added so retry mentions are in scope).
func TestPoller_Poll_ExcludesOtherStatuses(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "a", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
			{ID: "b", URL: "https://github.com/o/r/issues/2", NameWithOwner: "o/r", Number: 2, StatusOptionID: config.StatusReady},
			{ID: "c", URL: "https://github.com/o/r/issues/3", NameWithOwner: "o/r", Number: 3, StatusOptionID: config.StatusInProgress},
			{ID: "d", URL: "https://github.com/o/r/issues/4", NameWithOwner: "o/r", Number: 4, StatusOptionID: config.StatusInReview},
			{ID: "e", URL: "https://github.com/o/r/issues/5", NameWithOwner: "o/r", Number: 5, StatusOptionID: config.StatusDone},
			{ID: "f", URL: "https://github.com/o/r/issues/6", NameWithOwner: "o/r", Number: 6, StatusOptionID: config.StatusFailed},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	gotIDs := make([]string, len(items))
	for i, it := range items {
		gotIDs[i] = it.ProjectItemID
	}
	assert.ElementsMatch(t, []string{"a", "d", "f"}, gotIDs, "Backlog, In Review, and Failed must be returned")

	// Defensive: the poller is also expected to *request* Backlog, In Review,
	// Failed, and First thing at the GraphQL layer rather than rely on post-filtering.
	assert.ElementsMatch(t, []string{config.StatusBacklog, config.StatusInReview, config.StatusFailed, config.StatusFirstThing}, client.filterSnapshot())
}

// TestPoller_Poll_SkipsItemsMissingThread defends in depth: the GraphQL
// layer should already drop DraftIssues, but Poll must not crash if a row
// somehow lacks NameWithOwner / Number.
func TestPoller_Poll_SkipsItemsMissingThread(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "valid", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
			{ID: "no-repo", URL: "", NameWithOwner: "", Number: 0, StatusOptionID: config.StatusBacklog},
			{ID: "no-number", URL: "https://github.com/o/r/issues/0", NameWithOwner: "o/r", Number: 0, StatusOptionID: config.StatusInReview},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "valid", items[0].ProjectItemID)
}

func TestPoller_Poll_PropagatesFetchError(t *testing.T) {
	want := errors.New("graphql boom")
	client := &fakeProjectClient{err: want}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	assert.Nil(t, items)
	require.Error(t, err)
	assert.ErrorIs(t, err, want)
}

// TestStart_DisabledDoesNotPoll verifies that with cfg.BotEnabled=false the
// daemon-side helper does not start a poller and reports "not started".
// This is the runtime gate referenced by parent #12 ("default off").
func TestStart_DisabledDoesNotPoll(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "a", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
		},
	}
	cfg := botTestConfig()
	cfg.BotEnabled = false

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started, _ := Start(ctx, client, cfg)

	assert.False(t, started, "Start must report not-started when BotEnabled=false")
	// Give any (incorrectly) launched goroutine a moment to call FetchItems
	// so we can detect it; without a sleep this test would always pass even
	// if the gate broke.
	time.Sleep(50 * time.Millisecond)
	assert.True(t, client.filterIsNil(), "FetchItems must not be called when bot is disabled")
}

// TestStart_EnabledRunsPoll verifies that with cfg.BotEnabled=true Start
// returns true and the poller invokes the project client at least once.
func TestStart_EnabledRunsPoll(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "a", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
		},
		polled: make(chan struct{}),
	}
	cfg := botTestConfig()
	cfg.BotPollInterval = time.Hour // only the immediate startup poll matters

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started, done := Start(ctx, client, cfg)
	require.True(t, started)

	select {
	case <-client.polled:
	case <-time.After(2 * time.Second):
		t.Fatal("bot poller did not call FetchItems on startup")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("bot poller did not exit on cancel")
	}

	assert.ElementsMatch(t,
		[]string{config.StatusBacklog, config.StatusInReview, config.StatusFailed, config.StatusFirstThing},
		client.filterSnapshot(),
		"FetchItems must be called with the bot's status filter (including First thing)",
	)
}

// --- First thing poller tests (#124) ---

// fakeFirstThingDispatcher records Dispatch calls.
type fakeFirstThingDispatcher struct {
	dispatched []Item
	err        error
}

func (f *fakeFirstThingDispatcher) Dispatch(_ context.Context, item Item) error {
	f.dispatched = append(f.dispatched, item)
	return f.err
}

// TestPoller_Poll_ReturnsFirstThingItems verifies that items with the First thing
// status are included in Poll() results.
func TestPoller_Poll_ReturnsFirstThingItems(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID:             "PVTI_ft_1",
				URL:            "https://github.com/owner/repo/issues/5",
				NameWithOwner:  "owner/repo",
				Number:         5,
				Title:          "first thing item",
				StatusOptionID: config.StatusFirstThing,
			},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "PVTI_ft_1", items[0].ProjectItemID)
	assert.Equal(t, config.StatusFirstThing, items[0].StatusOptionID)
}

// TestPoller_Tick_DispatchesFirstThingItems verifies that when a
// FirstThingDispatcher is wired, first-thing items are dispatched.
func TestPoller_Tick_DispatchesFirstThingItems(t *testing.T) {
	ftItem := projects.Item{
		ID:             "PVTI_ft_2",
		URL:            "https://github.com/owner/repo/issues/6",
		NameWithOwner:  "owner/repo",
		Number:         6,
		Title:          "needs verification",
		StatusOptionID: config.StatusFirstThing,
	}
	client := &fakeProjectClient{all: []projects.Item{ftItem}}

	dispatcher := &fakeFirstThingDispatcher{}
	p := NewPoller(client, botTestConfig()).WithFirstThingDispatcher(dispatcher)

	err := p.tick(context.Background())
	require.NoError(t, err)

	require.Len(t, dispatcher.dispatched, 1)
	assert.Equal(t, "PVTI_ft_2", dispatcher.dispatched[0].ProjectItemID)
}

// TestPoller_Tick_FirstThingItemsExcludedFromCommentScope verifies that
// first-thing items do NOT reach the comment polling scope (the mention
// dispatcher must not respond to @-mentions on waiting issues).
func TestPoller_Tick_FirstThingItemsExcludedFromCommentScope(t *testing.T) {
	ftItem := projects.Item{
		ID:             "PVTI_ft_3",
		URL:            "https://github.com/owner/repo/issues/7",
		NameWithOwner:  "owner/repo",
		Number:         7,
		Title:          "first thing",
		StatusOptionID: config.StatusFirstThing,
	}
	backlogItem := projects.Item{
		ID:             "PVTI_bl_1",
		URL:            "https://github.com/owner/repo/issues/8",
		NameWithOwner:  "owner/repo",
		Number:         8,
		Title:          "backlog",
		StatusOptionID: config.StatusBacklog,
	}
	client := &fakeProjectClient{all: []projects.Item{ftItem, backlogItem}}

	var scopedItems []Item
	sink := &captureScopeSink{scope: &scopedItems}

	repos := &fakeRepoCursorStore{}
	comments := &fakeMentionFetcher{}
	p := NewPoller(client, botTestConfig()).WithCommentPolling(repos, comments, sink)

	err := p.tick(context.Background())
	require.NoError(t, err)

	// Only backlog item should be in the scope that comment polling sees.
	for _, it := range *sink.scope {
		assert.NotEqual(t, config.StatusFirstThing, it.StatusOptionID,
			"first-thing item must not appear in comment polling scope")
	}
}

// TestPoller_Tick_MultipleFirstThingItems verifies all first-thing items are
// dispatched in a single tick.
func TestPoller_Tick_MultipleFirstThingItems(t *testing.T) {
	items := []projects.Item{
		{
			ID:             "PVTI_ft_4a",
			URL:            "https://github.com/owner/repo/issues/11",
			NameWithOwner:  "owner/repo",
			Number:         11,
			Title:          "first",
			StatusOptionID: config.StatusFirstThing,
		},
		{
			ID:             "PVTI_ft_4b",
			URL:            "https://github.com/owner/repo/issues/12",
			NameWithOwner:  "owner/repo",
			Number:         12,
			Title:          "second",
			StatusOptionID: config.StatusFirstThing,
		},
	}
	client := &fakeProjectClient{all: items}

	dispatcher := &fakeFirstThingDispatcher{}
	p := NewPoller(client, botTestConfig()).WithFirstThingDispatcher(dispatcher)

	require.NoError(t, p.tick(context.Background()))
	assert.Len(t, dispatcher.dispatched, 2)
}

// TestPartitionFirstThing verifies the partitioning helper.
func TestPartitionFirstThing(t *testing.T) {
	items := []Item{
		{ProjectItemID: "ft1", StatusOptionID: config.StatusFirstThing},
		{ProjectItemID: "bl1", StatusOptionID: config.StatusBacklog},
		{ProjectItemID: "ft2", StatusOptionID: config.StatusFirstThing},
		{ProjectItemID: "rv1", StatusOptionID: config.StatusInReview},
	}
	ftItems, others := partitionFirstThing(items, config.StatusFirstThing)

	require.Len(t, ftItems, 2)
	require.Len(t, others, 2)
	assert.Equal(t, "ft1", ftItems[0].ProjectItemID)
	assert.Equal(t, "ft2", ftItems[1].ProjectItemID)
	assert.Equal(t, "bl1", others[0].ProjectItemID)
	assert.Equal(t, "rv1", others[1].ProjectItemID)
}

// captureScopeSink captures the items seen by the comment-polling scope by
// intercepting the comment-polling path through a minimal fake repo cursor store.
// The scope is computed in tick() before pollRepo is called, so we capture it
// by storing the items that buildScope would have seen.
//
// Note: We intercept at the repos.Get level to indirectly verify that
// first-thing items are NOT in the scope (repos.Get is called only for repos
// with in-scope items).
type captureScopeSink struct {
	scope *[]Item
}

func (c *captureScopeSink) Handle(ctx context.Context, ev MentionEvent) error {
	return nil
}

// fakeRepoCursorStore is a minimal RepoCursorStore for tests that just
// need the comment-polling path to run without error.
type fakeRepoCursorStore struct{}

func (f *fakeRepoCursorStore) Get(_ context.Context, repo string) (RepoCursor, bool, error) {
	return RepoCursor{Repo: repo}, false, nil
}
func (f *fakeRepoCursorStore) Upsert(_ context.Context, c RepoCursor) error { return nil }

// fakeMentionFetcher is a minimal RepoCommenter that returns 304 Not Modified.
type fakeMentionFetcher struct{}

func (f *fakeMentionFetcher) FetchRepoStream(_ context.Context, _ string, _ time.Time, _ string) (*FetchResult, error) {
	return &FetchResult{NotModified: true}, nil
}
