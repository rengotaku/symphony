package symphony

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"symphony/internal/config"
	"symphony/internal/projects"
	"symphony/internal/ratelimit"
	"symphony/internal/runner"
	"symphony/internal/runner/retry"
	"symphony/internal/sysevent"
)

// ProjectClient abstracts GitHub Projects v2 operations for testability.
type ProjectClient interface {
	FetchItems(ctx context.Context, projectID string, filterOptionIDs ...string) ([]projects.Item, error)
	UpdateStatus(ctx context.Context, projectID, itemID, fieldID, optionID string) error
}

// EventLogger records main-pipeline status transitions to the bot_events
// table so the Issues page timeline includes Ready → In progress →
// (In review | Failed) hops. Implemented in cmd/daemon.go by adapting
// bot.EventRecorder; nil here is a valid no-op (used by tests / when
// metrics is disabled).
type EventLogger interface {
	RecordStatusTransition(ctx context.Context, nameWithOwner string, number int, from, to string)
}

// FailedResetHandler is called when an item transitions to Failed status.
// It removes the 🚀 reaction and skip-tasks marker when the item was started
// via the 🚀 fast-path, enabling the user to retry by re-applying the reaction.
// nil is a valid no-op (used when metrics or bot is disabled).
type FailedResetHandler interface {
	ResetOnFailed(ctx context.Context, nameWithOwner string, issueNumber int) error
}

// Poller polls GitHub Projects v2 and dispatches ready items to the runner.
type Poller struct {
	client             ProjectClient
	runner             Runner
	state              *State
	cfg                *config.Config
	wg                 sync.WaitGroup
	scheduler          *retry.Scheduler // nil means retry polling is disabled
	events             EventLogger      // nil means do not persist transitions
	rateLimitState     *ratelimit.State // nil means no rate-limit suppression
	sysev              *sysevent.Recorder
	failedResetHandler FailedResetHandler  // nil means no reaction reset on failure
	projectLabel       string              // label for "project=" log field; "" → uses project_id from cfg
	tracker            *ConcurrencyTracker // global gate; nil → per-project State.Len()
}

func NewPoller(client ProjectClient, r Runner, state *State, cfg *config.Config) *Poller {
	return &Poller{
		client: client,
		runner: r,
		state:  state,
		cfg:    cfg,
	}
}

// WithScheduler wires the retry scheduler so the poller also processes Failed
// items and re-queues eligible ones as Ready.
func (p *Poller) WithScheduler(s *retry.Scheduler) *Poller {
	p.scheduler = s
	return p
}

// WithEventLogger wires the bot_events recorder so main-pipeline status
// transitions surface on the Issues page timeline. Pass nil to disable.
func (p *Poller) WithEventLogger(e EventLogger) *Poller {
	p.events = e
	return p
}

// WithRateLimitState wires the shared rate-limit posture state. When set,
// poll checks ShouldSkipDispatch before fetching Ready items: if the runner
// is in warning or exceeded cooldown mode, new dispatch is suppressed while
// in-flight runners are left to complete.
func (p *Poller) WithRateLimitState(s *ratelimit.State) *Poller {
	p.rateLimitState = s
	return p
}

// WithSysEventRecorder wires the sysevent recorder for poller lifecycle events.
func (p *Poller) WithSysEventRecorder(r *sysevent.Recorder) *Poller {
	p.sysev = r
	return p
}

// WithFailedResetHandler wires the handler that resets the 🚀 reaction and
// skip-tasks marker when an item transitions to Failed. When nil (the default),
// no reset is performed.
func (p *Poller) WithFailedResetHandler(h FailedResetHandler) *Poller {
	p.failedResetHandler = h
	return p
}

// WithProjectLabel sets the human-readable project identifier emitted as
// "project" in every structured log line. Multi-project mode passes the
// project URL; single-project mode leaves it empty (falls back to project_id).
func (p *Poller) WithProjectLabel(label string) *Poller {
	p.projectLabel = label
	return p
}

// WithConcurrencyTracker wires the global concurrency gate shared across all
// per-project Pollers. When set, poll() checks the tracker's total in-flight
// count against max_concurrent_runs instead of the per-project State.Len().
func (p *Poller) WithConcurrencyTracker(t *ConcurrencyTracker) *Poller {
	p.tracker = t
	return p
}

