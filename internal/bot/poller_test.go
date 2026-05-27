package bot

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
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
		StatusDiscussionID: config.StatusDiscussion,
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
// {Backlog, In Review, Failed, First thing, Discussion} are filtered at the
// GraphQL layer per parent #12 Decision Log #2.
func TestPoller_Poll_ExcludesOtherStatuses(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "a", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
			{ID: "b", URL: "https://github.com/o/r/issues/2", NameWithOwner: "o/r", Number: 2, StatusOptionID: config.StatusReady},
			{ID: "c", URL: "https://github.com/o/r/issues/3", NameWithOwner: "o/r", Number: 3, StatusOptionID: config.StatusInProgress},
			{ID: "d", URL: "https://github.com/o/r/issues/4", NameWithOwner: "o/r", Number: 4, StatusOptionID: config.StatusInReview},
			{ID: "e", URL: "https://github.com/o/r/issues/5", NameWithOwner: "o/r", Number: 5, StatusOptionID: config.StatusDone},
			{ID: "f", URL: "https://github.com/o/r/issues/6", NameWithOwner: "o/r", Number: 6, StatusOptionID: config.StatusFailed},
			{ID: "g", URL: "https://github.com/o/r/issues/7", NameWithOwner: "o/r", Number: 7, StatusOptionID: config.StatusDiscussion},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	gotIDs := make([]string, len(items))
	for i, it := range items {
		gotIDs[i] = it.ProjectItemID
	}
	assert.ElementsMatch(t, []string{"a", "d", "f", "g"}, gotIDs,
		"Backlog, In Review, Failed, and Discussion must be returned; Ready/InProgress/Done must be excluded")

	// Defensive: the poller is also expected to *request* Backlog, In Review,
	// Failed, First thing, and Discussion at the GraphQL layer rather than rely
	// on post-filtering.
	assert.ElementsMatch(t, []string{
		config.StatusBacklog, config.StatusInReview, config.StatusFailed,
		config.StatusFirstThing, config.StatusDiscussion,
	}, client.filterSnapshot())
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
		[]string{config.StatusBacklog, config.StatusInReview, config.StatusFailed, config.StatusFirstThing, config.StatusDiscussion},
		client.filterSnapshot(),
		"FetchItems must be called with the bot's status filter (including First thing and Discussion)",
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

// TestPoller_Tick_FirstThingItemsInCommentScope verifies that First thing
// items DO reach the comment polling scope alongside Backlog items.
// Automatic verification and mention-driven Q&A are parallel paths sharing
// the same worktree, so First thing issues must be included in the scope.
func TestPoller_Tick_FirstThingItemsInCommentScope(t *testing.T) {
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

	repos := &fakeRepoCursorStore{}
	comments := &fakeMentionFetcher{}
	// captureScopeSink records which repos are polled. pollRepo is called once
	// per repo in scope; since both items share the same repo, it fires once.
	polledRepos := &captureRepoStore{}
	p := NewPoller(client, botTestConfig()).WithCommentPolling(polledRepos, comments, LogSink{})

	err := p.tick(context.Background())
	require.NoError(t, err)

	// Both items share "owner/repo". pollRepo must be called exactly once,
	// meaning the First thing item's repo was included in the comment scope.
	assert.True(t, polledRepos.wasQueried("owner/repo"),
		"First thing item's repo must appear in comment polling scope")
	_ = repos // suppress unused warning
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

// TestFilterFirstThing verifies that filterFirstThing returns only First thing items.
func TestFilterFirstThing(t *testing.T) {
	items := []Item{
		{ProjectItemID: "ft1", StatusOptionID: config.StatusFirstThing},
		{ProjectItemID: "bl1", StatusOptionID: config.StatusBacklog},
		{ProjectItemID: "ft2", StatusOptionID: config.StatusFirstThing},
		{ProjectItemID: "rv1", StatusOptionID: config.StatusInReview},
		{ProjectItemID: "ds1", StatusOptionID: config.StatusDiscussion},
	}
	ftItems := filterFirstThing(items, config.StatusFirstThing)

	require.Len(t, ftItems, 2)
	assert.Equal(t, "ft1", ftItems[0].ProjectItemID)
	assert.Equal(t, "ft2", ftItems[1].ProjectItemID)
}

// TestPoller_Poll_ReturnsDiscussionItems verifies that Discussion items are
// included in Poll() results and treated identically to Backlog items.
func TestPoller_Poll_ReturnsDiscussionItems(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID:             "PVTI_disc_1",
				URL:            "https://github.com/owner/repo/issues/20",
				NameWithOwner:  "owner/repo",
				Number:         20,
				Title:          "discussion item",
				StatusOptionID: config.StatusDiscussion,
			},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "PVTI_disc_1", items[0].ProjectItemID)
	assert.Equal(t, config.StatusDiscussion, items[0].StatusOptionID)
}

