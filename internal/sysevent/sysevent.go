// Package sysevent records daemon boundary-operation lifecycle events
// (op.start / op.ok / op.error / heartbeat) to the sys_events table.
//
// Design decisions from issue #169:
//   - (5) DB は高レベルライフサイクルのみ、詳細トレースは slog 側
//   - (7) DB 書き込み失敗は slog.Warn のみで握り潰し、本体オペは継続
//   - (3) 高頻度 op (FetchItems) は 1 分窓 heartbeat 集約
//   - (4) scope=issue の op で target_number != nil の場合 bot_events にも追記
package sysevent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"symphony/internal/eventlog"
	"symphony/internal/metrics"
)

const (
	ScopeDaemon = "daemon"
	ScopeIssue  = "issue"

	PhaseStart     = "start"
	PhaseOK        = "ok"
	PhaseError     = "error"
	PhaseHeartbeat = "heartbeat"
	PhaseAbandoned = "abandoned"
	PhaseStartup   = "startup"

	OpDaemonStartup     = "daemon.startup"
	OpWorktreeGCRemoved = "worktree.gc_removed"
	OpWorktreeGCSkipped = "worktree.gc_skipped"
)

// botEventOps is the whitelist of ops whose ok/error events fan-out to
// bot_events when scope=issue and target_number != nil (decision (4)).
var botEventOps = map[string]bool{
	"projects.UpdateStatus":     true,
	"worktree.AddIssueWorktree": true,
	"worktree.Remove":           true,
	"runner.Run":                true,
	"issues.PostComment":        true,
	"issues.FetchComments":      true,
}

// heartbeatWindow accumulates ok events for a single (op, targetRepo) key
// within a 1-minute window.
type heartbeatWindow struct {
	windowStart time.Time
	op          string
	scope       string
	targetRepo  string
	count       int64
	totalDurMs  int64
}

// Recorder records sys_events lifecycle entries. A nil *Recorder is safe
// and is treated as a no-op everywhere — tests and disabled-metrics builds
// work without further plumbing.
//
// #382: a Recorder dual-writes every event to the jsonl eventlog (primary)
// AND the SQLite table (read-compat fallback). Both writes are best-effort:
// a jsonl failure does not block SQLite, and vice versa. The eventlog
// handle is set via WithEventLog; until it is, only SQLite is written
// (legacy behavior, used by unit tests that don't wire eventlog).
type Recorder struct {
	store    *metrics.Store
	log      *eventlog.Log
	failures int64 // atomic; incremented on each DB write failure

	hbMu     sync.Mutex
	hbWindow time.Duration // default 1 minute
	windows  map[string]*heartbeatWindow
}

// NewRecorder returns a recorder backed by store. nil store returns a
// recorder that only increments the failure counter (no-op DB path).
func NewRecorder(store *metrics.Store) *Recorder {
	return &Recorder{
		store:    store,
		hbWindow: time.Minute,
		windows:  make(map[string]*heartbeatWindow),
	}
}

// WithEventLog wires the jsonl event log so every sys_events row also lands
// in `<home>/.config/symphony/logs/sys-events/YYYY-MM-DD.jsonl`. Returns
// the receiver so callers can chain. nil log is permitted — the recorder
// then writes only SQLite as before #382.
func (r *Recorder) WithEventLog(log *eventlog.Log) *Recorder {
	if r == nil {
		return nil
	}
	r.log = log
	return r
}

// WriteFailures returns the cumulative count of DB write failures since
// process start. Used by the daemon health-check endpoint (decision (7)).
func (r *Recorder) WriteFailures() int64 {
	if r == nil {
		return 0
	}
	return atomic.LoadInt64(&r.failures)
}

// Start records an op.start event and returns an end function that MUST be
// deferred. The end function records op.ok or op.error with duration_ms.
//
// attrs is optional structured context (e.g. {"project_id": "..."}).
// DB failures are slog.Warn only — the body operation always continues.
func (r *Recorder) Start(ctx context.Context, op, scope, targetRepo string, targetNumber *int64, attrs map[string]any) (end func(err error)) {
	if r == nil {
		return func(error) {}
	}
	opID := uuid.New().String()
	start := time.Now()

	r.write(ctx, metrics.SysEventInsert{
		Op:           op,
		Phase:        PhaseStart,
		OpID:         opID,
		Scope:        scope,
		TargetRepo:   targetRepo,
		TargetNumber: targetNumber,
		Level:        "INFO",
		Attrs:        marshalAttrs(attrs),
	})

	return func(err error) {
		dur := time.Since(start).Milliseconds()
		phase := PhaseOK
		level := "INFO"
		errStr := ""
		if err != nil {
			phase = PhaseError
			level = "ERROR"
			errStr = err.Error()
		}
		ev := metrics.SysEventInsert{
			Op:           op,
			Phase:        phase,
			OpID:         opID,
			Scope:        scope,
			TargetRepo:   targetRepo,
			TargetNumber: targetNumber,
			DurationMs:   dur,
			Level:        level,
			Error:        errStr,
			Attrs:        marshalAttrs(attrs),
		}
		r.write(ctx, ev)
		if scope == ScopeIssue && targetNumber != nil && botEventOps[op] {
			r.fanOutBotEvent(ctx, op, phase, targetRepo, *targetNumber, errStr)
		}
	}
}

