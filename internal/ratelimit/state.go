// Package ratelimit provides shared rate-limit state for the symphony poller
// and runner. The runner writes warning/exceeded events; the poller reads the
// state to decide whether to suppress new item dispatch.
package ratelimit

import (
	"sync"
	"time"
)

// State tracks the current API rate-limit posture.
// RecordWarning / RecordExceeded are called by the runner streaming loop;
// ShouldSkipDispatch is checked by the poller before each new dispatch.
// All methods are goroutine-safe.
type State struct {
	mu           sync.RWMutex
	warningTimes []time.Time // timestamps of recent allowed_warning events
	exceededAt   time.Time   // time of last rejected event; zero = never
	resetAt      time.Time   // reset_at from payload; zero = unknown

	warningWindow    time.Duration // sliding window for counting warnings
	warningThreshold int           // min warnings in window to enter warning mode
	resetBuffer      time.Duration // buffer added to reset_at for exceeded cooldown
	maxWait          time.Duration // fallback cooldown when reset_at is unknown
}

// NewState creates a State with the given tuning parameters.
// Non-positive values use safe defaults:
//
//	warningWindow=5m, warningThreshold=3, resetBuffer=10s, maxWait=10m
func NewState(warningWindow time.Duration, warningThreshold int, resetBuffer, maxWait time.Duration) *State {
	if warningWindow <= 0 {
		warningWindow = 5 * time.Minute
	}
	if warningThreshold <= 0 {
		warningThreshold = 3
	}
	if resetBuffer <= 0 {
		resetBuffer = 10 * time.Second
	}
	if maxWait <= 0 {
		maxWait = 10 * time.Minute
	}
	return &State{
		warningWindow:    warningWindow,
		warningThreshold: warningThreshold,
		resetBuffer:      resetBuffer,
		maxWait:          maxWait,
	}
}

// RecordWarning records an allowed_warning event observed at time at.
// Old entries (older than 2×warningWindow) are pruned to bound memory use.
func (s *State) RecordWarning(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.warningTimes = append(s.warningTimes, at)
	// Prune entries outside the relevant window.
	cutoff := at.Add(-2 * s.warningWindow)
	i := 0
	for i < len(s.warningTimes) && !s.warningTimes[i].After(cutoff) {
		i++
	}
	s.warningTimes = s.warningTimes[i:]
}

// RecordExceeded records a rate_limit_exceeded (status=="rejected") event.
// resetAt is the reset_at value from the payload; pass the zero value when
// the payload does not include it (triggers maxWait fallback in ShouldSkipDispatch).
func (s *State) RecordExceeded(at, resetAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exceededAt = at
	if resetAt.After(s.resetAt) {
		s.resetAt = resetAt
	}
}

// ShouldSkipDispatch returns whether the poller should suppress a new item
// dispatch right now.
//
// Returns (skip, reason, until):
//   - skip: true when dispatch must be suppressed
//   - reason: "rate_limit_exceeded" or "rate_limit_warning"
//   - until: earliest time at which dispatch may resume (informational)
//
// Priority: exceeded cooldown > warning mode.
func (s *State) ShouldSkipDispatch(now time.Time) (skip bool, reason string, until time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Priority 1: exceeded cooldown.
	if !s.exceededAt.IsZero() {
		var cooldownUntil time.Time
		if !s.resetAt.IsZero() {
			cooldownUntil = s.resetAt.Add(s.resetBuffer)
		} else {
			// Fallback: reset_at was missing in the payload; use maxWait.
			cooldownUntil = s.exceededAt.Add(s.maxWait)
		}
		if !now.After(cooldownUntil) {
			return true, "rate_limit_exceeded", cooldownUntil
		}
	}

	// Priority 2: warning mode — N or more warnings in the last warningWindow.
	cutoff := now.Add(-s.warningWindow)
	count := 0
	var lastWarning time.Time
	for _, t := range s.warningTimes {
		if t.After(cutoff) {
			count++
			if t.After(lastWarning) {
				lastWarning = t
			}
		}
	}
	if count >= s.warningThreshold {
		return true, "rate_limit_warning", lastWarning.Add(s.warningWindow)
	}

	return false, "", time.Time{}
}
