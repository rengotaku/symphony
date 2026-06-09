package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/projects"
)

// mockDiscoverer implements ProjectDiscoverer for testing.
type mockDiscoverer struct {
	result *projects.DiscoveredProject
	err    error
}

func (m *mockDiscoverer) DiscoverProject(_ context.Context, _ string) (*projects.DiscoveredProject, error) {
	return m.result, m.err
}

func defaultDiscoveredProject() *projects.DiscoveredProject {
	return &projects.DiscoveredProject{
		ProjectID:     "PVT_kwHO_TEST123",
		StatusFieldID: "PVTSSF_field1",
		StatusOptions: []projects.StatusOption{
			{ID: "opt-backlog", Name: "Backlog"},
			{ID: "opt-done", Name: "Done"},
		},
	}
}

// newTestConfigProjectsAPI creates a ConfigProjectsAPI backed by a temp dir.
func newTestConfigProjectsAPI(t *testing.T, d ProjectDiscoverer) (api *ConfigProjectsAPI, dir string) {
	t.Helper()
	dir = t.TempDir()
	api = &ConfigProjectsAPI{
		ConfigPath: filepath.Join(dir, "config.toml"),
		SockPath:   filepath.Join(dir, "daemon.sock"), // non-existent → fast fail
		Discoverer: d,
	}
	return api, dir
}

func testProjectsRouter(api *ConfigProjectsAPI) *gin.Engine {
	r := gin.New()
	r.POST("/api/config/projects", api.postAddProject)
	return r
}

func postAddProject(t *testing.T, r *gin.Engine, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/config/projects", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// ── Happy path ───────────────────────────────────────────────────────────────

func TestConfigProjectsAPI_OK_FreshConfig(t *testing.T) {
	api, dir := newTestConfigProjectsAPI(t, &mockDiscoverer{result: defaultDiscoveredProject()})
	r := testProjectsRouter(api)

	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/myorg/projects/1",
	})

	require.Equal(t, http.StatusOK, w.Code)

	var resp map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "ok", resp["status"])
	proj, ok := resp["project"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "https://github.com/orgs/myorg/projects/1", proj["project_url"])
	assert.Equal(t, "PVT_kwHO_TEST123", proj["project_id"])
	assert.Equal(t, "PVTSSF_field1", proj["status_field_id"])

	configPath := filepath.Join(dir, "config.toml")
	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	content := string(raw)
	assert.Contains(t, content, "[[projects]]")
	assert.Contains(t, content, `project_url = "https://github.com/orgs/myorg/projects/1"`)
	assert.Contains(t, content, `project_id = "PVT_kwHO_TEST123"`)
	assert.Contains(t, content, `status_field_id = "PVTSSF_field1"`)
}

func TestConfigProjectsAPI_OK_AppendsToExisting(t *testing.T) {
	api, dir := newTestConfigProjectsAPI(t, &mockDiscoverer{
		result: &projects.DiscoveredProject{
			ProjectID:     "PVT_SECOND",
			StatusFieldID: "PVTSSF_second",
		},
	})
	configPath := filepath.Join(dir, "config.toml")

	// Write an existing config with one project.
	existing := `[bot]
interval = "60s"

[[projects]]
project_url = "https://github.com/orgs/acme/projects/1"
project_id = "PVT_FIRST"
status_field_id = "PVTSSF_first"
`
	require.NoError(t, os.WriteFile(configPath, []byte(existing), 0o644))

	r := testProjectsRouter(api)
	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/acme/projects/2",
	})

	require.Equal(t, http.StatusOK, w.Code)

	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	content := string(raw)

	// Original entry preserved.
	assert.Contains(t, content, "PVT_FIRST")
	assert.Contains(t, content, "acme/projects/1")
	// Bot config preserved.
	assert.Contains(t, content, `interval = "60s"`)
	// New entry appended.
	assert.Contains(t, content, "PVT_SECOND")
	assert.Contains(t, content, "acme/projects/2")
}

func TestConfigProjectsAPI_OK_NoNewlineAtEnd(t *testing.T) {
	api, dir := newTestConfigProjectsAPI(t, &mockDiscoverer{result: defaultDiscoveredProject()})
	configPath := filepath.Join(dir, "config.toml")

	// File without trailing newline.
	require.NoError(t, os.WriteFile(configPath, []byte(`[bot]`), 0o644))

	r := testProjectsRouter(api)
	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/myorg/projects/1",
	})

	require.Equal(t, http.StatusOK, w.Code)

	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	// Separator newline must be inserted so bot] and [[projects]] are on separate lines.
	assert.Contains(t, string(raw), "\n[[projects]]")
}

// ── Error cases ──────────────────────────────────────────────────────────────

func TestConfigProjectsAPI_EmptyURL(t *testing.T) {
	api, _ := newTestConfigProjectsAPI(t, &mockDiscoverer{result: defaultDiscoveredProject()})
	r := testProjectsRouter(api)

	w := postAddProject(t, r, map[string]any{"project_url": ""})

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "project_url")
}

func TestConfigProjectsAPI_WhitespaceURL(t *testing.T) {
	api, _ := newTestConfigProjectsAPI(t, &mockDiscoverer{result: defaultDiscoveredProject()})
	r := testProjectsRouter(api)

	w := postAddProject(t, r, map[string]any{"project_url": "   "})

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestConfigProjectsAPI_NoToken(t *testing.T) {
	// No Discoverer + no env token → 400.
	api, _ := newTestConfigProjectsAPI(t, nil)
	t.Setenv("GH_CLASSIC_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	r := testProjectsRouter(api)

	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/myorg/projects/1",
	})

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "token")
}

