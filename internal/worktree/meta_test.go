package worktree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteReadWorktreeMeta(t *testing.T) {
	dir := t.TempDir()

	// No file → empty string
	assert.Equal(t, "", ReadWorktreeMeta(dir))

	// Write "daemon" and read back
	require.NoError(t, WriteWorktreeMeta(dir, "daemon"))
	assert.Equal(t, "daemon", ReadWorktreeMeta(dir))

	// Overwrite with "manual"
	require.NoError(t, WriteWorktreeMeta(dir, "manual"))
	assert.Equal(t, "manual", ReadWorktreeMeta(dir))

	// Nonexistent path → empty
	assert.Equal(t, "", ReadWorktreeMeta("/nonexistent/path/that/does/not/exist"))
}

func TestReadWorktreeMeta_InvalidJSON(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".symphony-meta.json"), []byte("not-json"), 0o644))
	assert.Equal(t, "", ReadWorktreeMeta(dir))
}

func TestReadWorktreeMeta_EmptyCreatedBy(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".symphony-meta.json"), []byte(`{"created_by":""}`), 0o644))
	assert.Equal(t, "", ReadWorktreeMeta(dir))
}
