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
	"symphony/internal/metrics"
	"symphony/internal/projects"
)

// openTestProjectItemStore returns a fresh in-memory SQLite-backed
// ProjectItemStore. Tests close the underlying metrics.Store via t.Cleanup
// so each subtest gets a clean schema without sharing rows.
func openTestProjectItemStore(t *testing.T) *ProjectItemStore {
	t.Helper()
	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })
	return NewProjectItemStore(ms.StateDB())
}

func TestProjectItemStore_UpsertAndSelectByStatus(t *testing.T) {
	store := openTestProjectItemStore(t)
	ctx := context.Background()

	items := []Item{
		{
			ProjectItemID:  "PVTI_a",
			URL:            "https://github.com/owner/repo/issues/1",
			Title:          "alpha",
			StatusOptionID: config.StatusBacklog,
			Thread:         ThreadKey{NameWithOwner: "owner/repo", Number: 1},
		},
		{
			ProjectItemID:  "PVTI_b",
			URL:            "https://github.com/owner/repo/issues/2",
			Title:          "bravo",
			StatusOptionID: config.StatusInReview,
			Thread:         ThreadKey{NameWithOwner: "owner/repo", Number: 2},
		},
		{
			ProjectItemID:  "PVTI_c",
			URL:            "https://github.com/owner/repo/issues/3",
			Title:          "charlie",
			StatusOptionID: config.StatusBacklog,
			Thread:         ThreadKey{NameWithOwner: "owner/repo", Number: 3},
		},
	}
	require.NoError(t, store.Upsert(ctx, items))

	backlog, err := store.SelectByStatus(ctx, config.StatusBacklog)
	require.NoError(t, err)
	require.Len(t, backlog, 2)
	ids := []string{backlog[0].ProjectItemID, backlog[1].ProjectItemID}
	assert.Contains(t, ids, "PVTI_a")
	assert.Contains(t, ids, "PVTI_c")

	review, err := store.SelectByStatus(ctx, config.StatusInReview)
	require.NoError(t, err)
	require.Len(t, review, 1)
	assert.Equal(t, "PVTI_b", review[0].ProjectItemID)
	assert.Equal(t, "bravo", review[0].Title)
	assert.Equal(t, "owner/repo", review[0].Thread.NameWithOwner)
	assert.Equal(t, 2, review[0].Thread.Number)
}

func TestProjectItemStore_UpsertReplacesStatus(t *testing.T) {
	store := openTestProjectItemStore(t)
	ctx := context.Background()

	original := []Item{{
		ProjectItemID:  "PVTI_x",
		Title:          "v1",
		StatusOptionID: config.StatusBacklog,
		Thread:         ThreadKey{NameWithOwner: "owner/repo", Number: 5},
	}}
	require.NoError(t, store.Upsert(ctx, original))

	updated := []Item{{
		ProjectItemID:  "PVTI_x",
		Title:          "v2",
		StatusOptionID: config.StatusInReview,
		Thread:         ThreadKey{NameWithOwner: "owner/repo", Number: 5},
	}}
	require.NoError(t, store.Upsert(ctx, updated))

	backlog, err := store.SelectByStatus(ctx, config.StatusBacklog)
	require.NoError(t, err)
	assert.Empty(t, backlog, "row's status changed; old status must return zero rows")

	review, err := store.SelectByStatus(ctx, config.StatusInReview)
	require.NoError(t, err)
	require.Len(t, review, 1)
	assert.Equal(t, "v2", review[0].Title, "title must reflect the latest upsert")
}

func TestProjectItemStore_MarkRemoved_LogicalDelete(t *testing.T) {
	store := openTestProjectItemStore(t)
	ctx := context.Background()

	items := []Item{
		{ProjectItemID: "PVTI_keep", StatusOptionID: config.StatusBacklog, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}},
		{ProjectItemID: "PVTI_drop", StatusOptionID: config.StatusBacklog, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 2}},
	}
	require.NoError(t, store.Upsert(ctx, items))

	// Only PVTI_keep is present in the latest fetch.
	require.NoError(t, store.MarkRemoved(ctx, []string{"PVTI_keep"}))

	backlog, err := store.SelectByStatus(ctx, config.StatusBacklog)
	require.NoError(t, err)
	require.Len(t, backlog, 1, "logically deleted rows must be excluded")
	assert.Equal(t, "PVTI_keep", backlog[0].ProjectItemID)
}