// TestPoller_Tick_DiscussionItemsInCommentScope verifies that Discussion items
// are included in the comment polling scope, same as Backlog items.
func TestPoller_Tick_DiscussionItemsInCommentScope(t *testing.T) {
	discItem := projects.Item{
		ID:             "PVTI_disc_2",
		URL:            "https://github.com/owner/repo/issues/21",
		NameWithOwner:  "owner/repo",
		Number:         21,
		Title:          "discussion",
		StatusOptionID: config.StatusDiscussion,
	}
	client := &fakeProjectClient{all: []projects.Item{discItem}}

	polledRepos := &captureRepoStore{}
	comments := &fakeMentionFetcher{}
	p := NewPoller(client, botTestConfig()).WithCommentPolling(polledRepos, comments, LogSink{})

	require.NoError(t, p.tick(context.Background()))

	assert.True(t, polledRepos.wasQueried("owner/repo"),
		"Discussion item's repo must appear in comment polling scope")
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

// captureRepoStore is a RepoCursorStore that records which repos Get was called for.
// Used to verify that certain repos appear in the comment polling scope.
type captureRepoStore struct {
	mu      sync.Mutex
	queried []string
}

func (s *captureRepoStore) Get(_ context.Context, repo string) (RepoCursor, bool, error) {
	s.mu.Lock()
	s.queried = append(s.queried, repo)
	s.mu.Unlock()
	return RepoCursor{Repo: repo}, false, nil
}

func (s *captureRepoStore) Upsert(_ context.Context, _ RepoCursor) error { return nil }

func (s *captureRepoStore) wasQueried(repo string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.queried {
		if q == repo {
			return true
		}
	}
	return false
}

// --- #159: Tasks auto-fire removal and Ready flip tests ---

// fakeReadyFlipDispatcher records Dispatch calls.
type fakeReadyFlipDispatcher struct {
	dispatched []Item
	err        error
}

func (f *fakeReadyFlipDispatcher) Dispatch(_ context.Context, item Item) error {
	f.dispatched = append(f.dispatched, item)
	return f.err
}

// TestDiscussionToTasksAutoFireRemoved verifies that items in Tasks status are
// no longer auto-dispatched by the poller — they remain in the comment polling
// scope but processTasksItems is NOT called.
func TestDiscussionToTasksAutoFireRemoved(t *testing.T) {
	tasksItem := projects.Item{
		ID:             "PVTI_tasks_1",
		URL:            "https://github.com/owner/repo/issues/30",
		NameWithOwner:  "owner/repo",
		Number:         30,
		Title:          "tasks item",
		StatusOptionID: config.StatusTasks,
	}
	client := &fakeProjectClient{all: []projects.Item{tasksItem}}
	cfg := botTestConfig()
	cfg.StatusTasksID = config.StatusTasks

	// Wire a tasks dispatcher (to check it's NOT called for auto-fire).
	fakeTasksDisp := &fakeTasksDispatcherSpy{}
	p := NewPoller(client, cfg).WithTasksDispatcher(fakeTasksDisp)

	require.NoError(t, p.tick(context.Background()))

	// processTasksItems is no longer called in #159 — Dispatch must NOT be called.
	assert.Zero(t, fakeTasksDisp.dispatchCount,
		"Tasks auto-fire must be removed: Dispatch must not be called for Tasks-status items")
}

// fakeTasksDispatcherSpy records calls to Dispatch and RecordStatus.
type fakeTasksDispatcherSpy struct {
	dispatchCount    int
	recordStatusArgs []Item
}

func (f *fakeTasksDispatcherSpy) Dispatch(_ context.Context, _ Item) error {
	f.dispatchCount++
	return nil
}

func (f *fakeTasksDispatcherSpy) RecordStatus(_ context.Context, item Item) error {
	f.recordStatusArgs = append(f.recordStatusArgs, item)
	return nil
}

// TestReadyFlipTriggersDaemon verifies that when a ReadyFlipDispatcher is wired,
// items in Ready status trigger a Dispatch call. (#257: dispatch is async, so we
// drain inFlightWg before asserting.)
func TestReadyFlipTriggersDaemon(t *testing.T) {
	readyItem := projects.Item{
		ID:             "PVTI_ready_1",
		URL:            "https://github.com/owner/repo/issues/31",
		NameWithOwner:  "owner/repo",
		Number:         31,
		Title:          "ready item",
		StatusOptionID: config.StatusReady,
	}
	client := &fakeProjectClient{all: []projects.Item{readyItem}}
	cfg := botTestConfig()
	cfg.StatusReadyID = config.StatusReady

	dispatcher := &fakeReadyFlipDispatcher{}
	p := NewPoller(client, cfg).WithReadyFlipDispatcher(dispatcher)

	require.NoError(t, p.tick(context.Background()))
	p.inFlightWg.Wait() // wait for async ready-flip goroutine

	require.Len(t, dispatcher.dispatched, 1, "ReadyFlipDispatcher.Dispatch must be called for Ready items")
	assert.Equal(t, "PVTI_ready_1", dispatcher.dispatched[0].ProjectItemID)
}

// TestReadyFlipIsNonBlocking verifies that tick() returns without waiting for
// ReadyFlipDispatcher.Dispatch to complete (#257). A slow Dispatch must not
// block the tick from returning in time.
func TestReadyFlipIsNonBlocking(t *testing.T) {
	readyItem := projects.Item{
		ID:             "PVTI_ready_nb",
		URL:            "https://github.com/owner/repo/issues/40",
		NameWithOwner:  "owner/repo",
		Number:         40,
		StatusOptionID: config.StatusReady,
	}
	client := &fakeProjectClient{all: []projects.Item{readyItem}}
	cfg := botTestConfig()
	cfg.StatusReadyID = config.StatusReady

	dispatched := make(chan struct{})
	unblock := make(chan struct{})
	dispatcher := &fakeBlockingReadyFlipDispatcher{started: dispatched, unblock: unblock}

	p := NewPoller(client, cfg).WithReadyFlipDispatcher(dispatcher)

	done := make(chan error, 1)
	go func() { done <- p.tick(context.Background()) }()

	// tick must return well before the slow Dispatch finishes
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("tick() blocked on slow ReadyFlipDispatcher.Dispatch — should be non-blocking")
	}
	close(unblock) // let the goroutine finish
	p.inFlightWg.Wait()
}

