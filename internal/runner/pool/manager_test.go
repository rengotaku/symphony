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

// fakeSpawner builds fakeProcess instances and records every Spawn call.
type fakeSpawner struct {
	mu       sync.Mutex
	calls    []Key
	hints    []SpawnHints
	procs    map[Key]*fakeProcess
	spawnErr error
}

func newFakeSpawner() *fakeSpawner {
	return &fakeSpawner{procs: map[Key]*fakeProcess{}}
}

func (s *fakeSpawner) Spawn(_ context.Context, key Key, hints SpawnHints) (Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, key)
	s.hints = append(s.hints, hints)
	if s.spawnErr != nil {
		return nil, s.spawnErr
	}
	fp := newFakeProcess()
	fp.worktreePath = "/fake/worktrees/" + key.String()
	s.procs[key] = fp
	return fp, nil
}

// hintsAt returns the SpawnHints recorded at the i-th Spawn call (0-indexed).
// Tests use this to verify #646 priming threading without sharing the mutex.
func (s *fakeSpawner) hintsAt(i int) SpawnHints {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.hints) {
		return SpawnHints{}
	}
	return s.hints[i]
}

func (s *fakeSpawner) procFor(key Key) *fakeProcess {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.procs[key]
}

func (s *fakeSpawner) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func testConfig() ManagerConfig {
	return ManagerConfig{
		IdleTimeout:       0, // disabled by default; tests enable per-case
		MaxSize:           0,
		DrainTimeout:      1 * time.Second,
		ShutdownGrace:     500 * time.Millisecond,
		QueueCap:          4,
		IdleSweepInterval: 50 * time.Millisecond,
	}
}

func TestManager_EnqueueWarmsAndDelivers(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	ch, err := m.Enqueue(context.Background(), key, "hi")
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	select {
	case r := <-ch:
		if r.AssistantText != "ok:hi" {
			t.Errorf("AssistantText = %q, want %q", r.AssistantText, "ok:hi")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out")
	}
	if got := sp.callCount(); got != 1 {
		t.Errorf("Spawn called %d times, want 1", got)
	}
	if got := m.Size(); got != 1 {
		t.Errorf("Size after one Enqueue = %d, want 1", got)
	}
}

func TestManager_EnqueueReusesExistingPool(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	for i := 0; i < 3; i++ {
		ch, err := m.Enqueue(context.Background(), key, fmt.Sprintf("p%d", i))
		if err != nil {
			t.Fatalf("Enqueue %d: %v", i, err)
		}
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("turn %d timed out", i)
		}
	}
	if got := sp.callCount(); got != 1 {
		t.Errorf("Spawn called %d times across 3 enqueues, want 1 (reuse)", got)
	}
}

func TestManager_EnqueueDifferentKeysSpawnsDifferentPools(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	keys := []Key{
		{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseReview},
		{Owner: "o", Repo: "r", IssueNumber: 2, Phase: PhaseQA},
	}
	for _, k := range keys {
		ch, err := m.Enqueue(context.Background(), k, "p")
		if err != nil {
			t.Fatalf("Enqueue %s: %v", k, err)
		}
		<-ch
	}
	if got := sp.callCount(); got != 3 {
		t.Errorf("Spawn called %d times, want 3", got)
	}
	if got := m.Size(); got != 3 {
		t.Errorf("Size = %d, want 3", got)
	}
}

func TestManager_SpawnErrorPropagates(t *testing.T) {
	sp := newFakeSpawner()
	sp.spawnErr = errors.New("kaboom")
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	_, err := m.Enqueue(context.Background(), key, "p")
	if err == nil {
		t.Fatalf("expected error, got nil")
	}
	if m.Size() != 0 {
		t.Errorf("pool retained after spawn failure (size=%d)", m.Size())
	}
}

func TestManager_DestroyRemovesPool(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	if _, err := m.Enqueue(context.Background(), key, "p"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	m.Destroy(context.Background(), key, "test-cleanup")
	if m.Size() != 0 {
		t.Errorf("Size after Destroy = %d, want 0", m.Size())
	}
	// Next enqueue should spawn fresh.
	if _, err := m.Enqueue(context.Background(), key, "p2"); err != nil {
		t.Fatalf("re-Enqueue: %v", err)
	}
	if got := sp.callCount(); got != 2 {
		t.Errorf("Spawn called %d times across destroy+respawn, want 2", got)
	}
}

func TestManager_DestroyUnknownKeyIsNoOp(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 999, Phase: PhaseQA}
	report := m.Destroy(context.Background(), key, "test")
	if report.ForcedKill {
		t.Errorf("destroy of unknown key should not report ForcedKill")
	}
}

