package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestConfigAPI creates a ConfigAPI backed by a temp dir and a no-op exit func.
// The exitCh channel receives the exit code when doExit is called.
//
//nolint:gocritic // unnamedResult: three distinct test fixtures; naming them would obscure intent at call sites.
func newTestConfigAPI(t *testing.T) (*ConfigAPI, string, chan int) {
	t.Helper()
	dir := t.TempDir()
	exitCh := make(chan int, 1)
	api := &ConfigAPI{
		ConfigPath: filepath.Join(dir, "config.toml"),
		SockPath:   filepath.Join(dir, "daemon.sock"), // non-existent → fast fail
		exitFunc:   func(code int) { exitCh <- code },
	}
	return api, dir, exitCh
}

// testRouter registers only the ConfigAPI on a fresh gin.Engine.
func testRouter(api *ConfigAPI) *gin.Engine {
	r := gin.New()
	api.register(r)
	return r
}

// TestConfigAPI_GetConfig_OK verifies that GET /api/config returns a JSON map
// with the effective config values (including schema defaults).
func TestConfigAPI_GetConfig_OK(t *testing.T) {
	// Isolate from real ~/.config/symphony/config.toml so only schema defaults appear.
	t.Setenv("HOME", t.TempDir())
	api, _, _ := newTestConfigAPI(t)
	r := testRouter(api)

	req := httptest.NewRequest(http.MethodGet, "/api/config", http.NoBody)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var result map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))

	// Schema defaults must be present; bot.enabled has no default so must be absent.
	assert.NotContains(t, result, "bot.enabled")
	assert.Contains(t, result, "runner.claude_timeout")
	assert.Contains(t, result, "poller.interval")
}

// TestConfigAPI_PostConfig_ValidatePass verifies the happy path:
// valid config → backup created, new config.toml written, pending marker exists,
// response is 200 {"status":"ok","restarting":true}, exit is called.
func TestConfigAPI_PostConfig_ValidatePass(t *testing.T) {
	// required fields covered via env so the body needn't include them.
	t.Setenv("GH_CLASSIC_TOKEN", "ghp_test-token")
	t.Setenv("SYMPHONY_BOT_NAME", "test-bot")

	api, dir, exitCh := newTestConfigAPI(t)
	configPath := filepath.Join(dir, "config.toml")
	backupPath := configPath + ".bk"
	pendingPath := configPath + ".pending"

	// Write an existing config so there is something to back up.
	require.NoError(t, os.WriteFile(configPath, []byte(`[bot]
interval = "60s"
`), 0o644))

	// POST a minimal valid body (unknown keys would be rejected, so use known ones).
	input := map[string]any{
		"bot.interval":     "2m",
		"gh_classic_token": "ghp_test-token",
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var resp map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "ok", resp["status"])
	assert.Equal(t, true, resp["restarting"])

	// Backup must exist.
	assert.FileExists(t, backupPath, "config.toml.bk must be created")

	// New config.toml must exist and be valid TOML (non-empty is sufficient here).
	fi, err := os.Stat(configPath)
	require.NoError(t, err, "config.toml must exist after POST")
	assert.Greater(t, fi.Size(), int64(0))

	// Pending marker must exist with a valid RFC3339 timestamp.
	raw, err := os.ReadFile(pendingPath)
	require.NoError(t, err, "config.toml.pending must be created")
	_, err = time.Parse(time.RFC3339, string(raw))
	assert.NoError(t, err, "pending marker content must be a valid RFC3339 timestamp")

	// Exit must be called (the goroutine sleeps 200ms, so wait up to 1s).
	select {
	case code := <-exitCh:
		assert.Equal(t, 0, code)
	case <-time.After(time.Second):
		t.Fatal("os.Exit was not called within 1s after 200 OK")
	}
}

