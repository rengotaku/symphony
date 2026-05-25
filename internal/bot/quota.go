package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"symphony/internal/config"
)

// QuotaMode is the bucket key under which a thread's cap counters live.
// The dispatcher derives it directly from the event's Project v2 Status
// (#77 removed the bot.Mode enum layer). Q&A remains as the bucket used
// when no Status is present so synthesized events (legacy tests, dispatch
// paths that don't carry a Project v2 Status) still increment something
// instead of silently sharing a counter with PR Ops.
//
// The string values are persisted in bot_quota.mode and MUST stay stable.
type QuotaMode string

const (
	// QuotaModeQA is the fallback bucket used for events without a
	// resolved Project v2 Status (synthesized events in tests, or events
	// that arrive before Status is set). It mirrors the pre-#60 "single
	// mode-agnostic counter" semantics for callers that did not pass a
	// status.
	QuotaModeQA QuotaMode = "qa"
	// QuotaModeIssueOps is the bucket for Backlog runs.
	QuotaModeIssueOps QuotaMode = "issue_ops"
	// QuotaModePROps is the bucket for In Review runs.
	QuotaModePROps QuotaMode = "pr_ops"
)

// quotaModeFromStatus maps a Project v2 Status option ID to its quota
// bucket. An empty status falls through to QuotaModeQA (synthesized
// events / pre-#30 callers); any other unmapped status is a hard error so
// the caller can early-abort the run instead of defaulting to a more
// permissive bucket.
//
// Commands (#354) map to QuotaModeQA: command-board issues are read-only
// utility threads that only do mention-driven Q&A — they never spawn the
// IssueOps implementation flow, so the cheaper Q&A bucket is the right fit
// (and matches the "" → QA fallback semantics).
func quotaModeFromStatus(statusOptionID string) (QuotaMode, error) {
	switch statusOptionID {
	case "", config.StatusCommands:
		return QuotaModeQA, nil
	case config.StatusBacklog, config.StatusFirstThing, config.StatusDiscussion:
		return QuotaModeIssueOps, nil
	case config.StatusInReview:
		return QuotaModePROps, nil
	}
	return "", fmt.Errorf("quota mode resolve: unsupported status option id %q", statusOptionID)
}

// QuotaKey identifies one (thread, mode) cap bucket.
type QuotaKey struct {
	Thread ThreadKey
	Mode   QuotaMode
}

// QuotaState holds the per-(thread, mode) cap counters. Mirrors the
// shape of the legacy mode-agnostic ThreadState quota fields so the
// throttle / cost-cap helpers can switch over with a minimal diff.
type QuotaState struct {
	Key               QuotaKey
	TurnsInWindow     int
	WindowStartedAt   time.Time
	LastResponseAt    time.Time
	TotalInputTokens  int64
	TotalOutputTokens int64
	WarningPostedAt   time.Time
	CostCapNotifiedAt time.Time
}

// QuotaStore is the slice of ThreadStore the dispatcher needs to drive
// per-mode cap counters. Pulled out so dispatcher tests can substitute
// an in-memory fake instead of standing up SQLite.
type QuotaStore interface {
	GetQuota(ctx context.Context, key QuotaKey) (QuotaState, bool, error)
	RecordQuotaTurn(ctx context.Context, key QuotaKey, turnsInWindow int, windowStartedAt, lastResponseAt time.Time, totalIn, totalOut int64) error
	MarkQuotaWarning(ctx context.Context, key QuotaKey, at time.Time) error
	MarkQuotaCostCap(ctx context.Context, key QuotaKey, at time.Time) error
	ResetQuotaWindow(ctx context.Context, key QuotaKey) error
}

