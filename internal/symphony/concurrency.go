package symphony

import "sync"

// ConcurrencyTracker counts in-flight items across all per-project Pollers.
// A single shared instance enforces symphony.max_concurrent_runs globally when
// multiple projects run concurrently (S3 #621). A nil ConcurrencyTracker is
// never used directly — Poller.inFlightLen falls back to per-project State.Len().
type ConcurrencyTracker struct {
	mu    sync.Mutex
	count int
}

// NewConcurrencyTracker returns an empty tracker ready for use.
func NewConcurrencyTracker() *ConcurrencyTracker { return &ConcurrencyTracker{} }

// inc increments the count by one. Called after per-project State.TryAcquire succeeds.
func (t *ConcurrencyTracker) inc() { t.mu.Lock(); t.count++; t.mu.Unlock() }

// dec decrements the count by one. Called from the defer in runItem and on
// UpdateStatus error so the slot is released if the item never enters in-flight.
func (t *ConcurrencyTracker) dec() { t.mu.Lock(); t.count--; t.mu.Unlock() }

// Len returns the current total in-flight count across all project pollers.
func (t *ConcurrencyTracker) Len() int { t.mu.Lock(); defer t.mu.Unlock(); return t.count }
