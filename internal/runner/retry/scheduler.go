package retry

import (
	"context"
	"fmt"
	"time"

	"symphony/internal/config"
	"symphony/internal/metrics"
)

const rateLimitResetBuffer = 10 * time.Second

// RetryDecision describes whether and when to retry an item.
type RetryDecision struct {
	ShouldRetry bool
	NextAttempt int
	PrevCause   string
	NextRetryAt time.Time
	DenyReason  string
}

// Scheduler implements retry quota and timing checks backed by the metrics store.
type Scheduler struct {
	store       *metrics.Store
	cfg         config.RunnerRetry
	resetBuffer time.Duration // override for rateLimitResetBuffer; zero uses the constant
}

// NewScheduler creates a Scheduler.
func NewScheduler(store *metrics.Store, cfg config.RunnerRetry) *Scheduler {
	return &Scheduler{store: store, cfg: cfg}
}

// WithResetBuffer overrides the buffer added to reset_at for rate_limit_exceeded
// retries. Use this to keep the retry scheduler in sync with the poller's
// RateLimitResetBuffer config value. Defaults to rateLimitResetBuffer (10s).
func (s *Scheduler) WithResetBuffer(d time.Duration) *Scheduler {
	s.resetBuffer = d
	return s
}

// DecideRetry returns whether the given item should be auto-retried now.
// It checks cause class, per-item attempt cap, and sliding window cap.
func (s *Scheduler) DecideRetry(ctx context.Context, itemID string, now time.Time) (RetryDecision, error) {
	cause, attempt, rateLimitResetAt, finishedAt, err := s.store.LastRunForItem(ctx, itemID)
	if err != nil {
		return RetryDecision{}, fmt.Errorf("last run for item %s: %w", itemID, err)
	}
	if attempt == 0 {
		// No record → treat as first run; not a retry candidate.
		return RetryDecision{DenyReason: "no prior run record"}, nil
	}

	policy := ClassifyCause(cause)
	if policy.Class != PolicyClassAuto {
		return RetryDecision{DenyReason: fmt.Sprintf("cause %q class=%s is not auto", cause, policy.Class)}, nil
	}

	nextAttempt := attempt + 1
	allowed, reason := s.RetryQuotaOK(ctx, itemID, nextAttempt, now)
	if !allowed {
		return RetryDecision{DenyReason: reason}, nil
	}

	nextAt := s.NextRetryAt(cause, rateLimitResetAt, finishedAt, policy.CooldownSecs)
	return RetryDecision{
		ShouldRetry: true,
		NextAttempt: nextAttempt,
		PrevCause:   cause,
		NextRetryAt: nextAt,
	}, nil
}

// NextRetryAt returns the earliest time at which a retry may fire.
// For rate_limit_exceeded, it uses rateLimitResetAt + buffer (config or default).
// For other auto causes, it uses finishedAt + fixed cooldown.
func (s *Scheduler) NextRetryAt(cause string, rateLimitResetAt int64, finishedAt time.Time, cooldownSecs int) time.Time {
	if cause == "rate_limit_exceeded" && rateLimitResetAt > 0 {
		buf := s.resetBuffer
		if buf <= 0 {
			buf = rateLimitResetBuffer
		}
		return time.Unix(rateLimitResetAt, 0).Add(buf)
	}
	return finishedAt.Add(time.Duration(cooldownSecs) * time.Second)
}

// RetryQuotaOK returns whether the item is within both per-item and per-window caps.
func (s *Scheduler) RetryQuotaOK(ctx context.Context, itemID string, nextAttempt int, now time.Time) (allowed bool, denyReason string) {
	maxAttempts := s.cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 2
	}
	if nextAttempt > maxAttempts {
		return false, fmt.Sprintf("attempt %d exceeds max_attempts=%d", nextAttempt, maxAttempts)
	}

	windowSecs := s.cfg.WindowSecs
	if windowSecs <= 0 {
		windowSecs = 86400
	}
	maxPerWindow := s.cfg.MaxPerWindow
	if maxPerWindow <= 0 {
		maxPerWindow = 4
	}

	windowStart := now.Add(-time.Duration(windowSecs) * time.Second)
	count, err := s.store.CountRunsInWindow(ctx, itemID, windowStart)
	if err != nil {
		// Fail-open: allow retry if we cannot query.
		return true, ""
	}
	if count >= maxPerWindow {
		return false, fmt.Sprintf("runs in window (%d) >= max_per_window=%d", count, maxPerWindow)
	}
	return true, ""
}

// NextRunOptions returns the prevCause and nextAttempt the poller should pass
// to the runner for the next execution of itemID. On any lookup error the
// result defaults to a fresh first-run option so a transient DB hiccup cannot
// block the run.
func (s *Scheduler) NextRunOptions(ctx context.Context, itemID string) (prevCause string, nextAttempt int) {
	cause, attempt, _, _, err := s.store.LastRunForItem(ctx, itemID)
	if err != nil || attempt == 0 {
		return "", 1
	}
	return cause, attempt + 1
}