// projectLog returns the value for the "project" structured log field.
// Returns the explicit label when set, otherwise the project_id from config.
func (p *Poller) projectLog() string {
	if p.projectLabel != "" {
		return p.projectLabel
	}
	return p.cfg.GetString("project_id")
}

// inFlightLen returns the number of in-flight items used to gate dispatch.
// When a ConcurrencyTracker is wired it counts across all projects (global);
// otherwise it falls back to the per-project State (single-project / legacy).
func (p *Poller) inFlightLen() int {
	if p.tracker != nil {
		return p.tracker.Len()
	}
	return p.state.Len()
}

// trackAcquire increments the global tracker when wired.
func (p *Poller) trackAcquire() {
	if p.tracker != nil {
		p.tracker.inc()
	}
}

// trackRelease decrements the global tracker when wired.
func (p *Poller) trackRelease() {
	if p.tracker != nil {
		p.tracker.dec()
	}
}

// SchedulerEnabled reports whether the retry scheduler is wired.
// A false return means processFailedForRetry will be skipped every poll cycle.
func (p *Poller) SchedulerEnabled() bool { return p.scheduler != nil }

// recordTransition is a nil-safe helper that drops the call when item is
// missing the repo/number coordinates needed to build a ThreadKey (e.g.
// DraftIssue rows that slip through upstream filtering).
func (p *Poller) recordTransition(ctx context.Context, item projects.Item, from, to string) {
	if p.events == nil || item.NameWithOwner == "" || item.Number == 0 {
		return
	}
	p.events.RecordStatusTransition(ctx, item.NameWithOwner, item.Number, from, to)
}

// Run starts the polling loop and blocks until ctx is cancelled.
// It waits for any in-flight runners to finish before returning.
func (p *Poller) Run(ctx context.Context) error {
	slog.InfoContext(ctx, "poller started",
		"interval", p.cfg.GetDuration("poller.interval"),
		"project", p.projectLog())
	ticker := time.NewTicker(p.cfg.GetDuration("poller.interval"))
	defer ticker.Stop()

	// Poll immediately on startup.
	if err := p.poll(ctx); err != nil {
		slog.ErrorContext(ctx, "poll error", "error", err, "project", p.projectLog())
	}

	for {
		select {
		case <-ctx.Done():
			slog.InfoContext(ctx, "poller stopping, draining in-flight runners", "project", p.projectLog())
			p.wg.Wait()
			slog.InfoContext(ctx, "poller stopped", "project", p.projectLog())
			return nil
		case <-ticker.C:
			if err := p.poll(ctx); err != nil {
				slog.ErrorContext(ctx, "poll error", "error", err, "project", p.projectLog())
			}
		}
	}
}

// maxConcurrent returns the configured concurrent run limit. Falls back to 3
// when MaxConcurrentRuns is zero (e.g. Config constructed directly in tests).
func (p *Poller) maxConcurrent() int {
	if n := p.cfg.GetInt("symphony.max_concurrent_runs"); n > 0 {
		return n
	}
	return 3
}