// TestConfigAPI_PostConfig_ValidateFail verifies that sending an unknown config
// key returns 400 and leaves config.toml untouched.
func TestConfigAPI_PostConfig_ValidateFail(t *testing.T) {
	api, dir, _ := newTestConfigAPI(t)
	configPath := filepath.Join(dir, "config.toml")
	origContent := []byte("# original\n")
	require.NoError(t, os.WriteFile(configPath, origContent, 0o644))

	// Unknown key — schema rejects it.
	input := map[string]any{
		"totally.unknown.key": "value",
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	// config.toml must be unchanged.
	got, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Equal(t, origContent, got, "config.toml must not be modified on validate failure")
}

// TestConfigAPI_PostConfig_ValidateFail_WrongType verifies that sending a
// wrong type for a known field returns 400.
func TestConfigAPI_PostConfig_ValidateFail_WrongType(t *testing.T) {
	api, _, _ := newTestConfigAPI(t)

	// bot.max_concurrent_runs is int; sending a string must be rejected.
	input := map[string]any{
		"bot.max_concurrent_runs": "not-an-int",
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "validation failed")
}

// TestConfigAPI_PostConfig_BackupFail verifies that if the backup rename
// fails (e.g. backupPath is an existing directory), the handler returns 500
// and config.toml is left untouched.
func TestConfigAPI_PostConfig_BackupFail(t *testing.T) {
	// required fields covered by env.
	t.Setenv("GH_CLASSIC_TOKEN", "ghp_test-token")
	t.Setenv("SYMPHONY_BOT_NAME", "test-bot")

	api, dir, _ := newTestConfigAPI(t)
	configPath := filepath.Join(dir, "config.toml")
	backupPath := configPath + ".bk"

	origContent := []byte("# original\n")
	require.NoError(t, os.WriteFile(configPath, origContent, 0o644))

	// Create backupPath as a directory → rename(file, dir) fails with EISDIR.
	require.NoError(t, os.Mkdir(backupPath, 0o755))

	input := map[string]any{
		"bot.interval": "60s",
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "backup failed")

	// config.toml must still be the original.
	got, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Equal(t, origContent, got, "config.toml must not be modified when backup fails")
}

// ── Projects tests ────────────────────────────────────────────────────────────

// TestConfigAPI_GetConfig_IncludesProjects verifies that GET /api/config returns
// "projects" as a JSON array (empty when no projects are configured).
func TestConfigAPI_GetConfig_IncludesProjects(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	api, _, _ := newTestConfigAPI(t)
	r := testRouter(api)

	req := httptest.NewRequest(http.MethodGet, "/api/config", http.NoBody)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var result map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))

	proj, ok := result["projects"]
	require.True(t, ok, "response must contain 'projects' key")
	arr, ok := proj.([]any)
	require.True(t, ok, "'projects' must be a JSON array, got %T", proj)
	assert.Len(t, arr, 0, "no projects configured → empty array")
}

