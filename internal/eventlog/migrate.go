package eventlog

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// markerExt is the suffix appended to a category root to record that the
// one-shot migration ran. Presence of the file means "don't replay" —
// the daemon trusts the marker and never re-runs the export.
const markerExt = ".migrated"

// MigrateSysEvents performs a one-shot SQLite → jsonl export of all
// rows in the `sys_events` table. Rows are bucketed by their `ts` UTC
// date and appended to the corresponding `YYYY-MM-DD.jsonl` file.
//
// Idempotency:
//
//	A sentinel file `<root>/sys-events/.migrated` is created on success.
//	Subsequent calls observe the sentinel and return immediately.
//
// Returns the number of rows exported (0 on no-op replay).
func MigrateSysEvents(ctx context.Context, root string, db *sql.DB) (int64, error) {
	if root == "" {
		return 0, errors.New("eventlog: migrate sys: root is required")
	}
	if db == nil {
		return 0, nil
	}
	dir := filepath.Join(root, CategorySysEvents)
	marker := filepath.Join(dir, markerExt)
	if _, err := os.Stat(marker); err == nil {
		return 0, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("eventlog: mkdir %s: %w", dir, err)
	}

	const q = `SELECT ts, op, phase, op_id, scope, target_repo, target_number,
	                   duration_ms, level, error, attrs
	            FROM sys_events
	            ORDER BY ts, id`
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		// Missing table = nothing to export. The daemon may not have
		// created the SQLite schema in a fresh install.
		if isMissingTableErr(err) {
			return 0, writeMarker(marker)
		}
		return 0, fmt.Errorf("eventlog: select sys_events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	bucket, err := newDailyJSONLBucket(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = bucket.Close() }()

	var total int64
	for rows.Next() {
		var (
			ts, op, phase, opID, scope, targetRepo string
			targetNumber                           sql.NullInt64
			durationMs                             int64
			level, errText, attrs                  string
		)
		if scanErr := rows.Scan(&ts, &op, &phase, &opID, &scope, &targetRepo,
			&targetNumber, &durationMs, &level, &errText, &attrs); scanErr != nil {
			return total, fmt.Errorf("eventlog: scan sys_events: %w", scanErr)
		}
		rec := SysEventRecord{
			Ts:         normalizeTs(ts),
			Op:         op,
			Phase:      phase,
			OpID:       opID,
			Scope:      scope,
			TargetRepo: targetRepo,
			DurationMs: durationMs,
			Level:      level,
			Error:      errText,
			Attrs:      attrs,
		}
		if targetNumber.Valid {
			n := targetNumber.Int64
			rec.TargetNumber = &n
		}
		if err := bucket.write(rec.Ts, rec); err != nil {
			return total, err
		}
		total++
	}
	if err := rows.Err(); err != nil {
		return total, fmt.Errorf("eventlog: sys_events rows: %w", err)
	}
	if err := bucket.Close(); err != nil {
		return total, err
	}
	if err := writeMarker(marker); err != nil {
		return total, err
	}
	return total, nil
}

// MigrateBotEvents performs a one-shot SQLite → jsonl export of all
// rows in the `bot_events` table. Rows are bucketed first by sanitized
// thread_key, then by `at` UTC date. Sentinel:
// `<root>/bot-events/.migrated`.
func MigrateBotEvents(ctx context.Context, root string, db *sql.DB) (int64, error) {
	if root == "" {
		return 0, errors.New("eventlog: migrate bot: root is required")
	}
	if db == nil {
		return 0, nil
	}
	dir := filepath.Join(root, CategoryBotEvents)
	marker := filepath.Join(dir, markerExt)
	if _, err := os.Stat(marker); err == nil {
		return 0, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("eventlog: mkdir %s: %w", dir, err)
	}

	const q = `SELECT id, thread_key, event, body, actor, comment_id, at
	            FROM bot_events ORDER BY at, id`
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		if isMissingTableErr(err) {
			return 0, writeMarker(marker)
		}
		return 0, fmt.Errorf("eventlog: select bot_events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	buckets := make(map[string]*dailyJSONLBucket)
	defer func() {
		for _, b := range buckets {
			_ = b.Close()
		}
	}()

	var total int64
	for rows.Next() {
		var (
			id        int64
			threadKey string
			event     string
			body      string
			actor     string
			commentID int64
			at        string
		)
		if scanErr := rows.Scan(&id, &threadKey, &event, &body, &actor, &commentID, &at); scanErr != nil {
			return total, fmt.Errorf("eventlog: scan bot_events: %w", scanErr)
		}
		rec := BotEventRecord{
			ThreadKey: threadKey,
			Event:     event,
			Body:      body,
			Actor:     actor,
			CommentID: commentID,
			At:        normalizeTs(at),
			LegacyID:  id,
		}
		sub := SanitizeThreadKey(threadKey)
		subDir := filepath.Join(dir, sub)
		b, ok := buckets[sub]
		if !ok {
			if err := os.MkdirAll(subDir, 0o700); err != nil {
				return total, fmt.Errorf("eventlog: mkdir %s: %w", subDir, err)
			}
			b, err = newDailyJSONLBucket(subDir)
			if err != nil {
				return total, err
			}
			buckets[sub] = b
		}
		if err := b.write(rec.At, rec); err != nil {
			return total, err
		}
		total++
	}
	if err := rows.Err(); err != nil {
		return total, fmt.Errorf("eventlog: bot_events rows: %w", err)
	}
	for _, b := range buckets {
		if err := b.Close(); err != nil {
			return total, err
		}
	}
	if err := writeMarker(marker); err != nil {
		return total, err
	}
	return total, nil
}

// MigrateWorktreeSnapshots splits an existing pre-#382 single-file
// `worktree-snapshots.jsonl` into the new
// `<root>/worktree-snapshots/YYYY-MM-DD.jsonl` layout. The original
// file is renamed to `<srcPath>.migrated` on success — never deleted —
// so an operator can hand-verify or roll back.
//
// srcPath is the legacy file (typically `<home>/.config/symphony/logs/worktree-snapshots.jsonl`).
// When srcPath does not exist the function is a no-op and returns
// (0, nil). When the destination directory already contains a
// `.migrated` sentinel the function returns immediately so a
// previously-completed migration does not re-replay.
func MigrateWorktreeSnapshots(ctx context.Context, root, srcPath string) (int64, error) {
	if root == "" {
		return 0, errors.New("eventlog: migrate worktree: root is required")
	}
	dir := filepath.Join(root, CategoryWorktreeSnapshots)
	marker := filepath.Join(dir, markerExt)
	if _, err := os.Stat(marker); err == nil {
		return 0, nil
	}
	src, err := os.Open(srcPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Fresh install — nothing to split. Plant the sentinel so we
			// do not stat the missing file on every boot.
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return 0, fmt.Errorf("eventlog: mkdir %s: %w", dir, err)
			}
			return 0, writeMarker(marker)
		}
		return 0, fmt.Errorf("eventlog: open %s: %w", srcPath, err)
	}
	defer func() { _ = src.Close() }()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("eventlog: mkdir %s: %w", dir, err)
	}
	bucket, err := newDailyJSONLBucket(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = bucket.Close() }()

	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var total int64
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec WorktreeSnapshotRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			// Skip malformed line; preserving the rest is more useful
			// than aborting the whole split on one truncated tick.
			continue
		}
		if rec.TS == "" {
			continue
		}
		if err := bucket.write(rec.TS, rec); err != nil {
			return total, err
		}
		total++
	}
	if err := scanner.Err(); err != nil {
		return total, fmt.Errorf("eventlog: scan %s: %w", srcPath, err)
	}
	if err := bucket.Close(); err != nil {
		return total, err
	}
	// Preserve the original file under a `.migrated` suffix so the
	// operator has a fallback. Renaming is preferred over deleting so
	// a future audit can re-confirm the split.
	preserved := srcPath + ".migrated"
	if err := os.Rename(srcPath, preserved); err != nil {
		return total, fmt.Errorf("eventlog: preserve %s: %w", srcPath, err)
	}
	if err := writeMarker(marker); err != nil {
		return total, err
	}
	return total, nil
}

