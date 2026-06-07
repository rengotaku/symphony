package eventlog

import (
	"context"
	"path/filepath"
	"sort"
	"time"
)

// SysEventRecord is the on-disk jsonl shape for a sys-events row. Field
// names mirror the SQLite columns so a `jq` query designed against the
// old DB export keeps working on the new files. `Ts` carries the
// write-time RFC3339Nano string — set by the writer, not the caller, so
// jsonl ordering tracks wall-clock arrival even when two ops finish in
// the same microsecond.
//
// Compared to metrics.SysEventInsert/SysEvent:
//
//   - Ts is canonicalized at write time.
//   - There is no monotonically increasing `id` column. Readers that
//     need stable ordering use (Ts, line offset) as the tie-breaker.
//   - TargetNumber is omitempty so absent values do not bloat the file
//     with a noisy `"target_number":null` per line.
type SysEventRecord struct {
	Ts           string `json:"ts"`
	Op           string `json:"op"`
	Phase        string `json:"phase"`
	OpID         string `json:"op_id,omitempty"`
	Scope        string `json:"scope,omitempty"`
	TargetRepo   string `json:"target_repo,omitempty"`
	TargetNumber *int64 `json:"target_number,omitempty"`
	DurationMs   int64  `json:"duration_ms,omitempty"`
	Level        string `json:"level,omitempty"`
	Error        string `json:"error,omitempty"`
	Attrs        string `json:"attrs,omitempty"`
}

// SysEventsFilter mirrors metrics.SysEventsFilter so the web handler can
// keep its existing query shape across the migration. Time bounds use
// RFC3339; unset string fields skip that predicate.
type SysEventsFilter struct {
	Since        string
	Until        string
	Op           string
	Scope        string
	TargetRepo   string
	TargetNumber *int64
	Level        string
	Limit        int
	Offset       int
}

// AppendSysEvent writes one sys-events record. The caller leaves `Ts`
// empty; we stamp it here so a recorder that batches multiple Appends
// without re-reading the clock still gets monotonic timestamps.
func (l *Log) AppendSysEvent(ctx context.Context, r SysEventRecord) error {
	if l == nil {
		return nil
	}
	_ = ctx // reserved for future tracing; persistlog.Append is sync.
	if r.Ts == "" {
		r.Ts = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if r.Level == "" {
		r.Level = "INFO"
	}
	if r.Attrs == "" {
		r.Attrs = "{}"
	}
	return l.appendSys(r)
}

// ListSysEvents scans sys-events jsonl files (including `.gz` for older
// days) and returns rows matching f, ordered by Ts DESC. Limit/Offset
// are applied after sort. The reader is intentionally simple: a few
// hundred thousand lines per day is well within the budget for a linear
// scan, and the web UI's default 200-row limit caps tail size.
func (l *Log) ListSysEvents(ctx context.Context, f SysEventsFilter) ([]SysEventRecord, error) {
	if l == nil {
		return nil, nil
	}
	out, _, err := l.scanSysEvents(ctx, f, false)
	return out, err
}

// CountSysEvents returns the row count matching f (ignoring Limit/Offset).
func (l *Log) CountSysEvents(ctx context.Context, f SysEventsFilter) (int64, error) {
	if l == nil {
		return 0, nil
	}
	cf := f
	cf.Limit = 0
	cf.Offset = 0
	_, n, err := l.scanSysEvents(ctx, cf, true)
	return n, err
}

// scanSysEvents is the shared body of List/Count so a future
// optimization (date-range pruning, indexed metadata) only has to
// change one function.
//
// When countOnly is true the returned slice is nil and only the count
// is populated, saving the sort + slice allocation for the common
// `GET /api/sys-events` total path.
func (l *Log) scanSysEvents(ctx context.Context, f SysEventsFilter, countOnly bool) ([]SysEventRecord, int64, error) {
	dir := filepath.Join(l.root, CategorySysEvents)
	files, err := listDateFiles(dir, f.Since, f.Until)
	if err != nil {
		return nil, 0, err
	}

	var out []SysEventRecord
	var total int64
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		// Open inline; sysEventsFromFile streams without buffering an
		// entire file into memory.
		recs, n, err := readSysEventsFile(p, f, countOnly)
		if err != nil {
			return nil, 0, err
		}
		total += n
		if !countOnly {
			out = append(out, recs...)
		}
	}
	if countOnly {
		return nil, total, nil
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ts > out[j].Ts })
	if f.Offset > 0 {
		if f.Offset >= len(out) {
			return nil, total, nil
		}
		out = out[f.Offset:]
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, total, nil
}

