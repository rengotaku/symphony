package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// MentionState is the per-mention lifecycle stored in bot_mentions. It is the
// dedup source-of-truth for #236: once a comment_id transitions to RESPONDED
// the on-demand fallback path (#221) must skip the mention to prevent a
// duplicate GitHub comment.
//
// Transitions:
//
//	UNKNOWN → RECEIVED   (poller emitted MentionEvent for the first time)
//	RECEIVED → IN_FLIGHT (dispatcher began processing)
//	IN_FLIGHT → RESPONDED (postReply succeeded)
//	IN_FLIGHT → FAILED   (turn aborted — fallback may still proceed)
//
// UNKNOWN is the zero value used when GetState reads a missing row. It is
// distinct from RECEIVED so callers can tell "never seen" from "seen but
// not yet processed".
type MentionState string

const (
	MentionStateUnknown   MentionState = ""
	MentionStateReceived  MentionState = "received"
	MentionStateInFlight  MentionState = "in_flight"
	MentionStateResponded MentionState = "responded"
	MentionStateFailed    MentionState = "failed"
)

// MentionStore persists mention lifecycle in the bot_mentions table. The
// underlying *sql.DB is shared with the metrics package (same pattern as
// ThreadStore); this type owns no file lifecycle.
type MentionStore struct {
	db *sql.DB
}

// NewMentionStore wraps a shared *sql.DB. Schema creation lives in the metrics
// package migration, so the constructor is trivial.
func NewMentionStore(db *sql.DB) *MentionStore {
	return &MentionStore{db: db}
}

// MarkReceived inserts a fresh row at state=RECEIVED. If the row already
// exists at any state, it is intentionally NOT downgraded — the poller can
// re-deliver the same comment id (restart, ETag miss, etc.) and we must not
// lose progress made by an earlier dispatch.
func (s *MentionStore) MarkReceived(ctx context.Context, commentID int64, key ThreadKey) error {
	const q = `
INSERT INTO bot_mentions (comment_id, thread_key, state)
VALUES (?, ?, ?)
ON CONFLICT(comment_id) DO NOTHING`
	if _, err := s.db.ExecContext(ctx, q, commentID, key.String(), string(MentionStateReceived)); err != nil {
		return fmt.Errorf("mark mention received: %w", err)
	}
	return nil
}

// MarkInFlight transitions the row to IN_FLIGHT and bumps updated_at. If the
// row does not exist (legacy caller wired only IN_FLIGHT without RECEIVED)
// it is upserted with an empty thread_key so the state column still becomes
// the source of truth.
func (s *MentionStore) MarkInFlight(ctx context.Context, commentID int64) error {
	return s.setState(ctx, commentID, MentionStateInFlight)
}

// MarkResponded transitions to RESPONDED. This is the gate the #221 fallback
// path reads via IsResponded to skip already-answered mentions.
func (s *MentionStore) MarkResponded(ctx context.Context, commentID int64) error {
	return s.setState(ctx, commentID, MentionStateResponded)
}

// MarkFailed transitions to FAILED. FAILED rows do NOT short-circuit the
// fallback path — IsResponded returns false — so the dispatcher can still
// run on-demand recovery for the same mention.
func (s *MentionStore) MarkFailed(ctx context.Context, commentID int64) error {
	return s.setState(ctx, commentID, MentionStateFailed)
}

// GetState returns the persisted state for a comment id. When the row does
// not exist it returns (Unknown, false, nil) so callers can distinguish
// "never seen" from a legitimate state value.
func (s *MentionStore) GetState(ctx context.Context, commentID int64) (MentionState, bool, error) {
	const q = `SELECT state FROM bot_mentions WHERE comment_id = ?`
	var raw string
	err := s.db.QueryRowContext(ctx, q, commentID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return MentionStateUnknown, false, nil
	}
	if err != nil {
		return MentionStateUnknown, false, fmt.Errorf("get mention state: %w", err)
	}
	return MentionState(raw), true, nil
}

// IsResponded reports whether the mention has already been answered on
// GitHub. Missing rows return false so a fallback that fires before the
// pool could even MarkReceived still proceeds.
func (s *MentionStore) IsResponded(ctx context.Context, commentID int64) (bool, error) {
	state, _, err := s.GetState(ctx, commentID)
	if err != nil {
		return false, err
	}
	return state == MentionStateResponded, nil
}

// setState upserts the state column. Used by MarkInFlight/Responded/Failed
// so a row created by a legacy caller (without MarkReceived) still has the
// correct state — RESPONDED on a fresh row must remain the source of truth.
func (s *MentionStore) setState(ctx context.Context, commentID int64, state MentionState) error {
	const q = `
INSERT INTO bot_mentions (comment_id, thread_key, state)
VALUES (?, '', ?)
ON CONFLICT(comment_id) DO UPDATE SET
    state = excluded.state,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q, commentID, string(state)); err != nil {
		return fmt.Errorf("set mention state %s: %w", state, err)
	}
	return nil
}