// fakeBlockingReadyFlipDispatcher blocks until unblock is closed, then returns.
// Used to verify tick() does not wait for Dispatch to complete.
type fakeBlockingReadyFlipDispatcher struct {
	started chan struct{}
	unblock chan struct{}
}

func (f *fakeBlockingReadyFlipDispatcher) Dispatch(_ context.Context, _ Item) error {
	select {
	case f.started <- struct{}{}:
	default:
	}
	<-f.unblock
	return nil
}

// TestReadyFlipInFlightDedup verifies that two consecutive ticks do not
// double-dispatch the same item while its goroutine is still running (#257).
func TestReadyFlipInFlightDedup(t *testing.T) {
	readyItem := projects.Item{
		ID:             "PVTI_ready_dedup",
		URL:            "https://github.com/owner/repo/issues/41",
		NameWithOwner:  "owner/repo",
		Number:         41,
		StatusOptionID: config.StatusReady,
	}
	client := &fakeProjectClient{all: []projects.Item{readyItem}}
	cfg := botTestConfig()
	cfg.StatusReadyID = config.StatusReady

	unblock := make(chan struct{})
	dispatcher := &fakeBlockingReadyFlipDispatcher{
		started: make(chan struct{}, 1),
		unblock: unblock,
	}

	p := NewPoller(client, cfg).WithReadyFlipDispatcher(dispatcher)

	// tick 1 — goroutine starts but does not finish yet
	require.NoError(t, p.tick(context.Background()))

	// tick 2 — same item is in-flight; must NOT launch a second goroutine
	require.NoError(t, p.tick(context.Background()))

	// release the goroutine and wait for shutdown drain
	close(unblock)
	p.inFlightWg.Wait()

	// only one Dispatch should have been started
	assert.Len(t, dispatcher.started, 1, "in-flight dedup must suppress the second dispatch")
}