// readSysEventsFile reads one jsonl (or jsonl.gz) file and returns
// matching records. The count is the post-filter match count so
// CountSysEvents agrees with len(ListSysEvents) for the same filter.
func readSysEventsFile(path string, f SysEventsFilter, countOnly bool) ([]SysEventRecord, int64, error) {
	var out []SysEventRecord
	var n int64
	err := scanJSONL(path, func(rec SysEventRecord) error {
		if !sysEventMatches(rec, f) {
			return nil
		}
		n++
		if !countOnly {
			out = append(out, rec)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return out, n, nil
}

// sysEventMatches applies the SysEventsFilter predicates to one record.
func sysEventMatches(r SysEventRecord, f SysEventsFilter) bool {
	if f.Since != "" && r.Ts < f.Since {
		return false
	}
	if f.Until != "" && r.Ts >= f.Until {
		return false
	}
	if f.Op != "" && r.Op != f.Op {
		return false
	}
	if f.Scope != "" && r.Scope != f.Scope {
		return false
	}
	if f.TargetRepo != "" && r.TargetRepo != f.TargetRepo {
		return false
	}
	if f.TargetNumber != nil {
		if r.TargetNumber == nil || *r.TargetNumber != *f.TargetNumber {
			return false
		}
	}
	if f.Level != "" && r.Level != f.Level {
		return false
	}
	return true
}

// MarkAbandonedSysEvents replaces the SQLite UPDATE used to flip
// `start` rows left orphaned by a previous daemon crash. The jsonl
// equivalent walks the sys-events files (today + the most recent
// `.jsonl`) for `phase=start` rows whose op_id never appears with a
// later `ok` / `error` / `abandoned` row, and appends an
// `phase=abandoned` record for each.
//
// Returns the number of synthesized abandoned records.
//
// Implementation notes:
//
//   - We only look at today + yesterday. A daemon down for >24h is rare
//     and the cost of scanning weeks of compressed history each boot
//     would dominate startup latency.
//   - The matching is by op_id; missing op_id (older records before
//     #169 added it) are skipped to avoid false-positive sweeps.
func (l *Log) MarkAbandonedSysEvents(ctx context.Context) (int64, error) {
	if l == nil {
		return 0, nil
	}
	dir := filepath.Join(l.root, CategorySysEvents)
	files, err := listRecentSysEventFiles(dir, 2)
	if err != nil {
		return 0, err
	}
	starts := make(map[string]SysEventRecord)
	closed := make(map[string]struct{})
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if err := iterateSysEvents(p, func(rec SysEventRecord) {
			if rec.OpID == "" {
				return
			}
			switch rec.Phase {
			case "start":
				if _, isClosed := closed[rec.OpID]; !isClosed {
					starts[rec.OpID] = rec
				}
			case "ok", "error", "abandoned":
				closed[rec.OpID] = struct{}{}
				delete(starts, rec.OpID)
			}
		}); err != nil {
			return 0, err
		}
	}
	var n int64
	for opID := range starts {
		abandoned := starts[opID]
		abandoned.Phase = "abandoned"
		abandoned.Level = "WARN"
		abandoned.Ts = time.Now().UTC().Format(time.RFC3339Nano)
		if err := l.appendSys(abandoned); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// iterateSysEvents streams the records of a single sys-events file
// through fn. Used by MarkAbandonedSysEvents where building the full
// slice into memory is wasteful.
func iterateSysEvents(path string, fn func(SysEventRecord)) error {
	return scanJSONL(path, func(rec SysEventRecord) error {
		fn(rec)
		return nil
	})
}
