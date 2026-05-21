package pool

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeClock is an injectable monotonic clock for breaker tests. Time only
// advances when the test calls advance() — wall-clock independent so the
// HALF_OPEN recovery path is deterministic.
type fakeClock struct {
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 5, 21, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestBreaker(t *testing.T, threshold int, recovery time.Duration) (*Breaker, *fakeClock) {
	t.Helper()
	clk := newFakeClock()
	b := NewBreaker(BreakerConfig{
		FailureThreshold: threshold,
		RecoveryTimeout:  recovery,
		Now:              clk.Now,
	})
	return b, clk
}

func keyQA(issue int) Key {
	return Key{Owner: "o", Repo: "r", IssueNumber: issue, Phase: PhaseQA}
}

// TestBreaker_AllowsInitiallyAndOnSuccess covers the happy path: a fresh
// breaker is CLOSED → Allow returns true, RecordSuccess keeps it CLOSED.
// This is the "fallback success does not count as failure" contract from
// #235.
func TestBreaker_AllowsInitiallyAndOnSuccess(t *testing.T) {
	b, _ := newTestBreaker(t, 3, 60*time.Second)
	k := keyQA(1)

	assert.True(t, b.Allow(k), "fresh breaker must allow")
	assert.Equal(t, BreakerClosed, b.State(k))

	b.RecordSuccess(k)
	b.RecordSuccess(k)
	assert.True(t, b.Allow(k))
	assert.Equal(t, BreakerClosed, b.State(k))
}

// TestBreaker_OpensAtThreshold drives N consecutive failures and asserts
// the state transitions CLOSED → OPEN on the Nth call. openedNow must be
// true exactly once (the dispatcher uses this to post the GitHub comment
// once).
func TestBreaker_OpensAtThreshold(t *testing.T) {
	b, _ := newTestBreaker(t, 3, 60*time.Second)
	k := keyQA(1)

	st1, opened1 := b.RecordFailure(k)
	assert.Equal(t, BreakerClosed, st1, "1st failure stays CLOSED")
	assert.False(t, opened1)

	st2, opened2 := b.RecordFailure(k)
	assert.Equal(t, BreakerClosed, st2, "2nd failure stays CLOSED")
	assert.False(t, opened2)

	st3, opened3 := b.RecordFailure(k)
	assert.Equal(t, BreakerOpen, st3, "3rd failure trips to OPEN")
	assert.True(t, opened3, "openedNow must fire exactly on the transition")
}

// TestBreaker_AllowReturnsFalseWhenOpen — once OPEN, Allow rejects further
// requests until the recovery timer elapses. This is the "skip fallback,
// do not increment counter" gate.
func TestBreaker_AllowReturnsFalseWhenOpen(t *testing.T) {
	b, clk := newTestBreaker(t, 2, 60*time.Second)
	k := keyQA(1)

	_, _ = b.RecordFailure(k)
	_, openedNow := b.RecordFailure(k)
	require.True(t, openedNow)
	require.Equal(t, BreakerOpen, b.State(k))

	assert.False(t, b.Allow(k), "OPEN must reject")

	// Half-way through the recovery window — still OPEN.
	clk.advance(30 * time.Second)
	assert.False(t, b.Allow(k), "still inside recovery window")
}

// TestBreaker_OpenToHalfOpenAfterRecovery — after the recovery timer
// elapses, the very next Allow flips OPEN → HALF_OPEN and returns true so
// the dispatcher can try a single probe call.
func TestBreaker_OpenToHalfOpenAfterRecovery(t *testing.T) {
	b, clk := newTestBreaker(t, 2, 60*time.Second)
	k := keyQA(1)
	_, _ = b.RecordFailure(k)
	_, _ = b.RecordFailure(k)
	require.Equal(t, BreakerOpen, b.State(k))

	clk.advance(61 * time.Second)
	assert.True(t, b.Allow(k), "recovery elapsed → probe allowed")
	assert.Equal(t, BreakerHalfOpen, b.State(k))
}

// TestBreaker_HalfOpenProbeSuccessClosesBreaker — a successful probe in
// HALF_OPEN snaps the breaker back to CLOSED and resets the failure
// counter so a future trickle of failures starts fresh.
func TestBreaker_HalfOpenProbeSuccessClosesBreaker(t *testing.T) {
	b, clk := newTestBreaker(t, 2, 60*time.Second)
	k := keyQA(1)
	_, _ = b.RecordFailure(k)
	_, _ = b.RecordFailure(k)
	clk.advance(61 * time.Second)
	_ = b.Allow(k)
	require.Equal(t, BreakerHalfOpen, b.State(k))

	b.RecordSuccess(k)
	assert.Equal(t, BreakerClosed, b.State(k), "probe success → CLOSED")

	// Counter must be cleared: only (threshold-1) failures after this
	// must not re-open.
	st, opened := b.RecordFailure(k)
	assert.Equal(t, BreakerClosed, st, "1 failure post-recovery is below threshold")
	assert.False(t, opened)
}

// TestBreaker_HalfOpenProbeFailureReopens — a failed probe in HALF_OPEN
// reopens the breaker immediately and resets the recovery timer.
// openedNow fires again so the dispatcher posts a fresh outage comment
// (the previous outage closed when we entered HALF_OPEN).
func TestBreaker_HalfOpenProbeFailureReopens(t *testing.T) {
	b, clk := newTestBreaker(t, 2, 60*time.Second)
	k := keyQA(1)
	_, _ = b.RecordFailure(k)
	_, _ = b.RecordFailure(k)
	clk.advance(61 * time.Second)
	_ = b.Allow(k)
	require.Equal(t, BreakerHalfOpen, b.State(k))

	st, opened := b.RecordFailure(k)
	assert.Equal(t, BreakerOpen, st, "probe failure → OPEN")
	assert.True(t, opened, "openedNow re-fires for the second outage")
	assert.False(t, b.Allow(k), "and Allow is rejected again")
}

// TestBreaker_PerKeyIndependence — failures on (issue=1, qa) must not
// affect (issue=2, qa) nor (issue=1, review). #235 forbids any global
// breaker behavior.
func TestBreaker_PerKeyIndependence(t *testing.T) {
	b, _ := newTestBreaker(t, 2, 60*time.Second)
	k1 := keyQA(1)
	k2 := keyQA(2)
	k3 := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseReview}

	_, _ = b.RecordFailure(k1)
	_, _ = b.RecordFailure(k1)
	require.Equal(t, BreakerOpen, b.State(k1))

	assert.Equal(t, BreakerClosed, b.State(k2), "different issue unaffected")
	assert.Equal(t, BreakerClosed, b.State(k3), "different phase unaffected")
	assert.True(t, b.Allow(k2))
	assert.True(t, b.Allow(k3))
}

