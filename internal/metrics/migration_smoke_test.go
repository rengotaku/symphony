package metrics

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMigrationSmoke verifies the up → down → up lifecycle of the SQLite
// schema migrations. It opens a fresh DB (up), removes the files (down),
// then reopens from scratch (up again) to confirm reproducibility.
func TestMigrationSmoke(t *testing.T) {
	dir := t.TempDir()
	metricsPath := filepath.Join(dir, "metrics.db")

	// up: open a fresh DB, triggers applyMigrations on both metrics.db and state.db
	store, err := Open(metricsPath)
	if err != nil {
		t.Fatalf("Open (first): %v", err)
	}
	ver, err := store.SchemaVersion()
	if err != nil {
		t.Fatalf("SchemaVersion (first): %v", err)
	}
	if ver != BinarySchemaVersion {
		t.Errorf("schema version after first open: got %d, want %d", ver, BinarySchemaVersion)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	// down: remove DB files to simulate a clean-slate re-deploy
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(metricsPath + suffix)
		_ = os.Remove(StatePathFor(metricsPath) + suffix)
	}
	if _, err := os.Stat(metricsPath); !os.IsNotExist(err) {
		t.Fatalf("expected metrics.db to be removed; stat returned: %v", err)
	}

	// up again: reopen from scratch, must produce the same schema version
	store2, err := Open(metricsPath)
	if err != nil {
		t.Fatalf("Open (second): %v", err)
	}
	defer func() { _ = store2.Close() }()

	ver2, err := store2.SchemaVersion()
	if err != nil {
		t.Fatalf("SchemaVersion (second): %v", err)
	}
	if ver2 != BinarySchemaVersion {
		t.Errorf("schema version after second open: got %d, want %d", ver2, BinarySchemaVersion)
	}
}