// TestBacklogAndReadyFlipBothDispatched verifies that both processBacklogRocketItems
// and processReadyFlipItems dispatch their respective items within a single tick.
// Both are now async (#300 / #257) so strict completion order is not asserted;
// only that both dispatches happen.
func TestBacklogAndReadyFlipBothDispatched(t *testing.T) {
	backlogItem := projects.Item{
		ID:             "PVTI_backlog_order",
		URL:            "https://github.com/owner/repo/issues/50",
		NameWithOwner:  "owner/repo",
		Number:         50,
		StatusOptionID: config.StatusBacklog,
	}
	readyItem := projects.Item{
		ID:             "PVTI_ready_order",
		URL:            "https://github.com/owner/repo/issues/51",
		NameWithOwner:  "owner/repo",
		Number:         51,
		StatusOptionID: config.StatusReady,
	}
	client := &fakeProjectClient{all: []projects.Item{backlogItem, readyItem}}
	cfg := botTestConfig()
	cfg.StatusReadyID = config.StatusReady

	var mu sync.Mutex
	var callOrder []string

	backlogDisp := &fakeOrderedBacklogRocketDispatcher{
		mu: &mu, order: &callOrder, name: "backlog",
	}
	readyDisp := &fakeOrderedReadyFlipDispatcher{
		mu: &mu, order: &callOrder, name: "ready",
	}

	p := NewPoller(client, cfg).
		WithBacklogRocketDispatcher(backlogDisp).
		WithReadyFlipDispatcher(readyDisp)

	require.NoError(t, p.tick(context.Background()))
	p.inFlightWg.Wait()

	mu.Lock()
	order := append([]string(nil), callOrder...)
	mu.Unlock()

	require.Len(t, order, 2)
	assert.ElementsMatch(t, []string{"backlog", "ready"}, order, "both dispatchers must be called within the tick")
}

// TestBacklogRocketInFlightDedup verifies that a second tick does not
// double-dispatch a Backlog item whose goroutine is still in-flight (#300).
func TestBacklogRocketInFlightDedup(t *testing.T) {
	backlogItem := projects.Item{
		ID:             "PVTI_backlog_dedup",
		URL:            "https://github.com/owner/repo/issues/42",
		NameWithOwner:  "owner/repo",
		Number:         42,
		StatusOptionID: config.StatusBacklog,
	}
	client := &fakeProjectClient{all: []projects.Item{backlogItem}}
	cfg := botTestConfig()

	unblock := make(chan struct{})
	dispatcher := &fakeBlockingBacklogRocketDispatcher{
		started: make(chan struct{}, 1),
		unblock: unblock,
	}

	p := NewPoller(client, cfg).WithBacklogRocketDispatcher(dispatcher)

	// tick 1 — goroutine starts but does not finish yet
	require.NoError(t, p.tick(context.Background()))

	// tick 2 — same item is in-flight; must NOT launch a second goroutine
	require.NoError(t, p.tick(context.Background()))

	// release the goroutine and wait for shutdown drain
	close(unblock)
	p.inFlightWg.Wait()

	// only one Dispatch should have been started
	assert.Len(t, dispatcher.started, 1, "in-flight dedup must suppress the second dispatch")
}

type fakeBlockingBacklogRocketDispatcher struct {
	started chan struct{}
	unblock chan struct{}
}

func (f *fakeBlockingBacklogRocketDispatcher) Dispatch(_ context.Context, _ Item) error {
	select {
	case f.started <- struct{}{}:
	default:
	}
	<-f.unblock
	return nil
}