// TestConfigAPI_GetConfig_IncludesProjects_FromTOML verifies that GET /api/config
// returns the [[projects]] entries from config.toml.
func TestConfigAPI_GetConfig_IncludesProjects_FromTOML(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `[[projects]]
project_url = "https://github.com/orgs/acme/projects/1"
board_issue_url = "https://github.com/acme/repo/issues/5"
repos = ["acme/repo"]
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)

	api, _, _ := newTestConfigAPI(t)
	r := testRouter(api)

	req := httptest.NewRequest(http.MethodGet, "/api/config", http.NoBody)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var result map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))

	arr, ok := result["projects"].([]any)
	require.True(t, ok, "'projects' must be a JSON array")
	require.Len(t, arr, 1)

	entry, ok := arr[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "https://github.com/orgs/acme/projects/1", entry["project_url"])
	assert.Equal(t, "https://github.com/acme/repo/issues/5", entry["board_issue_url"])
	repos, ok := entry["repos"].([]any)
	require.True(t, ok)
	assert.Equal(t, []any{"acme/repo"}, repos)
}

// TestConfigAPI_PostConfig_WithProjects verifies the round-trip:
// POST with projects → config.toml has [[projects]], load returns correct values.
func TestConfigAPI_PostConfig_WithProjects(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "ghp_test-token")
	t.Setenv("SYMPHONY_BOT_NAME", "test-bot")

	api, dir, exitCh := newTestConfigAPI(t)

	input := map[string]any{
		"gh_classic_token": "ghp_test-token",
		"projects": []any{
			map[string]any{
				"project_url":     "https://github.com/orgs/acme/projects/1",
				"board_issue_url": "https://github.com/acme/repo/issues/5",
				"repos":           []any{"acme/repo"},
			},
			map[string]any{
				"project_url": "https://github.com/orgs/acme/projects/2",
			},
		},
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	// Wait for exit.
	select {
	case code := <-exitCh:
		assert.Equal(t, 0, code)
	case <-time.After(time.Second):
		t.Fatal("os.Exit was not called within 1s")
	}

	// Verify config.toml was written with [[projects]].
	configPath := filepath.Join(dir, "config.toml")
	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	content := string(raw)
	assert.Contains(t, content, "[[projects]]")
	assert.Contains(t, content, "https://github.com/orgs/acme/projects/1")
	assert.Contains(t, content, "https://github.com/orgs/acme/projects/2")
	assert.Contains(t, content, "acme/repo")
}

// TestConfigAPI_PostConfig_Projects_EmptyURL_Rejected verifies that a project entry
// with an empty project_url is rejected with 400.
func TestConfigAPI_PostConfig_Projects_EmptyURL_Rejected(t *testing.T) {
	api, _, _ := newTestConfigAPI(t)

	input := map[string]any{
		"projects": []any{
			map[string]any{
				"project_url": "",
			},
		},
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "project_url")
}

// TestConfigAPI_PostConfig_Projects_MissingURL_Rejected verifies that a project entry
// without project_url is rejected with 400.
func TestConfigAPI_PostConfig_Projects_MissingURL_Rejected(t *testing.T) {
	api, _, _ := newTestConfigAPI(t)

	input := map[string]any{
		"projects": []any{
			map[string]any{
				"board_issue_url": "https://github.com/acme/repo/issues/1",
			},
		},
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "project_url")
}

// TestConfigAPI_PostConfig_Projects_EmptyArray_NoProjectsKey verifies that
// an empty projects array results in no [[projects]] section in the TOML.
func TestConfigAPI_PostConfig_Projects_EmptyArray_NoProjectsKey(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "ghp_test-token")
	t.Setenv("SYMPHONY_BOT_NAME", "test-bot")

	api, dir, exitCh := newTestConfigAPI(t)

	input := map[string]any{
		"gh_classic_token": "ghp_test-token",
		"projects":         []any{},
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	select {
	case <-exitCh:
	case <-time.After(time.Second):
		t.Fatal("os.Exit was not called within 1s")
	}

	// config.toml must NOT have [[projects]] when list is empty.
	configPath := filepath.Join(dir, "config.toml")
	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "[[projects]]", "empty projects list must not produce [[projects]] in TOML")
}

// TestConfigAPI_PostConfig_Projects_NotArray_Rejected verifies that sending a non-array
// value for "projects" is rejected with 400.
func TestConfigAPI_PostConfig_Projects_NotArray_Rejected(t *testing.T) {
	api, _, _ := newTestConfigAPI(t)

	input := map[string]any{
		"projects": "not-an-array",
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestConfigAPI_PostConfig_Projects_FlatKeysUnchanged verifies that existing
// flat config keys still work correctly when projects are also present.
func TestConfigAPI_PostConfig_Projects_FlatKeysUnchanged(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "ghp_test-token")
	t.Setenv("SYMPHONY_BOT_NAME", "test-bot")

	api, dir, exitCh := newTestConfigAPI(t)

	input := map[string]any{
		"gh_classic_token": "ghp_test-token",
		"bot.interval":     "2m",
		"projects": []any{
			map[string]any{
				"project_url": "https://github.com/orgs/acme/projects/1",
			},
		},
	}
	body, err := json.Marshal(input)
	require.NoError(t, err)

	r := testRouter(api)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	select {
	case <-exitCh:
	case <-time.After(time.Second):
		t.Fatal("os.Exit was not called within 1s")
	}

	configPath := filepath.Join(dir, "config.toml")
	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	content := string(raw)

	// Both flat keys and projects must be present.
	assert.Contains(t, content, "interval")
	assert.Contains(t, content, "[[projects]]")
	assert.Contains(t, content, "acme/projects/1")
}
