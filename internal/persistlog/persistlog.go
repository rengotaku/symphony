// Package persistlog appends JSON records to date-rolling jsonl files and
// runs a housekeeping goroutine that gzip-compresses then deletes old
// files. It is the shared writer underlying event-sourcing logs that #366
// is moving out of SQLite (sys_events, bot_events; later
// worktree-snapshots.jsonl via #377).
//
// Layout (per parent #366 decision):
//
//	<rootDir>/<category>/[<subKey>/]YYYY-MM-DD.jsonl
//	<rootDir>/<category>/[<subKey>/]YYYY-MM-DD.jsonl.gz
//
// Lifecycle:
//
//   - days 0..GzipAfterDays-1: plain `.jsonl` (tail-friendly)
//   - days GzipAfterDays..RetentionDays-1: gzip-compressed `.jsonl.gz`
//   - day >= RetentionDays: deleted
//
// All date arithmetic is in UTC so the boundary is unambiguous across
// daylight-saving transitions and machines in different zones.
package persistlog

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

const (
	// dateLayout is the on-disk YYYY-MM-DD format used in file names.
	dateLayout = "2006-01-02"

	// fileExt is the active jsonl extension.
	fileExt = ".jsonl"

	// gzExt is the suffix appended to fileExt once a file has been
	// rotated to gzip.
	gzExt = ".gz"

	// dirPerm / filePerm follow the existing #154 snapshotter posture
	// (`0o700` / `0o600`) — logs may contain commit messages, repo
	// names, or other operator-visible context, so the daemon keeps
	// them off other local users by default.
	dirPerm  = 0o700
	filePerm = 0o600
)

