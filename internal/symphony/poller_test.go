package symphony

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/projects"
	"symphony/internal/ratelimit"
	"symphony/internal/runner"
	"symphony/internal/runner/retry"
)

// mockClient implements ProjectClient for testing.
type mockClient struct {
	mu            sync.Mutex
	items         []projects.Item
	failedItems   []projects.Item
	updateHistory []updateCall
	fetchErr      error
	updateErr     error
}

type updateCall struct {
	itemID   string
	optionID string
}

func (m *mockClient) FetchItems(_ context.Context, _ string, filterIDs ...string) ([]projects.Item, error) {
	if m.fetchErr != nil {
		return nil, m.fetchErr
	}
	// Return failed items when StatusFailed is requested, ready items otherwise.
	for _, id := range filterIDs {
		if id == config.StatusFailed {
			return m.failedItems, nil
		}
	}
	return m.items, nil
}

func (m *mockClient) UpdateStatus(_ context.Context, _, itemID, _, optionID string) error {
	m.mu.Lock()
	m.updateHistory = append(m.updateHistory, updateCall{itemID: itemID, optionID: optionID})
	m.mu.Unlock()
	return m.updateErr
}

// mockRunner records Run calls including the RunOptions.
type mockRunner struct {
	calls []runCall
	err   error
}

type runCall struct {
	itemID  string
	attempt int
}

func (r *mockRunner) Run(_ context.Context, item projects.Item, opts runner.RunOptions) error {
	r.calls = append(r.calls, runCall{itemID: item.ID, attempt: opts.Attempt})
	return r.err
}

func testConfig() *config.Config {
	c := &config.Config{}
	c.Set("gh_classic_token", "test")
	c.Set("poller.interval", 100*time.Millisecond)
	c.Set("project_id", "proj-id")
	c.Set("status_field_id", "field-id")
	c.Set("symphony.max_concurrent_runs", 1)
	return c
}

func openTestStore(t *testing.T) *metrics.Store {
	t.Helper()
	store, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func insertFailedRun(t *testing.T, store *metrics.Store, itemID, cause string, attempt int) {
	t.Helper()
	row := metrics.Row{
		ItemID:     itemID,
		IssueURL:   "https://github.com/owner/repo/issues/1",
		Repo:       "owner/repo",
		IssueKind:  "feat",
		Model:      "claude-sonnet-4-6",
		ExitCode:   1,
		Status:     "Failed",
		StartedAt:  time.Now().Add(-time.Hour).Format(time.RFC3339),
		FinishedAt: time.Now().Add(-time.Hour + time.Minute).Format(time.RFC3339),
		Cause:      cause,
		Attempt:    attempt,
		IsRetry:    attempt > 1,
	}
	require.NoError(t, store.Insert(context.Background(), row))
}

func TestOnce_DryRun_ListsItems(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "Fix bug"},
			{ID: "item2", URL: "https://github.com/owner2/repo2/issues/2", Title: "Add feature"},
		},
	}
	r := &mockRunner{}

	items, err := Once(context.Background(), client, testConfig(), r, true)

	require.NoError(t, err)
	assert.Len(t, items, 2)
	assert.Empty(t, client.updateHistory, "dry-run must not update status")
	assert.Empty(t, r.calls, "dry-run must not invoke runner")
}

func TestOnce_ProcessesFirstItem(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "Fix bug"},
		},
	}
	r := &mockRunner{}

	items, err := Once(context.Background(), client, testConfig(), r, false)

	require.NoError(t, err)
	assert.Len(t, items, 1)
	require.Len(t, client.updateHistory, 2)
	assert.Equal(t, config.StatusInProgress, client.updateHistory[0].optionID)
	assert.Equal(t, config.StatusInReview, client.updateHistory[1].optionID)
	require.Len(t, r.calls, 1)
	assert.Equal(t, "item1", r.calls[0].itemID)
	assert.Equal(t, 1, r.calls[0].attempt)
}

func TestOnce_NoItems(t *testing.T) {
	client := &mockClient{items: []projects.Item{}}
	r := &mockRunner{}

	items, err := Once(context.Background(), client, testConfig(), r, false)

	require.NoError(t, err)
	assert.Empty(t, items)
	assert.Empty(t, client.updateHistory)
}

func TestOnce_RunnerFailure_SetsStatusFailed(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "Broken task"},
		},
	}
	r := &mockRunner{err: errors.New("claude crashed")}

	_, err := Once(context.Background(), client, testConfig(), r, false)

	assert.Error(t, err)
	require.Len(t, client.updateHistory, 2)
	assert.Equal(t, config.StatusInProgress, client.updateHistory[0].optionID)
	assert.Equal(t, config.StatusFailed, client.updateHistory[1].optionID)
}

