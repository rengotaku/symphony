package metrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// stateTables enumerates every table that lives in state.db (see
// stateSchema). The migrateMetricsToState pass copies the subset of
// these tables that still resides inside a legacy single-file
// metrics.db (pre-#378 layout). Keep this list in sync with
// stateSchema; missing a table here would silently strand its rows
// in metrics.db on upgrade.
var stateTables = []string{
	"bot_threads",
	"bot_repos",
	"bot_quota",
	"bot_events",
	"bot_sync_proposals",
	"bot_mentions",
	"sys_events",
	"bot_issue_prs",
	"bot_issue_worktrees",
	"bot_sessions",
	"bot_project_items",
	"detection_events",
	"pr_body_repair_attempts",
}

// migrationBatchSize bounds how many rows the migration moves per
// transaction so the temporary state.db's rollback journal never
// balloons even when one of the legacy tables has millions of rows
// (issue #379 explicitly bans single-transaction bulk copies).
const migrationBatchSize = 1000

// migrateMetricsToState performs the one-time copy of the state
// tables from a legacy single metrics.db to a sibling state.db. It is
// a no-op when state.db already exists, when metricsPath is
// `:memory:`, or when metrics.db is a fresh install that never held
// the state tables (post-#378 + post-#379).
//
// Build sequence:
//  1. inspect metrics.db (read-only handle) to find which state
//     tables are actually present
//  2. open state.db.tmp with a plain rollback journal so a successful
//     build yields one file we can rename atomically
//  3. apply stateSchema to the tmp file
//  4. ATTACH the legacy metrics.db read-only and copy each present
//     table in rowid-keyed batches, verifying COUNT(*) per table
//  5. close the tmp DB and rename state.db.tmp → state.db
//
// Any failure removes state.db.tmp so the next Open retries from a
// clean slate (the spec forbids leaving a half-built file behind).
// metrics.db is read-only throughout: this migration never drops or
// alters the legacy tables, leaving older binaries able to keep
// opening the same metrics.db.
func migrateMetricsToState(ctx context.Context, metricsPath string) error {
	if metricsPath == ":memory:" {
		return nil
	}
	statePath := StatePathFor(metricsPath)
	if _, err := os.Stat(statePath); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stat state.db: %w", err)
	}

	inspect, err := openRO(metricsPath)
	if err != nil {
		return fmt.Errorf("open metrics db for inspection: %w", err)
	}
	defer func() { _ = inspect.Close() }()

	present, err := tablesPresentInDB(ctx, inspect, stateTables)
	if err != nil {
		return fmt.Errorf("inspect legacy metrics.db: %w", err)
	}
	if len(present) == 0 {
		return nil
	}

	tmpPath := statePath + ".tmp"
	if err := removeSQLiteFiles(tmpPath); err != nil {
		return fmt.Errorf("clear stale state.db.tmp: %w", err)
	}

	if err := buildStateDB(ctx, tmpPath, metricsPath, present); err != nil {
		_ = removeSQLiteFiles(tmpPath)
		return err
	}

	if err := os.Rename(tmpPath, statePath); err != nil {
		_ = removeSQLiteFiles(tmpPath)
		return fmt.Errorf("rename state.db.tmp -> state.db: %w", err)
	}

	slog.InfoContext(ctx, "metrics: migrated state tables from metrics.db to state.db",
		"metrics_path", metricsPath, "state_path", statePath, "tables", present)
	return nil
}

// buildStateDB owns the tmp DB's lifecycle. Splitting Open / migrate /
// copy / close from the orchestrator above keeps migrateMetricsToState
// easy to skim and lets the deferred Close happen here rather than
// inside the success path of the parent (which still has to do the
// rename).
func buildStateDB(ctx context.Context, tmpPath, metricsPath string, present []string) error {
	tmpDB, err := openMigrationTarget(tmpPath)
	if err != nil {
		return fmt.Errorf("open state.db.tmp: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = tmpDB.Close()
		}
	}()

	if err := applyMigrations(tmpDB, stateSchema, botThreadsAlters); err != nil {
		return fmt.Errorf("apply state schema to tmp: %w", err)
	}
	if err := copyStateTables(ctx, tmpDB, metricsPath, present); err != nil {
		return err
	}
	closed = true
	if err := tmpDB.Close(); err != nil {
		return fmt.Errorf("close state.db.tmp: %w", err)
	}
	return nil
}

// openMigrationTarget opens state.db.tmp with a rollback journal
// (journal_mode=DELETE) instead of WAL so a successful build is a
// single file we can rename. WAL would leave -wal/-shm sidecars that
// the next Open in WAL mode would happily resurrect from, mixing the
// migration's in-flight state into the live DB on partial failure.
func openMigrationTarget(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir state dir: %w", err)
	}
	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(DELETE)&_pragma=busy_timeout(10000)&_pragma=synchronous(NORMAL)",
		path,
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection only — the migration is single-threaded and we
	// rely on ATTACH state being shared across statements.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// copyStateTables ATTACHes the legacy metrics.db read-only and copies
