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

	"symphony/internal/detectionevent"
	"symphony/internal/metrics"
	"symphony/internal/projects"
)

// funcSink is a MentionSink that delegates to a function. Useful for
// test-local sink behaviour (blocking, counting, etc.).
type funcSink struct {
	handle func(ctx context.Context, ev MentionEvent) error
}

func (f *funcSink) Handle(ctx context.Context, ev MentionEvent) error {
	return f.handle(ctx, ev)
}

// TestPoller_WorkerPool_CrossRepoParallelDispatch verifies that mention events
// from different repositories run concurrently (cross-repo parallelism). With
// pool size >= 2 and two events that each block until released, both goroutines
// must be inflight before either finishes.
func TestPoller_WorkerPool_CrossRepoParallelDispatch(t *testing.T) {
	t1 := ThreadKey{NameWithOwner: "owner/repo1", Number: 1}
	t2 := ThreadKey{NameWithOwner: "owner/repo2", Number: 2}

	pc := botProjectClient(backlogItem(t1), backlogItem(t2))

	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo1", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e1"`,
		Comments: []Comment{{
			ID:        100,
			Body:      "@symphony\nhello",
			IssueURL:  issueAPIURL(t1),
			CreatedAt: time.Now(),
			User:      &CommentUser{Login: "alice"},
		}},
	})
	commenter.queue("owner/repo2", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e2"`,
		Comments: []Comment{{
			ID:        200,
			Body:      "@symphony\nhello",
			IssueURL:  issueAPIURL(t2),
			CreatedAt: time.Now(),
			User:      &CommentUser{Login: "alice"},
		}},
	})

	started := make(chan struct{}, 2)
	unblock := make(chan struct{})

	sink := &funcSink{func(ctx context.Context, ev MentionEvent) error {
		started <- struct{}{} // signal: this Handle is now running
		<-unblock             // wait until the test releases all
		return nil
	}}

	repos := newMemRepoStore()
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 3) // pool large enough for 2 concurrent events

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)

	tickDone := make(chan error, 1)
	go func() {
		tickDone <- p.tick(context.Background())
	}()

	// Expect both handles to start before either finishes.
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	got := 0
	for got < 2 {
		select {
		case <-started:
			got++
		case <-timer.C:
			t.Fatal("timed out: both handles did not start in parallel within 2s")
		}
	}

	// Both are running concurrently — now release.
	close(unblock)

	select {
	case err := <-tickDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("tick did not complete after releasing handles")
	}
}

// TestPoller_WorkerPool_CursorAdvancesAfterHandles verifies that the repo cursor
// is NOT advanced while a Handle is still in-flight, and IS advanced once tick
// returns (after tickWg.Wait() inside tick). This enforces the at-least-once
// delivery invariant: a failed Handle cannot lose a comment because the cursor
// advance waits for completion.
func TestPoller_WorkerPool_CursorAdvancesAfterHandles(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pc := botProjectClient(backlogItem(thread))

	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e1"`,
		Comments: []Comment{{
			ID:        100,
			Body:      "@symphony\nhello",
			IssueURL:  issueAPIURL(thread),
			CreatedAt: time.Now(),
			User:      &CommentUser{Login: "alice"},
		}},
	})

	repos := newMemRepoStore()

	sink := &funcSink{func(ctx context.Context, ev MentionEvent) error {
		// While Handle is executing, the cursor must not yet be advanced.
		c, _, err := repos.Get(ctx, "owner/repo")
		if err != nil {
			t.Errorf("repos.Get inside Handle: %v", err)
			return nil
		}
		// cursor.LastSeenCommentID should still be 0 (not advanced yet)
		if c.LastSeenCommentID != 0 {
			t.Errorf("cursor advanced before Handle completed: got LastSeenCommentID=%d, want 0", c.LastSeenCommentID)
		}
		return nil
	}}

	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 3)

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	// After tick: cursor must be advanced to the highest fetched comment ID.
	c, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(100), c.LastSeenCommentID, "cursor must be advanced after tick completes")
}

