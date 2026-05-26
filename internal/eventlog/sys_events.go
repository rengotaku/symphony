package eventlog

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	r, closer, err := openJSONLReader(path)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = closer.Close() }()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var out []SysEventRecord
	var n int64
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec SysEventRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			// Skip malformed line rather than aborting the scan — a
			// partial write at crash time should not deny the whole
			// day's data to readers.
			continue
		}
		if !sysEventMatches(rec, f) {
			continue
		}
		n++
		if !countOnly {
			out = append(out, rec)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, fmt.Errorf("eventlog: scan %s: %w", path, err)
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
	r, closer, err := openJSONLReader(path)
	if err != nil {
		return err
	}
	defer func() { _ = closer.Close() }()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec SysEventRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		fn(rec)
	}
	return scanner.Err()
}

// listDateFiles returns the matching jsonl/jsonl.gz files in dir, in
// ascending date order. since/until (RFC3339) are pre-filtered at the
// file-name level with a one-day slack on each side so a daemon whose
// clock drifted across UTC midnight between Ts assignment and file
// open never misses a record. Content filtering in sysEventMatches
// applies the precise predicate.
func listDateFiles(dir, since, until string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("eventlog: read %s: %w", dir, err)
	}
	sinceDate, untilDate := datePruneBounds(since, until)
	var paths []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		date, ok := dateFromName(name)
		if !ok {
			continue
		}
		if sinceDate != "" && date < sinceDate {
			continue
		}
		if untilDate != "" && date > untilDate {
			continue
		}
		paths = append(paths, filepath.Join(dir, name))
	}
	sort.Strings(paths)
	return paths, nil
}

// datePruneBounds returns the file-name date window to keep when
// pre-filtering, widened by one day on each side to absorb UTC
// midnight skew. Empty inputs are passed through unchanged.
func datePruneBounds(since, until string) (sinceDate, untilDate string) {
	if since != "" {
		sinceDate = shiftDateString(since[:min(10, len(since))], -1)
	}
	if until != "" {
		untilDate = shiftDateString(until[:min(10, len(until))], +1)
	}
	return sinceDate, untilDate
}

// shiftDateString shifts a `YYYY-MM-DD` string by deltaDays. Invalid
// inputs are returned unchanged so a malformed bound disables pruning
// rather than truncating it.
func shiftDateString(date string, deltaDays int) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, deltaDays).Format("2006-01-02")
}

// listRecentSysEventFiles returns at most n most-recent jsonl files
// (excluding gz). Used for the bounded MarkAbandonedSysEvents scan.
func listRecentSysEventFiles(dir string, n int) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("eventlog: read %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	if len(names) > n {
		names = names[:n]
	}
	// Restore ascending order so callers can replay in time order.
	sort.Strings(names)
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = filepath.Join(dir, name)
	}
	return out, nil
}

// dateFromName extracts YYYY-MM-DD from a `YYYY-MM-DD.jsonl[.gz]`
// filename. Returns ok=false for anything else so housekeeping leftovers
// (READMEs, lockfiles) are ignored without aborting the scan.
func dateFromName(name string) (string, bool) {
	if len(name) < 16 { // 10 + ".jsonl"
		return "", false
	}
	if name[4] != '-' || name[7] != '-' {
		return "", false
	}
	date := name[:10]
	rest := name[10:]
	if rest != ".jsonl" && rest != ".jsonl.gz" {
		return "", false
	}
	return date, true
}

// openJSONLReader opens a jsonl or jsonl.gz file and returns a Reader
// alongside the underlying io.Closer chain so callers can defer a
// single close.
func openJSONLReader(path string) (io.Reader, io.Closer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("eventlog: open %s: %w", path, err)
	}
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			return nil, nil, fmt.Errorf("eventlog: gzip %s: %w", path, err)
		}
		return gz, &chainCloser{gz: gz, f: f}, nil
	}
	return f, f, nil
}

// chainCloser closes the gzip layer first, then the underlying file.
type chainCloser struct {
	gz io.Closer
	f  io.Closer
}

func (c *chainCloser) Close() error {
	gzErr := c.gz.Close()
	fErr := c.f.Close()
	if gzErr != nil {
		return gzErr
	}
	return fErr
}

// ErrNotFound is returned when a callback expects a record that does
// not exist in the jsonl stream.
var ErrNotFound = errors.New("eventlog: record not found")
