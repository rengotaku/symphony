package ratelimit_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/ratelimit"
)

func newTestState() *ratelimit.State {
	return ratelimit.NewState(5*time.Minute, 3, 10*time.Second, 10*time.Minute)
}

// TestRateLimitState_RecoversAfterReset verifies that dispatch is suppressed
// during cooldown and automatically resumes after reset_at + buffer elapses.
func TestRateLimitState_RecoversAfterReset(t *testing.T) {
	s := newTestState()
	now := time.Now()
	resetAt := now.Add(2 * time.Second)

	s.RecordExceeded(now, resetAt)

	// Before cooldown expires: suppress.
	skip, reason, until := s.ShouldSkipDispatch(now)
	require.True(t, skip)
	assert.Equal(t, "rate_limit_exceeded", reason)
	assert.Equal(t, resetAt.Add(10*time.Second), until)

	// At exactly reset_at + buffer: suppress still (not strictly after).
	skip, _, _ = s.ShouldSkipDispatch(resetAt.Add(10 * time.Second))
	assert.True(t, skip, "should still suppress at exactly the boundary")

	// After reset_at + buffer: dispatch resumes.
	skip, _, _ = s.ShouldSkipDispatch(resetAt.Add(10*time.Second + time.Millisecond))
	assert.False(t, skip, "dispatch must resume after cooldown expires")
}

// TestRateLimitState_FallbackCooldown verifies that when reset_at is zero
// the fallback maxWait cooldown is applied.
func TestRateLimitState_FallbackCooldown(t *testing.T) {
	s := newTestState()
	now := time.Now()

	s.RecordExceeded(now, time.Time{}) // zero reset_at → fallback

	skip, reason, until := s.ShouldSkipDispatch(now)
	require.True(t, skip)
	assert.Equal(t, "rate_limit_exceeded", reason)
	assert.Equal(t, now.Add(10*time.Minute), until)

	// After maxWait: resumes.
	skip, _, _ = s.ShouldSkipDispatch(now.Add(10*time.Minute + time.Millisecond))
	assert.False(t, skip)
}

// TestRateLimitState_WarningModeEntersAndExpires verifies that the warning
// threshold triggers suppression and that it expires when no new warnings arrive.
func TestRateLimitState_WarningModeEntersAndExpires(t *testing.T) {
	s := newTestState()
	now := time.Now()

	// Two warnings: below threshold → no suppression.
	s.RecordWarning(now)
	s.RecordWarning(now)
	skip, _, _ := s.ShouldSkipDispatch(now)
	assert.False(t, skip, "below threshold: must not suppress")

	// Third warning: threshold reached → suppress.
	s.RecordWarning(now)
	skip, reason, until := s.ShouldSkipDispatch(now)
	require.True(t, skip)
	assert.Equal(t, "rate_limit_warning", reason)
	assert.Equal(t, now.Add(5*time.Minute), until)

	// After warningWindow passes (no new warnings): resumes.
	afterExpiry := now.Add(5*time.Minute + time.Millisecond)
	skip, _, _ = s.ShouldSkipDispatch(afterExpiry)
	assert.False(t, skip, "warning mode must expire after window")
}

// TestRateLimitState_ExceededOverridesWarning verifies that an exceeded
// cooldown takes priority over warning mode.
func TestRateLimitState_ExceededOverridesWarning(t *testing.T) {
	s := newTestState()
	now := time.Now()

	// Reach warning threshold.
	s.RecordWarning(now)
	s.RecordWarning(now)
	s.RecordWarning(now)

	// Also record exceeded with a longer cooldown.
	resetAt := now.Add(5 * time.Minute)
	s.RecordExceeded(now, resetAt)

	skip, reason, until := s.ShouldSkipDispatch(now)
	require.True(t, skip)
	assert.Equal(t, "rate_limit_exceeded", reason, "exceeded must take priority")
	assert.Equal(t, resetAt.Add(10*time.Second), until)
}

// TestRateLimitState_RecoversAfterReset is covered above; this variant checks
// the warning→exceeded→reset→warning-alone transition.
func TestRateLimitState_WarningAfterExceededExpires(t *testing.T) {
	s := newTestState()
	now := time.Now()

	// Record exceeded that has already expired.
	pastResetAt := now.Add(-1 * time.Minute)
	s.RecordExceeded(now.Add(-10*time.Minute), pastResetAt)

	// Add 3 warnings in the current window.
	s.RecordWarning(now)
	s.RecordWarning(now)
	s.RecordWarning(now)

	// Exceeded has expired; warning mode is active.
	skip, reason, _ := s.ShouldSkipDispatch(now)
	require.True(t, skip)
	assert.Equal(t, "rate_limit_warning", reason)
}

// TestRateLimitState_ConcurrentAccess verifies that concurrent reads and
// writes do not race (go test -race should pass).
func TestRateLimitState_ConcurrentAccess(t *testing.T) {
	s := newTestState()
	now := time.Now()
	resetAt := now.Add(time.Minute)

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			s.RecordWarning(now)
		}()
		go func() {
			defer wg.Done()
			if i%5 == 0 {
				s.RecordExceeded(now, resetAt)
			}
		}()
		go func() {
			defer wg.Done()
			s.ShouldSkipDispatch(now)
		}()
	}
	wg.Wait()
}

// TestRateLimitState_PastResetAt_NoSuppression verifies that a received
// reset_at already in the past does not indefinitely suppress dispatch.
func TestRateLimitState_PastResetAt_NoSuppression(t *testing.T) {
	s := newTestState()
	now := time.Now()

	// reset_at is already 1 hour in the past.
	pastResetAt := now.Add(-time.Hour)
	s.RecordExceeded(now.Add(-time.Hour-10*time.Second), pastResetAt)

	skip, _, _ := s.ShouldSkipDispatch(now)
	assert.False(t, skip, "stale exceeded must not suppress dispatch")
}

// TestRateLimitState_NoSuppression verifies the clean-slate case.
func TestRateLimitState_NoSuppression(t *testing.T) {
	s := newTestState()
	skip, _, _ := s.ShouldSkipDispatch(time.Now())
	assert.False(t, skip)
}

// TestRateLimitState_WarningPruning verifies that old warnings outside 2×window
// are pruned and do not accumulate unboundedly.
func TestRateLimitState_WarningPruning(t *testing.T) {
	s := ratelimit.NewState(time.Minute, 3, 10*time.Second, 10*time.Minute)
	old := time.Now().Add(-3 * time.Minute) // older than 2×warningWindow

	// Record several old warnings.
	for range 10 {
		s.RecordWarning(old)
	}

	now := time.Now()
	// Old warnings are outside the window; no suppression.
	skip, _, _ := s.ShouldSkipDispatch(now)
	assert.False(t, skip)
}
