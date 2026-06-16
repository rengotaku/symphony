package pool

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// recordingSpawner is the Spawner used by DispatchWithFallback tests. It
// hands out fakeProcess instances and records every Spawn invocation so
// tests can assert on warm count + ordering.
type recordingSpawner struct {
	mu sync.Mutex
	// procs is the list of processes minted so far. Test inspects
	// procs[len-1] to manipulate the "current" pool's process.
	procs []*fakeProcess
	// nextOverride, when non-nil, is consulted to customise procs[i].
	nextOverride func(idx int, fp *fakeProcess)
	// spawnDelay, when > 0, delays each Spawn so async-warm timing is
	// observable from the test.
	spawnDelay time.Duration
	// spawned counts the total number of Spawn calls (test assertion).
	spawned atomic.Int64
}

func newRecordingSpawner() *recordingSpawner {
	return &recordingSpawner{}
}

func (s *recordingSpawner) Spawn(_ context.Context, _ Key, _ SpawnHints) (Process, error) {
	if s.spawnDelay > 0 {
		time.Sleep(s.spawnDelay)
	}
	fp := newFakeProcess()
	s.mu.Lock()
	idx := len(s.procs)
	s.procs = append(s.procs, fp)
	override := s.nextOverride
	s.mu.Unlock()
	if override != nil {
		override(idx, fp)
	}
	s.spawned.Add(1)
	return fp, nil
}

func (s *recordingSpawner) current() *fakeProcess {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.procs) == 0 {
		return nil
	}
	return s.procs[len(s.procs)-1]
}

func (s *recordingSpawner) spawnCount() int64 { return s.spawned.Load() }

// newTestManager builds a Manager wired to a recordingSpawner with
// tunables that keep tests fast and deterministic.
func newTestManager(t *testing.T) (*Manager, *recordingSpawner) {
	t.Helper()
	sp := newRecordingSpawner()
	m := NewManager(ManagerConfig{
		IdleTimeout:       1 * time.Hour, // disable sweeper
		MaxSize:           8,
		DrainTimeout:      200 * time.Millisecond,
		ShutdownGrace:     200 * time.Millisecond,
		QueueCap:          4,
		IdleSweepInterval: 1 * time.Hour,
	}, sp)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()
		m.Close(ctx)
	})
	return m, sp
}

func qaKey(issue int) Key {
	return Key{Owner: "o", Repo: "r", IssueNumber: issue, Phase: PhaseQA}
}

func reviewKey(issue int) Key {
	return Key{Owner: "o", Repo: "r", IssueNumber: issue, Phase: PhaseReview}
}

// TestDispatch_PoolAlivePath — happy path: pool is healthy, the prompt
// is served by the pool's worker, no fallback fired, no breaker touched.
func TestDispatch_PoolAlivePath(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(1)

	fallbackCalled := atomic.Bool{}
	fallback := func(_ context.Context, _ Key, _ string) (Result, error) {
		fallbackCalled.Store(true)
		return Result{}, errors.New("fallback must not be called")
	}

	hookSuccess := atomic.Bool{}
	hookFailure := atomic.Bool{}
	hooks := DispatchHooks{
		OnFallbackSuccess: func() { hookSuccess.Store(true) },
		OnFallbackFailure: func() { hookFailure.Store(true) },
	}

	res, src, err := m.DispatchWithFallback(context.Background(), key, "hello", fallback, hooks)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if src != DispatchSourcePool {
		t.Errorf("source = %v, want pool", src)
	}
	if res.AssistantText != "ok:hello" {
		t.Errorf("AssistantText = %q, want %q", res.AssistantText, "ok:hello")
	}
	if fallbackCalled.Load() {
		t.Errorf("fallback fired on healthy pool")
	}
	if hookSuccess.Load() || hookFailure.Load() {
		t.Errorf("fallback hooks fired on pool path")
	}
	if got := sp.spawnCount(); got != 1 {
		t.Errorf("spawn count = %d, want 1 (initial warm)", got)
	}
}

