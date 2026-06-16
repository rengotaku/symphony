package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

func TestConfigStatusAPI_NoMarkersPresent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// ensure the symphony config dir exists but has no marker files
	dir := filepath.Join(t.TempDir(), ".config", "symphony")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	t.Setenv("HOME", filepath.Dir(filepath.Dir(dir)))

	r := setupConfigStatusRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/config/status", http.NoBody)
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var body config.ConfigStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.False(t, body.HasBackup)
	assert.False(t, body.Pending)
	assert.Empty(t, body.LastRollbackAt)
}

func TestConfigStatusAPI_WithRollbackMarkers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	symphonyDir := filepath.Join(home, ".config", "symphony")
	require.NoError(t, os.MkdirAll(symphonyDir, 0o755))

	// write marker files
	require.NoError(t, os.WriteFile(filepath.Join(symphonyDir, config.BackupFile), []byte("[web]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(symphonyDir, config.PendingMarker), []byte("2026-05-30T10:00:00Z"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(symphonyDir, config.LastRollbackFile), []byte("2026-05-30T09:00:00Z\n"), 0o644))

	r := setupConfigStatusRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/config/status", http.NoBody)
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var body config.ConfigStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.True(t, body.HasBackup)
	assert.True(t, body.Pending)
	assert.Equal(t, "2026-05-30T09:00:00Z", body.LastRollbackAt)
}

func setupConfigStatusRouter() http.Handler {
	return Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
}
