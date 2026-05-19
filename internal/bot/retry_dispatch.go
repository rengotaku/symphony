package bot

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"symphony/internal/config"
	"symphony/internal/runner/retry"
	"symphony/internal/sysevent"
)

// RetryStore wraps the metrics store methods the retry handler needs.
type RetryStore interface {
	LastRunForItem(ctx context.Context, itemID string) (cause string, attempt int, rateLimitResetAt int64, finishedAt time.Time, err error)
}

// RetryScheduler wraps the scheduler's quota-check so tests can inject a fake.
type RetryScheduler interface {
	RetryQuotaOK(ctx context.Context, itemID string, nextAttempt int, now time.Time) (allowed bool, denyReason string)
}

// StatusFlipper flips a Project v2 item's status option. Production wires a
// thin closure that bakes in projectID and statusFieldID from config so the
// Dispatcher does not need to carry those constants.
type StatusFlipper interface {
	FlipStatus(ctx context.Context, itemID, optionID string) error
}

// handleRetry processes CommandRetry mentions on Failed items. The caller (Handle)
// must invoke this BEFORE quotaModeFromStatus because config.StatusFailed is not a
// mapped quota mode.
//
// Flow:
//  1. Reject if retry dependencies are missing (config omission).
//  2. Reject if ProjectItemID is empty (item not in project scope).
//  3. Look up the last-run cause from the metrics store.
//  4. Check cause class vs. CommandKind policy:
//     - CommandRetry → auto + mention classes accepted; infra class rejected.
//  5. Check per-item attempt quota via RetryScheduler.RetryQuotaOK.
//  6. Check cooldown via GuardStore + QuotaModeQA Throttle.
//  7. Add 👀 reaction (accepted) then flip status Failed → Ready.
//  8. Record turn in QuotaModeQA bucket to advance the cooldown cursor.
//
// Rejections at steps 4-6 add 😕 reaction (same as cooldown skip).
func (d *Dispatcher) handleRetry(ctx context.Context, ev MentionEvent) error {
	if d.retryStore == nil || d.retryScheduler == nil || d.statusFlipper == nil {
		slog.WarnContext(ctx, "bot retry: dependencies not configured — skipping",
			"thread", ev.Thread.String(), "comment_id", ev.CommentID)
		d.tryReactCooldown(ctx, ev)
		return nil
	}

	if ev.ProjectItemID == "" {
		slog.InfoContext(ctx, "bot retry: no ProjectItemID — cannot flip status",
			"thread", ev.Thread.String(), "comment_id", ev.CommentID)
		d.tryReactCooldown(ctx, ev)
		return nil
	}

	now := d.now()
	itemID := ev.ProjectItemID

	cause, attempt, _, _, err := d.retryStore.LastRunForItem(ctx, itemID)
	if err != nil {
		d.postFallback(ctx, ev, "retry: last run lookup", err)
		return fmt.Errorf("retry last run for item %s: %w", itemID, err)
	}

	policy := retry.ClassifyCause(cause)
	allowed := ev.Command == CommandRetry &&
		(policy.Class == retry.PolicyClassAuto || policy.Class == retry.PolicyClassMention)
	if !allowed {
		slog.InfoContext(ctx, "bot retry: rejected (cause class not allowed)",
			"thread", ev.Thread.String(), "cause", cause, "class", string(policy.Class), "command", ev.Command)
		d.tryReactCooldown(ctx, ev)
		return nil
	}

	if attempt > 0 {
		nextAttempt := attempt + 1
		ok, denyReason := d.retryScheduler.RetryQuotaOK(ctx, itemID, nextAttempt, now)
		if !ok {
			slog.InfoContext(ctx, "bot retry: rejected (quota)",
				"thread", ev.Thread.String(), "reason", denyReason)
			d.tryReactCooldown(ctx, ev)
			return nil
		}
	}

	if d.guard != nil {
		qk := QuotaKey{Thread: ev.Thread, Mode: QuotaModeQA}
		state, _, qErr := d.guard.GetQuota(ctx, qk)
		if qErr != nil {
			slog.WarnContext(ctx, "bot retry: guard GetQuota error (fail-open)",
				"thread", ev.Thread.String(), "error", qErr)
		} else {
			td := d.throttleFor(QuotaModeQA).Check(state, now)
			if td.Action == ThrottleSkipCooldown {
				slog.InfoContext(ctx, "bot retry: rejected (cooldown)",
					"thread", ev.Thread.String())
				d.tryReactCooldown(ctx, ev)
				return nil
			}
		}
	}

	// Accepted: 👀 reaction first so the user gets immediate feedback.
	d.tryReact(ctx, ev)

	flipTarget := int64(ev.Thread.Number)
	sysevFlipEnd := d.sysev.Start(ctx, "projects.UpdateStatus", sysevent.ScopeIssue,
		ev.Thread.NameWithOwner, &flipTarget, nil)
	flipErr := d.statusFlipper.FlipStatus(ctx, itemID, config.StatusReady)
	sysevFlipEnd(flipErr)
	if flipErr != nil {
		d.postFallback(ctx, ev, "retry: status flip", flipErr)
		return fmt.Errorf("retry status flip %s: %w", itemID, flipErr)
	}

	// Record the turn to advance the cooldown cursor for subsequent retries.
	if d.guard != nil {
		qk := QuotaKey{Thread: ev.Thread, Mode: QuotaModeQA}
		state, _, _ := d.guard.GetQuota(ctx, qk)
		td := d.throttleFor(QuotaModeQA).Check(state, now)
		if rErr := d.guard.RecordQuotaTurn(ctx, qk, td.NextTurnsInWindow, td.NextWindowStartedAt, now, 0, 0); rErr != nil {
			slog.WarnContext(ctx, "bot retry: RecordQuotaTurn failed (non-fatal)",
				"thread", ev.Thread.String(), "error", rErr)
		}
	}

	slog.InfoContext(ctx, "bot retry: status flipped to Ready",
		"thread", ev.Thread.String(),
		"item_id", itemID,
		"cause", cause,
		"command", ev.Command,
	)
	return nil
}