// TestBreaker_SuccessResetsCounterBeforeThreshold — partial failure
// counts must reset on success, so an intermittent error stream does not
// silently accumulate to a trip. (CLOSED-state contract.)
func TestBreaker_SuccessResetsCounterBeforeThreshold(t *testing.T) {
	b, _ := newTestBreaker(t, 3, 60*time.Second)
	k := keyQA(1)

	_, _ = b.RecordFailure(k)
	_, _ = b.RecordFailure(k)
	b.RecordSuccess(k)

	st, opened := b.RecordFailure(k)
	assert.Equal(t, BreakerClosed, st,
		"counter must reset on success — this is failure #1 of a fresh run")
	assert.False(t, opened)
}

// TestBreaker_ResetForcesClosed — explicit Reset (called from
// DestroyAllForIssue / manager close) drops all state for a key.
func TestBreaker_ResetForcesClosed(t *testing.T) {
	b, _ := newTestBreaker(t, 2, 60*time.Second)
	k := keyQA(1)
	_, _ = b.RecordFailure(k)
	_, _ = b.RecordFailure(k)
	require.Equal(t, BreakerOpen, b.State(k))

	b.Reset(k)
	assert.Equal(t, BreakerClosed, b.State(k))
	assert.True(t, b.Allow(k))
}

// TestBreaker_DefaultsApplied — zero-valued config must fall back to
// sane production defaults so a misconfigured deployment still has a
// working breaker (threshold=3, recovery=60s per #235).
func TestBreaker_DefaultsApplied(t *testing.T) {
	b := NewBreaker(BreakerConfig{})
	k := keyQA(1)

	for i := 0; i < 2; i++ {
		st, opened := b.RecordFailure(k)
		assert.Equal(t, BreakerClosed, st)
		assert.False(t, opened)
	}
	st, opened := b.RecordFailure(k)
	assert.Equal(t, BreakerOpen, st, "default threshold must be 3")
	assert.True(t, opened)
}