// StartHeartbeat is for high-frequency ops like projects.FetchItems.
// No op.start row is written; ok calls are accumulated in a 1-minute
// window and flushed as a single heartbeat row.
// Errors are always recorded individually (not aggregated).
func (r *Recorder) StartHeartbeat(ctx context.Context, op, scope, targetRepo string) (end func(err error)) {
	if r == nil {
		return func(error) {}
	}
	opID := uuid.New().String()
	start := time.Now()

	return func(err error) {
		dur := time.Since(start).Milliseconds()
		if err != nil {
			r.write(ctx, metrics.SysEventInsert{
				Op:         op,
				Phase:      PhaseError,
				OpID:       opID,
				Scope:      scope,
				TargetRepo: targetRepo,
				DurationMs: dur,
				Level:      "ERROR",
				Error:      err.Error(),
			})
			return
		}
		r.accumulateHeartbeat(ctx, op, scope, targetRepo, dur)
	}
}

// FlushHeartbeats writes any pending heartbeat windows to DB. Called by
// the daemon on shutdown and by tests after a batch of calls.
func (r *Recorder) FlushHeartbeats(ctx context.Context) {
	if r == nil {
		return
	}
	r.hbMu.Lock()
	pending := make([]*heartbeatWindow, 0, len(r.windows))
	for k, w := range r.windows {
		pending = append(pending, w)
		delete(r.windows, k)
	}
	r.hbMu.Unlock()

	for _, w := range pending {
		r.flushHeartbeat(ctx, w)
	}
}

func (r *Recorder) accumulateHeartbeat(ctx context.Context, op, scope, targetRepo string, durMs int64) {
	r.hbMu.Lock()
	defer r.hbMu.Unlock()

	key := op + "\x00" + targetRepo
	w, ok := r.windows[key]
	now := time.Now()

	if !ok || now.Sub(w.windowStart) >= r.hbWindow {
		// Flush expired window before starting a new one.
		if ok {
			old := w
			r.hbMu.Unlock()
			r.flushHeartbeat(ctx, old)
			r.hbMu.Lock()
		}
		r.windows[key] = &heartbeatWindow{
			windowStart: now,
			op:          op,
			scope:       scope,
			targetRepo:  targetRepo,
			count:       1,
			totalDurMs:  durMs,
		}
		return
	}
	w.count++
	w.totalDurMs += durMs
}

func (r *Recorder) flushHeartbeat(ctx context.Context, w *heartbeatWindow) {
	if w.count == 0 {
		return
	}
	avgDur := w.totalDurMs / w.count
	attrs := fmt.Sprintf(`{"count":%d,"avg_duration_ms":%d,"window_start":%q}`,
		w.count, avgDur, w.windowStart.UTC().Format(time.RFC3339))
	r.write(ctx, metrics.SysEventInsert{
		Op:         w.op,
		Phase:      PhaseHeartbeat,
		OpID:       uuid.New().String(),
		Scope:      w.scope,
		TargetRepo: w.targetRepo,
		DurationMs: avgDur,
		Level:      "INFO",
		Attrs:      attrs,
	})
}

func (r *Recorder) fanOutBotEvent(ctx context.Context, op, phase, targetRepo string, targetNumber int64, errStr string) {
	threadKey := fmt.Sprintf("%s#%d", targetRepo, targetNumber)
	event := op + "." + phase
	body := ""
	if errStr != "" {
		body = errStr
	}
	if r.store != nil {
		if err := r.store.InsertBotEvent(ctx, metrics.BotEventInsert{
			ThreadKey: threadKey,
			Event:     event,
			Body:      body,
			Actor:     "system",
		}); err != nil {
			slog.WarnContext(ctx, "sysevent: bot_events fan-out failed",
				"thread", threadKey, "event", event, "err", err)
		}
	}
	if r.log != nil {
		if err := r.log.AppendBotEvent(ctx, eventlog.BotEventRecord{
			ThreadKey: threadKey,
			Event:     event,
			Body:      body,
			Actor:     "system",
		}); err != nil {
			slog.WarnContext(ctx, "sysevent: bot_events jsonl fan-out failed",
				"thread", threadKey, "event", event, "err", err)
		}
	}
}

