package bot

import (
	"context"
	"fmt"
	"log/slog"

	"symphony/internal/config"
	"symphony/internal/metrics"
)

// EventRecorder persists one bot timeline event per call so the Issues
// page can render per-thread history that survives daemon restarts.
//
// The recorder is intentionally additive: every call to Record runs
// alongside the existing slog.Info/Warn line, never in place of it.
// slog stays as the operator-facing real-time feed (journalctl / Live
// page), bot_events is the per-issue post-mortem record. A nil
// *EventRecorder is treated as "no DB" so unit tests and disabled-bot
// builds work without further plumbing.
type EventRecorder struct {
	store *metrics.Store
}

// NewEventRecorder returns a recorder that writes to bot_events. A nil
// store yields a nil recorder so callers can pass through unchanged.
func NewEventRecorder(store *metrics.Store) *EventRecorder {
	if store == nil {
		return nil
	}
	return &EventRecorder{store: store}
}

// EventOpt configures the optional fields of a bot_events row. Use the
// WithEvent* helpers — they read more cleanly than bare struct literals
// at call sites that fill 1 or 2 fields out of 5.
type EventOpt func(*metrics.BotEventInsert)

// WithEventActor records who triggered the event (e.g. `user:rengotaku`,
// `bot`, `runner`, `system`). Empty string means "unattributed".
func WithEventActor(actor string) EventOpt {
	return func(e *metrics.BotEventInsert) { e.Actor = actor }
}

// WithEventCommentID records the GitHub comment ID that the event
// references (a mention's source comment or the bot's reply). 0 means
// the event is not tied to a comment.
func WithEventCommentID(id int64) EventOpt {
	return func(e *metrics.BotEventInsert) { e.CommentID = id }
}

// WithEventBody attaches a free-form payload (excerpt of comment text,
// path that was cleared, status transition diff, …). The store truncates
// to BotEventBodyMaxBytes so callers do not need to police size.
func WithEventBody(body string) EventOpt {
	return func(e *metrics.BotEventInsert) { e.Body = body }
}

// Record best-effort persists the event. A nil recorder is a no-op so
// wiring is forgiving in tests. Persistence failures log WARN but never
// surface to the caller — event logging must not break Q&A dispatch.
func (r *EventRecorder) Record(ctx context.Context, key ThreadKey, event string, opts ...EventOpt) {
	if r == nil || r.store == nil {
		return
	}
	ev := metrics.BotEventInsert{
		ThreadKey: key.String(),
		Event:     event,
	}
	for _, opt := range opts {
		opt(&ev)
	}
	if err := r.store.InsertBotEvent(ctx, ev); err != nil {
		slog.WarnContext(ctx, "bot_events insert failed",
			"thread", key.String(),
			"event", event,
			"err", err,
		)
	}
}

// HasAnyEvent reports whether at least one bot_events row exists for the given
// thread. A nil recorder returns false, nil so the Marker Eraser (#334) safely
// treats unrecorded issues as candidates for erasure.
func (r *EventRecorder) HasAnyEvent(ctx context.Context, key ThreadKey) (bool, error) {
	if r == nil || r.store == nil {
		return false, nil
	}
	return r.store.HasBotEventForThread(ctx, key.String())
}

// HasEventOfType reports whether at least one bot_events row with the given
// event type exists for the thread. A nil recorder returns false, nil so
// callers can safely treat the absence of persistence as "event not found".
func (r *EventRecorder) HasEventOfType(ctx context.Context, key ThreadKey, eventType string) (bool, error) {
	if r == nil || r.store == nil {
		return false, nil
	}
	return r.store.HasBotEventOfType(ctx, key.String(), eventType)
}

// RecordStatusTransition is the adapter that satisfies symphony.EventLogger
// from the symphony pipeline (Ready → In progress → In review / Failed,
// plus Failed → Ready on retry re-queue). The body is formatted with the
// human-readable labels from config.StatusName so the timeline reads
// "Ready → In progress" rather than the raw option IDs.
func (r *EventRecorder) RecordStatusTransition(ctx context.Context, nameWithOwner string, number int, from, to string) {
	if r == nil || r.store == nil || nameWithOwner == "" || number <= 0 {
		return
	}
	key := ThreadKey{NameWithOwner: nameWithOwner, Number: number}
	r.Record(ctx, key, "status.transition",
		WithEventActor("system"),
		WithEventBody(fmt.Sprintf("%s → %s", config.StatusName(from), config.StatusName(to))),
	)
}