// TestPoller_WorkerPool_BoundedConcurrency verifies that with pool size N only
// N Handle calls run simultaneously. A sink that blocks on a channel allows us
// to observe the maximum parallelism achieved.
func TestPoller_WorkerPool_BoundedConcurrency(t *testing.T) {
	t1 := ThreadKey{NameWithOwner: "owner/alpha", Number: 1}
	t2 := ThreadKey{NameWithOwner: "owner/beta", Number: 2}

	pc := botProjectClient(backlogItem(t1), backlogItem(t2))

	commenter := newFakeRepoCommenter()
	commenter.queue("owner/alpha", FetchResult{
		StatusCode: 200,
		Comments: []Comment{{
			ID:        10,
			Body:      "@symphony\nhello",
			IssueURL:  issueAPIURL(t1),
			CreatedAt: time.Now(),
			User:      &CommentUser{Login: "alice"},
		}},
	})
	commenter.queue("owner/beta", FetchResult{
		StatusCode: 200,
		Comments: []Comment{{
			ID:        20,
			Body:      "@symphony\nhello",
			IssueURL:  issueAPIURL(t2),
			CreatedAt: time.Now(),
			User:      &CommentUser{Login: "alice"},
		}},
	})

	var mu sync.Mutex
	var maxConcurrent, current int
	unblock := make(chan struct{})

	sink := &funcSink{func(ctx context.Context, ev MentionEvent) error {
		mu.Lock()
		current++
		if current > maxConcurrent {
			maxConcurrent = current
		}
		mu.Unlock()

		<-unblock // block until released

		mu.Lock()
		current--
		mu.Unlock()
		return nil
	}}

	repos := newMemRepoStore()
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 1) // only 1 concurrent Handle at a time

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)

	tickDone := make(chan error, 1)
	go func() {
		tickDone <- p.tick(context.Background())
	}()

	// Release handles one by one (unbuffered unblock means sequential release).
	// tick() is blocked waiting for semaphore after the first goroutine starts.
	// Release the first, wait a moment, then close to release the rest.
	unblock <- struct{}{} // release first Handle
	time.Sleep(20 * time.Millisecond)
	close(unblock) // release remaining

	select {
	case err := <-tickDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("tick did not complete")
	}

	assert.Equal(t, 1, maxConcurrent, "with pool size 1, at most 1 Handle should run at the same time")
}

// TestPoller_WorkerPool_PoolFullBuffersInQueue verifies that when more events
// are submitted than worker count, every event is still handled (none dropped).
// Surplus events queue up in the internal channel buffer rather than blocking
// the detection loop — see TestPoller_WorkerPool_DetectionLoopDoesNotBlock for
// that specific property.
func TestPoller_WorkerPool_PoolFullBuffersInQueue(t *testing.T) {
	// 3 events, pool size 2 — the 3rd waits in the queue until a worker frees.
	threads := []ThreadKey{
		{NameWithOwner: "owner/repo", Number: 1},
		{NameWithOwner: "owner/repo", Number: 2},
		{NameWithOwner: "owner/repo", Number: 3},
	}
	items := make([]projects.Item, len(threads))
	comments := make([]Comment, len(threads))
	for i, th := range threads {
		items[i] = backlogItem(th)
		comments[i] = Comment{
			ID:        int64(100 + i),
			Body:      "@symphony\nhello",
			IssueURL:  issueAPIURL(th),
			CreatedAt: time.Now(),
			User:      &CommentUser{Login: "alice"},
		}
	}

	pc := botProjectClient(items...)
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		Comments:   comments,
	})

	var handled atomic.Int32
	unblock := make(chan struct{})

	sink := &funcSink{func(ctx context.Context, ev MentionEvent) error {
		<-unblock
		handled.Add(1)
		return nil
	}}

	repos := newMemRepoStore()
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 2) // 2 workers, but 3 events

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)

	tickDone := make(chan error, 1)
	go func() {
		tickDone <- p.tick(context.Background())
	}()

	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, int32(0), handled.Load(), "no handles should have completed before unblock")

	close(unblock) // release all

	select {
	case err := <-tickDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("tick did not complete after releasing pool")
	}

	assert.Equal(t, int32(3), handled.Load(), "all 3 events must be handled (none dropped)")
}

