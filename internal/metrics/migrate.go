package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // SQLite ドライバ登録
)

// openRW opens one read/write handle with the standard PRAGMA set and
// the #372 single-writer pool. Extracted so Open() can mint state and
// metrics handles with identical busy_timeout / WAL / synchronous /
// journal_size_limit semantics — diverging here would be a silent
// footgun (see #360 for the per-connection PRAGMA bug we already hit
// on a single DB).
func openRW(path string) (*sql.DB, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("mkdir db dir: %w", err)
		}
	}
	// Use a file: URI for on-disk DBs so that WAL, busy_timeout,
	// synchronous=NORMAL, and journal_size_limit are encoded in the DSN
	// and applied to every new connection the pool creates — not just
	// the first one. Without this, goroutines that get a fresh
	// connection from the pool have busy_timeout=0 and return
	// SQLITE_BUSY immediately when another goroutine holds a write lock
	// (issue #360). :memory: keeps its plain name for per-connection
	// isolation in tests.
	dsn := path
	if path != ":memory:" {
		dsn = fmt.Sprintf(
			"file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(%d)",
			path, walJournalSizeLimitBytes,
		)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// #372: physically serialize writers. SQLite already allows only one
	// writer at a time, but Go's `database/sql` pool can hand out multiple
	// connections that then queue on the SQLite file lock and surface
	// SQLITE_BUSY under bursty load. Pinning to 1 connection collapses that
	// queue into the in-process pool wait, which respects ctx cancellation
	// and Go's scheduler. Read-only consumers (`symphony web`) open a
	// separate *sql.DB via OpenReadOnly() so dashboard reads keep their
	// concurrency.
	db.SetMaxOpenConns(1)
	if path == ":memory:" {
		if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("enable WAL: %w", err)
		}
	}
	return db, nil
}

// applyMigrations runs the CREATE TABLE batch + ALTERs for one handle.
// alters may be nil for a DB that has no historical columns to add.
func applyMigrations(db *sql.DB, schemaSQL string, alters []string) error {
	if _, err := db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}
	for _, stmt := range alters {
		if _, err := db.Exec(stmt); err != nil && !isDuplicateColumnErr(err) {
			return fmt.Errorf("alter: %w", err)
		}
	}
	// Only ever advance user_version forward so a stale binary can detect
	// it is older than the DB it just opened.
	var dbVer int
	if verErr := db.QueryRow("PRAGMA user_version").Scan(&dbVer); verErr == nil && dbVer < BinarySchemaVersion {
		_, _ = db.Exec(fmt.Sprintf("PRAGMA user_version = %d", BinarySchemaVersion))
	}
	return nil
}

// startCheckpointLoop spins up the housekeeping goroutine that periodically
// truncates the WAL file for one handle. Errors are logged but never fatal —
// a missed checkpoint just means the WAL stays larger until the next tick.
// `label` is included in log lines so failures on state.db vs metrics.db are
// distinguishable in production telemetry.
func (s *Store) startCheckpointLoop(db *sql.DB, stop <-chan struct{}, label string) {
	s.checkpointWG.Add(1)
	go func() {
		defer s.checkpointWG.Done()
		t := time.NewTicker(walCheckpointInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				ctx, cancel := context.WithTimeout(context.Background(), walCheckpointTimeout)
				if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
					slog.WarnContext(ctx, "metrics: wal_checkpoint(TRUNCATE) failed", "db", label, "err", err)
				}
				cancel()
			}
		}
	}()
}

// Open opens the metrics.db + state.db pair in WAL mode and runs
// migrations on each. metricsPath points at metrics.db; state.db is
// derived via StatePathFor so callers don't need a second flag.
// path == ":memory:" yields two independent in-memory DBs for tests.
func Open(metricsPath string) (*Store, error) {
	metricsDB, err := openRW(metricsPath)
	if err != nil {
		return nil, fmt.Errorf("open metrics db: %w", err)
	}
	if err := applyMigrations(metricsDB, metricsSchema, metricsAlters); err != nil {
		_ = metricsDB.Close()
		return nil, fmt.Errorf("migrate metrics db: %w", err)
	}

	// #379: upgrading from a pre-#378 binary leaves the state tables
	// (bot_threads, bot_quota, ...) inside metrics.db. Migrate them
	// into the sibling state.db once, before openRW(statePath) below
	// would create an empty file and short-circuit the detection.
	if err := migrateMetricsToState(context.Background(), metricsPath); err != nil {
		_ = metricsDB.Close()
		return nil, fmt.Errorf("migrate metrics->state: %w", err)
	}

	statePath := StatePathFor(metricsPath)
	stateDB, err := openRW(statePath)
	if err != nil {
		_ = metricsDB.Close()
		return nil, fmt.Errorf("open state db: %w", err)
	}
	stateAlters := make([]string, 0, len(botThreadsAlters)+len(detectionEventsAlters))
	stateAlters = append(stateAlters, botThreadsAlters...)
	stateAlters = append(stateAlters, detectionEventsAlters...)
	if err := applyMigrations(stateDB, stateSchema, stateAlters); err != nil {
		_ = metricsDB.Close()
		_ = stateDB.Close()
		return nil, fmt.Errorf("migrate state db: %w", err)
	}

	s := &Store{stateDB: stateDB, metricsDB: metricsDB}
	// :memory: has no WAL file on disk, so skip housekeeping (#372)
	// to keep tests goroutine-free.
	if metricsPath != ":memory:" {
		s.metricsCheckpointStop = make(chan struct{})
		s.startCheckpointLoop(metricsDB, s.metricsCheckpointStop, "metrics")
		s.stateCheckpointStop = make(chan struct{})
		s.startCheckpointLoop(stateDB, s.stateCheckpointStop, "state")
	}
	return s, nil
}

// isDuplicateColumnErr は SQLite が "duplicate column name" を返したかを判定する。
// modernc.org/sqlite はエラー文字列で返すため、文字列マッチで吸収する。
func isDuplicateColumnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "duplicate column name") || strings.Contains(msg, "already exists")
}