// TestDispatch_DeadPoolFallback — the simulated PoC #233 scenario: the
// pool's process is dead at dispatch time. The fallback is invoked, the
// result is returned to the caller, async-warm respawns a fresh pool,
// and OnFallbackSuccess hook fires (so the dispatcher can commit
// MentionStore.MarkResponded).
func TestDispatch_DeadPoolFallback(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(2)

	// Pre-warm a pool, then kill the underlying process to simulate
	// SIGKILL or claude crash.
	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	sp.current().alive.Store(false)

	fallbackCalls := atomic.Int64{}
	fallback := func(_ context.Context, k Key, prompt string) (Result, error) {
		fallbackCalls.Add(1)
		if k != key {
			t.Errorf("fallback got key %s, want %s", k, key)
		}
		return Result{AssistantText: "fallback:" + prompt}, nil
	}

	hookSuccess := atomic.Int64{}
	hookFailure := atomic.Int64{}
	hooks := DispatchHooks{
		OnFallbackSuccess: func() { hookSuccess.Add(1) },
		OnFallbackFailure: func() { hookFailure.Add(1) },
	}

	res, src, err := m.DispatchWithFallback(context.Background(), key, "ping", fallback, hooks)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if src != DispatchSourceFallback {
		t.Errorf("source = %v, want fallback", src)
	}
	if res.AssistantText != "fallback:ping" {
		t.Errorf("AssistantText = %q, want %q", res.AssistantText, "fallback:ping")
	}
	if got := fallbackCalls.Load(); got != 1 {
		t.Errorf("fallback called %d times, want 1", got)
	}
	if hookSuccess.Load() != 1 {
		t.Errorf("OnFallbackSuccess fired %d times, want 1", hookSuccess.Load())
	}
	if hookFailure.Load() != 0 {
		t.Errorf("OnFallbackFailure fired %d times, want 0", hookFailure.Load())
	}

	// Async warm: a fresh Process must have been spawned for this key.
	// Poll up to 1s to absorb scheduling jitter.
	if !waitFor(1*time.Second, func() bool { return sp.spawnCount() >= 2 }) {
		t.Errorf("expected async warm spawn (count=%d, want >= 2)", sp.spawnCount())
	}
}

// TestDispatch_FallbackFailureRecordedOnHookAndBreaker — the fallback
// itself returns an error. OnFallbackFailure must fire AND the breaker
// (when supplied) must observe RecordFailure.
func TestDispatch_FallbackFailureRecordedOnHookAndBreaker(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(3)

	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	sp.current().alive.Store(false)

	breaker := NewBreaker(BreakerConfig{FailureThreshold: 99}) // never trips during this test
	hookFailure := atomic.Int64{}
	hooks := DispatchHooks{
		Breaker:           breaker,
		OnFallbackFailure: func() { hookFailure.Add(1) },
	}

	fallback := func(_ context.Context, _ Key, _ string) (Result, error) {
		return Result{}, errors.New("on-demand resume failed")
	}

	_, src, err := m.DispatchWithFallback(context.Background(), key, "x", fallback, hooks)
	if err == nil {
		t.Fatalf("expected fallback error, got nil")
	}
	if src != DispatchSourceFallback {
		t.Errorf("source = %v, want fallback", src)
	}
	if hookFailure.Load() != 1 {
		t.Errorf("OnFallbackFailure fired %d times, want 1", hookFailure.Load())
	}

	// Two more failures, each requiring us to kill the async-warmed
	// replacement so the dispatch keeps hitting the fallback path.
	for i := 0; i < 2; i++ {
		if !waitFor(1*time.Second, func() bool { return int64(i+2) <= sp.spawnCount() }) {
			t.Fatalf("iter %d: async warm didn't fire (count=%d)", i, sp.spawnCount())
		}
		sp.current().alive.Store(false)
		_, _, _ = m.DispatchWithFallback(context.Background(), key, "x", fallback, hooks)
	}
	if state := breaker.State(key); state != BreakerClosed {
		t.Errorf("breaker state = %v after 3 failures (threshold 99), want closed", state)
	}
	if hookFailure.Load() != 3 {
		t.Errorf("OnFallbackFailure total = %d, want 3", hookFailure.Load())
	}
}

