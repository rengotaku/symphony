package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"symphony/internal/config"
	"symphony/internal/runner"
	"symphony/internal/runner/retry"
	"symphony/internal/sysevent"
	"symphony/internal/worktree"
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

// handleRetry processes /retry slash command mentions on Failed items. The
// caller (Handle) must invoke this BEFORE quotaModeFromStatus because
// config.StatusFailed is not a mapped quota mode.
//
// Flow:
//  1. Reject if retry dependencies are missing (config omission).
//  2. Reject if ProjectItemID is empty (item not in project scope).
//  3. Look up the last-run cause from the metrics store.
//  4. Check cause class policy: auto + mention classes accepted; infra rejected.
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
		d.postFallback(ctx, ev, "retry: last run lookup", err, "")
		return fmt.Errorf("retry last run for item %s: %w", itemID, err)
	}

	policy := retry.ClassifyCause(cause)
	allowed := ev.SlashCmd == "retry" &&
		(policy.Class == retry.PolicyClassAuto || policy.Class == retry.PolicyClassMention)
	if !allowed {
		slog.InfoContext(ctx, "bot retry: rejected (cause class not allowed)",
			"thread", ev.Thread.String(), "cause", cause, "class", string(policy.Class), "slash_cmd", ev.SlashCmd)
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
		d.postFallback(ctx, ev, "retry: status flip", flipErr, "")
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
	)
	return nil
}

// handleRetryForce processes `/retry force` mentions (#252). Unlike the
// regular `/retry` path it is a *recovery* command: it archives every
// per-issue worktree (clean and dirty) before flipping the item status
// Failed → Ready so a previous `worktree_qa_dirty` failure can be cleared
// from GitHub without the user shelling into the daemon host.
//
// The flow intentionally bypasses the cause-class policy, the per-item
// attempt quota, and the cooldown — those guards exist to stop the user
// from burning Claude tokens on a code-quality retry loop. `/retry force`
// does not run claude until the *next* impl tick, so those budgets are not
// at risk here.
//
// Gates:
//  1. Author must be the repo owner (Symphony has no other ACL concept —
//     allowed_authors covers Q&A but `/retry force` is the most destructive
//     restart we expose and we want the strictest filter on it).
//  2. ProjectItemID must be present (no item → no status to flip).
//  3. WorkspaceDir + force-archive helper must be wired (production sets
//     both; tests opt out by leaving them nil).
//
// On rejection the dispatcher adds a 😕 reaction so the user gets visible
// feedback. On success it adds the 👀 reaction and posts a one-line
// confirmation comment so the actor knows the archive happened.
func (d *Dispatcher) handleRetryForce(ctx context.Context, ev MentionEvent) error {
	if d.statusFlipper == nil {
		slog.WarnContext(ctx, "bot retry-force: status flipper not configured — skipping",
			"thread", ev.Thread.String(), "comment_id", ev.CommentID)
		d.tryReactCooldown(ctx, ev)
		return nil
	}
	if ev.ProjectItemID == "" {
		slog.InfoContext(ctx, "bot retry-force: no ProjectItemID — cannot flip status",
			"thread", ev.Thread.String(), "comment_id", ev.CommentID)
		d.tryReactCooldown(ctx, ev)
		return nil
	}

	owner, repo, ok := splitNameWithOwner(ev.Thread.NameWithOwner)
	if !ok {
		slog.WarnContext(ctx, "bot retry-force: malformed NameWithOwner — skipping",
			"thread", ev.Thread.String(), "nwo", ev.Thread.NameWithOwner)
		d.tryReactCooldown(ctx, ev)
		return nil
	}
	if !strings.EqualFold(ev.AuthorLogin, owner) {
		slog.InfoContext(ctx, "bot retry-force: rejected (author is not repo owner)",
			"thread", ev.Thread.String(),
			"author", ev.AuthorLogin,
			"owner", owner)
		d.tryReactCooldown(ctx, ev)
		return nil
	}

	if d.workspaceDir == "" || d.forceArchiveQAWorktrees == nil {
		slog.WarnContext(ctx, "bot retry-force: workspace not configured — skipping",
			"thread", ev.Thread.String(), "comment_id", ev.CommentID)
		d.tryReactCooldown(ctx, ev)
		return nil
	}

	// Accept first so the actor gets immediate feedback while the archive
	// rename runs. Both the reaction and the comment are best-effort.
	d.tryReact(ctx, ev)

	if archiveErr := d.forceArchiveQAWorktrees(ctx, d.workspaceDir, repo, ev.Thread.Number); archiveErr != nil {
		// The force path renames dirty worktrees instead of returning
		// ErrDirtyWorktree, so a non-nil err here is genuinely
		// unexpected (e.g. EACCES on the workspace root). Surface it
		// to the user so they know not to retry blindly.
		if errors.Is(archiveErr, worktree.ErrDirtyWorktree) {
			// Should not happen because dirtyPolicyArchive renames
			// dirty worktrees, but guard defensively.
			d.postFallback(ctx, ev, "retry-force: dirty worktree (unexpected)", archiveErr, "")
			return fmt.Errorf("retry-force archive %s: %w", ev.Thread.String(), archiveErr)
		}
		d.postFallback(ctx, ev, "retry-force: worktree archive", archiveErr, "")
		return fmt.Errorf("retry-force archive %s: %w", ev.Thread.String(), archiveErr)
	}

	itemID := ev.ProjectItemID
	flipTarget := int64(ev.Thread.Number)
	sysevFlipEnd := d.sysev.Start(ctx, "projects.UpdateStatus", sysevent.ScopeIssue,
		ev.Thread.NameWithOwner, &flipTarget, nil)
	flipErr := d.statusFlipper.FlipStatus(ctx, itemID, config.StatusReady)
	sysevFlipEnd(flipErr)
	if flipErr != nil {
		d.postFallback(ctx, ev, "retry-force: status flip", flipErr, "")
		return fmt.Errorf("retry-force status flip %s: %w", itemID, flipErr)
	}

	// Post a one-line confirmation so the actor sees a clear receipt — the
	// next visible event will be the runner's startup comment on the next
	// poller tick, which can be ≥1 minute away.
	if d.poster != nil {
		body := runner.FormatReplyTo(formatRetryForceSuccess(ev.AuthorLogin), ev.HTMLURL)
		if err := d.poster.Post(ctx, ev.ResolvedSource(), body); err != nil {
			slog.WarnContext(ctx, "bot retry-force: success notice post failed",
				"thread", ev.Thread.String(), "error", err)
		}
	}

	slog.InfoContext(ctx, "bot retry-force: archive done, status flipped to Ready",
		"thread", ev.Thread.String(),
		"item_id", itemID,
		"owner", owner,
		"repo", repo,
	)
	return nil
}

// formatRetryForceSuccess builds the confirmation comment for `/retry
// force`. The actor's mention is included so GitHub notifies them directly
// instead of silently re-flipping the item.
func formatRetryForceSuccess(author string) string {
	var b strings.Builder
	if author != "" {
		b.WriteString("@")
		b.WriteString(author)
		b.WriteString(" ")
	}
	b.WriteString("`/retry force` 完了: dirty worktree は `_archives/` 以下にアーカイブし、status を `Ready` に戻しました。次の poller tick で再走します。")
	return b.String()
}