// TestTick_PollFailureContinuesCommentPolling verifies that comment polling
// continues with the last-known scope when Poll fails, so @-mention detection
// is not blocked when GraphQL ProjectV2 is temporarily down (#300).
//
// #316: tick() no longer propagates the Poll error to its caller. Per the
// refactor, downstream processes (FirstThing / BacklogRocket / comment
// polling / etc.) must continue against the DB (or in-memory cache when no
// store is wired) regardless of whether FetchItems succeeded, so callers
// cannot key off the error to know "did the GraphQL call work" — they
// inspect logs or sysevent instead. This test covers the in-memory cache
// fallback path used when projectItems is nil.
func TestTick_PollFailureContinuesCommentPolling(t *testing.T) {
	backlogItem := projects.Item{
		ID:             "PVTI_bl_fallback",
		URL:            "https://github.com/owner/repo/issues/10",
		NameWithOwner:  "owner/repo",
		Number:         10,
		StatusOptionID: config.StatusBacklog,
	}
	client := &fakeProjectClient{all: []projects.Item{backlogItem}}
	polledRepos := &captureRepoStore{}
	comments := &fakeMentionFetcher{}

	p := NewPoller(client, botTestConfig()).WithCommentPolling(polledRepos, comments, LogSink{})

	// First tick: successful Poll populates lastKnownItems cache.
	require.NoError(t, p.tick(context.Background()))
	assert.True(t, polledRepos.wasQueried("owner/repo"), "repo must be polled on the first (successful) tick")

	// Inject Poll error for the second tick.
	client.mu.Lock()
	client.err = errors.New("graphql down")
	client.mu.Unlock()

	// #316: Poll error is logged but no longer surfaced to the tick caller —
	// downstream processes (including comment polling) must continue.
	require.NoError(t, p.tick(context.Background()), "tick must not surface the Poll error after #316")

	// Comment polling must have been called again (using cached items).
	polledRepos.mu.Lock()
	totalCalls := len(polledRepos.queried)
	polledRepos.mu.Unlock()
	assert.Equal(t, 2, totalCalls, "comment polling must run on both ticks (second uses cached items)")
}

// countingProjectItemStore is a minimal ProjectItemRepository that counts
// Upsert (written by tickFetchItems) and SelectByStatuses (written by
// tickCommentPolling) calls via atomic counters. Used to verify interval
// separation in runSplit (#320).
type countingProjectItemStore struct {
	upsert           atomic.Int64
	selectByStatus   atomic.Int64
	selectByStatuses atomic.Int64
}

func (s *countingProjectItemStore) Upsert(_ context.Context, _ []Item) error {
	s.upsert.Add(1)
	return nil
}

func (s *countingProjectItemStore) SelectByStatus(_ context.Context, _ string) ([]Item, error) {
	s.selectByStatus.Add(1)
	return nil, nil
}

func (s *countingProjectItemStore) SelectByStatuses(_ context.Context, _ []string) ([]Item, error) {
	s.selectByStatuses.Add(1)
	return nil, nil
}

func (s *countingProjectItemStore) MarkRemoved(_ context.Context, _ []string) error {
	return nil
}

// TestRunSplit_FetchIntervalSeparated verifies that the fetch_items goroutine
// ticks at BotFetchInterval while DB-item pollers tick at BotPollInterval (#320).
func TestRunSplit_FetchIntervalSeparated(t *testing.T) {
	store := &countingProjectItemStore{}
	client := &fakeProjectClient{}

	cfg := &config.Config{
		ProjectID:          "proj",
		BotPollInterval:    50 * time.Millisecond,
		BotFetchInterval:   10 * time.Millisecond,
		StatusFirstThingID: config.StatusFirstThing,
		StatusDiscussionID: config.StatusDiscussion,
		StatusReadyID:      config.StatusReady,
		BotMentionAliases:  []string{"symphony"},
	}

	p := NewPoller(client, cfg)
	p.WithProjectItemStore(store)
	p.initWorkerPool()

	ctx, cancel := context.WithTimeout(context.Background(), 130*time.Millisecond)
	defer cancel()

	p.runSplit(ctx, cfg.BotFetchInterval, cfg.BotPollInterval)

	// With fetch_interval=10ms and poll_interval=50ms over ~130ms:
	// - fetch_items fires ~13 times (initial + ~12 ticks)
	// - tickCommentPolling fires ~3 times (initial + ~2 ticks)
	// Assert fetch fired at least 3x more than comment_polling.
	fetchCalls := store.upsert.Load()
	commentCalls := store.selectByStatuses.Load()
	assert.GreaterOrEqual(t, fetchCalls, int64(5), "fetch_items should fire multiple times with 10ms interval")
	assert.Greater(t, fetchCalls, commentCalls*2, "fetch_items should fire significantly more often than comment_polling")
}