// TestDispatch_BreakerOpenSkipsFallback — when the breaker is OPEN, the
// fallback must NOT be invoked. ErrBreakerOpen is returned so the
// dispatcher can surface a user-visible skip.
func TestDispatch_BreakerOpenSkipsFallback(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(4)

	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	sp.current().alive.Store(false)

	// Trip the breaker manually (threshold = 1 for fast OPEN).
	breaker := NewBreaker(BreakerConfig{FailureThreshold: 1, RecoveryTimeout: 1 * time.Hour})
	breaker.RecordFailure(key) // → OPEN

	fallbackCalls := atomic.Int64{}
	fallback := func(_ context.Context, _ Key, _ string) (Result, error) {
		fallbackCalls.Add(1)
		return Result{AssistantText: "should-not-run"}, nil
	}

	hookSuccess := atomic.Int64{}
	hookFailure := atomic.Int64{}
	hooks := DispatchHooks{
		Breaker:           breaker,
		OnFallbackSuccess: func() { hookSuccess.Add(1) },
		OnFallbackFailure: func() { hookFailure.Add(1) },
	}

	_, src, err := m.DispatchWithFallback(context.Background(), key, "x", fallback, hooks)
	if !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("err = %v, want ErrBreakerOpen", err)
	}
	if src != DispatchSourceFallback {
		t.Errorf("source = %v, want fallback (breaker open is a fallback-attempt outcome)", src)
	}
	if fallbackCalls.Load() != 0 {
		t.Errorf("fallback ran %d times despite OPEN breaker", fallbackCalls.Load())
	}
	if hookSuccess.Load() != 0 || hookFailure.Load() != 0 {
		t.Errorf("fallback hooks fired on OPEN-breaker skip (success=%d failure=%d)", hookSuccess.Load(), hookFailure.Load())
	}
}

// TestDispatch_FallbackSuccessRecordsBreakerSuccess — after a successful
// fallback, the breaker must observe RecordSuccess so a transient outage
// resets the failure counter.
func TestDispatch_FallbackSuccessRecordsBreakerSuccess(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(5)

	breaker := NewBreaker(BreakerConfig{FailureThreshold: 2})
	hooks := DispatchHooks{Breaker: breaker}

	// First, two failures to push counter to 1 (below threshold).
	fail := func(_ context.Context, _ Key, _ string) (Result, error) {
		return Result{}, errors.New("transient")
	}
	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	sp.current().alive.Store(false)
	if _, _, err := m.DispatchWithFallback(context.Background(), key, "x", fail, hooks); err == nil {
		t.Fatalf("expected fail err")
	}

	// Wait for async warm to land so the next dispatch can again kill it.
	if !waitFor(1*time.Second, func() bool { return sp.spawnCount() >= 2 }) {
		t.Fatalf("async warm didn't fire (count=%d)", sp.spawnCount())
	}
	sp.current().alive.Store(false)

	// Then a successful fallback resets the counter.
	ok := func(_ context.Context, _ Key, prompt string) (Result, error) {
		return Result{AssistantText: "ok:" + prompt}, nil
	}
	if _, _, err := m.DispatchWithFallback(context.Background(), key, "y", ok, hooks); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if state := breaker.State(key); state != BreakerClosed {
		t.Errorf("breaker state = %v after RecordSuccess, want closed", state)
	}

	// Now drive 2 fresh failures starting from counter=0; this should
	// trip the breaker exactly on the second failure.
	if !waitFor(1*time.Second, func() bool { return sp.spawnCount() >= 3 }) {
		t.Fatalf("async warm didn't fire (count=%d)", sp.spawnCount())
	}
	sp.current().alive.Store(false)
	_, _, _ = m.DispatchWithFallback(context.Background(), key, "x", fail, hooks)

	if !waitFor(1*time.Second, func() bool { return sp.spawnCount() >= 4 }) {
		t.Fatalf("async warm didn't fire (count=%d)", sp.spawnCount())
	}
	sp.current().alive.Store(false)
	_, _, _ = m.DispatchWithFallback(context.Background(), key, "x", fail, hooks)

	if state := breaker.State(key); state != BreakerOpen {
		t.Errorf("breaker state = %v after threshold-2 failures, want open", state)
	}
}