func (r *Recorder) write(ctx context.Context, ev metrics.SysEventInsert) {
	if r.store != nil {
		if err := r.store.InsertSysEvent(ctx, ev); err != nil {
			atomic.AddInt64(&r.failures, 1)
			slog.WarnContext(ctx, "sysevent: DB write failed (non-fatal)",
				"op", ev.Op, "phase", ev.Phase, "err", err)
		}
	}
	if r.log != nil {
		if err := r.log.AppendSysEvent(ctx, sysEventInsertToRecord(ev)); err != nil {
			atomic.AddInt64(&r.failures, 1)
			slog.WarnContext(ctx, "sysevent: jsonl write failed (non-fatal)",
				"op", ev.Op, "phase", ev.Phase, "err", err)
		}
	}
}

// sysEventInsertToRecord adapts the SQLite insert struct onto the jsonl
// record shape. Ts is left empty so AppendSysEvent stamps it at write
// time — keeping clock canonicalization on one side of the API.
func sysEventInsertToRecord(ev metrics.SysEventInsert) eventlog.SysEventRecord {
	return eventlog.SysEventRecord{
		Op:           ev.Op,
		Phase:        ev.Phase,
		OpID:         ev.OpID,
		Scope:        ev.Scope,
		TargetRepo:   ev.TargetRepo,
		TargetNumber: ev.TargetNumber,
		DurationMs:   ev.DurationMs,
		Level:        ev.Level,
		Error:        ev.Error,
		Attrs:        ev.Attrs,
	}
}

func marshalAttrs(attrs map[string]any) string {
	if len(attrs) == 0 {
		return "{}"
	}
	b, err := json.Marshal(attrs)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// RecordPoint writes a single standalone event with no matching start/end
// pair. Use for one-shot conditions detected externally (e.g.
// pool.spawn.died_early) where the lifecycle Start/end pattern would be
// misleading.
func (r *Recorder) RecordPoint(ctx context.Context, op, scope, targetRepo string, targetNumber *int64, durationMs int64, level, errStr, attrs string) {
	if r == nil {
		return
	}
	r.write(ctx, metrics.SysEventInsert{
		Op:           op,
		Phase:        PhaseError,
		OpID:         uuid.New().String(),
		Scope:        scope,
		TargetRepo:   targetRepo,
		TargetNumber: targetNumber,
		DurationMs:   durationMs,
		Level:        level,
		Error:        errStr,
		Attrs:        attrs,
	})
}

// RecordStartup records a one-shot daemon.startup event to sys_events.
// Called once at daemon boot so System Log shows when the daemon (re)started.
// attrs includes pid and version for operator identification (#423).
func (r *Recorder) RecordStartup(ctx context.Context, version string) {
	if r == nil {
		return
	}
	attrs := fmt.Sprintf(`{"pid":%d,"version":%q}`, os.Getpid(), version)
	r.write(ctx, metrics.SysEventInsert{
		Op:    OpDaemonStartup,
		Phase: PhaseStartup,
		OpID:  uuid.New().String(),
		Scope: ScopeDaemon,
		Level: "INFO",
		Attrs: attrs,
	})
}

// RecordOK writes a single standalone ok event without a matching start. Use
// for one-shot outcomes where the lifecycle Start/end pattern would be
// misleading — e.g. GC scan results (gc_removed, gc_skipped).
// attrs must be valid JSON; callers may pass "{}" for empty.
func (r *Recorder) RecordOK(ctx context.Context, op, scope, targetRepo string, targetNumber *int64, durationMs int64, attrs string) {
	if r == nil {
		return
	}
	if attrs == "" {
		attrs = "{}"
	}
	r.write(ctx, metrics.SysEventInsert{
		Op:           op,
		Phase:        PhaseOK,
		OpID:         uuid.New().String(),
		Scope:        scope,
		TargetRepo:   targetRepo,
		TargetNumber: targetNumber,
		DurationMs:   durationMs,
		Level:        "INFO",
		Attrs:        attrs,
	})
}

// ThreadKeyFromParts reconstructs the bot thread_key from owner/repo and
// issue number. Exported so callers that only have these parts can form the
// key without importing the bot package.
func ThreadKeyFromParts(nameWithOwner string, number int64) string {
	return fmt.Sprintf("%s#%d", nameWithOwner, number)
}

// ParseTargetNumber extracts the issue number embedded in a worktree path
// following the convention `<repo>--feat-issue-<N>-<hash>`. Returns nil
// when the path does not match — callers use this for best-effort annotation.
func ParseTargetNumber(worktreePath string) *int64 {
	base := worktreePath
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	// Pattern: <repo>--feat-issue-<N>-<hash>
	const marker = "--feat-issue-"
	idx := strings.Index(base, marker)
	if idx < 0 {
		return nil
	}
	rest := base[idx+len(marker):]
	numStr, _, _ := strings.Cut(rest, "-")
	n, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}
