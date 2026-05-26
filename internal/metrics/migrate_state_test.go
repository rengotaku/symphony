package metrics

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// seedLegacyMetricsDB writes a metrics.db that mirrors the pre-#378
// layout: the metrics-side tables (metrics, github_api_calls,
// github_rate_limits) live next to the full set of state-side tables
// (bot_threads, bot_quota, sys_events, ...). Returns the file path so
// the test can hand it straight to metrics.Open.
func seedLegacyMetricsDB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "metrics.db")

	// Plain sql.Open here (not metrics.Open) so we can freely build a
	// schema that mixes the metrics + state worlds and seed rows
	// without the migration kicking in.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(DELETE)")
	if err != nil {
		t.Fatalf("open legacy metrics db: %v", err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.Exec(metricsSchema); err != nil {
		t.Fatalf("apply metricsSchema: %v", err)
	}
	if _, err := db.Exec(stateSchema); err != nil {
		t.Fatalf("apply stateSchema: %v", err)
	}
	for _, stmt := range botThreadsAlters {
		if _, err := db.Exec(stmt); err != nil && !isDuplicateColumnErr(err) {
			t.Fatalf("alter bot_threads: %v", err)
		}
	}

	// One row per state table that hits the migration so the per-table
	// COUNT(*) verify has something to match. Token-style values are
	// arbitrary — we only assert equality between src and dst.
	must := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	must(`INSERT INTO bot_threads (thread_key, last_polled_at, session_id, status, pr_number)
	      VALUES ('owner/repo#1', '2026-05-01T00:00:00Z', 'sess-a', 'Reviewing', 42)`)
	must(`INSERT INTO bot_threads (thread_key, last_polled_at, status, pr_number)
	      VALUES ('owner/repo#2', '2026-05-02T00:00:00Z', 'Implementing', 43)`)
	must(`INSERT INTO bot_repos (repo, last_polled_at) VALUES ('owner/repo', '2026-05-03T00:00:00Z')`)
	must(`INSERT INTO bot_quota (thread_key, mode, turns_in_window) VALUES ('owner/repo#1', 'issue_ops', 5)`)
	must(`INSERT INTO bot_quota (thread_key, mode, turns_in_window) VALUES ('owner/repo#1', 'pr_ops', 3)`)
	must(`INSERT INTO bot_events (thread_key, event, body, actor, comment_id)
	      VALUES ('owner/repo#1', 'comment', 'hi', 'human', 100)`)
	must(`INSERT INTO bot_events (thread_key, event, actor) VALUES ('owner/repo#2', 'status_changed', 'bot')`)
	must(`INSERT INTO bot_sync_proposals (thread_key, proposal_id, comment_id) VALUES ('owner/repo#1', 'prop-1', 200)`)
	must(`INSERT INTO bot_mentions (comment_id, thread_key, state) VALUES (300, 'owner/repo#1', 'queued')`)
	must(`INSERT INTO sys_events (op, phase, op_id, scope, level, ts)
	      VALUES ('projects.FetchItems', 'ok', 'op-1', 'daemon', 'INFO', '2026-05-04T00:00:00Z')`)
	must(`INSERT INTO sys_events (op, phase, op_id, scope, level, ts)
	      VALUES ('issues.PostComment', 'ok', 'op-2', 'daemon', 'INFO', '2026-05-04T00:00:01Z')`)
	must(`INSERT INTO bot_issue_prs (thread_key, pr_number, pr_url) VALUES ('owner/repo#1', 42, 'https://github.com/owner/repo/pull/42')`)
	must(`INSERT INTO bot_issue_worktrees (thread_key, path, branch, head)
	      VALUES ('owner/repo#1', '/tmp/owner-repo-1', 'feat/x', 'deadbeef')`)
	must(`INSERT INTO bot_sessions (thread_key, worktree_path, session_id)
	      VALUES ('owner/repo#1', '/tmp/owner-repo-1', 'sess-a')`)
	must(`INSERT INTO bot_project_items (project_item_id, name_with_owner, number, url, title, status_option_id)
	      VALUES ('PI_1', 'owner/repo', 1, 'https://github.com/owner/repo/issues/1', 'thing', 'st-ready')`)
	must(`INSERT INTO detection_events (kind, thread_key, external_id, github_created_at)
	      VALUES ('mention', 'owner/repo#1', 'comment-1', '2026-05-05T00:00:00Z')`)
	must(`INSERT INTO detection_events (kind, thread_key, external_id, github_created_at)
	      VALUES ('mention', 'owner/repo#1', 'comment-2', '2026-05-05T00:01:00Z')`)

	return path
}

func tableCount(t *testing.T, db *sql.DB, table string) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// TestMigrateMetricsToState_HappyPath covers the DoD acceptance:
// opening a legacy metrics.db spawns a sibling state.db whose row
// counts match the legacy file, while metrics.db keeps its state
// tables intact so an older binary can still boot.
func TestMigrateMetricsToState_HappyPath(t *testing.T) {
	metricsPath := seedLegacyMetricsDB(t)
	statePath := StatePathFor(metricsPath)

	// Snapshot the legacy row counts before Open mutates anything.
	legacy, err := sql.Open("sqlite", "file:"+metricsPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open legacy snapshot: %v", err)
	}
	want := make(map[string]int64, len(stateTables))
	for _, table := range stateTables {
		want[table] = tableCount(t, legacy, table)
	}
	_ = legacy.Close()

	store, err := Open(metricsPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("state.db was not created: %v", err)
	}
	if _, err := os.Stat(statePath + ".tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("state.db.tmp should be cleaned up after successful migration: stat=%v", err)
	}

	for _, table := range stateTables {
		got := tableCount(t, store.StateDB(), table)
		if got != want[table] {
			t.Errorf("state.db.%s row count = %d, want %d", table, got, want[table])
		}
	}

	// metrics.db must still own the legacy state tables (the older
	// binary needs to keep booting) and the migration must not have
	// truncated them.
	for _, table := range stateTables {
		got := tableCount(t, store.MetricsDB(), table)
		if got != want[table] {
			t.Errorf("metrics.db.%s row count after migration = %d, want %d (must not drop)", table, got, want[table])
		}
	}

	// Spot-check that field values round-tripped correctly, not just
	// counts — confirms the column intersection logic used by the
	// copy didn't drop a column for a real schema.
	var prNumber int
	if err := store.StateDB().QueryRow(
		`SELECT pr_number FROM bot_threads WHERE thread_key = ?`, "owner/repo#1",
	).Scan(&prNumber); err != nil {
		t.Fatalf("read migrated bot_threads row: %v", err)
	}
	if prNumber != 42 {
		t.Errorf("bot_threads.pr_number = %d, want 42", prNumber)
	}
}

// TestMigrateMetricsToState_SkipOnSecondOpen guards the "only ever
// runs once" guarantee: once state.db exists the migration must not
// touch it, even if metrics.db still contains the legacy tables.
func TestMigrateMetricsToState_SkipOnSecondOpen(t *testing.T) {
	metricsPath := seedLegacyMetricsDB(t)

	store, err := Open(metricsPath)
	if err != nil {
		t.Fatalf("Open #1: %v", err)
	}

	// Plant a sentinel row only in state.db. If the second Open
	// re-ran the migration it would rebuild state.db from metrics.db
	// and the sentinel would vanish.
	if _, err := store.StateDB().Exec(
		`INSERT INTO bot_threads (thread_key, last_polled_at) VALUES (?, ?)`,
		"sentinel/new#1", "2026-05-10T00:00:00Z",
	); err != nil {
		t.Fatalf("plant sentinel: %v", err)
	}
	_ = store.Close()

	store2, err := Open(metricsPath)
	if err != nil {
		t.Fatalf("Open #2: %v", err)
	}
	defer func() { _ = store2.Close() }()

	var found int
	if err := store2.StateDB().QueryRow(
		`SELECT COUNT(*) FROM bot_threads WHERE thread_key = ?`, "sentinel/new#1",
	).Scan(&found); err != nil {
		t.Fatalf("query sentinel: %v", err)
	}
	if found != 1 {
		t.Errorf("sentinel row count = %d, want 1 (Open #2 must skip migration)", found)
	}
}

// TestMigrateMetricsToState_FreshInstall covers the no-op path: a
// metrics.db that only contains the post-#378 metrics tables (no
// legacy state tables) must skip the migration silently, and Open
// must still create an empty state.db so writers can start.
func TestMigrateMetricsToState_FreshInstall(t *testing.T) {
	dir := t.TempDir()
	metricsPath := filepath.Join(dir, "metrics.db")

	db, err := sql.Open("sqlite", "file:"+metricsPath+"?_pragma=journal_mode(DELETE)")
	if err != nil {
		t.Fatalf("open fresh metrics db: %v", err)
	}
	if _, err := db.Exec(metricsSchema); err != nil {
		t.Fatalf("apply metricsSchema: %v", err)
	}
	_ = db.Close()

	store, err := Open(metricsPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	statePath := StatePathFor(metricsPath)
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("state.db should be created on fresh install: %v", err)
	}
	for _, table := range stateTables {
		if n := tableCount(t, store.StateDB(), table); n != 0 {
			t.Errorf("fresh state.db.%s should be empty, got %d rows", table, n)
		}
	}
}

// TestMigrateMetricsToState_AbortOnVerifyFailure exercises the abort
// + cleanup path required by DoD: when a row would violate the new
// schema (here a UNIQUE conflict in detection_events that the legacy
// metrics.db lacked), the migration must abort and leave neither
// state.db nor state.db.tmp behind so the next Open retries clean.
func TestMigrateMetricsToState_AbortOnVerifyFailure(t *testing.T) {
	dir := t.TempDir()
	metricsPath := filepath.Join(dir, "metrics.db")

	db, err := sql.Open("sqlite", "file:"+metricsPath+"?_pragma=journal_mode(DELETE)")
	if err != nil {
		t.Fatalf("open legacy metrics db: %v", err)
	}
	if _, err := db.Exec(metricsSchema); err != nil {
		t.Fatalf("apply metricsSchema: %v", err)
	}
	// detection_events deliberately created WITHOUT the UNIQUE(kind,
	// external_id) constraint that stateSchema enforces, and seeded
	// with two rows that violate it. The migration will fail when it
	// tries to land both rows in the new schema.
	if _, err := db.Exec(`CREATE TABLE detection_events (
        id               INTEGER PRIMARY KEY AUTOINCREMENT,
        kind             TEXT NOT NULL,
        thread_key       TEXT NOT NULL,
        external_id      TEXT NOT NULL,
        github_created_at TEXT NOT NULL,
        detected_at      TEXT NOT NULL DEFAULT '',
        lag_ms           INTEGER NOT NULL DEFAULT 0,
        op               TEXT NOT NULL DEFAULT '',
        attrs            TEXT NOT NULL DEFAULT '{}'
    )`); err != nil {
		t.Fatalf("legacy detection_events: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO detection_events (kind, thread_key, external_id, github_created_at)
	      VALUES ('mention', 'owner/repo#1', 'dupe', '2026-05-05T00:00:00Z'),
	             ('mention', 'owner/repo#1', 'dupe', '2026-05-05T00:01:00Z')`); err != nil {
		t.Fatalf("seed duplicates: %v", err)
	}
	_ = db.Close()

	if _, err := Open(metricsPath); err == nil {
		t.Fatal("expected Open to fail because migration aborts on UNIQUE conflict, got nil")
	}

	statePath := StatePathFor(metricsPath)
	if _, err := os.Stat(statePath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("state.db must not exist after aborted migration: stat=%v", err)
	}
	if _, err := os.Stat(statePath + ".tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("state.db.tmp must be cleaned up after aborted migration: stat=%v", err)
	}
}

// TestMigrateMetricsToState_RemovesStaleTmp confirms the pre-clean
// step deletes a leftover state.db.tmp from a previous aborted run
// (otherwise openMigrationTarget would attach to a half-populated
// file and produce a corrupt state.db).
func TestMigrateMetricsToState_RemovesStaleTmp(t *testing.T) {
	metricsPath := seedLegacyMetricsDB(t)
	statePath := StatePathFor(metricsPath)
	tmpPath := statePath + ".tmp"

	// Plant a stale tmp file whose contents would be silently shadowed
	// by the migration if we forgot to remove it.
	if err := os.WriteFile(tmpPath, []byte("not a sqlite file"), 0o600); err != nil {
		t.Fatalf("plant stale tmp: %v", err)
	}

	ctx := context.Background()
	if err := migrateMetricsToState(ctx, metricsPath); err != nil {
		t.Fatalf("migrateMetricsToState: %v", err)
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("state.db not created: %v", err)
	}
	if _, err := os.Stat(tmpPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale tmp should be gone: stat=%v", err)
	}
}

// TestMigrateMetricsToState_InMemoryIsNoOp ensures the migration is a
// silent no-op on :memory: — both because StatePathFor returns the
// same sentinel string and because there is no on-disk legacy to
// upgrade.
func TestMigrateMetricsToState_InMemoryIsNoOp(t *testing.T) {
	if err := migrateMetricsToState(context.Background(), ":memory:"); err != nil {
		t.Errorf("migrateMetricsToState(\":memory:\"): %v", err)
	}
}

// TestMigrateMetricsToState_PathWithApostrophe defends the ATTACH
// string-literal escape: a user whose $HOME contains an apostrophe
// would otherwise produce a syntactically broken ATTACH and fail to
// migrate.
func TestMigrateMetricsToState_PathWithApostrophe(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Bob's data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	metricsPath := filepath.Join(dir, "metrics.db")

	db, err := sql.Open("sqlite", "file:"+metricsPath+"?_pragma=journal_mode(DELETE)")
	if err != nil {
		t.Fatalf("open legacy: %v", err)
	}
	for _, stmt := range []string{metricsSchema, stateSchema} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO bot_threads (thread_key) VALUES ('owner/repo#1')`); err != nil {
		t.Fatalf("seed bot_threads: %v", err)
	}
	_ = db.Close()

	store, err := Open(metricsPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	if n := tableCount(t, store.StateDB(), "bot_threads"); n != 1 {
		t.Errorf("state.db.bot_threads = %d, want 1 (path with apostrophe broke ATTACH?)", n)
	}
}

// Tiny sanity: stateTables must be a subset of the tables created by
// stateSchema. A drift here would silently strand state in metrics.db
// on upgrade — the kind of bug the test suite must catch loudly.
func TestStateTablesMatchSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "schema_check.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(stateSchema); err != nil {
		t.Fatalf("stateSchema: %v", err)
	}
	rows, err := db.Query(`SELECT name FROM sqlite_master
	    WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer func() { _ = rows.Close() }()
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan: %v", err)
		}
		have[name] = true
	}
	for _, t2 := range stateTables {
		if !have[t2] {
			t.Errorf("stateTables lists %q but stateSchema does not create it", t2)
		}
	}
	// inverse check: tables created by stateSchema that are NOT
	// listed in stateTables would be silently skipped by the
	// migration.
	for name := range have {
		found := false
		for _, t2 := range stateTables {
			if t2 == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("stateSchema creates %q but stateTables omits it", name)
		}
	}
}