// TestPoller_MultiRepoItems verifies that items from multiple repos are handled correctly.
func TestPoller_MultiRepoItems(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo-a/issues/10", NameWithOwner: "owner/repo-a", Number: 10, Title: "task-a"},
			{ID: "item2", URL: "https://github.com/owner/repo-b/issues/20", NameWithOwner: "owner/repo-b", Number: 20, Title: "task-b"},
		},
	}
	r := &mockRunner{}

	items, err := Once(context.Background(), client, testConfig(), r, true)

	require.NoError(t, err)
	assert.Len(t, items, 2)

	urls := make([]string, len(items))
	for i, it := range items {
		urls[i] = it.URL
	}
	assert.Contains(t, urls, "https://github.com/owner/repo-a/issues/10")
	assert.Contains(t, urls, "https://github.com/owner/repo-b/issues/20")
}

func TestPoller_MaxConcurrency(t *testing.T) {
	dispatched := make(chan string, 10)
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "task-1"},
			{ID: "item2", URL: "https://github.com/owner/repo/issues/2", Title: "task-2"},
		},
	}

	blockCh := make(chan struct{})
	r := &blockingRunner{dispatched: dispatched, blockCh: blockCh}
	state := NewState()
	cfg := testConfig()
	poller := NewPoller(client, r, state, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() { _ = poller.Run(ctx) }()

	select {
	case id := <-dispatched:
		assert.Equal(t, "item1", id)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for item dispatch")
	}

	// Second item must NOT be dispatched while the first is still running.
	select {
	case id := <-dispatched:
		t.Fatalf("second item %s dispatched while first still running", id)
	case <-time.After(200 * time.Millisecond):
		// expected: no dispatch
	}

	close(blockCh)
}

type blockingRunner struct {
	dispatched chan<- string
	blockCh    <-chan struct{}
}

func (r *blockingRunner) Run(_ context.Context, item projects.Item, _ runner.RunOptions) error {
	r.dispatched <- item.ID
	<-r.blockCh
	return nil
}

// TestPoller_Retry_AutoCause_ReQueues verifies that a Failed item with an auto
// cause (heartbeat_killed) is transitioned to Ready on the next poll cycle.
func TestPoller_Retry_AutoCause_ReQueues(t *testing.T) {
	store := openTestStore(t)
	insertFailedRun(t, store, "item-auto", "heartbeat_killed", 1)

	sched := retry.NewScheduler(store, config.RunnerRetry{
		MaxAttempts:  2,
		WindowSecs:   86400,
		MaxPerWindow: 4,
	})

	client := &mockClient{
		failedItems: []projects.Item{
			{ID: "item-auto", URL: "https://github.com/owner/repo/issues/1", Title: "task"},
		},
	}
	r := &mockRunner{}
	poller := NewPoller(client, r, NewState(), testConfig()).WithScheduler(sched)

	err := poller.processFailedForRetry(context.Background())
	require.NoError(t, err)

	// Should have re-queued (transitioned to Ready).
	require.Len(t, client.updateHistory, 1)
	assert.Equal(t, "item-auto", client.updateHistory[0].itemID)
	assert.Equal(t, config.StatusReady, client.updateHistory[0].optionID)
}

// TestPoller_Retry_MentionCause_NoReQueue verifies that a Failed item with a
// mention cause (no_pr_created) is NOT automatically re-queued.
func TestPoller_Retry_MentionCause_NoReQueue(t *testing.T) {
	store := openTestStore(t)
	insertFailedRun(t, store, "item-mention", "no_pr_created", 1)

	sched := retry.NewScheduler(store, config.RunnerRetry{
		MaxAttempts:  2,
		WindowSecs:   86400,
		MaxPerWindow: 4,
	})

	client := &mockClient{
		failedItems: []projects.Item{
			{ID: "item-mention", URL: "https://github.com/owner/repo/issues/2", Title: "task"},
		},
	}
	poller := NewPoller(client, &mockRunner{}, NewState(), testConfig()).WithScheduler(sched)

	err := poller.processFailedForRetry(context.Background())
	require.NoError(t, err)
	assert.Empty(t, client.updateHistory, "mention cause must not be auto re-queued")
}