func TestProjectItemStore_MarkRemoved_EmptyPresentSet(t *testing.T) {
	store := openTestProjectItemStore(t)
	ctx := context.Background()

	require.NoError(t, store.Upsert(ctx, []Item{
		{ProjectItemID: "PVTI_a", StatusOptionID: config.StatusBacklog, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}},
		{ProjectItemID: "PVTI_b", StatusOptionID: config.StatusInReview, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 2}},
	}))

	require.NoError(t, store.MarkRemoved(ctx, nil))

	backlog, err := store.SelectByStatus(ctx, config.StatusBacklog)
	require.NoError(t, err)
	assert.Empty(t, backlog, "empty present set must mark every row as removed")

	review, err := store.SelectByStatus(ctx, config.StatusInReview)
	require.NoError(t, err)
	assert.Empty(t, review)
}

func TestProjectItemStore_UpsertReactivatesRemoved(t *testing.T) {
	store := openTestProjectItemStore(t)
	ctx := context.Background()

	require.NoError(t, store.Upsert(ctx, []Item{
		{ProjectItemID: "PVTI_a", StatusOptionID: config.StatusBacklog, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}},
	}))
	require.NoError(t, store.MarkRemoved(ctx, nil))

	// Re-fetch sees the item again — upsert must clear removed_at so the
	// item is visible to downstream goroutines on the next tick.
	require.NoError(t, store.Upsert(ctx, []Item{
		{ProjectItemID: "PVTI_a", StatusOptionID: config.StatusBacklog, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}},
	}))

	backlog, err := store.SelectByStatus(ctx, config.StatusBacklog)
	require.NoError(t, err)
	assert.Len(t, backlog, 1, "re-upserting a removed item must reactivate it")
}

func TestProjectItemStore_SelectByStatuses_MultipleStatuses(t *testing.T) {
	store := openTestProjectItemStore(t)
	ctx := context.Background()

	require.NoError(t, store.Upsert(ctx, []Item{
		{ProjectItemID: "PVTI_a", StatusOptionID: config.StatusBacklog, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}},
		{ProjectItemID: "PVTI_b", StatusOptionID: config.StatusInReview, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 2}},
		{ProjectItemID: "PVTI_c", StatusOptionID: config.StatusFailed, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 3}},
	}))

	got, err := store.SelectByStatuses(ctx, []string{config.StatusBacklog, config.StatusInReview, ""})
	require.NoError(t, err)
	require.Len(t, got, 2)
	ids := []string{got[0].ProjectItemID, got[1].ProjectItemID}
	assert.Contains(t, ids, "PVTI_a")
	assert.Contains(t, ids, "PVTI_b")
}

// inMemoryProjectItemStore is a test-only ProjectItemRepository that mirrors
// the SQLite store's behaviour without involving the DB. Used by tests that
// want to drive the Poller's #316 paths under tight goroutine-level control.
type inMemoryProjectItemStore struct {
	mu          sync.Mutex
	items       map[string]Item
	removed     map[string]bool
	upsertCalls int
	markCalls   int
}

func newInMemoryProjectItemStore() *inMemoryProjectItemStore {
	return &inMemoryProjectItemStore{
		items:   make(map[string]Item),
		removed: make(map[string]bool),
	}
}

func (s *inMemoryProjectItemStore) Upsert(_ context.Context, items []Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upsertCalls++
	for _, it := range items {
		if it.ProjectItemID == "" {
			continue
		}
		s.items[it.ProjectItemID] = it
		delete(s.removed, it.ProjectItemID)
	}
	return nil
}

func (s *inMemoryProjectItemStore) SelectByStatus(_ context.Context, statusOptionID string) ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Item{}
	for id, it := range s.items {
		if s.removed[id] {
			continue
		}
		if it.StatusOptionID == statusOptionID {
			out = append(out, it)
		}
	}
	return out, nil
}

