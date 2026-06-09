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

func newDocsHandler(t *testing.T, api *DocsAPI) http.Handler {
	t.Helper()
	return Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, api, nil, nil)
}

// TestDocsAPI_GetTree_DirNotExists verifies that when docs/ does not exist,
// the endpoint returns an empty tree with HTTP 200.
func TestDocsAPI_GetTree_DirNotExists(t *testing.T) {
	root := filepath.Join(t.TempDir(), "docs")
	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})

	req := httptest.NewRequest(http.MethodGet, "/api/docs", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp DocsTreeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Empty(t, resp.Nodes)
}

// TestDocsAPI_GetTree_FilesAndDirs verifies that dirs and .md files are listed
// in the expected tree structure.
func TestDocsAPI_GetTree_FilesAndDirs(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sub"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"), []byte("a"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "b.md"), []byte("b"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "sub", "c.md"), []byte("c"), 0o600))

	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})
	req := httptest.NewRequest(http.MethodGet, "/api/docs", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp DocsTreeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	// Expect: folder "sub" first, then files "a.md" and "b.md".
	require.Len(t, resp.Nodes, 3)
	assert.Equal(t, "folder", resp.Nodes[0].Type)
	assert.Equal(t, "sub", resp.Nodes[0].Name)
	assert.Equal(t, "sub", resp.Nodes[0].Path)
	require.Len(t, resp.Nodes[0].Children, 1)
	assert.Equal(t, "c.md", resp.Nodes[0].Children[0].Name)
	assert.Equal(t, "sub/c.md", resp.Nodes[0].Children[0].Path)

	assert.Equal(t, "file", resp.Nodes[1].Type)
	assert.Equal(t, "a.md", resp.Nodes[1].Name)
	assert.Equal(t, "file", resp.Nodes[2].Type)
	assert.Equal(t, "b.md", resp.Nodes[2].Name)
}

// TestDocsAPI_GetTree_FiltersNonMd verifies that non-.md files are excluded.
func TestDocsAPI_GetTree_FiltersNonMd(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "keep.md"), []byte("ok"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "skip.txt"), []byte("no"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "skip.yaml"), []byte("no"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "noext"), []byte("no"), 0o600))

	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})
	req := httptest.NewRequest(http.MethodGet, "/api/docs", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp DocsTreeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Nodes, 1)
	assert.Equal(t, "keep.md", resp.Nodes[0].Name)
}

// TestDocsAPI_GetTree_SortOrder verifies folder-first then alphabetical within each group.
func TestDocsAPI_GetTree_SortOrder(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "zzz"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "aaa"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "zzz", "z.md"), []byte("z"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "aaa", "a.md"), []byte("a"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "z.md"), []byte("z"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"), []byte("a"), 0o600))

	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})
	req := httptest.NewRequest(http.MethodGet, "/api/docs", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp DocsTreeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	require.Len(t, resp.Nodes, 4)
	assert.Equal(t, "folder", resp.Nodes[0].Type)
	assert.Equal(t, "aaa", resp.Nodes[0].Name)
	assert.Equal(t, "folder", resp.Nodes[1].Type)
	assert.Equal(t, "zzz", resp.Nodes[1].Name)
	assert.Equal(t, "file", resp.Nodes[2].Type)
	assert.Equal(t, "a.md", resp.Nodes[2].Name)
	assert.Equal(t, "file", resp.Nodes[3].Type)
	assert.Equal(t, "z.md", resp.Nodes[3].Name)
}

// TestDocsAPI_GetTree_EmptyDirOmitted verifies that directories with no .md files are omitted.
func TestDocsAPI_GetTree_EmptyDirOmitted(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "empty"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "empty", "skip.txt"), []byte("no"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "keep.md"), []byte("ok"), 0o600))

	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})
	req := httptest.NewRequest(http.MethodGet, "/api/docs", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp DocsTreeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Nodes, 1)
	assert.Equal(t, "keep.md", resp.Nodes[0].Name)
}

// TestDocsAPI_GetFile_OK verifies that an existing .md file is returned with its content.
func TestDocsAPI_GetFile_OK(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "hello.md"), []byte("# Hello"), 0o600))

	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})
	req := httptest.NewRequest(http.MethodGet, "/api/docs/file?path=hello.md", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	var resp DocsFileResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "hello.md", resp.Path)
	assert.Equal(t, "# Hello", resp.Content)
}

// TestDocsAPI_GetFile_SubdirOK verifies that .md files in subdirectories are served.
func TestDocsAPI_GetFile_SubdirOK(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "decisions"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "decisions", "adr-001.md"), []byte("# ADR"), 0o600))

	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})
	req := httptest.NewRequest(http.MethodGet, "/api/docs/file?path=decisions/adr-001.md", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	var resp DocsFileResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "decisions/adr-001.md", resp.Path)
	assert.Equal(t, "# ADR", resp.Content)
}

// TestDocsAPI_GetFile_NotFound verifies that a missing file returns 404.
func TestDocsAPI_GetFile_NotFound(t *testing.T) {
	root := t.TempDir()
	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})

	req := httptest.NewRequest(http.MethodGet, "/api/docs/file?path=missing.md", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "NOT_FOUND")
}

// TestDocsAPI_GetFile_PathRequired verifies that omitting path returns 400.
func TestDocsAPI_GetFile_PathRequired(t *testing.T) {
	root := t.TempDir()
	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})

	req := httptest.NewRequest(http.MethodGet, "/api/docs/file", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVALID_PARAM")
}

// TestDocsAPI_GetFile_NonMdExtension verifies that non-.md paths are rejected with 400.
func TestDocsAPI_GetFile_NonMdExtension(t *testing.T) {
	root := t.TempDir()
	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})

	cases := []string{"secret.txt", "config.yaml", "noext"}
	for _, p := range cases {
		t.Run(p, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/docs/file?path="+p, http.NoBody)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code, "path=%q", p)
			assert.Contains(t, rec.Body.String(), "INVALID_PARAM")
		})
	}
}

// TestDocsAPI_GetFile_PathTraversal verifies that traversal attempts are rejected with 400.
func TestDocsAPI_GetFile_PathTraversal(t *testing.T) {
	root := t.TempDir()
	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})

	cases := []string{
		"../etc/passwd",
		"../../etc/passwd.md",
		"docs/../../foo.md",
		"..\\foo.md",
	}
	for _, p := range cases {
		t.Run(p, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/docs/file?path="+p, http.NoBody)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code, "path=%q should be rejected", p)
		})
	}
}

// TestDocsAPI_GetFile_AbsolutePath verifies that absolute paths are rejected with 400.
func TestDocsAPI_GetFile_AbsolutePath(t *testing.T) {
	root := t.TempDir()
	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})

	req := httptest.NewRequest(http.MethodGet, "/api/docs/file?path=/etc/passwd.md", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVALID_PARAM")
}

// TestDocsAPI_GetFile_IsDirectory verifies that a directory path is rejected.
func TestDocsAPI_GetFile_IsDirectory(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "subdir.md"), 0o700))

	h := newDocsHandler(t, &DocsAPI{FS: os.DirFS(root)})
	req := httptest.NewRequest(http.MethodGet, "/api/docs/file?path=subdir.md", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}