// TestPoller_Retry_NextRetryAt_NotYetDue verifies that a Failed item whose
// NextRetryAt is in the future is NOT re-queued on this poll cycle.
func TestPoller_Retry_NextRetryAt_NotYetDue(t *testing.T) {
	store := openTestStore(t)

	// Insert a rate_limit_exceeded run whose ResetsAt is 10 minutes in the future.
	resetsAt := time.Now().Add(10 * time.Minute).Unix()
	row := metrics.Row{
		ItemID:           "item-rl",
		IssueURL:         "https://github.com/owner/repo/issues/3",
		Repo:             "owner/repo",
		IssueKind:        "feat",
		Model:            "claude-sonnet-4-6",
		ExitCode:         1,
		Status:           "Failed",
		StartedAt:        time.Now().Add(-time.Hour).Format(time.RFC3339),
		FinishedAt:       time.Now().Add(-time.Hour + time.Minute).Format(time.RFC3339),
		Cause:            "rate_limit_exceeded",
		Attempt:          1,
		RateLimitResetAt: resetsAt,
	}
	require.NoError(t, store.Insert(context.Background(), row))

	sched := retry.NewScheduler(store, config.RunnerRetry{
		MaxAttempts:  2,
		WindowSecs:   86400,
		MaxPerWindow: 4,
	})

	client := &mockClient{
		failedItems: []projects.Item{
			{ID: "item-rl", URL: "https://github.com/owner/repo/issues/3", Title: "task"},
		},
	}
	poller := NewPoller(client, &mockRunner{}, NewState(), testConfig()).WithScheduler(sched)

	err := poller.processFailedForRetry(context.Background())
	require.NoError(t, err)
	assert.Empty(t, client.updateHistory, "item should not be re-queued before NextRetryAt")
}

// TestPoller_Retry_CapExceeded_NoReQueue verifies that a Failed item that has
// exhausted max_attempts is NOT re-queued.
func TestPoller_Retry_CapExceeded_NoReQueue(t *testing.T) {
	store := openTestStore(t)
	insertFailedRun(t, store, "item-cap", "heartbeat_killed", 2) // already at max_attempts=2

	sched := retry.NewScheduler(store, config.RunnerRetry{
		MaxAttempts:  2,
		WindowSecs:   86400,
		MaxPerWindow: 4,
	})

	client := &mockClient{
		failedItems: []projects.Item{
			{ID: "item-cap", URL: "https://github.com/owner/repo/issues/4", Title: "task"},
		},
	}
	poller := NewPoller(client, &mockRunner{}, NewState(), testConfig()).WithScheduler(sched)

	err := poller.processFailedForRetry(context.Background())
	require.NoError(t, err)
	assert.Empty(t, client.updateHistory, "capped item must not be re-queued")
}

// recordedTransition captures one EventLogger.RecordStatusTransition call.
type recordedTransition struct {
	nameWithOwner string
	number        int
	from          string
	to            string
}

// mockEventLogger records every RecordStatusTransition call so the poller
// test can assert the exact sequence of main-pipeline transitions emitted.
type mockEventLogger struct {
	mu    sync.Mutex
	calls []recordedTransition
}

func (m *mockEventLogger) RecordStatusTransition(_ context.Context, nameWithOwner string, number int, from, to string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, recordedTransition{
		nameWithOwner: nameWithOwner,
		number:        number,
		from:          from,
		to:            to,
	})
}

func (m *mockEventLogger) snapshot() []recordedTransition {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedTransition, len(m.calls))
	copy(out, m.calls)
	return out
}

// TestPoller_RecordsStatusTransitions_SuccessPath verifies that a happy-path
// run emits Ready → In progress and In progress → In review through the
// wired EventLogger (#167).
func TestPoller_RecordsStatusTransitions_SuccessPath(t *testing.T) {
	item := projects.Item{
		ID:            "item1",
		URL:           "https://github.com/owner/repo/issues/42",
		NameWithOwner: "owner/repo",
		Number:        42,
		Title:         "task",
	}
	client := &mockClient{items: []projects.Item{item}}
	logger := &mockEventLogger{}
	poller := NewPoller(client, &mockRunner{}, NewState(), testConfig()).WithEventLogger(logger)

	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	calls := logger.snapshot()
	require.Len(t, calls, 2)
	assert.Equal(t, recordedTransition{
		nameWithOwner: "owner/repo", number: 42,
		from: config.StatusReady, to: config.StatusInProgress,
	}, calls[0])
	assert.Equal(t, recordedTransition{
		nameWithOwner: "owner/repo", number: 42,
		from: config.StatusInProgress, to: config.StatusInReview,
	}, calls[1])
}