func (s *inMemoryProjectItemStore) SelectByStatuses(_ context.Context, statusOptionIDs []string) ([]Item, error) {
	wanted := make(map[string]bool, len(statusOptionIDs))
	for _, id := range statusOptionIDs {
		if id != "" {
			wanted[id] = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Item{}
	for id, it := range s.items {
		if s.removed[id] {
			continue
		}
		if wanted[it.StatusOptionID] {
			out = append(out, it)
		}
	}
	return out, nil
}

func (s *inMemoryProjectItemStore) MarkRemoved(_ context.Context, presentIDs []string) error {
	present := make(map[string]bool, len(presentIDs))
	for _, id := range presentIDs {
		present[id] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markCalls++
	for id := range s.items {
		if !present[id] {
			s.removed[id] = true
		}
	}
	return nil
}

func (s *inMemoryProjectItemStore) seed(items ...Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range items {
		s.items[it.ProjectItemID] = it
	}
}

// recordingBacklogRocketDispatcher captures the items each Dispatch call
// receives so #316 tests can assert which Backlog items were forwarded.
type recordingBacklogRocketDispatcher struct {
	mu         sync.Mutex
	dispatched []Item
}

func (d *recordingBacklogRocketDispatcher) Dispatch(_ context.Context, it Item) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dispatched = append(d.dispatched, it)
	return nil
}

func (d *recordingBacklogRocketDispatcher) calls() []Item {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]Item, len(d.dispatched))
	copy(out, d.dispatched)
	return out
}

// TestTick_FetchItemsFailureStillDispatchesBacklogFromDB verifies the
// core #316 fix: with projectItems wired and a previous successful Poll
// in the DB, a subsequent FetchItems failure does NOT stop Backlog rocket
// dispatch — the goroutine reads from the DB and keeps running.
func TestTick_FetchItemsFailureStillDispatchesBacklogFromDB(t *testing.T) {
	backlogItem := projects.Item{
		ID:             "PVTI_bl_dbdriven",
		URL:            "https://github.com/owner/repo/issues/42",
		NameWithOwner:  "owner/repo",
		Number:         42,
		StatusOptionID: config.StatusBacklog,
	}
	client := &fakeProjectClient{all: []projects.Item{backlogItem}}
	projectItemsStore := newInMemoryProjectItemStore()
	dispatcher := &recordingBacklogRocketDispatcher{}

	p := NewPoller(client, botTestConfig()).
		WithProjectItemStore(projectItemsStore).
		WithBacklogRocketDispatcher(dispatcher)

	// First tick: Poll succeeds, items written to DB, Backlog dispatched.
	require.NoError(t, p.tick(context.Background()))
	require.Eventually(t, func() bool { return len(dispatcher.calls()) == 1 }, eventuallyDelay, eventuallyTick)

	// Now break FetchItems. The DB still holds PVTI_bl_dbdriven in Backlog.
	client.mu.Lock()
	client.err = errors.New("graphql ProjectV2 down")
	client.mu.Unlock()

	// Second tick: Poll fails, but Backlog rocket dispatch still fires
	// because the goroutine reads from the DB, not from this Poll's result.
	require.NoError(t, p.tick(context.Background()), "tick must not surface Poll failure")
	require.Eventually(t, func() bool { return len(dispatcher.calls()) == 2 }, eventuallyDelay, eventuallyTick)
}

// TestTick_FetchItemsFailureDoesNotMarkItemsRemoved guards against a footgun:
// a FetchItems error must NOT trigger logical deletion of every DB row.
// Otherwise a single GraphQL hiccup would zombie-flag the entire scope
// and downstream goroutines would silently process zero items.
func TestTick_FetchItemsFailureDoesNotMarkItemsRemoved(t *testing.T) {
	projectItemsStore := newInMemoryProjectItemStore()
	projectItemsStore.seed(Item{
		ProjectItemID:  "PVTI_seeded",
		Title:          "seeded",
		StatusOptionID: config.StatusBacklog,
		Thread:         ThreadKey{NameWithOwner: "owner/repo", Number: 1},
	})

	client := &fakeProjectClient{err: errors.New("graphql down")}
	dispatcher := &recordingBacklogRocketDispatcher{}

	p := NewPoller(client, botTestConfig()).
		WithProjectItemStore(projectItemsStore).
		WithBacklogRocketDispatcher(dispatcher)

	require.NoError(t, p.tick(context.Background()))

	projectItemsStore.mu.Lock()
	markCalls := projectItemsStore.markCalls
	upsertCalls := projectItemsStore.upsertCalls
	projectItemsStore.mu.Unlock()
	assert.Zero(t, markCalls, "MarkRemoved must not run when FetchItems failed")
	assert.Zero(t, upsertCalls, "Upsert must not run when FetchItems failed")

	require.Eventually(t, func() bool { return len(dispatcher.calls()) == 1 }, eventuallyDelay, eventuallyTick,
		"the seeded DB item must still be dispatched")
}