// poll fetches Ready items and dispatches any not yet in-progress.
// Concurrency is bounded by MaxConcurrentRuns (default 3; see [symphony] max_concurrent_runs).
func (p *Poller) poll(ctx context.Context) error {
	// Re-queue Failed items that are eligible for auto retry.
	if p.scheduler != nil {
		if err := p.processFailedForRetry(ctx); err != nil {
			slog.ErrorContext(ctx, "retry re-queue error", "error", err)
		}
	}

	// Suppress new Ready item pickup when rate-limit warning/exceeded is active.
	// In-flight runners are not affected: they continue to completion.
	if p.rateLimitState != nil {
		if skip, reason, until := p.rateLimitState.ShouldSkipDispatch(time.Now()); skip {
			slog.InfoContext(ctx, "[rate_limit] dispatch suppressed, skipping new pickup",
				"reason", reason,
				"until", until.Format(time.RFC3339),
				"project", p.projectLog())
			return nil
		}
	}

	sysevFetchEnd := p.sysev.StartHeartbeat(ctx, "projects.FetchItems", sysevent.ScopeDaemon, "")
	items, err := p.client.FetchItems(ctx, p.cfg.GetString("project_id"), config.StatusReady)
	sysevFetchEnd(err)
	if err != nil {
		return fmt.Errorf("fetch ready items: %w", err)
	}

	for _, item := range items {
		if p.inFlightLen() >= p.maxConcurrent() {
			slog.DebugContext(ctx, "max concurrency reached, skipping", "item", item.ID, "project", p.projectLog())
			break
		}
		if !p.state.TryAcquire(item) {
			continue
		}
		p.trackAcquire()

		slog.InfoContext(ctx, "dispatching item", "id", item.ID, "title", item.Title, "url", item.URL, "project", p.projectLog())

		itemNum := int64(item.Number)
		sysevUpdEnd := p.sysev.Start(ctx, "projects.UpdateStatus", sysevent.ScopeIssue,
			item.NameWithOwner, &itemNum, nil)
		updErr := p.client.UpdateStatus(ctx, p.cfg.GetString("project_id"), item.ID, p.cfg.GetString("status_field_id"), config.StatusInProgress)
		sysevUpdEnd(updErr)
		if updErr != nil {
			p.state.Release(item.ID)
			p.trackRelease()
			slog.ErrorContext(ctx, "failed to update status to in-progress", "item", item.ID, "error", updErr, "project", p.projectLog())
			continue
		}
		p.recordTransition(ctx, item, config.StatusReady, config.StatusInProgress)

		opts := p.resolveRunOptions(ctx, item.ID)
		p.wg.Add(1)
		go p.runItem(ctx, item, opts)
	}
	return nil
}

// processFailedForRetry fetches Failed items and transitions eligible ones to Ready.
func (p *Poller) processFailedForRetry(ctx context.Context) error {
	sysevFailedEnd := p.sysev.StartHeartbeat(ctx, "projects.FetchItems", sysevent.ScopeDaemon, "")
	failedItems, err := p.client.FetchItems(ctx, p.cfg.GetString("project_id"), config.StatusFailed)
	sysevFailedEnd(err)
	if err != nil {
		return fmt.Errorf("fetch failed items: %w", err)
	}

	now := time.Now()
	for _, item := range failedItems {
		decision, err := p.scheduler.DecideRetry(ctx, item.ID, now)
		if err != nil {
			slog.ErrorContext(ctx, "retry decision error", "item", item.ID, "error", err, "project", p.projectLog())
			continue
		}
		if !decision.ShouldRetry {
			slog.DebugContext(ctx, "retry denied", "item", item.ID, "reason", decision.DenyReason, "project", p.projectLog())
			continue
		}
		if now.Before(decision.NextRetryAt) {
			slog.DebugContext(ctx, "retry not yet due", "item", item.ID,
				"nextRetryAt", decision.NextRetryAt.Format(time.RFC3339), "project", p.projectLog())
			continue
		}
		slog.InfoContext(ctx, "re-queuing failed item for auto retry",
			"item", item.ID, "cause", decision.PrevCause, "nextAttempt", decision.NextAttempt, "project", p.projectLog())
		requeueNum := int64(item.Number)
		sysevRequeueEnd := p.sysev.Start(ctx, "projects.UpdateStatus", sysevent.ScopeIssue,
			item.NameWithOwner, &requeueNum, nil)
		updateErr := p.client.UpdateStatus(ctx, p.cfg.GetString("project_id"), item.ID, p.cfg.GetString("status_field_id"), config.StatusReady)
		sysevRequeueEnd(updateErr)
		if updateErr != nil {
			slog.ErrorContext(ctx, "failed to re-queue item", "item", item.ID, "error", updateErr, "project", p.projectLog())
			continue
		}
		p.recordTransition(ctx, item, config.StatusFailed, config.StatusReady)
	}
	return nil
}

// resolveRunOptions computes RunOptions for the next execution of itemID.
// Falls back to first-run defaults if the scheduler is not wired or lookup fails.
// Always sets Phase=PhaseImpl because the symphony poller is exclusively the
// implementation path (Ready → In progress → PR creation).
func (p *Poller) resolveRunOptions(ctx context.Context, itemID string) runner.RunOptions {
	if p.scheduler == nil {
		return runner.RunOptions{Attempt: 1, Phase: runner.PhaseImpl}
	}
	prevCause, nextAttempt := p.scheduler.NextRunOptions(ctx, itemID)
	return runner.RunOptions{Attempt: nextAttempt, PrevCause: prevCause, Phase: runner.PhaseImpl}
}