// TestPoller_WorkerPool_DetectionLoopDoesNotBlock verifies the core #408
// property: when every worker is busy, submitHandle still returns without
// blocking the caller (the queue absorbs the surplus). This is the structural
// guarantee that long Claude runs cannot stall comment-fetching for other
// repositories.
func TestPoller_WorkerPool_DetectionLoopDoesNotBlock(t *testing.T) {
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 1) // one worker — easy to saturate

	unblock := make(chan struct{})
	sink := &funcSink{func(ctx context.Context, ev MentionEvent) error {
		<-unblock
		return nil
	}}

	p := NewPoller(&fakeProjectClient{}, cfg)
	p.sink = sink
	p.initWorkerPool()

	// Saturate the single worker, then enqueue many extra events. With the
	// pre-#408 semaphore design every submit beyond the first would block;
	// here they all return immediately because the queue has headroom.
	ctx := context.Background()
	var tickWg sync.WaitGroup
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 10; i++ {
			ev := MentionEvent{
				Thread:    thread,
				Source:    thread,
				CommentID: int64(100 + i),
			}
			if !p.submitHandle(ctx, ev, &tickWg) {
				t.Errorf("submitHandle returned false at i=%d", i)
				return
			}
		}
	}()

	select {
	case <-done:
		// All 10 submits completed without blocking — exactly the property #408 fixes.
	case <-time.After(500 * time.Millisecond):
		t.Fatal("submitHandle blocked the detection loop while workers were saturated")
	}

	close(unblock)
	tickWg.Wait()
}

// TestPoller_WorkerPool_DefaultMaxConcurrentRuns verifies that the default
// BotMaxConcurrentRuns (3) is used when the field is zero.
func TestPoller_WorkerPool_DefaultMaxConcurrentRuns(t *testing.T) {
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 0) // should fall back to default 3

	p := NewPoller(&fakeProjectClient{}, cfg)
	p.initWorkerPool()

	assert.Equal(t, 3, p.workerCount, "default worker count should be 3")
}

// TestPoller_WorkerPool_ConfigurableMaxConcurrentRuns verifies that
// BotMaxConcurrentRuns is respected when set explicitly.
func TestPoller_WorkerPool_ConfigurableMaxConcurrentRuns(t *testing.T) {
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 5)

	p := NewPoller(&fakeProjectClient{}, cfg)
	p.initWorkerPool()

	assert.Equal(t, 5, p.workerCount, "worker count should match BotMaxConcurrentRuns")
}

// fakeDetectionStore is a test-local stub for the detectionevent store interface.
// It counts calls to UpdateDetectionEventCompleted and captures (kind, externalID)
// arguments so tests can verify that RecordCompleted fires correctly (#432, #450).
type fakeDetectionStore struct {
	completedCalls atomic.Int32
	startedKinds   []string
	completedKinds []string
	mu             sync.Mutex
}

func (f *fakeDetectionStore) InsertDetectionEvent(_ context.Context, _ metrics.DetectionEventInsert) error {
	return nil
}

func (f *fakeDetectionStore) UpdateDetectionEventStarted(_ context.Context, kind, _ string) error {
	f.mu.Lock()
	f.startedKinds = append(f.startedKinds, kind)
	f.mu.Unlock()
	return nil
}

func (f *fakeDetectionStore) UpdateDetectionEventCompleted(_ context.Context, kind, _ string) error {
	f.completedCalls.Add(1)
	f.mu.Lock()
	f.completedKinds = append(f.completedKinds, kind)
	f.mu.Unlock()
	return nil
}

func (f *fakeDetectionStore) UpdateDetectionEventSkipReason(_ context.Context, _, _, _ string) error {
	return nil
}

// TestPoller_RunWorkItem_RecordCompleted_DeferredOnPanic verifies that
// RecordCompleted is called via defer even when sink.Handle panics, ensuring
// completed_at is always recorded in the detection log (#432).
func TestPoller_RunWorkItem_RecordCompleted_DeferredOnPanic(t *testing.T) {
	store := &fakeDetectionStore{}
	rec := detectionevent.NewRecorder(store)

	p := NewPoller(&fakeProjectClient{}, botTestConfig())
	p.WithDetectionRecorder(rec)
	p.sink = &funcSink{func(_ context.Context, _ MentionEvent) error {
		panic("simulated sink panic (#432)")
	}}

	var tickWg sync.WaitGroup
	tickWg.Add(1)
	p.inFlightWg.Add(1)

	work := workItem{
		ctx:    context.Background(),
		ev:     MentionEvent{CommentID: 42, Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}},
		tickWg: &tickWg,
	}

	// runWorkItem panics — recover so the test goroutine doesn't crash.
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		p.runWorkItem(work)
	}()
	<-done

	assert.Equal(t, int32(1), store.completedCalls.Load(),
		"RecordCompleted must be called via defer even when sink.Handle panics")
}