// TestTick_FetchItemsSuccessUpsertsAndMarksRemoved is the happy path: a
// successful Poll writes the returned items to the DB and flags any
// previously-known item that did not come back as removed.
func TestTick_FetchItemsSuccessUpsertsAndMarksRemoved(t *testing.T) {
	first := projects.Item{
		ID:             "PVTI_first",
		URL:            "https://github.com/owner/repo/issues/1",
		NameWithOwner:  "owner/repo",
		Number:         1,
		StatusOptionID: config.StatusBacklog,
	}
	second := projects.Item{
		ID:             "PVTI_second",
		URL:            "https://github.com/owner/repo/issues/2",
		NameWithOwner:  "owner/repo",
		Number:         2,
		StatusOptionID: config.StatusBacklog,
	}
	client := &fakeProjectClient{all: []projects.Item{first, second}}

	projectItemsStore := newInMemoryProjectItemStore()
	p := NewPoller(client, botTestConfig()).
		WithProjectItemStore(projectItemsStore)

	require.NoError(t, p.tick(context.Background()))

	got, err := projectItemsStore.SelectByStatus(context.Background(), config.StatusBacklog)
	require.NoError(t, err)
	assert.Len(t, got, 2)

	// Now PVTI_first disappears from the Project board.
	client.mu.Lock()
	client.all = []projects.Item{second}
	client.mu.Unlock()
	require.NoError(t, p.tick(context.Background()))

	got, err = projectItemsStore.SelectByStatus(context.Background(), config.StatusBacklog)
	require.NoError(t, err)
	require.Len(t, got, 1, "PVTI_first must have been marked removed")
	assert.Equal(t, "PVTI_second", got[0].ProjectItemID)
}

// TestProcessBacklogRocketItems_SkipsWhenFlipEventInDB verifies the #359 fix:
// when a bot.backlog_rocket.flip event exists in bot_events for a Backlog item,
// processBacklogRocketItems must NOT launch a goroutine for it on the next tick.
// This simulates the "daemon restart" scenario: the in-flight map is empty, but
// the DB records confirm the item was already fully dispatched.
func TestProcessBacklogRocketItems_SkipsWhenFlipEventInDB(t *testing.T) {
	backlogItem := projects.Item{
		ID:             "PVTI_359_test",
		URL:            "https://github.com/owner/repo/issues/42",
		NameWithOwner:  "owner/repo",
		Number:         42,
		StatusOptionID: config.StatusBacklog,
	}
	client := &fakeProjectClient{all: []projects.Item{backlogItem}}
	projectItemsStore := newInMemoryProjectItemStore()
	dispatcher := &recordingBacklogRocketDispatcher{}

	// Build an in-memory event store and pre-record the flip event.
	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })
	eventRec := NewEventRecorder(ms)
	ctx := context.Background()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	eventRec.Record(ctx, thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	p := NewPoller(client, botTestConfig()).
		WithProjectItemStore(projectItemsStore).
		WithBacklogRocketDispatcher(dispatcher).
		WithBacklogRocketEvents(eventRec)

	// First tick: DB flip event exists — dispatcher must NOT be called.
	require.NoError(t, p.tick(ctx))
	// Give any goroutine time to run (none should be launched).
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, dispatcher.calls(),
		"dispatcher must not be called when flip event already exists in DB")
}

// TestProcessBacklogRocketItems_DispatchesWhenNoFlipEvent verifies that without
// a flip event in the DB the poller still dispatches normally (#359 regression guard).
func TestProcessBacklogRocketItems_DispatchesWhenNoFlipEvent(t *testing.T) {
	backlogItem := projects.Item{
		ID:             "PVTI_359_no_flip",
		URL:            "https://github.com/owner/repo/issues/43",
		NameWithOwner:  "owner/repo",
		Number:         43,
		StatusOptionID: config.StatusBacklog,
	}
	client := &fakeProjectClient{all: []projects.Item{backlogItem}}
	projectItemsStore := newInMemoryProjectItemStore()
	dispatcher := &recordingBacklogRocketDispatcher{}

	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })
	eventRec := NewEventRecorder(ms)

	p := NewPoller(client, botTestConfig()).
		WithProjectItemStore(projectItemsStore).
		WithBacklogRocketDispatcher(dispatcher).
		WithBacklogRocketEvents(eventRec)

	// No flip event in DB — dispatcher must still be called.
	require.NoError(t, p.tick(context.Background()))
	require.Eventually(t, func() bool { return len(dispatcher.calls()) == 1 },
		eventuallyDelay, eventuallyTick,
		"dispatcher must be called when no flip event exists in DB")
}

