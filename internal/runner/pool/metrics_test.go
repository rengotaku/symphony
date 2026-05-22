package pool

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRecorder records every recorder call without locking on the hot path
// of slice appends to keep the test deterministic when the sweeper races
// the assertion.
type fakeRecorder struct {
	mu             sync.Mutex
	warmed         atomic.Int32
	destroyed      []destroyEvent
	restarts       []restartEvent
	hits           atomic.Int32
	misses         []missEvent
	breakerOpened  atomic.Int32
	mentionLatency []latencyEvent
	turnDuration   []latencyEvent
	tokenUsage     []tokenEvent
}

type destroyEvent struct {
	Key    Key
	Reason string
}

type restartEvent struct {
	Key    Key
	Reason string
}

type missEvent struct {
	Key    Key
	Reason string
}

type latencyEvent struct {
	Key  Key
	Mode string
	Sec  float64
}

type tokenEvent struct {
	Key  Key
	Kind string
	N    int64
}

func (f *fakeRecorder) OnPoolWarmed(k Key) { f.warmed.Add(1); _ = k }
func (f *fakeRecorder) OnPoolDestroyed(k Key, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.destroyed = append(f.destroyed, destroyEvent{Key: k, Reason: reason})
}
func (f *fakeRecorder) OnPoolRestart(k Key, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, restartEvent{Key: k, Reason: reason})
}
func (f *fakeRecorder) OnPoolHit(k Key) { f.hits.Add(1); _ = k }
func (f *fakeRecorder) OnPoolMiss(k Key, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.misses = append(f.misses, missEvent{Key: k, Reason: reason})
}
func (f *fakeRecorder) OnCircuitBreakerOpened(k Key) { f.breakerOpened.Add(1); _ = k }
func (f *fakeRecorder) ObserveMentionLatency(k Key, mode string, sec float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mentionLatency = append(f.mentionLatency, latencyEvent{Key: k, Mode: mode, Sec: sec})
}
func (f *fakeRecorder) ObserveTurnDuration(k Key, mode string, sec float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turnDuration = append(f.turnDuration, latencyEvent{Key: k, Mode: mode, Sec: sec})
}
func (f *fakeRecorder) OnTokenUsage(k Key, kind string, n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenUsage = append(f.tokenUsage, tokenEvent{Key: k, Kind: kind, N: n})
}

func (f *fakeRecorder) destroyReasons() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.destroyed))
	for _, d := range f.destroyed {
		out = append(out, d.Reason)
	}
	return out
}

func (f *fakeRecorder) restartReasons() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.restarts))
	for _, r := range f.restarts {
		out = append(out, r.Reason)
	}
	return out
}

func keyForTest(n int, phase Phase) Key {
	return Key{Owner: "o", Repo: "r", IssueNumber: n, Phase: phase}
}

// TestManager_WarmRecordsMetric asserts the lazy-warm path fires
// OnPoolWarmed exactly once per fresh spawn. The active gauge that's
// derived from this in the prometheus impl is the dashboard's "how many
// claudes are alive?" signal.
func TestManager_WarmRecordsMetric(t *testing.T) {
	spawner := newFakeSpawner()
	rec := &fakeRecorder{}
	cfg := testConfig()
	cfg.Metrics = rec
	mgr := NewManager(cfg, spawner)
	t.Cleanup(func() { mgr.Close(context.Background()) })

	require.NoError(t, mgr.GetOrWarm(context.Background(), keyForTest(1, PhaseQA)))
	require.NoError(t, mgr.GetOrWarm(context.Background(), keyForTest(2, PhaseReview)))
	// Reuse — must NOT increment warmed.
	require.NoError(t, mgr.GetOrWarm(context.Background(), keyForTest(1, PhaseQA)))

	assert.Equal(t, int32(2), rec.warmed.Load(), "warmed must fire once per fresh spawn (2 keys, 3 calls)")
}

// TestManager_DestroyRecordsReason asserts the explicit Destroy path
// records the reason verbatim — that's how the dashboard renders the
// "why" breakdown.
func TestManager_DestroyRecordsReason(t *testing.T) {
	spawner := newFakeSpawner()
	rec := &fakeRecorder{}
	cfg := testConfig()
	cfg.Metrics = rec
	mgr := NewManager(cfg, spawner)
	t.Cleanup(func() { mgr.Close(context.Background()) })

	require.NoError(t, mgr.GetOrWarm(context.Background(), keyForTest(1, PhaseQA)))
	mgr.Destroy(context.Background(), keyForTest(1, PhaseQA), "mode-switch")

	assert.Equal(t, []string{"mode-switch"}, rec.destroyReasons())
	// mode-switch is a restart bucket per destroyReasonToRestart.
	assert.Equal(t, []string{"mode_switch"}, rec.restartReasons())
}