// TestPoller_RunWorkItem_SyntheticKind verifies that when a MentionEvent
// carries DetectionKind="synthetic" and DetectionExternalID, runWorkItem passes
// those values to RecordStarted/RecordCompleted instead of using "issue_comment"
// and CommentID (#450).
func TestPoller_RunWorkItem_SyntheticKind(t *testing.T) {
	store := &fakeDetectionStore{}
	rec := detectionevent.NewRecorder(store)

	p := NewPoller(&fakeProjectClient{}, botTestConfig())
	p.WithDetectionRecorder(rec)
	p.sink = &funcSink{func(_ context.Context, _ MentionEvent) error { return nil }}

	var tickWg sync.WaitGroup
	tickWg.Add(1)
	p.inFlightWg.Add(1)

	work := workItem{
		ctx: context.Background(),
		ev: MentionEvent{
			CommentID:           0, // synthetic has no real comment id
			Thread:              ThreadKey{NameWithOwner: "owner/repo", Number: 1},
			DetectionKind:       "synthetic",
			DetectionExternalID: "synthetic-owner_repo_1-99999",
		},
		tickWg: &tickWg,
	}

	p.runWorkItem(work)

	require.Len(t, store.startedKinds, 1)
	assert.Equal(t, "synthetic", store.startedKinds[0], "RecordStarted must use kind='synthetic'")
	require.Len(t, store.completedKinds, 1)
	assert.Equal(t, "synthetic", store.completedKinds[0], "RecordCompleted must use kind='synthetic'")
}

// TestPoller_RunWorkItem_DefaultKind verifies that a MentionEvent without
// DetectionKind still uses "issue_comment" as the kind (#450 backward-compat).
func TestPoller_RunWorkItem_DefaultKind(t *testing.T) {
	store := &fakeDetectionStore{}
	rec := detectionevent.NewRecorder(store)

	p := NewPoller(&fakeProjectClient{}, botTestConfig())
	p.WithDetectionRecorder(rec)
	p.sink = &funcSink{func(_ context.Context, _ MentionEvent) error { return nil }}

	var tickWg sync.WaitGroup
	tickWg.Add(1)
	p.inFlightWg.Add(1)

	work := workItem{
		ctx: context.Background(),
		ev: MentionEvent{
			CommentID: 100,
			Thread:    ThreadKey{NameWithOwner: "owner/repo", Number: 1},
			// DetectionKind and DetectionExternalID not set — legacy path.
		},
		tickWg: &tickWg,
	}

	p.runWorkItem(work)

	require.Len(t, store.startedKinds, 1)
	assert.Equal(t, "issue_comment", store.startedKinds[0], "legacy event must default to 'issue_comment'")
	require.Len(t, store.completedKinds, 1)
	assert.Equal(t, "issue_comment", store.completedKinds[0], "legacy event must default to 'issue_comment'")
}

