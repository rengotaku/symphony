// Package ghtailer reads the sandbox action log written by the gh PATH
// shim (#416, sandbox/bin/gh) and forwards each `kind:"gh_invoke"` entry
// to a Recorder so it lands in the github_api_calls table.
//
// The log is per-run (created by bot.ensureRunStateDir and torn down by
// the same defer) so Tail does not need offset / inode bookkeeping: one
// read at run end covers every entry exactly once. A daemon restart
// mid-run also clears the state dir, so the log can never be re-ingested.
package ghtailer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

// Recorder is the subset of metrics.Recorder this package needs. It
// mirrors the shape used by internal/runner/ghclient so the same store
// receives gh CLI calls regardless of which path (host helper, sandbox
// shim) emitted them.
type Recorder interface {
	RecordGitHubAPICall(ctx context.Context, subcommand, endpoint, repo string, exitCode int, durationMs int64, calledAt time.Time) error
}

// invokeLine is the JSON envelope produced by sandbox/bin/gh. Fields not
// listed here (command, is_write) are intentionally ignored: command is
// log-only, is_write is consumed by the salvage Stop hook on the sandbox
// side and has no meaning for the github_api_calls table.
type invokeLine struct {
	TS         string `json:"ts"`
	Kind       string `json:"kind"`
	Subcommand string `json:"subcommand"`
	Endpoint   string `json:"endpoint"`
	Repo       string `json:"repo"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
}

// Tail reads path and forwards every gh_invoke entry to rec. Returns the
// number of rows forwarded. A nil recorder, an empty path, or a missing
// file are all no-ops (returns 0, nil) so callers can wire this in
// unconditionally — the bot runner always calls it, the coding flow may
// or may not have an action log.
//
// Parse errors on individual lines are skipped (best-effort: a truncated
// final line or a non-gh hook entry in the same file must not abort the
// whole tail). Recorder errors are NOT propagated either — the metrics
// path is best-effort by design; we keep counting rows that were
// successfully forwarded.
func Tail(ctx context.Context, rec Recorder, path string) (int, error) {
	if rec == nil || path == "" {
		return 0, nil
	}
	f, err := os.Open(path) //nolint:gosec // path is host-controlled (per-run state dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer func() { _ = f.Close() }()
	return tailFromReader(ctx, rec, f)
}

func tailFromReader(ctx context.Context, rec Recorder, r io.Reader) (int, error) {
	scanner := bufio.NewScanner(r)
	// 1 MB per-line cap: the shim already truncates the command echo to
	// 4 KB; even with redaction noise the per-line envelope stays well
	// under 64 KB. The cap exists to prevent a corrupted file from
	// allocating unbounded memory.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	count := 0
	for scanner.Scan() {
		raw := scanner.Bytes()
		if len(raw) == 0 || raw[0] != '{' {
			continue
		}
		var inv invokeLine
		if err := json.Unmarshal(raw, &inv); err != nil {
			continue
		}
		if inv.Kind != "gh_invoke" {
			continue
		}
		calledAt, perr := time.Parse(time.RFC3339Nano, inv.TS)
		if perr != nil || calledAt.IsZero() {
			calledAt = time.Now().UTC()
		}
		_ = rec.RecordGitHubAPICall(ctx, inv.Subcommand, inv.Endpoint, inv.Repo, inv.ExitCode, inv.DurationMs, calledAt.UTC())
		count++
	}
	if err := scanner.Err(); err != nil {
		return count, err
	}
	return count, nil
}