// TestRunSplit_FetchIntervalFallback verifies that when BotFetchInterval is
// zero (unset), fetch_items uses BotPollInterval — both goroutine groups fire
// at the same cadence and the call ratio is approximately 1:1 (#320).
func TestRunSplit_FetchIntervalFallback(t *testing.T) {
	store := &countingProjectItemStore{}
	client := &fakeProjectClient{}

	cfg := &config.Config{
		ProjectID:          "proj",
		BotPollInterval:    20 * time.Millisecond,
		BotFetchInterval:   0, // unset → fallback to BotPollInterval
		StatusFirstThingID: config.StatusFirstThing,
		StatusDiscussionID: config.StatusDiscussion,
		StatusReadyID:      config.StatusReady,
		BotMentionAliases:  []string{"symphony"},
	}

	p := NewPoller(client, cfg)
	p.WithProjectItemStore(store)
	p.initWorkerPool()

	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Millisecond)
	defer cancel()

	p.runSplit(ctx, cfg.BotPollInterval, cfg.BotPollInterval)

	// Both goroutines use 20ms interval over ~70ms → each fires ~3-4 times.
	// The counts should be close; assert both fired at least once.
	fetchCalls := store.upsert.Load()
	commentCalls := store.selectByStatuses.Load()
	assert.GreaterOrEqual(t, fetchCalls, int64(1), "fetch_items must fire at least once")
	assert.GreaterOrEqual(t, commentCalls, int64(1), "comment_polling must fire at least once")
	// With same interval, counts should be within 2x of each other.
	assert.LessOrEqual(t, fetchCalls, commentCalls*2+1,
		"with same interval, fetch and comment_polling should tick at similar rates")
}

type fakeOrderedBacklogRocketDispatcher struct {
	mu    *sync.Mutex
	order *[]string
	name  string
}

func (f *fakeOrderedBacklogRocketDispatcher) Dispatch(_ context.Context, _ Item) error {
	f.mu.Lock()
	*f.order = append(*f.order, f.name)
	f.mu.Unlock()
	return nil
}

type fakeOrderedReadyFlipDispatcher struct {
	mu    *sync.Mutex
	order *[]string
	name  string
}

func (f *fakeOrderedReadyFlipDispatcher) Dispatch(_ context.Context, _ Item) error {
	f.mu.Lock()
	*f.order = append(*f.order, f.name)
	f.mu.Unlock()
	return nil
}

// TestPoller_DetectionRecorderEnabled verifies that WithDetectionRecorder sets
// the detection field and DetectionRecorderEnabled reports it correctly (#361).
func TestPoller_DetectionRecorderEnabled(t *testing.T) {
	p := NewPoller(nil, botTestConfig())
	assert.False(t, p.DetectionRecorderEnabled(), "no recorder wired yet")
	p.WithDetectionRecorder(detectionevent.NewRecorder(nil))
	assert.True(t, p.DetectionRecorderEnabled(), "recorder must be wired after WithDetectionRecorder")
}

// TestStartWithProjectItems_WiresDetectionRecorder verifies that
// StartWithProjectItems accepts a *detectionevent.Recorder parameter and
// wires it to the created Poller. Before #361 fix this failed to compile
// because the parameter did not exist.
func TestStartWithProjectItems_WiresDetectionRecorder(t *testing.T) {
	cfg := botTestConfig()
	cfg.BotEnabled = false // return immediately; we only need compile+param correctness
	rec := detectionevent.NewRecorder(nil)

	started, _ := StartWithProjectItems(
		context.Background(),
		nil, cfg,
		nil, nil, nil, nil, nil,
		nil, nil, nil,
		nil, nil, nil,
		nil, nil,
		nil, nil, nil,
		nil, rec,
		nil, // inReviewCIDispatcher
	)
	assert.False(t, started, "BotEnabled=false → not started")
}