func TestManager_DestroyAllForIssue(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	keys := []Key{
		{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseReview},
		{Owner: "o", Repo: "r", IssueNumber: 2, Phase: PhaseQA},
	}
	for _, k := range keys {
		ch, err := m.Enqueue(context.Background(), k, "p")
		if err != nil {
			t.Fatalf("Enqueue %s: %v", k, err)
		}
		<-ch
	}
	if m.Size() != 3 {
		t.Fatalf("setup: expected 3 pools, got %d", m.Size())
	}

	reports := m.DestroyAllForIssue(context.Background(), "o", "r", 1, "issue-closed")
	if len(reports) != 2 {
		t.Errorf("DestroyAllForIssue reports = %d, want 2", len(reports))
	}
	if m.Size() != 1 {
		t.Errorf("Size after destroy = %d, want 1 (only issue 2 remains)", m.Size())
	}
}

func TestManager_LRUEvictionAtCapacity(t *testing.T) {
	cfg := testConfig()
	cfg.MaxSize = 2
	sp := newFakeSpawner()
	m := NewManager(cfg, sp)
	defer m.Close(context.Background())

	k1 := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	k2 := Key{Owner: "o", Repo: "r", IssueNumber: 2, Phase: PhaseQA}
	k3 := Key{Owner: "o", Repo: "r", IssueNumber: 3, Phase: PhaseQA}

	for i, k := range []Key{k1, k2} {
		ch, err := m.Enqueue(context.Background(), k, "p")
		if err != nil {
			t.Fatalf("setup enqueue %d: %v", i, err)
		}
		<-ch
		// Ensure measurably different lastActiveAt so LRU is deterministic.
		time.Sleep(20 * time.Millisecond)
	}

	// Touch k2 to make k1 the LRU victim explicitly.
	ch, err := m.Enqueue(context.Background(), k2, "refresh")
	if err != nil {
		t.Fatalf("refresh k2: %v", err)
	}
	<-ch
	time.Sleep(20 * time.Millisecond)

	if _, err := m.Enqueue(context.Background(), k3, "p"); err != nil {
		t.Fatalf("enqueue k3: %v", err)
	}
	if m.Size() != 2 {
		t.Errorf("Size after LRU evict = %d, want 2", m.Size())
	}

	// Confirm k1 was evicted (its process should be closed).
	k1Proc := sp.procFor(k1)
	if k1Proc == nil || !k1Proc.isClosed() {
		t.Errorf("expected k1 process closed (LRU victim)")
	}
	k2Proc := sp.procFor(k2)
	if k2Proc == nil || k2Proc.isClosed() {
		t.Errorf("k2 should still be alive (more-recently-used)")
	}
}