// TestPoller_RecordsStatusTransitions_FailurePath verifies that a runner
// failure emits Ready → In progress and In progress → Failed.
func TestPoller_RecordsStatusTransitions_FailurePath(t *testing.T) {
	item := projects.Item{
		ID:            "item1",
		URL:           "https://github.com/owner/repo/issues/7",
		NameWithOwner: "owner/repo",
		Number:        7,
		Title:         "broken",
	}
	client := &mockClient{items: []projects.Item{item}}
	r := &mockRunner{err: errors.New("runner exploded")}
	logger := &mockEventLogger{}
	poller := NewPoller(client, r, NewState(), testConfig()).WithEventLogger(logger)

	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	calls := logger.snapshot()
	require.Len(t, calls, 2)
	assert.Equal(t, config.StatusReady, calls[0].from)
	assert.Equal(t, config.StatusInProgress, calls[0].to)
	assert.Equal(t, config.StatusInProgress, calls[1].from)
	assert.Equal(t, config.StatusFailed, calls[1].to)
}

// TestPoller_RecordsStatusTransitions_FailedRetry verifies that the retry
// scheduler path emits Failed → Ready when an item is re-queued.
func TestPoller_RecordsStatusTransitions_FailedRetry(t *testing.T) {
	store := openTestStore(t)
	insertFailedRun(t, store, "item-auto", "heartbeat_killed", 1)

	sched := retry.NewScheduler(store, config.RunnerRetry{
		MaxAttempts:  2,
		WindowSecs:   86400,
		MaxPerWindow: 4,
	})

	client := &mockClient{
		failedItems: []projects.Item{
			{
				ID:            "item-auto",
				URL:           "https://github.com/owner/repo/issues/9",
				NameWithOwner: "owner/repo",
				Number:        9,
				Title:         "retry me",
			},
		},
	}
	logger := &mockEventLogger{}
	poller := NewPoller(client, &mockRunner{}, NewState(), testConfig()).
		WithScheduler(sched).
		WithEventLogger(logger)

	require.NoError(t, poller.processFailedForRetry(context.Background()))

	calls := logger.snapshot()
	require.Len(t, calls, 1)
	assert.Equal(t, recordedTransition{
		nameWithOwner: "owner/repo", number: 9,
		from: config.StatusFailed, to: config.StatusReady,
	}, calls[0])
}

// TestPoller_RecordTransition_DropsDraftItems guards against writing junk
// thread keys when the item lacks repo coordinates (DraftIssue rows).
func TestPoller_RecordTransition_DropsDraftItems(t *testing.T) {
	logger := &mockEventLogger{}
	poller := NewPoller(&mockClient{}, &mockRunner{}, NewState(), testConfig()).
		WithEventLogger(logger)

	poller.recordTransition(context.Background(),
		projects.Item{ID: "draft", NameWithOwner: "", Number: 0},
		config.StatusReady, config.StatusInProgress)
	poller.recordTransition(context.Background(),
		projects.Item{ID: "draft2", NameWithOwner: "owner/repo", Number: 0},
		config.StatusReady, config.StatusInProgress)

	assert.Empty(t, logger.snapshot(), "draft / repo-less items must not be recorded")
}

func newTestRateLimitState() *ratelimit.State {
	return ratelimit.NewState(5*time.Minute, 3, 10*time.Second, 10*time.Minute)
}

// TestPoller_SkipsDispatchOnWarning verifies that when the rate-limit state is
// in warning mode (≥ threshold warnings in the window), the poller does not
// dispatch new Ready items.
func TestPoller_SkipsDispatchOnWarning(t *testing.T) {
	item := projects.Item{
		ID:    "item1",
		URL:   "https://github.com/owner/repo/issues/1",
		Title: "task",
	}
	client := &mockClient{items: []projects.Item{item}}
	r := &mockRunner{}

	rlState := newTestRateLimitState()
	now := time.Now()
	// Record 3 warnings to reach the threshold.
	rlState.RecordWarning(now)
	rlState.RecordWarning(now)
	rlState.RecordWarning(now)

	poller := NewPoller(client, r, NewState(), testConfig()).WithRateLimitState(rlState)
	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	assert.Empty(t, r.calls, "dispatch must be suppressed in warning mode")
	assert.Empty(t, client.updateHistory, "status must not be updated in warning mode")
}