// TestDispatch_PoolDeathMidTurnRoutesToFallback — pool was Alive at
// dispatch entry but SendTurn returned ErrProcessDead (claude exited
// mid-turn). The Manager must transparently invoke the fallback and
// surface its result.
func TestDispatch_PoolDeathMidTurnRoutesToFallback(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(6)

	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	// Process is technically Alive() but SendTurn observes a stdin write
	// failure → ErrProcessDead. This is the most subtle path: the pool
	// only learns of death by *attempting* a turn.
	sp.current().respond = func(turn Turn) Result {
		return Result{Err: fmt.Errorf("write stdin: %w", ErrProcessDead)}
	}

	fallback := func(_ context.Context, _ Key, prompt string) (Result, error) {
		return Result{AssistantText: "fb:" + prompt}, nil
	}

	res, src, err := m.DispatchWithFallback(context.Background(), key, "p", fallback, DispatchHooks{})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if src != DispatchSourceFallback {
		t.Errorf("source = %v, want fallback (mid-turn death routes to fallback)", src)
	}
	if res.AssistantText != "fb:p" {
		t.Errorf("AssistantText = %q, want fb:p", res.AssistantText)
	}
	// Status should now be PoolStatusDead, and async warm should fire.
	if !waitFor(1*time.Second, func() bool { return sp.spawnCount() >= 2 }) {
		t.Errorf("expected async warm after mid-turn death (count=%d)", sp.spawnCount())
	}
}

// TestDispatch_PerKeyFallbackIsolation — phase=qa pool death must not
// affect phase=review on the same issue (or any other key). DoD #1
// requires phase=qa fallback NOT to drag phase=review pool down.
func TestDispatch_PerKeyFallbackIsolation(t *testing.T) {
	m, sp := newTestManager(t)
	kQA := qaKey(7)
	kReview := reviewKey(7)

	if err := m.GetOrWarm(context.Background(), kQA); err != nil {
		t.Fatalf("warm qa: %v", err)
	}
	qaProc := sp.current()
	if err := m.GetOrWarm(context.Background(), kReview); err != nil {
		t.Fatalf("warm review: %v", err)
	}
	// Kill qa only.
	qaProc.alive.Store(false)

	fallback := func(_ context.Context, _ Key, _ string) (Result, error) {
		return Result{AssistantText: "fb"}, nil
	}

	_, srcQA, err := m.DispatchWithFallback(context.Background(), kQA, "q", fallback, DispatchHooks{})
	if err != nil {
		t.Fatalf("dispatch qa: %v", err)
	}
	if srcQA != DispatchSourceFallback {
		t.Errorf("qa source = %v, want fallback", srcQA)
	}

	_, srcRev, err := m.DispatchWithFallback(context.Background(), kReview, "r", fallback, DispatchHooks{})
	if err != nil {
		t.Fatalf("dispatch review: %v", err)
	}
	if srcRev != DispatchSourcePool {
		t.Errorf("review source = %v, want pool (review pool is healthy)", srcRev)
	}
}

// TestDispatch_Auth401PoolFallback verifies that when the pool process returns
// a Result with IsAuth401=true (OAuth token expired inside the sandbox), the
// manager routes to the fallback path rather than returning the raw error text
// as AssistantText. An async-warm is also triggered so the next mention can
// use a freshly spawned pool (#280).
func TestDispatch_Auth401PoolFallback(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(10)

	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	// Make the pool process return a 401 auth error result.
	sp.current().respond = func(turn Turn) Result {
		return Result{
			AssistantText: "Failed to authenticate. API Error: 401 Invalid authentication credentials",
			Err:           fmt.Errorf("stream session: claude reported error (api_status=401)"),
			IsAuth401:     true,
		}
	}

	fallbackCalled := atomic.Int64{}
	fallback := func(_ context.Context, _ Key, prompt string) (Result, error) {
		fallbackCalled.Add(1)
		return Result{AssistantText: "fallback-after-401:" + prompt}, nil
	}

	hookSuccess := atomic.Int64{}
	hooks := DispatchHooks{
		OnFallbackSuccess: func() { hookSuccess.Add(1) },
	}

	res, src, err := m.DispatchWithFallback(context.Background(), key, "ping", fallback, hooks)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if src != DispatchSourceFallback {
		t.Errorf("source = %v, want fallback (401 must not use pool path)", src)
	}
	if res.AssistantText != "fallback-after-401:ping" {
		t.Errorf("AssistantText = %q, want fallback reply (not raw 401 error)", res.AssistantText)
	}
	if fallbackCalled.Load() != 1 {
		t.Errorf("fallback called %d times, want 1", fallbackCalled.Load())
	}
	if hookSuccess.Load() != 1 {
		t.Errorf("OnFallbackSuccess fired %d times, want 1", hookSuccess.Load())
	}
	// Async warm must have fired: the manager should respawn for this key.
	if !waitFor(1*time.Second, func() bool { return sp.spawnCount() >= 2 }) {
		t.Errorf("expected async warm after 401 fallback (spawn count=%d, want >=2)", sp.spawnCount())
	}
}

