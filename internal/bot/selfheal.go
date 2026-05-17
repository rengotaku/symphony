package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// SelfHealReport summarises one daemon-startup pass over bot_threads. Both
// counts are >= 0 and refer to rows the function inspected during this call
// (Checked == total non-empty session_id rows; Invalidated <= Checked).
type SelfHealReport struct {
	Checked     int
	Invalidated int
}

// SelfHealSessions walks every bot_threads row with a non-empty session_id
// and clears session_id on rows whose
// `<ClaudeProjectsDir(home, worktree_path)>/<session_id>.jsonl` no longer
// exists. The next mention on that thread then mints a fresh UUID via
// SessionManager instead of issuing `claude --resume <stale-uuid>` and
// failing with "No conversation found with session ID" (#111).
//
// Triggering conditions (all must hold for a row to be invalidated):
//
//  1. `session_id` is non-empty (uninvolved rows are skipped at SQL level).
//  2. `os.Stat(<host JSONL>)` returns `os.IsNotExist`.
//
// Any other Stat error (permission denied, I/O failure) is logged at WARN
// and the row is left untouched — the issue body's "do not widen the clear
// condition" rule: only physical absence is grounds to invalidate, because
// a 0-byte JSONL is a valid in-progress session.
//
// All errors are non-fatal. A SELECT failure logs WARN and returns a zero
// report so the daemon startup is not blocked by a transient sqlite hiccup;
// per-row UPDATE failures log WARN and continue with the next row. The
// caller (cmd/daemon.go) is expected to log the returned report and never
// treat a non-nil error as a startup blocker.
func SelfHealSessions(ctx context.Context, store *ThreadStore, home string) (SelfHealReport, error) {
	if store == nil {
		return SelfHealReport{}, errors.New("nil thread store")
	}
	rows, err := store.ListSessionRows(ctx)
	if err != nil {
		return SelfHealReport{}, fmt.Errorf("list session rows: %w", err)
	}
	var report SelfHealReport
	for i := range rows {
		row := &rows[i]
		report.Checked++
		jsonl := filepath.Join(ClaudeProjectsDir(home, row.WorktreePath), row.SessionID+".jsonl")
		_, statErr := os.Stat(jsonl)
		if statErr == nil {
			continue
		}
		if !os.IsNotExist(statErr) {
			slog.WarnContext(ctx, "self-heal stat failed; leaving row",
				"thread", row.ThreadKey.String(),
				"err", statErr,
			)
			continue
		}
		if err := store.ClearSession(ctx, row.ThreadKey); err != nil {
			slog.WarnContext(ctx, "self-heal clear failed; leaving row",
				"thread", row.ThreadKey.String(),
				"err", err,
			)
			continue
		}
		report.Invalidated++
		slog.InfoContext(ctx, "self-heal invalidated stale session_id",
			"thread", row.ThreadKey.String(),
			"event", "bot.session.self_heal",
		)
	}
	return report, nil
}
