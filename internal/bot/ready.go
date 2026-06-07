package bot

import (
	"context"
	"fmt"
	"log/slog"

	"symphony/internal/config"
)

// ReadyFlipDispatcher dispatches a daemon run for items that have just entered
// Ready status.
type ReadyFlipDispatcher interface {
	Dispatch(ctx context.Context, item Item) error
}

// ReadyFlipStore is the DB interface ReadyFlipRunner needs for thread-level state.
type ReadyFlipStore interface {
	GetLastSeenStatus(ctx context.Context, key ThreadKey) (string, error)
	SetLastSeenStatus(ctx context.Context, key ThreadKey, status string) error
}

// ReadyFlipRunner implements ReadyFlipDispatcher.
// When an item enters Ready status it records the transition so the symphony
// poller's impl runner can handle execution. Re-entry is suppressed via
// last_seen_status to prevent duplicate dispatches across poll ticks.
type ReadyFlipRunner struct {
	cfg    *config.Config
	store  ReadyFlipStore
	events *EventRecorder
}

// NewReadyFlipRunner creates a ReadyFlipRunner.
func NewReadyFlipRunner(
	cfg *config.Config,
	store ReadyFlipStore,
) *ReadyFlipRunner {
	return &ReadyFlipRunner{
		cfg:   cfg,
		store: store,
	}
}

// WithEventRecorder attaches a bot_events recorder.
func (r *ReadyFlipRunner) WithEventRecorder(ev *EventRecorder) *ReadyFlipRunner {
	r.events = ev
	return r
}

// Dispatch implements ReadyFlipDispatcher.
func (r *ReadyFlipRunner) Dispatch(ctx context.Context, item Item) error {
	_, _, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("ready flip: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	lastSeen, err := r.store.GetLastSeenStatus(ctx, item.Thread)
	if err != nil {
		return fmt.Errorf("ready flip: get last seen status: %w", err)
	}

	// Re-entry guard: already dispatched for this Ready transition.
	if lastSeen == r.cfg.GetString("status_ready_id") {
		slog.InfoContext(ctx, "ready flip: already dispatched, skipping",
			"item", item.ProjectItemID, "thread", item.Thread.String(), "event", "bot.ready_flip.skip")
		r.events.Record(ctx, item.Thread, "bot.ready_flip.skip", WithEventActor("system"))
		return nil
	}

	// Update last_seen_status to Ready immediately to prevent re-fire.
	if setErr := r.store.SetLastSeenStatus(ctx, item.Thread, r.cfg.GetString("status_ready_id")); setErr != nil {
		slog.WarnContext(ctx, "ready flip: set last seen status failed",
			"item", item.ProjectItemID, "error", setErr)
	}

	return nil
}