func TestConfigProjectsAPI_DiscoverError(t *testing.T) {
	api, _ := newTestConfigProjectsAPI(t, &mockDiscoverer{
		err: fmt.Errorf("GraphQL error: insufficient permissions"),
	})
	r := testProjectsRouter(api)

	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/myorg/projects/1",
	})

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "discover project")
}

func TestConfigProjectsAPI_DuplicateProjectID(t *testing.T) {
	api, dir := newTestConfigProjectsAPI(t, &mockDiscoverer{
		result: &projects.DiscoveredProject{
			ProjectID:     "PVT_EXISTING",
			StatusFieldID: "PVTSSF_x",
		},
	})
	configPath := filepath.Join(dir, "config.toml")

	require.NoError(t, os.WriteFile(configPath, []byte(`[[projects]]
project_url = "https://github.com/orgs/acme/projects/1"
project_id = "PVT_EXISTING"
status_field_id = "PVTSSF_x"
`), 0o644))

	r := testProjectsRouter(api)
	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/acme/projects/2",
	})

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "project_id")
}

func TestConfigProjectsAPI_DuplicateProjectURL(t *testing.T) {
	api, dir := newTestConfigProjectsAPI(t, &mockDiscoverer{
		result: &projects.DiscoveredProject{
			ProjectID:     "PVT_NEW_DIFFERENT",
			StatusFieldID: "PVTSSF_new",
		},
	})
	configPath := filepath.Join(dir, "config.toml")

	require.NoError(t, os.WriteFile(configPath, []byte(`[[projects]]
project_url = "https://github.com/orgs/myorg/projects/1"
project_id = "PVT_OLD"
status_field_id = "PVTSSF_old"
`), 0o644))

	r := testProjectsRouter(api)
	// Same project_url as existing entry.
	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/myorg/projects/1",
	})

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "project_url")
}

func TestConfigProjectsAPI_LegacyFormat(t *testing.T) {
	api, dir := newTestConfigProjectsAPI(t, &mockDiscoverer{result: defaultDiscoveredProject()})
	configPath := filepath.Join(dir, "config.toml")

	// Config with legacy top-level project_url key.
	require.NoError(t, os.WriteFile(configPath, []byte(`project_url = "https://github.com/orgs/acme/projects/1"
board_issue_url = "https://github.com/acme/repo/issues/1"
`), 0o644))

	r := testProjectsRouter(api)
	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/myorg/projects/2",
	})

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "legacy")
}

func TestConfigProjectsAPI_InvalidJSON(t *testing.T) {
	api, _ := newTestConfigProjectsAPI(t, &mockDiscoverer{result: defaultDiscoveredProject()})
	r := testProjectsRouter(api)

	req := httptest.NewRequest(http.MethodPost, "/api/config/projects", bytes.NewReader([]byte("not-json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "invalid JSON")
}

// ── formatProjectBlock ───────────────────────────────────────────────────────

func TestFormatProjectBlock_ContainsExpectedFields(t *testing.T) {
	block := formatProjectBlock(
		"https://github.com/orgs/myorg/projects/1",
		"PVT_kwHO_TEST",
		"PVTSSF_field1",
	)

	assert.True(t, strings.HasPrefix(block, "[[projects]]\n"))
	assert.Contains(t, block, `project_url = "https://github.com/orgs/myorg/projects/1"`)
	assert.Contains(t, block, `project_id = "PVT_kwHO_TEST"`)
	assert.Contains(t, block, `status_field_id = "PVTSSF_field1"`)
}

// ── extractProjectEntries ────────────────────────────────────────────────────

func TestExtractProjectEntries_NilWhenNoKey(t *testing.T) {
	entries, err := extractProjectEntries(map[string]any{})
	require.NoError(t, err)
	assert.Nil(t, entries)
}

func TestExtractProjectEntries_MapSlice(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []map[string]any{
			{"project_url": "https://github.com/orgs/a/projects/1", "project_id": "PVT_A"},
		},
	}
	entries, err := extractProjectEntries(tomlMap)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "PVT_A", entries[0]["project_id"])
}

func TestExtractProjectEntries_AnySlice(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []any{
			map[string]any{"project_url": "https://github.com/orgs/a/projects/1", "project_id": "PVT_B"},
		},
	}
	entries, err := extractProjectEntries(tomlMap)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "PVT_B", entries[0]["project_id"])
}

// ── TOML round-trip: verify parseable by config package ─────────────────────

func TestConfigProjectsAPI_AppendsValidTOML(t *testing.T) {
	api, dir := newTestConfigProjectsAPI(t, &mockDiscoverer{result: defaultDiscoveredProject()})
	r := testProjectsRouter(api)

	w := postAddProject(t, r, map[string]any{
		"project_url": "https://github.com/orgs/myorg/projects/1",
	})
	require.Equal(t, http.StatusOK, w.Code)

	configPath := filepath.Join(dir, "config.toml")
	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)

	// Verify the written TOML is parseable.
	var parsed map[string]any
	_, decodeErr := toml.Decode(string(raw), &parsed)
	assert.NoError(t, decodeErr, "written TOML must be valid")

	entries, err := extractProjectEntries(parsed)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "PVT_kwHO_TEST123", entries[0]["project_id"])
}
