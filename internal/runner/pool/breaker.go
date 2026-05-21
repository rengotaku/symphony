package pool

import (
	"sync"
	"time"
)

// BreakerState is the state of a per-Key circuit breaker.
//
// CLOSED is normal operation: Allow always returns true and failures
// accumulate toward FailureThreshold. OPEN means too many recent
// failures, so Allow returns false until RecoveryTimeout has elapsed
// since the trip. HALF_OPEN admits a single probe call after recovery
// elapses; its outcome decides whether the breaker closes (success) or
// re-opens (failure).
//
// #235 scope: the breaker is keyed on (Owner, Repo, IssueNumber, Phase)
// and never holds global state. The dispatcher (#221) is responsible for
// surfacing the OPEN transition to GitHub via the openedNow return of
// RecordFailure; this package stays free of side effects so it can be
// unit-tested without mocks.
type BreakerState uint8

const (
	BreakerClosed BreakerState = iota
	BreakerOpen
	BreakerHalfOpen
)

// String implements fmt.Stringer for log fields and metric labels.
func (s BreakerState) String() string {
	switch s {
	case BreakerClosed:
		return "closed"
	case BreakerOpen:
		return "open"
	case BreakerHalfOpen:
		return "half_open"
	default:
		return "unknown"
	}
}

// BreakerConfig holds the tunables. Zero values fall back to #235
// defaults (threshold=3, recovery=60s) so a Breaker constructed with
// BreakerConfig{} is still production-safe.
type BreakerConfig struct {
	// FailureThreshold is the number of consecutive failures on a key
	// that trips it from CLOSED to OPEN. Per #235 default 3.
	FailureThreshold int

	// RecoveryTimeout is how long a key stays OPEN before the next
	// Allow flips it to HALF_OPEN. Per #235 default 60s.
	RecoveryTimeout time.Duration

	// Now is the clock source. Tests inject a fake; production leaves
	// it nil and time.Now is used.
	Now func() time.Time
}

const (
	defaultBreakerThreshold = 3
	defaultBreakerRecovery  = 60 * time.Second
)

// breakerEntry is the per-Key state. Mutated only under Breaker.mu.
type breakerEntry struct {
	state           BreakerState
	consecutiveFail int
	openedAt        time.Time
}

// Breaker is the per-Key circuit breaker. Safe for concurrent use across
// dispatcher goroutines.
type Breaker struct {
	threshold int
	recovery  time.Duration
	now       func() time.Time

	mu      sync.Mutex
	entries map[Key]*breakerEntry
}

// NewBreaker builds a Breaker with the given config. Zero-valued fields
// fall back to defaults.
func NewBreaker(cfg BreakerConfig) *Breaker {
	threshold := cfg.FailureThreshold
	if threshold <= 0 {
		threshold = defaultBreakerThreshold
	}
	recovery := cfg.RecoveryTimeout
	if recovery <= 0 {
		recovery = defaultBreakerRecovery
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Breaker{
		threshold: threshold,
		recovery:  recovery,
		now:       now,
		entries:   make(map[Key]*breakerEntry),
	}
}

// Allow reports whether the dispatcher may attempt the fallback for key.
// Side effect: when the state is OPEN and the recovery window has
// elapsed, Allow transitions OPEN → HALF_OPEN and returns true (the
// "probe" call). All other transitions are driven by RecordSuccess /
// RecordFailure.
//
// Per #235: a "skip" return (false) must NOT increment any counter; the
// caller simply abandons the fallback for this attempt and the next
// turn will re-poll.
func (b *Breaker) Allow(key Key) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entryLocked(key)
	switch e.state {
	case BreakerClosed, BreakerHalfOpen:
		return true
	case BreakerOpen:
		if b.now().Sub(e.openedAt) >= b.recovery {
			e.state = BreakerHalfOpen
			return true
		}
		return false
	default:
		return true
	}
}

// RecordSuccess marks the most recent attempt for key as successful.
// In CLOSED it clears the consecutive-failure counter. In HALF_OPEN it
// closes the breaker and clears state. In OPEN (which should not
// happen — Allow gates the call) it is a no-op.
func (b *Breaker) RecordSuccess(key Key) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entryLocked(key)
	switch e.state {
	case BreakerClosed:
		e.consecutiveFail = 0
	case BreakerHalfOpen:
		e.state = BreakerClosed
		e.consecutiveFail = 0
		e.openedAt = time.Time{}
	}
}

// RecordFailure marks the most recent attempt for key as failed and
// returns the resulting state. openedNow is true exactly on the
// transition into OPEN (CLOSED→OPEN at threshold, or HALF_OPEN→OPEN on
// a failed probe); the dispatcher uses this to post the user-visible
// outage comment exactly once per outage event.
func (b *Breaker) RecordFailure(key Key) (state BreakerState, openedNow bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entryLocked(key)
	switch e.state {
	case BreakerClosed:
		e.consecutiveFail++
		if e.consecutiveFail >= b.threshold {
			e.state = BreakerOpen
			e.openedAt = b.now()
			return BreakerOpen, true
		}
		return BreakerClosed, false
	case BreakerHalfOpen:
		e.state = BreakerOpen
		e.openedAt = b.now()
		// consecutiveFail intentionally not reset — the probe failure
		// is a continuation of the prior failure streak; the timer
		// just restarted.
		return BreakerOpen, true
	case BreakerOpen:
		// Shouldn't happen if Allow gated the call, but tolerate it
		// idempotently to avoid double-firing openedNow.
		return BreakerOpen, false
	default:
		return BreakerClosed, false
	}
}

// State returns the current state for key. Used by metrics export and
// log fields; does not advance the state machine.
func (b *Breaker) State(key Key) BreakerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.entries[key]; ok {
		return e.state
	}
	return BreakerClosed
}

// Reset forcibly drops all breaker state for key (CLOSED, counter=0).
// Called when the pool itself is destroyed (#220 DestroyAllForIssue,
// manager close) so a fresh pool for the same key starts with a clean
// slate.
func (b *Breaker) Reset(key Key) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.entries, key)
}

func (b *Breaker) entryLocked(key Key) *breakerEntry {
	if e, ok := b.entries[key]; ok {
		return e
	}
	e := &breakerEntry{state: BreakerClosed}
	b.entries[key] = e
	return e
}