// runItem executes the runner for one item, updating GitHub status on completion.
// A 30-second shutdown context ensures the final status write lands even after the
// main context is cancelled.
func (p *Poller) runItem(ctx context.Context, item projects.Item, opts runner.RunOptions) {
	defer p.wg.Done()
	defer p.state.Release(item.ID)
	defer p.trackRelease()

	runErr := p.runner.Run(ctx, item, opts)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	runItemNum := int64(item.Number)
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			return
		}
		slog.ErrorContext(ctx, "runner failed", "item", item.ID, "error", runErr, "project", p.projectLog())
		sysevFailEnd := p.sysev.Start(shutdownCtx, "projects.UpdateStatus", sysevent.ScopeIssue,
			item.NameWithOwner, &runItemNum, nil)
		updateErr := p.client.UpdateStatus(shutdownCtx, p.cfg.GetString("project_id"), item.ID, p.cfg.GetString("status_field_id"), config.StatusFailed)
		sysevFailEnd(updateErr)
		if updateErr != nil {
			slog.ErrorContext(ctx, "failed to update status to failed", "item", item.ID, "error", updateErr, "project", p.projectLog())
			return
		}
		p.recordTransition(shutdownCtx, item, config.StatusInProgress, config.StatusFailed)
		if p.failedResetHandler != nil {
			var rfe *runner.RunFailedError
			if errors.As(runErr, &rfe) && retry.ClassifyCause(rfe.Cause).Class == retry.PolicyClassAuto {
				slog.InfoContext(shutdownCtx, "poller: skipping failed reset: auto-retry cause",
					"item", item.ID, "cause", rfe.Cause, "project", p.projectLog())
			} else if resetErr := p.failedResetHandler.ResetOnFailed(shutdownCtx, item.NameWithOwner, item.Number); resetErr != nil {
				slog.WarnContext(shutdownCtx, "poller: failed reset handler error",
					"item", item.ID, "thread", item.NameWithOwner, "error", resetErr, "project", p.projectLog())
			}
		}
		return
	}

	sysevReviewEnd := p.sysev.Start(shutdownCtx, "projects.UpdateStatus", sysevent.ScopeIssue,
		item.NameWithOwner, &runItemNum, nil)
	updateErr := p.client.UpdateStatus(shutdownCtx, p.cfg.GetString("project_id"), item.ID, p.cfg.GetString("status_field_id"), config.StatusInReview)
	sysevReviewEnd(updateErr)
	if updateErr != nil {
		slog.ErrorContext(ctx, "failed to update status to in-review", "item", item.ID, "error", updateErr, "project", p.projectLog())
	} else {
		p.recordTransition(shutdownCtx, item, config.StatusInProgress, config.StatusInReview)
	}
	slog.InfoContext(ctx, "item completed", "id", item.ID, "title", item.Title, "project", p.projectLog())
}

// Once fetches Ready items and optionally processes them. With dryRun=true it only lists.
func Once(ctx context.Context, client ProjectClient, cfg *config.Config, r Runner, dryRun bool) ([]projects.Item, error) {
	items, err := client.FetchItems(ctx, cfg.GetString("project_id"), config.StatusReady)
	if err != nil {
		return nil, fmt.Errorf("fetch ready items: %w", err)
	}

	if dryRun || len(items) == 0 {
		return items, nil
	}

	item := items[0]
	slog.InfoContext(ctx, "processing item", "id", item.ID, "title", item.Title, "url", item.URL)

	if err := client.UpdateStatus(ctx, cfg.GetString("project_id"), item.ID, cfg.GetString("status_field_id"), config.StatusInProgress); err != nil {
		return items, fmt.Errorf("update status: %w", err)
	}

	runErr := r.Run(ctx, item, runner.RunOptions{Attempt: 1, Phase: runner.PhaseImpl})
	if runErr != nil {
		updateErr := client.UpdateStatus(ctx, cfg.GetString("project_id"), item.ID, cfg.GetString("status_field_id"), config.StatusFailed)
		return items, errors.Join(fmt.Errorf("runner: %w", runErr), updateErr)
	}

	if updateErr := client.UpdateStatus(ctx, cfg.GetString("project_id"), item.ID, cfg.GetString("status_field_id"), config.StatusInReview); updateErr != nil {
		return items, fmt.Errorf("update status to in-review: %w", updateErr)
	}
	return items, nil
}