// dateRe matches a `<YYYY-MM-DD>.jsonl` or `<YYYY-MM-DD>.jsonl.gz` base
// name. Housekeeping ignores files that do not match so foreign content
// (READMEs, half-written rotations from older builds) is never deleted.
var dateRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\.jsonl(\.gz)?$`)

// Writer appends JSON records to a date-rolling jsonl file. One Writer
// instance is bound to one (category, subKey) pair. It is safe for
// concurrent Append from many goroutines.
//
// The Writer does NOT stat the file on every write: it tracks the last
// observed UTC date and reopens the file descriptor only when the date
// rolls over. External rotations (housekeeping gzip'ing today's file)
// cannot happen because housekeeping skips files dated today.
type Writer struct {
	rootDir  string
	category string
	subKey   string
	nowFn    func() time.Time

	mu       sync.Mutex
	file     *os.File
	buf      *bufio.Writer
	openDate string // YYYY-MM-DD of currently-open file; "" means not yet opened
}

// Option configures a Writer or Housekeeper at construction time.
type Option func(*options)

type options struct {
	nowFn func() time.Time
}

// WithClock overrides the clock used for date-boundary detection and
// housekeeping age comparisons. Tests pass a controllable clock; the
// production path uses time.Now.
func WithClock(now func() time.Time) Option {
	return func(o *options) { o.nowFn = now }
}

func applyOptions(opts []Option) *options {
	o := &options{nowFn: time.Now}
	for _, fn := range opts {
		fn(o)
	}
	return o
}

// NewWriter returns a Writer bound to <rootDir>/<category>/[<subKey>/].
// subKey may be empty to omit the level. The directory is created on
// first Append (lazy), not here, so a misconfigured rootDir does not
// blow up daemon startup before logging is even needed.
func NewWriter(rootDir, category, subKey string, opts ...Option) (*Writer, error) {
	if rootDir == "" {
		return nil, errors.New("persistlog: rootDir is required")
	}
	if category == "" {
		return nil, errors.New("persistlog: category is required")
	}
	o := applyOptions(opts)
	return &Writer{
		rootDir:  rootDir,
		category: category,
		subKey:   subKey,
		nowFn:    o.nowFn,
	}, nil
}

// dir returns the directory containing today's file (no trailing slash).
func (w *Writer) dir() string {
	if w.subKey == "" {
		return filepath.Join(w.rootDir, w.category)
	}
	return filepath.Join(w.rootDir, w.category, w.subKey)
}

// pathFor returns the absolute path of the jsonl file for the given UTC
// date (YYYY-MM-DD).
func (w *Writer) pathFor(date string) string {
	return filepath.Join(w.dir(), date+fileExt)
}

// Append marshals record to JSON, appends a single line terminated by
// '\n', and flushes the buffered writer so the line is visible to other
// readers (e.g. `tail -f`) immediately. fsync is deliberately NOT
// called — see issue #373's "やってはいけないこと" — so the OS page
// cache absorbs the write cost.
func (w *Writer) Append(record any) error {
	line, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("persistlog: marshal: %w", err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	today := w.nowFn().UTC().Format(dateLayout)
	if w.openDate != today {
		if err := w.rotateLocked(today); err != nil {
			return err
		}
	}

	if _, err := w.buf.Write(line); err != nil {
		return fmt.Errorf("persistlog: write line: %w", err)
	}
	if err := w.buf.WriteByte('\n'); err != nil {
		return fmt.Errorf("persistlog: write newline: %w", err)
	}
	// Flush so concurrent readers see the line immediately. The bufio
	// layer still amortizes the small Write/WriteByte split above into
	// a single underlying write(2), which is the main reason to use it.
	if err := w.buf.Flush(); err != nil {
		return fmt.Errorf("persistlog: flush: %w", err)
	}
	return nil
}

// Close flushes and releases the current file descriptor. Safe to call
// multiple times. After Close, the next Append reopens the file.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closeLocked()
}

func (w *Writer) closeLocked() error {
	if w.file == nil {
		return nil
	}
	var firstErr error
	if w.buf != nil {
		if err := w.buf.Flush(); err != nil {
			firstErr = err
		}
		w.buf = nil
	}
	if err := w.file.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	w.file = nil
	w.openDate = ""
	return firstErr
}

// rotateLocked closes the current fd (if any) and opens the file for
// the given date, creating parent directories on demand. Must be called
// with w.mu held.
func (w *Writer) rotateLocked(date string) error {
	if err := w.closeLocked(); err != nil {
		// Best-effort: log via slog rather than failing the Append.
		// Losing the old fd is benign because we are about to open a
		// new one for a different date.
		slog.Warn("persistlog: close previous file failed (continuing)", "err", err)
	}
	if err := os.MkdirAll(w.dir(), dirPerm); err != nil {
		return fmt.Errorf("persistlog: mkdir %s: %w", w.dir(), err)
	}
	path := w.pathFor(date)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, filePerm)
	if err != nil {
		return fmt.Errorf("persistlog: open %s: %w", path, err)
	}
	w.file = f
	w.buf = bufio.NewWriter(f)
	w.openDate = date
	return nil
}

// HousekeeperConfig configures the housekeeping goroutine.
type HousekeeperConfig struct {
	// RootDir is the directory under which all categories live.
	// Subdirectories (one per category, optionally one more per sub-key)
	// are walked recursively.
	RootDir string
	// GzipAfterDays: files with a file-name date strictly older than
	// (today - GzipAfterDays days) get compressed. Must be >= 1.
	GzipAfterDays int
	// RetentionDays: files older than (today - RetentionDays days) get
	// deleted. 0 disables deletion. Must be 0 or > GzipAfterDays.
	RetentionDays int
	// Interval is the housekeeping sweep period after the initial
	// startup sweep. Defaults to 24h when zero.
	Interval time.Duration
}

// Housekeeper compresses and deletes aged-out persistlog files.
type Housekeeper struct {
	cfg   HousekeeperConfig
	nowFn func() time.Time
}

// NewHousekeeper validates cfg and returns a ready-to-Run housekeeper.
func NewHousekeeper(cfg HousekeeperConfig, opts ...Option) (*Housekeeper, error) {
	if cfg.RootDir == "" {
		return nil, errors.New("persistlog: housekeeper RootDir is required")
	}
	if cfg.GzipAfterDays < 1 {
		return nil, fmt.Errorf("persistlog: GzipAfterDays must be >= 1, got %d", cfg.GzipAfterDays)
	}
	if cfg.RetentionDays != 0 && cfg.RetentionDays <= cfg.GzipAfterDays {
		return nil, fmt.Errorf("persistlog: RetentionDays (%d) must be 0 or > GzipAfterDays (%d)",
			cfg.RetentionDays, cfg.GzipAfterDays)
	}
	if cfg.Interval == 0 {
		cfg.Interval = 24 * time.Hour
	}
	o := applyOptions(opts)
	return &Housekeeper{cfg: cfg, nowFn: o.nowFn}, nil
}

// Run executes a sweep immediately, then sweeps every Interval until
// ctx is canceled. Returns ctx.Err() at shutdown so callers can
// distinguish clean shutdown from an unexpected exit.
func (h *Housekeeper) Run(ctx context.Context) error {
	h.sweepLogging(ctx)

	t := time.NewTicker(h.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			h.sweepLogging(ctx)
		}
	}
}

func (h *Housekeeper) sweepLogging(ctx context.Context) {
	if err := h.Sweep(ctx); err != nil {
		slog.WarnContext(ctx, "persistlog: housekeeping sweep failed",
			"root", h.cfg.RootDir, "err", err)
	}
}

// Sweep performs a single housekeeping pass: gzip-then-delete. Exported
// so tests can advance the clock and invoke deterministic sweeps without
// driving the ticker. Idempotent: re-running on the same tree is a
// no-op.
func (h *Housekeeper) Sweep(ctx context.Context) error {
	root := h.cfg.RootDir
	info, err := os.Stat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("persistlog: stat root: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("persistlog: root %s is not a directory", root)
	}

	today := h.nowFn().UTC().Truncate(24 * time.Hour)

	return filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			// Surface the dir error but keep walking — a single
			// transient mkdir/rmdir race shouldn't abort the sweep.
			slog.WarnContext(ctx, "persistlog: walk entry failed (continuing)",
				"path", path, "err", walkErr)
			return nil
		}
		if d.IsDir() {
			return nil
		}
		base := d.Name()
		m := dateRe.FindStringSubmatch(base)
		if m == nil {
			return nil
		}
		fileDate, err := time.ParseInLocation(dateLayout, m[1], time.UTC)
		if err != nil {
			return nil
		}
		ageDays := int(today.Sub(fileDate).Hours() / 24)
		isGz := m[2] == gzExt

		switch {
		case h.cfg.RetentionDays > 0 && ageDays >= h.cfg.RetentionDays:
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				slog.WarnContext(ctx, "persistlog: delete failed",
					"path", path, "err", err)
			}
		case !isGz && ageDays >= h.cfg.GzipAfterDays:
			if err := compressFile(path); err != nil {
				slog.WarnContext(ctx, "persistlog: gzip failed",
					"path", path, "err", err)
			}
		}
		return nil
	})
}

// compressFile gzip-compresses path → path+".gz" and removes the
// original on success. Atomic: writes to path+".gz.tmp" first then
// renames so a crash mid-compression cannot leave a half-written
// `.jsonl.gz` that future sweeps would treat as authoritative. If the
// `.gz` already exists (e.g. an aborted retry), the existing file is
// trusted and the source is removed.
func compressFile(src string) error {
	dst := src + gzExt
	if _, err := os.Stat(dst); err == nil {
		// Already compressed by a previous sweep. Defensive: just
		// drop the source if it somehow survived.
		if rmErr := os.Remove(src); rmErr != nil && !os.IsNotExist(rmErr) {
			return fmt.Errorf("persistlog: remove stale source %s: %w", src, rmErr)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("persistlog: stat %s: %w", dst, err)
	}

	tmp := dst + ".tmp"
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("persistlog: open source %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, filePerm)
	if err != nil {
		return fmt.Errorf("persistlog: create tmp %s: %w", tmp, err)
	}
	gw := gzip.NewWriter(out)
	if _, err := io.Copy(gw, in); err != nil {
		_ = gw.Close()
		_ = out.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("persistlog: copy to gzip: %w", err)
	}
	if err := gw.Close(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("persistlog: close gzip: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("persistlog: close tmp: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("persistlog: rename %s -> %s: %w", tmp, dst, err)
	}
	if err := os.Remove(src); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("persistlog: remove source %s: %w", src, err)
	}
	return nil
}
