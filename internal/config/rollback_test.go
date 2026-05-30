package config

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helpers to set up marker files in a temp dir

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
}

func fileExists(t *testing.T, dir, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(data)
}

func TestCheckPendingAndMaybeRollback_NoPending(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	err := checkPendingAndMaybeRollback(ctx, dir, nil)

	require.NoError(t, err)
	assert.False(t, fileExists(t, dir, AttemptsFile))
}

func TestCheckPendingAndMaybeRollback_FirstBoot_AttemptsIncrements(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// pending + backup exist, no attempts file
	writeFile(t, dir, PendingMarker, "2026-05-30T10:00:00Z")
	writeFile(t, dir, BackupFile, "[web]\naddr = \"127.0.0.1:7117\"\n")

	err := checkPendingAndMaybeRollback(ctx, dir, nil)

	require.NoError(t, err)
	// attempts should be written as 1
	assert.True(t, fileExists(t, dir, AttemptsFile))
	n, _ := strconv.Atoi(strings.TrimSpace(readFile(t, dir, AttemptsFile)))
	assert.Equal(t, 1, n)
	// backup and pending still exist (no rollback yet)
	assert.True(t, fileExists(t, dir, BackupFile))
	assert.True(t, fileExists(t, dir, PendingMarker))
}

func TestCheckPendingAndMaybeRollback_SecondBoot_Rollback(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	pendingContent := "2026-05-30T10:00:00Z"
	backupContent := "[web]\naddr = \"127.0.0.1:7117\"\n"

	writeFile(t, dir, PendingMarker, pendingContent)
	writeFile(t, dir, BackupFile, backupContent)
	writeFile(t, dir, AttemptsFile, "1\n") // already attempted once

	var callbackFired bool
	onRollback := func(_ context.Context) { callbackFired = true }

	err := checkPendingAndMaybeRollback(ctx, dir, onRollback)

	require.NoError(t, err)

	// .bk must have been renamed to config.toml
	assert.True(t, fileExists(t, dir, ConfigFile))
	assert.Equal(t, backupContent, readFile(t, dir, ConfigFile))

	// .bk itself must be gone
	assert.False(t, fileExists(t, dir, BackupFile))

	// pending marker must be gone
	assert.False(t, fileExists(t, dir, PendingMarker))

	// attempts counter must be gone
	assert.False(t, fileExists(t, dir, AttemptsFile))

	// last_rollback timestamp must be written
	assert.True(t, fileExists(t, dir, LastRollbackFile))
	ts := strings.TrimSpace(readFile(t, dir, LastRollbackFile))
	assert.NotEmpty(t, ts)

	// onRollback callback must have fired
	assert.True(t, callbackFired)
}

func TestCheckPendingAndMaybeRollback_MissingBackup_NoRollback(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	writeFile(t, dir, PendingMarker, "2026-05-30T10:00:00Z")
	// no backup file

	err := checkPendingAndMaybeRollback(ctx, dir, nil)

	// should return nil (startup continues) with an error log
	require.NoError(t, err)
	// no config.toml should have been created by rollback
	assert.False(t, fileExists(t, dir, ConfigFile))
	// pending is untouched
	assert.True(t, fileExists(t, dir, PendingMarker))
}

func TestCheckPendingAndMaybeRollback_CorruptAttempts_TreatedAsZero(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	writeFile(t, dir, PendingMarker, "2026-05-30T10:00:00Z")
	writeFile(t, dir, BackupFile, "[web]\n")
	writeFile(t, dir, AttemptsFile, "not-a-number\n")

	err := checkPendingAndMaybeRollback(ctx, dir, nil)

	require.NoError(t, err)
	// corrupt file treated as 0, incremented to 1 — no rollback
	assert.True(t, fileExists(t, dir, AttemptsFile))
	n, _ := strconv.Atoi(strings.TrimSpace(readFile(t, dir, AttemptsFile)))
	assert.Equal(t, 1, n)
	assert.True(t, fileExists(t, dir, PendingMarker))
}

func TestCheckPendingAndMaybeRollback_OnRollbackNil_NoError(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	writeFile(t, dir, PendingMarker, "2026-05-30T10:00:00Z")
	writeFile(t, dir, BackupFile, "[web]\n")
	writeFile(t, dir, AttemptsFile, "1\n")

	// nil onRollback must not panic
	err := checkPendingAndMaybeRollback(ctx, dir, nil)
	require.NoError(t, err)
	assert.True(t, fileExists(t, dir, ConfigFile))
}

func TestMarkBootSuccess_ClearsMarkers(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	writeFile(t, dir, PendingMarker, "2026-05-30T10:00:00Z")
	writeFile(t, dir, AttemptsFile, "1\n")

	markBootSuccess(ctx, dir)

	assert.False(t, fileExists(t, dir, PendingMarker))
	assert.False(t, fileExists(t, dir, AttemptsFile))
}

func TestMarkBootSuccess_NoOp_WhenNoMarkers(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// neither file exists — should not error
	markBootSuccess(ctx, dir)

	assert.False(t, fileExists(t, dir, PendingMarker))
	assert.False(t, fileExists(t, dir, AttemptsFile))
}

func TestReadConfigStatus_AllPresent(t *testing.T) {
	dir := t.TempDir()

	writeFile(t, dir, BackupFile, "[web]\n")
	writeFile(t, dir, PendingMarker, "2026-05-30T10:00:00Z")
	writeFile(t, dir, LastRollbackFile, "2026-05-30T09:59:00Z\n")

	s, err := readConfigStatus(dir)

	require.NoError(t, err)
	assert.True(t, s.HasBackup)
	assert.True(t, s.Pending)
	assert.Equal(t, "2026-05-30T09:59:00Z", s.LastRollbackAt)
}

func TestReadConfigStatus_NonePresent(t *testing.T) {
	dir := t.TempDir()

	s, err := readConfigStatus(dir)

	require.NoError(t, err)
	assert.False(t, s.HasBackup)
	assert.False(t, s.Pending)
	assert.Empty(t, s.LastRollbackAt)
}

func TestReadConfigStatus_OnlyBackup(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, BackupFile, "[web]\n")

	s, err := readConfigStatus(dir)

	require.NoError(t, err)
	assert.True(t, s.HasBackup)
	assert.False(t, s.Pending)
	assert.Empty(t, s.LastRollbackAt)
}