// dailyJSONLBucket appends jsonl lines to per-day files inside dir.
// File handles are reused across writes targeted at the same day to
// avoid open/close churn on the typical "rows come in time-sorted by
// SQLite query" path. Out-of-order writes work but re-open the file
// each time the day flips.
type dailyJSONLBucket struct {
	dir         string
	currentDate string
	file        *os.File
	buf         *bufio.Writer
}

func newDailyJSONLBucket(dir string) (*dailyJSONLBucket, error) {
	return &dailyJSONLBucket{dir: dir}, nil
}

func (b *dailyJSONLBucket) write(ts string, record any) error {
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

func (b *dailyJSONLBucket) flushClose() error {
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
func (b *dailyJSONLBucket) Close() error {
	if b == nil {
		return nil
	}
	return b.flushClose()
}

// writeMarker creates the `.migrated` sentinel file. Empty content is
// fine — the marker's existence is the signal, not its content.
func writeMarker(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("eventlog: write marker %s: %w", path, err)
	}
	if _, err := f.WriteString(time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		_ = f.Close()
		return fmt.Errorf("eventlog: write marker body %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("eventlog: close marker %s: %w", path, err)
	}
	return nil
}

// normalizeTs ensures the on-disk Ts is RFC3339-ish so per-day
// bucketing works. SQLite's strftime('%Y-%m-%dT%H:%M:%fZ') yields a
// value compatible with the desired format already; bare dates with no
// time portion (legacy rows) are padded with T00:00:00Z.
func normalizeTs(ts string) string {
	if ts == "" {
		return time.Now().UTC().Format(time.RFC3339Nano)
	}
	if len(ts) == 10 && ts[4] == '-' && ts[7] == '-' {
		return ts + "T00:00:00Z"
	}
	return ts
}

// isMissingTableErr returns true when err is SQLite's "no such table"
// signal. modernc.org/sqlite reports it via a string-encoded message so
// we match on the substring.
func isMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "no such table")
}

// listSubDirs returns the subdirectory names of dir, sorted
// ascending. Used by bot_events readers that need to enumerate every
// known thread_key sub-key.
func listSubDirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("eventlog: read %s: %w", dir, err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out, nil
}

// _ keeps listSubDirs reachable for future use (issues page deep-link)
// without producing an "unused function" lint warning on a build that
// does not yet exercise it.
var _ = listSubDirs