// TestPoller_BlocksUntilResetAt verifies that after a rate_limit_exceeded event,
// the poller suppresses new dispatch until reset_at + buffer elapses.
func TestPoller_BlocksUntilResetAt(t *testing.T) {
	item := projects.Item{
		ID:    "item1",
		URL:   "https://github.com/owner/repo/issues/1",
		Title: "task",
	}
	client := &mockClient{items: []projects.Item{item}}
	r := &mockRunner{}

	rlState := newTestRateLimitState()
	now := time.Now()
	resetAt := now.Add(5 * time.Minute) // reset_at is in the future
	rlState.RecordExceeded(now, resetAt)

	poller := NewPoller(client, r, NewState(), testConfig()).WithRateLimitState(rlState)
	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	assert.Empty(t, r.calls, "dispatch must be blocked until reset_at + buffer")
	assert.Empty(t, client.updateHistory, "status must not be updated during exceeded cooldown")
}

// TestPoller_ResumesAfterCooldown verifies that dispatch resumes once the
// exceeded cooldown has elapsed.
func TestPoller_ResumesAfterCooldown(t *testing.T) {
	item := projects.Item{
		ID:    "item1",
		URL:   "https://github.com/owner/repo/issues/1",
		Title: "task",
	}
	client := &mockClient{items: []projects.Item{item}}
	r := &mockRunner{}

	rlState := newTestRateLimitState()
	// Record an exceeded event whose cooldown has already expired.
	pastResetAt := time.Now().Add(-5 * time.Minute)
	rlState.RecordExceeded(time.Now().Add(-10*time.Minute), pastResetAt)

	poller := NewPoller(client, r, NewState(), testConfig()).WithRateLimitState(rlState)
	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	// Cooldown expired → dispatch should proceed.
	require.Len(t, r.calls, 1, "dispatch must resume after cooldown expires")
	assert.Equal(t, "item1", r.calls[0].itemID)
}

// TestPoller_NoRateLimitState_NormalDispatch verifies that when no
// RateLimitState is wired, the poller behaves exactly as before.
func TestPoller_NoRateLimitState_NormalDispatch(t *testing.T) {
	item := projects.Item{
		ID:    "item1",
		URL:   "https://github.com/owner/repo/issues/1",
		Title: "task",
	}
	client := &mockClient{items: []projects.Item{item}}
	r := &mockRunner{}

	// No WithRateLimitState — backward-compatible default.
	poller := NewPoller(client, r, NewState(), testConfig())
	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	require.Len(t, r.calls, 1)
	assert.Equal(t, "item1", r.calls[0].itemID)
}

// TestPoller_MaxConcurrentRuns_Default verifies that maxConcurrent() falls
// back to 3 when MaxConcurrentRuns is zero (Config constructed without setting it).
func TestPoller_MaxConcurrentRuns_Default(t *testing.T) {
	cfg := &config.Config{}
	cfg.Set("gh_classic_token", "test")
	cfg.Set("project_id", "proj-id")
	cfg.Set("status_field_id", "field-id")
	// MaxConcurrentRuns intentionally left at zero value - GetInt returns 0 by default.
	poller := NewPoller(&mockClient{}, &mockRunner{}, NewState(), cfg)
	assert.Equal(t, 3, poller.maxConcurrent())
}

// TestPoller_ParallelPickup verifies that with MaxConcurrentRuns=3 and 4 Ready
// items, exactly 3 are dispatched concurrently and the 4th is skipped until
// a slot opens.
func TestPoller_ParallelPickup(t *testing.T) {
	dispatched := make(chan string, 10)
	blockCh := make(chan struct{})

	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "task-1"},
			{ID: "item2", URL: "https://github.com/owner/repo/issues/2", Title: "task-2"},
			{ID: "item3", URL: "https://github.com/owner/repo/issues/3", Title: "task-3"},
			{ID: "item4", URL: "https://github.com/owner/repo/issues/4", Title: "task-4"},
		},
	}
	r := &blockingRunner{dispatched: dispatched, blockCh: blockCh}
	state := NewState()
	cfg := testConfig()
	cfg.Set("symphony.max_concurrent_runs", 3)
	poller := NewPoller(client, r, state, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, poller.poll(ctx))

	// Exactly 3 items must be dispatched (concurrency cap = 3).
	var got []string
	deadline := time.After(2 * time.Second)
	for i := 0; i < 3; i++ {
		select {
		case id := <-dispatched:
			got = append(got, id)
		case <-deadline:
			t.Fatalf("timed out waiting for dispatch %d/3", i+1)
		}
	}
	assert.Len(t, got, 3)
	assert.ElementsMatch(t, []string{"item1", "item2", "item3"}, got)

	// 4th item must NOT be dispatched while 3 are in-flight.
	select {
	case id := <-dispatched:
		t.Fatalf("4th item %s was dispatched beyond N=3", id)
	case <-time.After(200 * time.Millisecond):
		// expected
	}

	close(blockCh)
	poller.wg.Wait()
}