// eventuallyDelay / eventuallyTick are the time bounds passed to require.Eventually
// for #316 tests. The dispatchers are synchronous in our fakes but Backlog rocket
// dispatch spawns a goroutine; Eventually shields the assertion from that lag.
const (
	eventuallyDelay = 500 * time.Millisecond
	eventuallyTick  = 10 * time.Millisecond
)

// countingBacklogRocketDispatcher records the number of Dispatch calls so
// the interval test can compare reaction-goroutine call frequency with
// fetch_items call frequency.
type countingBacklogRocketDispatcher struct {
	mu    sync.Mutex
	count int
}

func (d *countingBacklogRocketDispatcher) Dispatch(_ context.Context, _ Item) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.count++
	return nil
}

func (d *countingBacklogRocketDispatcher) n() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.count
}

// TestRunSplit_ReactionIntervalIndependentFromFetchInterval verifies (#321)
// that when BotReactionInterval is shorter than BotPollInterval, the DB item
// pollers (here: backlog_rocket) fire more often than fetch_items within the
// same wall-clock window. When BotReactionInterval is zero the two intervals
// collapse to the same value and call counts should be equal.
func TestRunSplit_ReactionIntervalIndependentFromFetchInterval(t *testing.T) {
	const (
		fetchInterval    = 80 * time.Millisecond
		reactionInterval = 20 * time.Millisecond
		window           = 300 * time.Millisecond
	)

	backlogItem := projects.Item{
		ID:             "PVTI_reaction_test",
		URL:            "https://github.com/owner/repo/issues/99",
		NameWithOwner:  "owner/repo",
		Number:         99,
		StatusOptionID: config.StatusBacklog,
	}

	t.Run("reaction_shorter_than_fetch", func(t *testing.T) {
		client := &fakeProjectClient{all: []projects.Item{backlogItem}}
		store := newInMemoryProjectItemStore()
		dispatcher := &countingBacklogRocketDispatcher{}

		cfg := botTestConfig()
		cfg.Set("bot.interval", fetchInterval)
		cfg.Set("bot.reaction_interval", reactionInterval)

		p := NewPoller(client, cfg).
			WithProjectItemStore(store).
			WithBacklogRocketDispatcher(dispatcher)

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = p.Run(ctx)
		}()

		time.Sleep(window)
		cancel()
		<-done

		client.mu.Lock()
		fetchCalls := len(client.lastFilter) // non-zero only after at least one call
		client.mu.Unlock()
		_ = fetchCalls

		// fetch_items fires every fetchInterval; backlog_rocket fires every reactionInterval.
		// Over `window`, backlog_rocket should fire at least 3× more than fetch_items.
		// We use store.upsertCalls as a proxy for fetch_items call count.
		store.mu.Lock()
		fetches := store.upsertCalls
		store.mu.Unlock()
		dispatches := dispatcher.n()

		require.Greater(t, dispatches, fetches,
			"backlog_rocket (reaction interval=%v) must fire more than fetch_items (fetch interval=%v) over %v; dispatches=%d fetches=%d",
			reactionInterval, fetchInterval, window, dispatches, fetches)
	})

	t.Run("reaction_interval_zero_falls_back_to_poll_interval", func(t *testing.T) {
		client := &fakeProjectClient{all: []projects.Item{backlogItem}}
		store := newInMemoryProjectItemStore()
		dispatcher := &countingBacklogRocketDispatcher{}

		cfg := botTestConfig()
		cfg.Set("bot.interval", reactionInterval)
		cfg.Set("bot.reaction_interval", 0) // unset → fallback to BotPollInterval

		p := NewPoller(client, cfg).
			WithProjectItemStore(store).
			WithBacklogRocketDispatcher(dispatcher)

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = p.Run(ctx)
		}()

		time.Sleep(window)
		cancel()
		<-done

		store.mu.Lock()
		fetches := store.upsertCalls
		store.mu.Unlock()
		dispatches := dispatcher.n()

		// Both goroutines share the same interval; call counts must be roughly equal.
		// Allow ±1 slack for scheduling jitter; they cannot differ by more than 1.
		diff := dispatches - fetches
		if diff < 0 {
			diff = -diff
		}
		assert.LessOrEqualf(t, diff, 1,
			"with zero BotReactionInterval both goroutines use the same interval; dispatches=%d fetches=%d",
			dispatches, fetches)
	})
}