// TestDispatch_Auth401DoesNotPostRawText is a non-regression check: the
// AssistantText returned from DispatchWithFallback must be the fallback reply,
// not the raw "Failed to authenticate. API Error: ..." string.
func TestDispatch_Auth401DoesNotPostRawText(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(11)

	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	const rawErrText = "Failed to authenticate. API Error: 401 Invalid authentication credentials"
	sp.current().respond = func(_ Turn) Result {
		return Result{AssistantText: rawErrText, Err: errors.New("auth 401"), IsAuth401: true}
	}

	fallback := func(_ context.Context, _ Key, _ string) (Result, error) {
		return Result{AssistantText: "safe-fallback-reply"}, nil
	}

	res, _, err := m.DispatchWithFallback(context.Background(), key, "hi", fallback, DispatchHooks{})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if res.AssistantText == rawErrText {
		t.Errorf("AssistantText = raw 401 error text — must be blocked and replaced by fallback reply")
	}
	if res.AssistantText != "safe-fallback-reply" {
		t.Errorf("AssistantText = %q, want safe-fallback-reply", res.AssistantText)
	}
}

// TestDispatch_FallbackErrorStagePreserved verifies that the ErrorStage set
// by the FallbackFunc is propagated intact through runFallback so callers
// can distinguish which pipeline step failed without parsing error messages.
// See #363.
func TestDispatch_FallbackErrorStagePreserved(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(20)

	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	sp.current().alive.Store(false)

	fallback := func(_ context.Context, _ Key, _ string) (Result, error) {
		return Result{
			Err:        errors.New("worktree broken"),
			ErrorStage: ErrorStageWorktreeResolve,
		}, errors.New("worktree resolve: broken")
	}

	res, src, err := m.DispatchWithFallback(context.Background(), key, "p", fallback, DispatchHooks{})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if src != DispatchSourceFallback {
		t.Errorf("source = %v, want fallback", src)
	}
	if res.ErrorStage != ErrorStageWorktreeResolve {
		t.Errorf("ErrorStage = %q, want %q", res.ErrorStage, ErrorStageWorktreeResolve)
	}
}

// TestDispatch_FallbackErrorStageEmptyOnSuccess verifies that a successful
// fallback result carries an empty ErrorStage (zero value, not polluted by
// a previous error path).
func TestDispatch_FallbackErrorStageEmptyOnSuccess(t *testing.T) {
	m, sp := newTestManager(t)
	key := qaKey(21)

	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("warm: %v", err)
	}
	sp.current().alive.Store(false)

	fallback := func(_ context.Context, _ Key, _ string) (Result, error) {
		return Result{AssistantText: "ok"}, nil
	}

	res, _, err := m.DispatchWithFallback(context.Background(), key, "p", fallback, DispatchHooks{})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if res.ErrorStage != "" {
		t.Errorf("ErrorStage = %q on success, want empty", res.ErrorStage)
	}
}

// waitFor polls fn every 5ms up to d, returning true if fn ever returns
// true. Used to absorb async-warm scheduling jitter without sleeping
// blindly.
func waitFor(d time.Duration, fn func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fn()
}
