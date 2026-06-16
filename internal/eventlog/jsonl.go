package eventlog

import (
	"bufio"
	"compress/gzip"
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

// jsonl buffer sizes shared by every eventlog jsonl scan. 64 KiB initial
// keeps the common short line off the re-alloc path; 4 MiB ceiling lets a
// gzip-expanded sys-events `attrs` blob through without a
// bufio.ErrTooLong. These bounds are load-bearing for behavior
// compatibility — do not tune them without a migration plan.
const (
	jsonlScanInitBuf = 64 * 1024
	jsonlScanMaxBuf  = 4 * 1024 * 1024
)

// errStopScan is the sentinel a scanJSONL callback returns to halt the
// scan early without surfacing an error (e.g. the first-match fast-exit
// readers). It never escapes scanJSONL.
var errStopScan = errors.New("eventlog: stop scan")

// ErrNotFound is returned when a callback expects a record that does
// not exist in the jsonl stream.
var ErrNotFound = errors.New("eventlog: record not found")

// NewLineScanner returns a bufio.Scanner over r configured with the
// given initial and maximum buffer sizes. It centralizes the
// scanner.Buffer(make([]byte, ...), ...) boilerplate shared by the jsonl
// readers here and the proxy access-log parser.
func NewLineScanner(r io.Reader, initBuf, maxBuf int) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, initBuf), maxBuf)
	return s
}

// scanJSONL opens path (transparently handling a `.gz` suffix), scans it
// line by line with the shared jsonl buffer, and invokes fn for every
// decoded record. Empty lines and lines that fail to json.Unmarshal are
// skipped — a partial write at crash time must not deny the rest of the
// file to readers. A callback returning errStopScan halts the scan
// without error (first-match fast exit); any other callback error is
// returned verbatim.
func scanJSONL[T any](path string, fn func(T) error) error {
	r, closer, err := openJSONLReader(path)
	if err != nil {
		return err
	}
	defer func() { _ = closer.Close() }()

	scanner := NewLineScanner(r, jsonlScanInitBuf, jsonlScanMaxBuf)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec T
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if err := fn(rec); err != nil {
			if errors.Is(err, errStopScan) {
				return nil
			}
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("eventlog: scan %s: %w", path, err)
	}
	return nil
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

// listDateFiles returns the matching jsonl/jsonl.gz files in dir, in
// ascending date order. since/until (RFC3339) are pre-filtered at the
// file-name level with a one-day slack on each side so a daemon whose
// clock drifted across UTC midnight between Ts assignment and file
// open never misses a record. Content filtering applies the precise
// predicate.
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

// DailyJSONLBucket appends jsonl lines to per-day files inside dir.
// File handles are reused across writes targeted at the same day to
// avoid open/close churn on the typical "rows come in time-sorted by
// SQLite query" path. Out-of-order writes work but re-open the file
// each time the day flips.
type DailyJSONLBucket struct {
	dir         string
	currentDate string
	file        *os.File
	buf         *bufio.Writer
}

// NewDailyJSONLBucket returns a bucket that writes per-day jsonl files
// under dir. The directory is expected to already exist.
func NewDailyJSONLBucket(dir string) (*DailyJSONLBucket, error) {
	return &DailyJSONLBucket{dir: dir}, nil
}

// Write appends record as one jsonl line to the per-day file selected by
// the YYYY-MM-DD prefix of ts.
func (b *DailyJSONLBucket) Write(ts string, record any) error {
	date := ts[:min(10, len(ts))]
	if len(date) != 10 || date[4] != '-' || date[7] != '-' {
		return fmt.Errorf("eventlog: bad timestamp %q", ts)
	}
	if date != b.currentDate {
		if err := b.flushClose(); err != nil {
			return err
		}
		path := filepath.Join(b.dir, date+".jsonl")
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("eventlog: open %s: %w", path, err)
		}
		b.file = f
		b.buf = bufio.NewWriter(f)
		b.currentDate = date
	}
	line, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("eventlog: marshal: %w", err)
	}
	if _, err := b.buf.Write(line); err != nil {
		return fmt.Errorf("eventlog: write: %w", err)
	}
	if err := b.buf.WriteByte('\n'); err != nil {
		return fmt.Errorf("eventlog: write newline: %w", err)
	}
	return nil
}

func (b *DailyJSONLBucket) flushClose() error {
	if b.file == nil {
		return nil
	}
	var firstErr error
	if b.buf != nil {
		if err := b.buf.Flush(); err != nil {
			firstErr = err
		}
		b.buf = nil
	}
	if err := b.file.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	b.file = nil
	b.currentDate = ""
	return firstErr
}

// Close flushes any buffered data and releases the open fd.
func (b *DailyJSONLBucket) Close() error {
	if b == nil {
		return nil
	}
	return b.flushClose()
}