// TestManager_IdleEvictDoesNotCountAsRestart asserts idle-timeout
// destroys hit destroyed (so the gauge balances) but NOT the restart
// counter — idle eviction is pure reclamation and conflating it with
// mode-switch / health-check restarts would distort the operational
// signal.
func TestManager_IdleEvictDoesNotCountAsRestart(t *testing.T) {
	spawner := newFakeSpawner()
	rec := &fakeRecorder{}
	cfg := testConfig()
	cfg.IdleTimeout = 10 * time.Millisecond
	cfg.IdleSweepInterval = 5 * time.Millisecond
	cfg.Metrics = rec
	mgr := NewManager(cfg, spawner)
	t.Cleanup(func() { mgr.Close(context.Background()) })

	require.NoError(t, mgr.GetOrWarm(context.Background(), keyForTest(1, PhaseQA)))

	// Wait for the sweeper to fire.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(rec.destroyReasons()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	reasons := rec.destroyReasons()
	require.NotEmpty(t, reasons, "sweeper should have destroyed the idle pool")
	assert.Contains(t, reasons, "idle-timeout")
	assert.Empty(t, rec.restartReasons(), "idle-timeout is pure reclamation; must NOT count as restart")
}

// TestManager_DestroyAllForIssueDoesNotCountAsRestart asserts that the
// issue-close path destroys pools but does NOT increment the restart
// counter. issue-close is pure reclamation (no planned replacement); the
// restart counter's HELP says "destroy + planned replacement", so an
// issue-close restart bump would over-report restart rate on the
// dashboard. Regression test for #250: prior to the fix DestroyAllForIssue
// hardcoded OnPoolRestart("status_transition") which violated this
// contract.
func TestManager_DestroyAllForIssueDoesNotCountAsRestart(t *testing.T) {
	spawner := newFakeSpawner()
	rec := &fakeRecorder{}
	cfg := testConfig()
	cfg.Metrics = rec
	mgr := NewManager(cfg, spawner)
	t.Cleanup(func() { mgr.Close(context.Background()) })

	require.NoError(t, mgr.GetOrWarm(context.Background(), keyForTest(42, PhaseQA)))
	require.NoError(t, mgr.GetOrWarm(context.Background(), keyForTest(42, PhaseReview)))

	mgr.DestroyAllForIssue(context.Background(), "o", "r", 42, "issue-close")

	assert.Equal(t, []string{"issue-close", "issue-close"}, rec.destroyReasons(),
		"both pools must be destroyed with the issue-close reason")
	assert.Empty(t, rec.restartReasons(),
		"issue-close is pure reclamation; must NOT count as restart")
}

// TestManager_DispatchHitRecordsMetric asserts the happy pool path
// increments OnPoolHit exactly once. This is the numerator of the hit-rate
// graph; an off-by-one would make the dashboard misleading.
func TestManager_DispatchHitRecordsMetric(t *testing.T) {
	spawner := newFakeSpawner()
	rec := &fakeRecorder{}
	cfg := testConfig()
	cfg.Metrics = rec
	mgr := NewManager(cfg, spawner)
	t.Cleanup(func() { mgr.Close(context.Background()) })

	key := keyForTest(1, PhaseQA)
	// Synchronous response from the fake process.
	require.NoError(t, mgr.GetOrWarm(context.Background(), key))
	proc := spawner.procFor(key)
	proc.mu.Lock()
	proc.respond = func(_ Turn) Result { return Result{AssistantText: "hello"} }
	proc.mu.Unlock()

	fallbackCalls := 0
	fallback := func(_ context.Context, _ Key, _ string) (Result, error) {
		fallbackCalls++
		return Result{AssistantText: "should-not-fallback"}, nil
	}

	res, src, err := mgr.DispatchWithFallback(context.Background(), key, "prompt", fallback, DispatchHooks{})
	require.NoError(t, err)
	assert.Equal(t, DispatchSourcePool, src)
	assert.Equal(t, "hello", res.AssistantText)
	assert.Equal(t, 0, fallbackCalls)
	assert.Equal(t, int32(1), rec.hits.Load(), "exactly one OnPoolHit per pool-served turn")
}