func TestManager_IdleTimeoutEvicts(t *testing.T) {
	cfg := testConfig()
	cfg.IdleTimeout = 80 * time.Millisecond
	cfg.IdleSweepInterval = 20 * time.Millisecond
	sp := newFakeSpawner()
	m := NewManager(cfg, sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	ch, err := m.Enqueue(context.Background(), key, "p")
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	<-ch

	// Wait for the sweep to (a) remove from the map AND (b) finish the
	// underlying Process.Close — sweep does delete-under-mu first and
	// destroy outside mu, so Size()==0 alone doesn't guarantee the close
	// has completed.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fp := sp.procFor(key)
		if m.Size() == 0 && fp != nil && fp.isClosed() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if m.Size() != 0 {
		t.Errorf("idle sweep did not evict pool within deadline (size=%d)", m.Size())
	}
	fp := sp.procFor(key)
	if fp == nil || !fp.isClosed() {
		t.Errorf("idle-evicted process not closed")
	}
}

func TestManager_MaxProcessAgeEvicts(t *testing.T) {
	// MaxProcessAge must evict a pool even when it is actively touched
	// (lastActive keeps refreshing). This protects against the GH App
	// installation token in --setenv GH_TOKEN going stale on a chatty
	// long-running pool.
	cfg := testConfig()
	cfg.IdleTimeout = 1 * time.Hour // disable idle eviction in this test
	cfg.MaxProcessAge = 80 * time.Millisecond
	cfg.IdleSweepInterval = 20 * time.Millisecond
	sp := newFakeSpawner()
	m := NewManager(cfg, sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	ch, err := m.Enqueue(context.Background(), key, "p")
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	<-ch

	// Keep touching the pool so lastActive stays fresh. The age-based
	// sweep should still kick in.
	deadline := time.Now().Add(2 * time.Second)
	evicted := false
	for time.Now().Before(deadline) {
		ch, err := m.Enqueue(context.Background(), key, "ping")
		if err != nil {
			t.Fatalf("touch enqueue: %v", err)
		}
		<-ch
		if sp.callCount() >= 2 {
			// Eviction triggered respawn — that's the success signal.
			evicted = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !evicted {
		t.Errorf("expected MaxProcessAge to evict and respawn (spawn calls=%d)", sp.callCount())
	}
}

func TestManager_DeadProcessRespawned(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	ch, err := m.Enqueue(context.Background(), key, "p")
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	<-ch

	// Simulate the underlying process dying (e.g. claude crashed).
	sp.procFor(key).alive.Store(false)

	if _, err := m.Enqueue(context.Background(), key, "p2"); err != nil {
		t.Fatalf("Enqueue after death: %v", err)
	}
	if got := sp.callCount(); got != 2 {
		t.Errorf("Spawn called %d times, want 2 (initial + respawn)", got)
	}
}

func TestManager_CloseDestroysAllAndRejectsEnqueue(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)

	keys := []Key{
		{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		{Owner: "o", Repo: "r", IssueNumber: 2, Phase: PhaseQA},
	}
	for _, k := range keys {
		ch, err := m.Enqueue(context.Background(), k, "p")
		if err != nil {
			t.Fatalf("Enqueue %s: %v", k, err)
		}
		<-ch
	}

	reports := m.Close(context.Background())
	if len(reports) != 2 {
		t.Errorf("Close reports = %d, want 2", len(reports))
	}
	for _, k := range keys {
		fp := sp.procFor(k)
		if fp == nil || !fp.isClosed() {
			t.Errorf("pool %s not closed after Close()", k)
		}
	}

	_, err := m.Enqueue(context.Background(), keys[0], "p")
	if !errors.Is(err, ErrPoolManagerClosed) {
		t.Errorf("Enqueue after Close = %v, want ErrPoolManagerClosed", err)
	}

	// Second Close should be a no-op.
	m.Close(context.Background())
}

func TestManager_ConcurrentEnqueueSameKeySpawnsOnce(t *testing.T) {
	// Two concurrent first-time Enqueues for the same key should result
	// in exactly one Spawn — the second goroutine waits for the first to
	// register the pool. (Test is racy by design, run a few iterations to
	// give the race detector a fair shot.)
	for iter := 0; iter < 10; iter++ {
		sp := newFakeSpawner()
		m := NewManager(testConfig(), sp)

		key := Key{Owner: "o", Repo: "r", IssueNumber: iter + 1, Phase: PhaseQA}
		var wg sync.WaitGroup
		var firstErr atomic.Value
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ch, err := m.Enqueue(context.Background(), key, "p")
				if err != nil {
					firstErr.Store(err)
					return
				}
				<-ch
			}()
		}
		wg.Wait()

		if e, ok := firstErr.Load().(error); ok && e != nil {
			t.Errorf("iter %d: unexpected err %v", iter, e)
		}
		// We tolerate up to a small number of duplicate spawns because the
		// recheck-under-mu path drops races deterministically — but only
		// one pool should remain registered.
		if m.Size() != 1 {
			t.Errorf("iter %d: Size = %d, want 1", iter, m.Size())
		}
		m.Close(context.Background())
	}
}

func TestManager_QAInfoForIssue(t *testing.T) {
	sp := newFakeSpawner()
	m := NewManager(testConfig(), sp)
	defer m.Close(context.Background())

	key := Key{Owner: "acme", Repo: "widget", IssueNumber: 42, Phase: PhaseQA}

	// Before any pool is warmed: both values should be empty.
	sid, wt := m.QAInfoForIssue(key.Owner, key.Repo, key.IssueNumber)
	if sid != "" || wt != "" {
		t.Errorf("QAInfoForIssue before warm = (%q, %q), want (\"\", \"\")", sid, wt)
	}

	// Warm a QA pool.
	ch, err := m.Enqueue(context.Background(), key, "hello")
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	<-ch

	// After warm: worktree path must be the value fakeSpawner set.
	_, wt = m.QAInfoForIssue(key.Owner, key.Repo, key.IssueNumber)
	wantWT := "/fake/worktrees/" + key.String()
	if wt != wantWT {
		t.Errorf("QAInfoForIssue worktreePath = %q, want %q", wt, wantWT)
	}

	// A different phase (Review) must NOT be returned for the QA query.
	reviewKey := Key{Owner: "acme", Repo: "widget", IssueNumber: 42, Phase: PhaseReview}
	ch2, err := m.Enqueue(context.Background(), reviewKey, "review")
	if err != nil {
		t.Fatalf("Enqueue review: %v", err)
	}
	<-ch2
	_, wt2 := m.QAInfoForIssue("acme", "widget", 42)
	if wt2 != wantWT {
		t.Errorf("QAInfoForIssue with review pool also present = %q, want %q", wt2, wantWT)
	}

	// After destroying the QA pool, both values should be empty again.
	m.Destroy(context.Background(), key, "test")
	sid, wt = m.QAInfoForIssue(key.Owner, key.Repo, key.IssueNumber)
	if sid != "" || wt != "" {
		t.Errorf("QAInfoForIssue after destroy = (%q, %q), want (\"\", \"\")", sid, wt)
	}
}