// every table in `present` in rowid-keyed batches, verifying COUNT(*)
// per table before returning success.
func copyStateTables(ctx context.Context, tmpDB *sql.DB, metricsPath string, present []string) error {
	absPath, err := filepath.Abs(metricsPath)
	if err != nil {
		return fmt.Errorf("absolute metrics path: %w", err)
	}
	// Single quotes inside ATTACH must be doubled per SQLite's string
	// literal escape; the path is computed by symphony itself but a
	// user's home directory can still contain an apostrophe.
	safe := strings.ReplaceAll(absPath, "'", "''")
	attach := fmt.Sprintf(`ATTACH DATABASE 'file:%s?mode=ro' AS src`, safe)
	if _, err := tmpDB.ExecContext(ctx, attach); err != nil {
		return fmt.Errorf("ATTACH metrics.db: %w", err)
	}
	defer func() { _, _ = tmpDB.ExecContext(ctx, `DETACH DATABASE src`) }()

	for _, table := range present {
		dstCols, err := tableColumns(ctx, tmpDB, "main", table)
		if err != nil {
			return fmt.Errorf("read dst columns for %s: %w", table, err)
		}
		srcCols, err := tableColumns(ctx, tmpDB, "src", table)
		if err != nil {
			return fmt.Errorf("read src columns for %s: %w", table, err)
		}
		common := intersectColumns(srcCols, dstCols)
		if len(common) == 0 {
			return fmt.Errorf("copy %s: no common columns between metrics.db and state.db", table)
		}

		if err := copyTableBatched(ctx, tmpDB, table, common); err != nil {
			return fmt.Errorf("copy %s: %w", table, err)
		}

		srcN, dstN, err := compareRowCounts(ctx, tmpDB, table)
		if err != nil {
			return fmt.Errorf("verify %s: %w", table, err)
		}
		if srcN != dstN {
			return fmt.Errorf("verify %s: src=%d dst=%d (row count mismatch)", table, srcN, dstN)
		}
	}
	return nil
}

// copyTableBatched walks src.<table> in rowid windows of at most
// migrationBatchSize. Each batch commits independently so a multi-
// million-row table never holds a single transaction open. Columns
// missing from src (newer columns added by botThreadsAlters since
// the legacy DB was created) fall back to the DEFAULT defined in
// stateSchema — that is why we copy by explicit column list rather
// than SELECT *.
func copyTableBatched(ctx context.Context, db *sql.DB, table string, common []string) error {
	quoted := make([]string, len(common))
	for i, c := range common {
		quoted[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
	}
	cols := strings.Join(quoted, ", ")

	pickSQL := fmt.Sprintf(
		`SELECT COALESCE(MAX(rowid), 0) FROM (SELECT rowid FROM src.%s WHERE rowid > ? ORDER BY rowid LIMIT %d)`,
		quoteIdent(table), migrationBatchSize,
	)
	insertSQL := fmt.Sprintf(
		`INSERT INTO main.%[1]s (%[2]s) SELECT %[2]s FROM src.%[1]s WHERE rowid > ? AND rowid <= ?`,
		quoteIdent(table), cols,
	)

	var lastID int64
	for {
		var batchMax int64
		if err := db.QueryRowContext(ctx, pickSQL, lastID).Scan(&batchMax); err != nil {
			return fmt.Errorf("pick batch window: %w", err)
		}
		if batchMax <= lastID {
			return nil
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin batch: %w", err)
		}
		if _, err := tx.ExecContext(ctx, insertSQL, lastID, batchMax); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("insert batch (rowid %d..%d): %w", lastID, batchMax, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit batch: %w", err)
		}
		lastID = batchMax
	}
}

// compareRowCounts queries COUNT(*) on both src and main for the given
// table. The migration aborts on mismatch — the contract is that a
// rename only happens when every byte of state actually crossed.
func compareRowCounts(ctx context.Context, db *sql.DB, table string) (srcN, dstN int64, err error) {
	qt := quoteIdent(table)
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM src."+qt).Scan(&srcN); err != nil {
		return 0, 0, fmt.Errorf("count src.%s: %w", table, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM main."+qt).Scan(&dstN); err != nil {
		return 0, 0, fmt.Errorf("count main.%s: %w", table, err)
	}
	return srcN, dstN, nil
}

// tablesPresentInDB returns the subset of `wanted` whose tables exist
// in db. Used twice: (1) to decide whether the legacy metrics.db has
// any state rows worth migrating, (2) implicitly by copyStateTables
// to skip absent tables.
func tablesPresentInDB(ctx context.Context, db *sql.DB, wanted []string) ([]string, error) {
	if len(wanted) == 0 {
		return nil, nil
	}
	args := make([]any, len(wanted))
	for i, t := range wanted {
		args[i] = t
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(wanted)), ",")
	q := fmt.Sprintf(`SELECT name FROM sqlite_master WHERE type='table' AND name IN (%s) ORDER BY name`, placeholders)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	found := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		found[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]string, 0, len(wanted))
	for _, t := range wanted {
		if found[t] {
			out = append(out, t)
		}
	}
	return out, nil
}

// tableColumns reads PRAGMA <schema>.table_info(<table>) and returns
// the column names in declaration order. Used to compute the
// column-by-column INSERT used during the copy.
func tableColumns(ctx context.Context, db *sql.DB, schema, table string) ([]string, error) {
	q := fmt.Sprintf("PRAGMA %s.table_info(%s)", schema, quoteIdent(table))
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var cols []string
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

// intersectColumns returns the columns present in both lists, in the
// order they appear in `dst` so the SELECT and INSERT use matching
// column orders.
func intersectColumns(src, dst []string) []string {
	have := make(map[string]bool, len(src))
	for _, c := range src {
		have[c] = true
	}
	out := make([]string, 0, len(dst))
	for _, c := range dst {
		if have[c] {
			out = append(out, c)
		}
	}
	return out
}

// removeSQLiteFiles deletes path plus the journal sidecars that SQLite
// may have left behind (WAL/SHM for journal_mode=WAL, rollback journal
// for journal_mode=DELETE). Treats fs.ErrNotExist as success so the
// caller can pre-clean unconditionally.
func removeSQLiteFiles(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		p := path + suffix
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// quoteIdent wraps a SQLite identifier in double quotes, doubling any
// embedded double quote per the standard escape. Tables in
// stateSchema are all ASCII snake_case, so this is defence in depth
// for the case where a future table name contains a reserved word.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
