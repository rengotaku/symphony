// Package detectionevent records GitHub event detection lag into the
// detection_events table. The recorder mirrors the sysevent.Recorder
// contract: DB write failures are logged as slog.Warn and never propagate
// to the caller (the bot's primary operations must always continue).
package detectionevent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"symphony/internal/metrics"
)

// detectionStore is the subset of metrics.Store the Recorder depends on.
type detectionStore interface {
	InsertDetectionEvent(ctx context.Context, ev metrics.DetectionEventInsert) error
	UpdateDetectionEventStarted(ctx context.Context, kind, externalID string) error
	UpdateDetectionEventCompleted(ctx context.Context, kind, externalID string) error
	UpdateDetectionEventSkipReason(ctx context.Context, kind, externalID, skipReason string) error
}

// Recorder records detection_events rows. A nil *Recorder is safe and is
// treated as a no-op everywhere, matching the sysevent.Recorder contract.
type Recorder struct {
	store detectionStore
}

// NewRecorder returns a Recorder backed by store.
func NewRecorder(store detectionStore) *Recorder {
	return &Recorder{store: store}
}

// RecordReaction records that a GitHub reaction was first detected by the daemon.
// content is the reaction emoji name (e.g. "rocket"). userLogin is the GitHub login.
func (r *Recorder) RecordReaction(ctx context.Context, threadKey, externalID string, githubCreatedAt time.Time, op, content, userLogin string) {
	if r == nil {
		return
	}
	attrs := marshalAttrs(map[string]any{
		"content":    content,
		"user_login": userLogin,
	})
	r.write(ctx, metrics.DetectionEventInsert{
		Kind:            "reaction",
		ThreadKey:       threadKey,
		ExternalID:      externalID,
		GithubCreatedAt: githubCreatedAt,
		Op:              op,
		Attrs:           attrs,
	})
}

// RecordComment records that a GitHub issue comment was first detected by the daemon.
func (r *Recorder) RecordComment(ctx context.Context, threadKey, externalID string, githubCreatedAt time.Time, op, userLogin string) {
	if r == nil {
		return
	}
	attrs := marshalAttrs(map[string]any{
		"user_login": userLogin,
	})
	r.write(ctx, metrics.DetectionEventInsert{
		Kind:            "issue_comment",
		ThreadKey:       threadKey,
		ExternalID:      externalID,
		GithubCreatedAt: githubCreatedAt,
		Op:              op,
		Attrs:           attrs,
	})
}

// RecordStarted marks the dispatch start time for the detection row identified
// by (kind, externalID). A nil Recorder or nil store is a no-op.
func (r *Recorder) RecordStarted(ctx context.Context, kind, externalID string) {
	if r == nil || r.store == nil {
		return
	}
	if err := r.store.UpdateDetectionEventStarted(ctx, kind, externalID); err != nil {
		slog.WarnContext(ctx, "detectionevent: started_at update failed (non-fatal)",
			"kind", kind, "external_id", externalID, "err", err)
	}
}

// RecordCompleted marks the dispatch completion time for the detection row
// identified by (kind, externalID). A nil Recorder or nil store is a no-op.
func (r *Recorder) RecordCompleted(ctx context.Context, kind, externalID string) {
	if r == nil || r.store == nil {
		return
	}
	if err := r.store.UpdateDetectionEventCompleted(ctx, kind, externalID); err != nil {
		slog.WarnContext(ctx, "detectionevent: completed_at update failed (non-fatal)",
			"kind", kind, "external_id", externalID, "err", err)
	}
}

// RecordSkipReason sets skip_reason for the row identified by (kind, externalID).
// It is a no-op when called on a nil Recorder, when skipReason is empty, or when
// skip_reason is already set (first-write-wins). DB failures are logged but never
// propagated so the caller's primary operation is unaffected.
func (r *Recorder) RecordSkipReason(ctx context.Context, kind, externalID, skipReason string) {
	if r == nil || r.store == nil || skipReason == "" {
		return
	}
	if err := r.store.UpdateDetectionEventSkipReason(ctx, kind, externalID, skipReason); err != nil {
		slog.WarnContext(ctx, "detectionevent: skip_reason update failed (non-fatal)",
			"kind", kind, "external_id", externalID, "skip_reason", skipReason, "err", err)
	}
}

func (r *Recorder) write(ctx context.Context, ev metrics.DetectionEventInsert) {
	if r.store == nil {
		return
	}
	if err := r.store.InsertDetectionEvent(ctx, ev); err != nil {
		slog.WarnContext(ctx, "detectionevent: DB write failed (non-fatal)",
			"kind", ev.Kind, "external_id", ev.ExternalID, "err", err)
	}
}

func marshalAttrs(attrs map[string]any) string {
	if len(attrs) == 0 {
		return "{}"
	}
	b, err := json.Marshal(attrs)
	if err != nil {
		return fmt.Sprintf(`{"marshal_error":%q}`, err.Error())
	}
	return string(b)
}