// TestPoller_SubmitHandle_ReactsBeforeEnqueue verifies the core #501 fix:
// when the worker pool is fully saturated, submitHandle still fires
// AddMentionReaction immediately — before the worker ever dequeues the event.
// This ensures users see 👀 even when all bot.max_concurrent_runs slots are busy.
func TestPoller_SubmitHandle_ReactsBeforeEnqueue(t *testing.T) {
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 1) // single worker — easy to saturate

	// workerStarted is closed once the single worker has started its first
	// Handle, proving the pool is saturated and the second event is in queue.
	workerStarted := make(chan struct{})
	var workerOnce sync.Once
	// unblockWorker releases all blocked Handles so the pool can drain.
	unblockWorker := make(chan struct{})

	sink := &funcSink{func(ctx context.Context, ev MentionEvent) error {
		workerOnce.Do(func() { close(workerStarted) })
		<-unblockWorker
		return nil
	}}

	reactor := &fakeReactor{}

	p := NewPoller(&fakeProjectClient{}, cfg)
	p.sink = sink
	p.WithReactor(reactor)
	p.initWorkerPool()

	ctx := context.Background()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}

	var tickWg sync.WaitGroup

	// Saturate the single worker with the first event.
	ev1 := MentionEvent{Thread: thread, Source: thread, CommentID: 101}
	require.True(t, p.submitHandle(ctx, ev1, &tickWg))

	// Wait until the worker is actually running (pool is now full).
	select {
	case <-workerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first Handle did not start within 2s")
	}

	// Submit the second event while the worker is still busy.
	ev2 := MentionEvent{Thread: thread, Source: thread, CommentID: 202}
	require.True(t, p.submitHandle(ctx, ev2, &tickWg))

	// The reaction for ev2 must arrive quickly — well before the worker
	// drains the queue. Poll with a short deadline.
	deadline := time.After(500 * time.Millisecond)
	for len(reactor.snapshot()) < 2 {
		select {
		case <-deadline:
			t.Fatalf("pre-enqueue reaction did not fire within 500ms while pool was saturated; got %d reaction(s), want 2", len(reactor.snapshot()))
		case <-time.After(5 * time.Millisecond):
		}
	}

	// Both events should have triggered a reaction (ev1 when pool was free,
	// ev2 while pool was saturated).
	snaps := reactor.snapshot()
	assert.Len(t, snaps, 2, "both submitHandle calls must fire AddMentionReaction")
	commentIDs := make(map[int64]bool)
	for _, s := range snaps {
		commentIDs[s.CommentID] = true
	}
	assert.True(t, commentIDs[101], "ev1 (commentID=101) reaction must fire")
	assert.True(t, commentIDs[202], "ev2 (commentID=202) reaction must fire even when pool is saturated")

	// Release the worker so the test can drain cleanly.
	close(unblockWorker)
	tickWg.Wait()
}

// TestPoller_SubmitHandle_NoReactorNoPanic verifies that submitHandle
// behaves correctly (no panic, returns true) when no reactor is wired (#501
// backward-compat: legacy tests and configurations without a reactor).
func TestPoller_SubmitHandle_NoReactorNoPanic(t *testing.T) {
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 1)

	unblock := make(chan struct{})
	sink := &funcSink{func(_ context.Context, _ MentionEvent) error {
		<-unblock
		return nil
	}}

	p := NewPoller(&fakeProjectClient{}, cfg)
	p.sink = sink
	// No WithReactor call — reactor is nil.
	p.initWorkerPool()

	ctx := context.Background()
	var tickWg sync.WaitGroup
	ev := MentionEvent{Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}, CommentID: 1}
	require.True(t, p.submitHandle(ctx, ev, &tickWg), "submitHandle must return true without a reactor")

	close(unblock)
	tickWg.Wait()
}

// TestPoller_SubmitHandle_ReactorError verifies that a reaction failure does
// not affect submitHandle's return value or the worker pool behaviour (#501:
// errors are swallowed, same policy as Dispatcher.tryReact).
func TestPoller_SubmitHandle_ReactorError(t *testing.T) {
	cfg := botTestConfig()
	cfg.Set("bot.max_concurrent_runs", 1)

	unblock := make(chan struct{})
	sink := &funcSink{func(_ context.Context, _ MentionEvent) error {
		<-unblock
		return nil
	}}

	reactor := &fakeReactor{err: errors.New("reaction API 503")}

	p := NewPoller(&fakeProjectClient{}, cfg)
	p.sink = sink
	p.WithReactor(reactor)
	p.initWorkerPool()

	ctx := context.Background()
	var tickWg sync.WaitGroup
	ev := MentionEvent{Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}, CommentID: 1}
	require.True(t, p.submitHandle(ctx, ev, &tickWg), "submitHandle must return true even when reactor errors")

	close(unblock)
	tickWg.Wait()

	// The reactor is invoked in a fire-and-forget goroutine that tickWg does
	// not track, so poll until it lands. Same pattern as the saturated-pool
	// test above.
	deadline := time.After(500 * time.Millisecond)
	for len(reactor.snapshot()) < 1 {
		select {
		case <-deadline:
			t.Fatalf("pre-enqueue reaction did not fire within 500ms; got 0 reaction(s), want 1")
		case <-time.After(5 * time.Millisecond):
		}
	}

	// The reactor was called (and returned an error), but we confirm it was
	// called at all — proving the error path is exercised.
	assert.Len(t, reactor.snapshot(), 1, "reactor.AddMentionReaction must be called once despite error")
}