// TestPoller_SameIssueNotPickedTwice verifies that a duplicate item.ID in the
// FetchItems response is not dispatched more than once within a single poll cycle.
func TestPoller_SameIssueNotPickedTwice(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "task"},
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "task"},
		},
	}
	r := &mockRunner{}
	state := NewState()
	cfg := testConfig()
	cfg.Set("symphony.max_concurrent_runs", 3)
	poller := NewPoller(client, r, state, cfg)

	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	assert.Len(t, r.calls, 1, "same item.ID must not be dispatched twice in one poll cycle")
}

// mockFailedResetHandler records every ResetOnFailed call.
type mockFailedResetHandler struct {
	mu    sync.Mutex
	calls []string
}

func (h *mockFailedResetHandler) ResetOnFailed(_ context.Context, nameWithOwner string, issueNumber int) error {
	h.mu.Lock()
	h.calls = append(h.calls, fmt.Sprintf("%s#%d", nameWithOwner, issueNumber))
	h.mu.Unlock()
	return nil
}

func (h *mockFailedResetHandler) snapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.calls))
	copy(out, h.calls)
	return out
}

// TestRunItem_AutoRetryCause_SkipsResetOnFailed verifies that when Run returns a
// RunFailedError with a PolicyClassAuto cause (rate_limit_exceeded, heartbeat_killed,
// context_fetch, claude_auth_401), ResetOnFailed is NOT called so the 🚀 reaction
// and skip-tasks marker are preserved for the auto-retry scheduler (#630).
func TestRunItem_AutoRetryCause_SkipsResetOnFailed(t *testing.T) {
	autoCauses := []string{"rate_limit_exceeded", "heartbeat_killed", "context_fetch", "claude_auth_401"}
	for _, cause := range autoCauses {
		t.Run(cause, func(t *testing.T) {
			item := projects.Item{
				ID:            "item-auto",
				URL:           "https://github.com/owner/repo/issues/1",
				NameWithOwner: "owner/repo",
				Number:        1,
				Title:         "task",
			}
			r := &mockRunner{err: &runner.RunFailedError{
				Cause: cause,
				Err:   errors.New("simulated auto-retry failure"),
			}}
			resetHandler := &mockFailedResetHandler{}
			client := &mockClient{items: []projects.Item{item}}
			poller := NewPoller(client, r, NewState(), testConfig()).
				WithFailedResetHandler(resetHandler)

			require.NoError(t, poller.poll(context.Background()))
			poller.wg.Wait()

			assert.Empty(t, resetHandler.snapshot(),
				"cause=%s: ResetOnFailed must NOT be called for PolicyClassAuto", cause)
		})
	}
}

// TestRunItem_MentionCause_CallsResetOnFailed verifies that when Run returns a
// RunFailedError with a PolicyClassMention cause, ResetOnFailed IS called.
func TestRunItem_MentionCause_CallsResetOnFailed(t *testing.T) {
	item := projects.Item{
		ID:            "item-mention",
		URL:           "https://github.com/owner/repo/issues/2",
		NameWithOwner: "owner/repo",
		Number:        2,
		Title:         "task",
	}
	r := &mockRunner{err: &runner.RunFailedError{
		Cause: "no_pr_created",
		Err:   errors.New("no PR created"),
	}}
	resetHandler := &mockFailedResetHandler{}
	client := &mockClient{items: []projects.Item{item}}
	poller := NewPoller(client, r, NewState(), testConfig()).
		WithFailedResetHandler(resetHandler)

	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	assert.Equal(t, []string{"owner/repo#2"}, resetHandler.snapshot(),
		"ResetOnFailed must be called once for PolicyClassMention cause")
}

// TestRunItem_InfraCause_CallsResetOnFailed verifies that when Run returns a
// RunFailedError with a PolicyClassInfra cause, ResetOnFailed IS called.
func TestRunItem_InfraCause_CallsResetOnFailed(t *testing.T) {
	item := projects.Item{
		ID:            "item-infra",
		URL:           "https://github.com/owner/repo/issues/3",
		NameWithOwner: "owner/repo",
		Number:        3,
		Title:         "task",
	}
	r := &mockRunner{err: &runner.RunFailedError{
		Cause: "runtime_error",
		Err:   errors.New("infra failure"),
	}}
	resetHandler := &mockFailedResetHandler{}
	client := &mockClient{items: []projects.Item{item}}
	poller := NewPoller(client, r, NewState(), testConfig()).
		WithFailedResetHandler(resetHandler)

	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	assert.Equal(t, []string{"owner/repo#3"}, resetHandler.snapshot(),
		"ResetOnFailed must be called once for PolicyClassInfra cause")
}