// GetQuota returns the persisted quota state for (thread, mode). When no
// row exists Get returns a zero-valued QuotaState (with Key populated)
// and ok=false so callers can distinguish "first turn" from "row exists
// with zero counters".
func (s *ThreadStore) GetQuota(ctx context.Context, key QuotaKey) (QuotaState, bool, error) {
	const q = `SELECT turns_in_window, window_started_at, last_response_at,
                  total_input_tokens, total_output_tokens,
                  warning_posted_at, cost_cap_notified_at
              FROM bot_quota WHERE thread_key = ? AND mode = ?`
	var (
		st              = QuotaState{Key: key}
		windowStartText string
		lastRespText    string
		warningText     string
		costCapText     string
	)
	err := s.db.QueryRowContext(ctx, q, key.Thread.String(), string(key.Mode)).Scan(
		&st.TurnsInWindow,
		&windowStartText,
		&lastRespText,
		&st.TotalInputTokens,
		&st.TotalOutputTokens,
		&warningText,
		&costCapText,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return st, false, nil
	}
	if err != nil {
		return st, false, fmt.Errorf("query bot_quota: %w", err)
	}
	for _, p := range []struct {
		col  string
		text string
		into *time.Time
	}{
		{"window_started_at", windowStartText, &st.WindowStartedAt},
		{"last_response_at", lastRespText, &st.LastResponseAt},
		{"warning_posted_at", warningText, &st.WarningPostedAt},
		{"cost_cap_notified_at", costCapText, &st.CostCapNotifiedAt},
	} {
		t, perr := parseStoredTime(p.text)
		if perr != nil {
			return st, true, fmt.Errorf("parse %s %q: %w", p.col, p.text, perr)
		}
		*p.into = t
	}
	return st, true, nil
}

// RecordQuotaTurn persists a successful turn against the (thread, mode)
// counters. The row is created on first turn so callers do not have to
// pre-seed bot_quota.
func (s *ThreadStore) RecordQuotaTurn(ctx context.Context, key QuotaKey, turnsInWindow int, windowStartedAt, lastResponseAt time.Time, totalIn, totalOut int64) error {
	const q = `
INSERT INTO bot_quota (thread_key, mode, turns_in_window, window_started_at, last_response_at, total_input_tokens, total_output_tokens, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key, mode) DO UPDATE SET
    turns_in_window = excluded.turns_in_window,
    window_started_at = excluded.window_started_at,
    last_response_at = excluded.last_response_at,
    total_input_tokens = excluded.total_input_tokens,
    total_output_tokens = excluded.total_output_tokens,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q,
		key.Thread.String(),
		string(key.Mode),
		turnsInWindow,
		formatStoredTime(windowStartedAt),
		formatStoredTime(lastResponseAt),
		totalIn,
		totalOut,
	); err != nil {
		return fmt.Errorf("record bot_quota turn: %w", err)
	}
	return nil
}

// MarkQuotaWarning records the time the turn-cap warning was emitted for
// the (thread, mode) bucket. Idempotent: the dispatcher gates the post
// on WarningPostedAt being zero, so the column should only ever go from
// zero to a real timestamp before a window roll.
func (s *ThreadStore) MarkQuotaWarning(ctx context.Context, key QuotaKey, at time.Time) error {
	return s.markQuotaFlag(ctx, key, "warning_posted_at", at)
}

// MarkQuotaCostCap records the time the token-cap notification was
// emitted for the (thread, mode) bucket. Same idempotency contract as
// MarkQuotaWarning.
func (s *ThreadStore) MarkQuotaCostCap(ctx context.Context, key QuotaKey, at time.Time) error {
	return s.markQuotaFlag(ctx, key, "cost_cap_notified_at", at)
}

// ResetQuotaWindow clears the warning flag when the (thread, mode)'s
// rolling window rolls over. Other counters are intentionally NOT
// reset — RecordQuotaTurn writes the post-roll values.
func (s *ThreadStore) ResetQuotaWindow(ctx context.Context, key QuotaKey) error {
	const q = `UPDATE bot_quota SET warning_posted_at = '', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE thread_key = ? AND mode = ?`
	if _, err := s.db.ExecContext(ctx, q, key.Thread.String(), string(key.Mode)); err != nil {
		return fmt.Errorf("reset bot_quota window: %w", err)
	}
	return nil
}

func (s *ThreadStore) markQuotaFlag(ctx context.Context, key QuotaKey, column string, at time.Time) error {
	q := fmt.Sprintf(`
INSERT INTO bot_quota (thread_key, mode, %s, created_at, updated_at)
VALUES (?, ?, ?, strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now'), strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now'))
ON CONFLICT(thread_key, mode) DO UPDATE SET
    %s = excluded.%s,
    updated_at = strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now')`, column, column, column)
	if _, err := s.db.ExecContext(ctx, q, key.Thread.String(), string(key.Mode), formatStoredTime(at)); err != nil {
		return fmt.Errorf("mark bot_quota %s: %w", column, err)
	}
	return nil
}
