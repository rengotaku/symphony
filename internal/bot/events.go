package bot

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"symphony/internal/config"
	"symphony/internal/eventlog"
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
//
// #382: dual-writes to the jsonl eventlog (primary) AND the SQLite
// bot_events table (read-compat fallback). The eventlog handle is set
// via WithEventLog; until it is, only SQLite is written.
type EventRecorder struct {
	store *metrics.Store
	log   *eventlog.Log
}

// NewEventRecorder returns a recorder that writes to bot_events. A nil
// store yields a nil recorder so callers can pass through unchanged.
func NewEventRecorder(store *metrics.Store) *EventRecorder {
	if store == nil {
		return nil
	}
	return &EventRecorder{store: store}
}

// WithEventLog wires the jsonl event log so every Record/HasAnyEvent/
// HasEventOfType call dual-writes (or dual-reads) against the
// `<home>/.config/symphony/logs/bot-events/<thread>/YYYY-MM-DD.jsonl`
// layout. Returns the receiver so callers can chain. A nil log is
// permitted — the recorder then behaves as before #382.
func (r *EventRecorder) WithEventLog(log *eventlog.Log) *EventRecorder {
	if r == nil {
		return nil
	}
	r.log = log
	return r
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
	if r == nil {
		return
	}
	ev := metrics.BotEventInsert{
		ThreadKey: key.String(),
		Event:     event,
	}
	for _, opt := range opts {
		opt(&ev)
	}
	// #382: pin one timestamp so the SQLite row, the jsonl record, and
	// bot_threads.last_event_at all carry the same value. SQLite's own
	// `strftime('now')` and eventlog's `time.Now()` diverge by sub-ms,
	// which would otherwise let last_event_at lag the events the UI
	// fetches.
	at := time.Now().UTC().Format(time.RFC3339Nano)
	ev.At = at
	if r.store != nil {
		if err := r.store.InsertBotEvent(ctx, ev); err != nil {
			slog.WarnContext(ctx, "bot_events insert failed",
				"thread", key.String(),
				"event", event,
				"err", err,
			)
		}
	}
	if r.log != nil {
		if err := r.log.AppendBotEvent(ctx, eventlog.BotEventRecord{
			ThreadKey: ev.ThreadKey,
			Event:     ev.Event,
			Body:      ev.Body,
			Actor:     ev.Actor,
			CommentID: ev.CommentID,
			At:        at,
		}); err != nil {
			slog.WarnContext(ctx, "bot_events jsonl insert failed",
				"thread", key.String(),
				"event", event,
				"err", err,
			)
		}
	}
	// last_event_at on bot_threads is maintained inside InsertBotEvent
	// so it survives the eventual SQLite-table drop only after the
	// fan-out path also writes through a single sink; for now the dual
	// write keeps both stores in sync without extra round-trips here.
}

// HasAnyEvent reports whether at least one bot_events row exists for the given
// thread. A nil recorder returns false, nil so the Marker Eraser (#334) safely
// treats unrecorded issues as candidates for erasure.
func (r *EventRecorder) HasAnyEvent(ctx context.Context, key ThreadKey) (bool, error) {
	if r == nil {
		return false, nil
	}
	if r.log != nil {
		has, err := r.log.HasBotEventForThread(ctx, key.String())
		if err == nil && has {
			return true, nil
		}
		if err != nil {
			slog.WarnContext(ctx, "bot_events jsonl HasAnyEvent failed; falling back to sqlite",
				"thread", key.String(), "err", err)
		}
	}
	if r.store == nil {
		return false, nil
	}
	return r.store.HasBotEventForThread(ctx, key.String())
}

// HasEventOfType reports whether at least one bot_events row with the given
// event type exists for the thread. A nil recorder returns false, nil so
// callers can safely treat the absence of persistence as "event not found".
func (r *EventRecorder) HasEventOfType(ctx context.Context, key ThreadKey, eventType string) (bool, error) {
	if r == nil {
		return false, nil
	}
	if r.log != nil {
		has, err := r.log.HasBotEventOfType(ctx, key.String(), eventType)
		if err == nil && has {
			return true, nil
		}
		if err != nil {
			slog.WarnContext(ctx, "bot_events jsonl HasEventOfType failed; falling back to sqlite",
				"thread", key.String(), "event_type", eventType, "err", err)
		}
	}
	if r.store == nil {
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