// TestRunItem_GenericError_CallsResetOnFailed verifies that when Run returns a
// plain error without RunFailedError, ResetOnFailed IS called (fail-safe default).
func TestRunItem_GenericError_CallsResetOnFailed(t *testing.T) {
	item := projects.Item{
		ID:            "item-generic",
		URL:           "https://github.com/owner/repo/issues/4",
		NameWithOwner: "owner/repo",
		Number:        4,
		Title:         "task",
	}
	r := &mockRunner{err: errors.New("unexpected generic error")}
	resetHandler := &mockFailedResetHandler{}
	client := &mockClient{items: []projects.Item{item}}
	poller := NewPoller(client, r, NewState(), testConfig()).
		WithFailedResetHandler(resetHandler)

	require.NoError(t, poller.poll(context.Background()))
	poller.wg.Wait()

	assert.Equal(t, []string{"owner/repo#4"}, resetHandler.snapshot(),
		"ResetOnFailed must be called for plain errors (fail-safe)")
}

// TestPoller_ShutdownDrain verifies that cancelling ctx while runners are
// in-flight causes poller.wg.Wait() to return once all goroutines complete.
func TestPoller_ShutdownDrain(t *testing.T) {
	dispatched := make(chan string, 10)
	blockCh := make(chan struct{})

	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "task-1"},
			{ID: "item2", URL: "https://github.com/owner/repo/issues/2", Title: "task-2"},
		},
	}
	r := &blockingRunner{dispatched: dispatched, blockCh: blockCh}
	state := NewState()
	cfg := testConfig()
	cfg.Set("symphony.max_concurrent_runs", 3)
	poller := NewPoller(client, r, state, cfg)

	ctx, cancel := context.WithCancel(context.Background())

	require.NoError(t, poller.poll(ctx))

	// Wait for both runners to start.
	for i := 0; i < 2; i++ {
		select {
		case <-dispatched:
		case <-time.After(2 * time.Second):
			t.Fatalf("runner %d did not start", i+1)
		}
	}
	assert.Equal(t, 2, state.Len(), "both items should be in-flight")

	// Cancel context while goroutines are blocked.
	cancel()

	// Release goroutines and wait for cleanup.
	close(blockCh)
	done := make(chan struct{})
	go func() {
		poller.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("wg.Wait() timed out: goroutine or Release leaked")
	}
	assert.Equal(t, 0, state.Len(), "all items must be released after drain")
}

// TestPoller_MaxConcurrentRuns_One_BackwardCompat verifies that setting
// MaxConcurrentRuns=1 produces exactly the same behaviour as the legacy
// Decision Log 20 hardcoded limit: only one item in-flight at a time.
func TestPoller_MaxConcurrentRuns_One_BackwardCompat(t *testing.T) {
	dispatched := make(chan string, 10)
	blockCh := make(chan struct{})

	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "task-1"},
			{ID: "item2", URL: "https://github.com/owner/repo/issues/2", Title: "task-2"},
		},
	}
	r := &blockingRunner{dispatched: dispatched, blockCh: blockCh}
	state := NewState()
	cfg := testConfig() // single-run limit
	poller := NewPoller(client, r, state, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, poller.poll(ctx))

	select {
	case id := <-dispatched:
		assert.Equal(t, "item1", id)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for item dispatch")
	}

	// Second item must NOT be dispatched while the first is still running.
	select {
	case id := <-dispatched:
		t.Fatalf("second item %s dispatched while first still running (MaxConcurrentRuns=1)", id)
	case <-time.After(200 * time.Millisecond):
		// expected
	}

	close(blockCh)
}

// ---- Rollback and FailedReset integration tests (#533) ----

// fakeFailedResetHandler records ResetOnFailed calls.
type fakeFailedResetHandler struct {
	mu    sync.Mutex
	calls []string // "nameWithOwner#number"
	err   error
}

func (f *fakeFailedResetHandler) ResetOnFailed(_ context.Context, nameWithOwner string, issueNumber int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("%s#%d", nameWithOwner, issueNumber))
	return f.err
}

