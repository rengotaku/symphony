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
)

func newContextDocsHandler(t *testing.T, api *ContextDocsAPI) http.Handler {
	t.Helper()
	return Routes(staticStub(), nil, nil, nil, nil, nil, api, nil, nil, nil, nil, nil, nil, nil)
}

// TestContextDocsAPI_ListFiles_DirNotExists verifies that when the context doc
// directory has not been generated yet, the endpoint returns exists=false and
// an empty files array rather than 404 or 500.
func TestContextDocsAPI_ListFiles_DirNotExists(t *testing.T) {
	home := t.TempDir()
	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/42/context", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp ContextDocsListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.False(t, resp.Exists)
	assert.Empty(t, resp.Files)
	assert.NotEmpty(t, resp.Dir)
}

// TestContextDocsAPI_ListFiles_DirExists verifies that markdown files in the
// context directory are listed.
func TestContextDocsAPI_ListFiles_DirExists(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".symphony", "context", "owner", "repo", "42")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "_index.md"), []byte("# Parent"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "43.md"), []byte("# Sub"), 0o600))

	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/42/context", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp ContextDocsListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.True(t, resp.Exists)
	require.Len(t, resp.Files, 2)
}

// TestContextDocsAPI_ListFiles_IgnoresNonMdFiles ensures that non-.md files
// (e.g. temporary files, lock files) in the context dir are not exposed.
func TestContextDocsAPI_ListFiles_IgnoresNonMdFiles(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".symphony", "context", "o", "r", "10")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "_index.md"), []byte("ok"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("skip"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".tmp"), []byte("skip"), 0o600))

	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/o/r/10/context", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp ContextDocsListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Files, 1)
	assert.Equal(t, "_index.md", resp.Files[0].Name)
}

// TestContextDocsAPI_ListFiles_SortsIndexFirst verifies _index.md always
// appears as the first entry regardless of directory ordering.
func TestContextDocsAPI_ListFiles_SortsIndexFirst(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".symphony", "context", "o", "r", "5")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "200.md"), []byte("b"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "_index.md"), []byte("a"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "100.md"), []byte("c"), 0o600))

	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/o/r/5/context", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp ContextDocsListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Files, 3)
	assert.Equal(t, "_index.md", resp.Files[0].Name)
	assert.Equal(t, "100.md", resp.Files[1].Name)
	assert.Equal(t, "200.md", resp.Files[2].Name)
}

// TestContextDocsAPI_ListFiles_InvalidParams verifies 400 for bad issue numbers.
func TestContextDocsAPI_ListFiles_InvalidParams(t *testing.T) {
	home := t.TempDir()
	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	cases := []string{
		"/api/issues/o/r/abc/context",
		"/api/issues/o/r/0/context",
		"/api/issues/o/r/-1/context",
	}
	for _, path := range cases {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, http.NoBody)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
		})
	}
}

// TestContextDocsAPI_GetFile_OK verifies that an existing file's content is
// returned with HTTP 200.
func TestContextDocsAPI_GetFile_OK(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".symphony", "context", "owner", "repo", "42")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "_index.md"), []byte("# Hello"), 0o600))

	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/42/context/file?name=_index.md", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	var resp ContextDocFileResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "_index.md", resp.Name)
	assert.Equal(t, "# Hello", resp.Content)
}

// TestContextDocsAPI_GetFile_NotFound verifies that requesting a file that
// does not exist returns 404 with NOT_FOUND code.
func TestContextDocsAPI_GetFile_NotFound(t *testing.T) {
	home := t.TempDir()
	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/42/context/file?name=_index.md", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "NOT_FOUND")
}

// TestContextDocsAPI_GetFile_NameRequired ensures a request without the name
// query param returns 400 INVALID_PARAM.
func TestContextDocsAPI_GetFile_NameRequired(t *testing.T) {
	home := t.TempDir()
	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/42/context/file", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVALID_PARAM")
}

// TestContextDocsAPI_GetFile_PathTraversal verifies that names containing path
// separators are rejected to prevent directory traversal.
func TestContextDocsAPI_GetFile_PathTraversal(t *testing.T) {
	home := t.TempDir()
	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	cases := []string{
		"../evil.md",
		"../../etc/passwd",
		"sub/evil.md",
		"sub\\evil.md",
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet,
				"/api/issues/owner/repo/42/context/file?name="+name, http.NoBody)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code, "name=%q should be rejected", name)
		})
	}
}

// TestContextDocsAPI_GetFile_NonMdExtension verifies that non-.md filenames
// are rejected.
func TestContextDocsAPI_GetFile_NonMdExtension(t *testing.T) {
	home := t.TempDir()
	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/42/context/file?name=secret.txt", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVALID_PARAM")
}

// TestContextDocsAPI_Dir_MatchesContextdocPackage verifies that the dir path
// returned by the API matches what contextdoc.Dir produces.
func TestContextDocsAPI_Dir_MatchesContextdocPackage(t *testing.T) {
	home := t.TempDir()
	h := newContextDocsHandler(t, &ContextDocsAPI{Home: home})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/rengotaku/symphony/287/context", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp ContextDocsListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	wantSuffix := filepath.Join(".symphony", "context", "rengotaku", "symphony", "287")
	assert.Contains(t, resp.Dir, wantSuffix)
}