// blockingAfterFirstRunner runs once (returning runErr or nil), then blocks
// on blockCh for subsequent calls. This prevents re-dispatch during the
// short test window while still allowing the first run to complete.
type blockingAfterFirstRunner struct {
	runErr  error
	blockCh chan struct{}
	ran     bool
	mu      sync.Mutex
}

func newBlockingAfterFirstRunner(runErr error) *blockingAfterFirstRunner {
	return &blockingAfterFirstRunner{runErr: runErr, blockCh: make(chan struct{})}
}

func (r *blockingAfterFirstRunner) Run(ctx context.Context, _ projects.Item, _ runner.RunOptions) error {
	r.mu.Lock()
	first := !r.ran
	r.ran = true
	r.mu.Unlock()
	if first {
		return r.runErr
	}
	// Subsequent calls block until context is cancelled.
	<-ctx.Done()
	return ctx.Err()
}

// TestPoller_runItem_RolledBackToBacklog verifies that when the runner returns
// ErrRolledBackToBacklog, the poller flips the item to Backlog (not Failed)
// and does NOT call the failed reset handler.
func TestPoller_runItem_RolledBackToBacklog(t *testing.T) {
	item := projects.Item{
		ID:             "item1",
		NameWithOwner:  "owner/repo",
		Number:         42,
		Title:          "feat: no marker",
		StatusOptionID: config.StatusReady,
	}
	client := &mockClient{items: []projects.Item{item}}
	r := newBlockingAfterFirstRunner(runner.ErrRolledBackToBacklog)
	resetHandler := &fakeFailedResetHandler{}

	state := NewState()
	cfg := testConfig()
	poller := NewPoller(client, r, state, cfg).
		WithFailedResetHandler(resetHandler)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = poller.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-done

	assert.Empty(t, resetHandler.calls, "FailedResetHandler must NOT be called for rollback")
	// First two updates: InProgress (setup) then Backlog (rollback).
	require.GreaterOrEqual(t, len(client.updateHistory), 2)
	assert.Equal(t, config.StatusInProgress, client.updateHistory[0].optionID)
	assert.Equal(t, config.StatusBacklog, client.updateHistory[1].optionID)
}

// TestPoller_runItem_FailedCallsResetHandler verifies that when the runner
// returns a non-rollback error, the item is set to Failed AND the
// FailedResetHandler is called.
func TestPoller_runItem_FailedCallsResetHandler(t *testing.T) {
	item := projects.Item{
		ID:             "item1",
		NameWithOwner:  "owner/repo",
		Number:         42,
		Title:          "feat: claude fails",
		StatusOptionID: config.StatusReady,
	}
	client := &mockClient{items: []projects.Item{item}}
	r := newBlockingAfterFirstRunner(errors.New("claude crashed"))
	resetHandler := &fakeFailedResetHandler{}

	state := NewState()
	cfg := testConfig()
	poller := NewPoller(client, r, state, cfg).
		WithFailedResetHandler(resetHandler)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = poller.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-done

	assert.Len(t, resetHandler.calls, 1, "FailedResetHandler must be called once")
	assert.Contains(t, resetHandler.calls[0], "owner/repo#42")
	require.GreaterOrEqual(t, len(client.updateHistory), 2)
	assert.Equal(t, config.StatusInProgress, client.updateHistory[0].optionID)
	assert.Equal(t, config.StatusFailed, client.updateHistory[1].optionID)
}

// TestPoller_runItem_SuccessDoesNotCallResetHandler verifies that a successful
// run does NOT call the FailedResetHandler.
func TestPoller_runItem_SuccessDoesNotCallResetHandler(t *testing.T) {
	item := projects.Item{
		ID:             "item1",
		NameWithOwner:  "owner/repo",
		Number:         42,
		Title:          "feat: success",
		StatusOptionID: config.StatusReady,
	}
	client := &mockClient{items: []projects.Item{item}}
	r := newBlockingAfterFirstRunner(nil) // nil = success
	resetHandler := &fakeFailedResetHandler{}

	state := NewState()
	cfg := testConfig()
	poller := NewPoller(client, r, state, cfg).
		WithFailedResetHandler(resetHandler)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = poller.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-done

	assert.Empty(t, resetHandler.calls, "FailedResetHandler must NOT be called on success")
	require.GreaterOrEqual(t, len(client.updateHistory), 2)
	assert.Equal(t, config.StatusInProgress, client.updateHistory[0].optionID)
	assert.Equal(t, config.StatusInReview, client.updateHistory[1].optionID)
}
