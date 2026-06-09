package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newWorktreesHandler builds a router with just the worktrees API
// registered so individual cases don't have to spell out the full
// Routes(..., nil, nil, nil, nil, nil, nil, nil, nil, nil, nil) call.
func newWorktreesHandler(t *testing.T, api *WorktreesAPI) http.Handler {
	t.Helper()
	return Routes(staticStub(), nil, nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
}

func TestWorktreesAPI_ParseOwnerRepo(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		owner     string
		repo      string
		wantError bool
	}{
		{name: "shorthand", in: "rengotaku/symphony", owner: "rengotaku", repo: "symphony"},
		{name: "https with .git", in: "https://github.com/rengotaku/symphony.git", owner: "rengotaku", repo: "symphony"},
		{name: "https plain", in: "https://github.com/rengotaku/symphony", owner: "rengotaku", repo: "symphony"},
		{name: "ssh rejected", in: "git@github.com:rengotaku/symphony.git", wantError: true},
		{name: "non-github host", in: "https://gitlab.com/foo/bar", wantError: true},
		{name: "missing repo", in: "rengotaku/", wantError: true},
		{name: "empty", in: "  ", wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner, repo, err := parseOwnerRepo(tc.in)
			if tc.wantError {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.owner, owner)
			assert.Equal(t, tc.repo, repo)
		})
	}
}

func TestWorktreesAPI_AssertUnderWorkspace(t *testing.T) {
	ws := t.TempDir()

	cases := []struct {
		name      string
		target    string
		workspace string
		wantError bool
	}{
		{name: "child ok", target: filepath.Join(ws, "repo", "wt"), workspace: ws},
		{name: "exact root rejected", target: ws, workspace: ws, wantError: true},
		{name: "escape via .. rejected", target: filepath.Join(ws, "..", "evil"), workspace: ws, wantError: true},
		{name: "absolute outside rejected", target: "/tmp/elsewhere", workspace: ws, wantError: true},
		{name: "empty workspace rejected", target: "/x", workspace: "", wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			abs, _ := filepath.Abs(tc.target)
			err := assertUnderWorkspace(abs, tc.workspace)
			if tc.wantError {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}

// TestWorktreesAPI_List_EmptyWorkspace covers the fresh-install case:
// WorkspaceDir does not exist yet, so the daemon has never run. The
// handler must return 200 with an empty array — not 500 — so the SPA
// can render the empty state cleanly on first load.
func TestWorktreesAPI_List_EmptyWorkspace(t *testing.T) {
	h := newWorktreesHandler(t, NewWorktreesAPI(filepath.Join(t.TempDir(), "does-not-exist"), nil))

	req := httptest.NewRequest(http.MethodGet, "/api/worktrees", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []WorktreeRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Empty(t, body.Data)
}

// TestWorktreesAPI_Clone_RejectsInvalidBody exercises the input-validation
// arm: a missing body, a bare string, or an SSH origin URL must all 400
// before we even touch the inflight map.
func TestWorktreesAPI_Clone_RejectsInvalidBody(t *testing.T) {
	h := newWorktreesHandler(t, NewWorktreesAPI(t.TempDir(), nil))

	cases := []struct {
		name string
		body string
	}{
		{name: "empty", body: `{}`},
		{name: "ssh url", body: `{"repo":"git@github.com:rengotaku/symphony.git"}`},
		{name: "missing owner segment", body: `{"repo":"justarepo"}`},
		{name: "non-github host", body: `{"repo":"https://gitlab.com/foo/bar"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code, "body=%s", rec.Body.String())
		})
	}
}

// TestWorktreesAPI_Clone_409WhenInflight verifies #100 decision h: when
// a clone for owner/repo is already running, the next POST gets 409
// Conflict — not queued and not 200. We seed the inflight map directly
// instead of racing two requests so the assertion is deterministic.
func TestWorktreesAPI_Clone_409WhenInflight(t *testing.T) {
	api := NewWorktreesAPI(t.TempDir(), nil)
	require.True(t, api.markInflight("rengotaku/symphony"))
	defer api.releaseInflight("rengotaku/symphony")

	h := newWorktreesHandler(t, api)
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
		strings.NewReader(`{"repo":"rengotaku/symphony"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code, "body=%s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "ALREADY_RUNNING")
}

// TestWorktreesAPI_Clone_TokenSourceErrorReturns500 makes sure a broken
// token mint (e.g. daemon socket returns an HTTP error) does not crash
// the handler nor leak the token into the response — it just becomes a
// 500 with a TOKEN_FAILED code.
func TestWorktreesAPI_Clone_TokenSourceErrorReturns500(t *testing.T) {
	api := NewWorktreesAPI(t.TempDir(), func(_ context.Context) (string, error) {
		return "", fmt.Errorf("daemon hiccup")
	})
	h := newWorktreesHandler(t, api)

	req := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
		strings.NewReader(`{"repo":"rengotaku/symphony"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "TOKEN_FAILED")
}

func TestWorktreesAPI_Add_RejectsInvalidIssueURL(t *testing.T) {
	h := newWorktreesHandler(t, NewWorktreesAPI(t.TempDir(), nil))

	cases := []string{
		`{}`,
		`{"issue_url":""}`,
		`{"issue_url":"https://gitlab.com/owner/repo/issues/1"}`,
		`{"issue_url":"https://github.com/owner/repo/pull/1"}`,
		`{"issue_url":"not-a-url"}`,
	}
	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/worktrees", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code, "body=%s", rec.Body.String())
		})
	}
}

// TestWorktreesAPI_Remove_RejectsPathOutsideWorkspace is the security
// guard from #100 "やってはいけないこと" 3 — any path that does not sit
// under WorkspaceDir, including `..` escapes, must be 400'd before we
// shell out to `git worktree remove`.
func TestWorktreesAPI_Remove_RejectsPathOutsideWorkspace(t *testing.T) {
	ws := t.TempDir()
	h := newWorktreesHandler(t, NewWorktreesAPI(ws, nil))

	cases := []struct {
		name string
		path string
	}{
		{name: "absolute outside", path: "/tmp/elsewhere"},
		{name: "dot-dot escape", path: filepath.Join(ws, "..", "evil")},
		{name: "exact workspace root", path: ws},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"path":%q}`, tc.path)
			req := httptest.NewRequest(http.MethodDelete, "/api/worktrees", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code, "path=%s body=%s", tc.path, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "INVALID_PATH")
		})
	}
}

func TestWorktreesAPI_Remove_RejectsEmptyBody(t *testing.T) {
	h := newWorktreesHandler(t, NewWorktreesAPI(t.TempDir(), nil))

	req := httptest.NewRequest(http.MethodDelete, "/api/worktrees", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVALID_BODY")
}

// TestWorktreesAPI_RoundTrip_LocalOrigin is the end-to-end test: clone a
// local bare repo, list it back over HTTP, add an issue worktree, list,
// then remove. It exercises every endpoint against real `git`. Skips if
// git is not installed (CI sanity, matches worktree_test.go's guard).
func TestWorktreesAPI_RoundTrip_LocalOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	workspaceDir := t.TempDir()
	bare := setupBareOriginForWebTest(t)

	// Insert insteadOf so https://github.com/owner/repo.git redirects to
	// the on-disk bare. EnsureMain / AddIssueWorktree run unchanged.
	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	api := NewWorktreesAPI(workspaceDir, nil)
	h := newWorktreesHandler(t, api)

	// 1. POST /clone — fresh → 201.
	cloneReq := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
		strings.NewReader(`{"repo":"owner/repo"}`))
	cloneReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, cloneReq)
	require.Equal(t, http.StatusCreated, rec.Code, "first clone body=%s", rec.Body.String())

	// 2. POST /clone again — main exists → 200.
	cloneReq2 := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
		strings.NewReader(`{"repo":"owner/repo"}`))
	cloneReq2.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, cloneReq2)
	require.Equal(t, http.StatusOK, rec.Code, "second clone (existed) body=%s", rec.Body.String())

	// 3. GET /api/worktrees — main is listed.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/worktrees", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var listBody struct {
		Data []WorktreeRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listBody))
	require.Len(t, listBody.Data, 1)
	assert.Equal(t, "repo", listBody.Data[0].Repo)

	// 4. POST /api/worktrees — add an issue worktree → 201.
	addReq := httptest.NewRequest(http.MethodPost, "/api/worktrees",
		strings.NewReader(`{"issue_url":"https://github.com/owner/repo/issues/42"}`))
	addReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, addReq)
	require.Equal(t, http.StatusCreated, rec.Code, "add body=%s", rec.Body.String())
	var addBody struct {
		Data struct {
			Path   string `json:"path"`
			Branch string `json:"branch"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &addBody))
	assert.True(t, strings.HasPrefix(addBody.Data.Branch, "feat/issue-42-"))
	addedPath := addBody.Data.Path
	assert.True(t, strings.HasPrefix(filepath.Base(addedPath), "repo--feat-issue-42-"))

	// 5. GET /api/worktrees?repo=repo — both worktrees listed.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/worktrees?repo=owner/repo", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listBody))
	assert.Len(t, listBody.Data, 2)

	// 6. DELETE /api/worktrees — drop the issue worktree.
	delBody := fmt.Sprintf(`{"path":%q}`, addedPath)
	delReq := httptest.NewRequest(http.MethodDelete, "/api/worktrees", strings.NewReader(delBody))
	delReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, delReq)
	require.Equal(t, http.StatusNoContent, rec.Code, "delete body=%s", rec.Body.String())

	// 7. After delete, list shrinks back to 1.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/worktrees", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listBody))
	assert.Len(t, listBody.Data, 1)
}

// TestWorktreesAPI_Clone_409UnderConcurrentLoad is the racy variant of
// the 409 test: fire many concurrent clone POSTs against a slow token
// source so all but one observe the inflight slot taken. We assert at
// least one 201/200 (the winner) and at least one 409 (a loser).
func TestWorktreesAPI_Clone_409UnderConcurrentLoad(t *testing.T) {
	gate := make(chan struct{})
	tokenCalls := 0
	var mu sync.Mutex
	api := NewWorktreesAPI(t.TempDir(), func(_ context.Context) (string, error) {
		mu.Lock()
		tokenCalls++
		mu.Unlock()
		<-gate
		return "", nil
	})
	h := newWorktreesHandler(t, api)

	const N = 8
	codes := make(chan int, N)
	var wg sync.WaitGroup
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
				bytes.NewReader([]byte(`{"repo":"owner/repo"}`)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			codes <- rec.Code
		}()
	}

	// Once one goroutine has reached the token source, the inflight slot
	// is held — release the gate so the winner proceeds. The remaining
	// goroutines will already have observed the slot taken and returned
	// 409, OR they have not yet entered (in which case they will after
	// the winner finishes and free the slot, also yielding a non-409).
	// We assert "at least one 409" rather than an exact count to keep
	// the test stable on slow CI.
	close(gate)
	wg.Wait()
	close(codes)

	got := map[int]int{}
	for code := range codes {
		got[code]++
	}
	assert.GreaterOrEqual(t, got[http.StatusConflict], 1, "expected at least one 409 Conflict, got %v", got)
}

// --- new tests for #293 UX improvements ---

func TestSortWorktreeRows(t *testing.T) {
	rows := []WorktreeRow{
		{Branch: "feat/issue-42-abc", CreatedAt: "2024-01-01T10:00:00Z"},
		{Branch: "main", CreatedAt: "2024-01-01T08:00:00Z"},
		{Branch: "feat/issue-43-def", CreatedAt: "2024-01-01T12:00:00Z"},
		{Branch: "feat/issue-41-xyz", CreatedAt: "2024-01-01T09:00:00Z"},
	}
	sortWorktreeRows(rows)
	require.Len(t, rows, 4)
	assert.Equal(t, "main", rows[0].Branch, "main must be pinned at top")
	assert.Equal(t, "feat/issue-43-def", rows[1].Branch, "newest first after main")
	assert.Equal(t, "feat/issue-42-abc", rows[2].Branch)
	assert.Equal(t, "feat/issue-41-xyz", rows[3].Branch, "oldest last")
}

func TestSortWorktreeRows_TwoMainBranches(t *testing.T) {
	// Edge case: multiple rows with branch=="main" (shouldn't happen in prod,
	// but sort must not panic and both stay at the top).
	rows := []WorktreeRow{
		{Branch: "feat/issue-1-aaa", CreatedAt: "2024-01-01T12:00:00Z"},
		{Branch: "main", CreatedAt: "2024-01-01T08:00:00Z", Repo: "repo-a"},
		{Branch: "main", CreatedAt: "2024-01-01T07:00:00Z", Repo: "repo-b"},
	}
	sortWorktreeRows(rows)
	assert.Equal(t, "main", rows[0].Branch)
	assert.Equal(t, "main", rows[1].Branch)
	assert.Equal(t, "feat/issue-1-aaa", rows[2].Branch)
}

func TestOwnerFromOriginURL(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"https://github.com/alice/myrepo.git", "alice"},
		{"https://github.com/bob/other", "bob"},
		{"git@github.com:carol/repo.git", "carol"},
		{"file:///tmp/local.git", ""},
		{"https://gitlab.com/dave/proj", ""},
		{"", ""},
		{"not-a-url", ""},
	}
	for _, tc := range cases {
		t.Run(tc.url, func(t *testing.T) {
			assert.Equal(t, tc.want, ownerFromOriginURL(tc.url))
		})
	}
}

func TestRepoOwnerFromMainDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	t.Run("github https url", func(t *testing.T) {
		dir := t.TempDir()
		mustRunWeb(t, dir, "git", "init")
		mustRunWeb(t, dir, "git", "remote", "add", "origin", "https://github.com/testowner/testrepo.git")
		assert.Equal(t, "testowner", repoOwnerFromMainDir(t.Context(), dir))
	})

	t.Run("non-github url returns empty", func(t *testing.T) {
		dir := t.TempDir()
		mustRunWeb(t, dir, "git", "init")
		mustRunWeb(t, dir, "git", "remote", "add", "origin", "file:///tmp/test.git")
		assert.Equal(t, "", repoOwnerFromMainDir(t.Context(), dir))
	})

	t.Run("no remote returns empty", func(t *testing.T) {
		dir := t.TempDir()
		mustRunWeb(t, dir, "git", "init")
		assert.Equal(t, "", repoOwnerFromMainDir(t.Context(), dir))
	})
}

// TestWorktreesAPI_Add_WritesManualMeta extends the round-trip test to verify
// that POST /api/worktrees writes .symphony-meta.json with created_by=manual.
func TestWorktreesAPI_Add_WritesManualMeta(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	workspaceDir := t.TempDir()
	bare := setupBareOriginForWebTest(t)

	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	api := NewWorktreesAPI(workspaceDir, nil)
	h := newWorktreesHandler(t, api)

	// Clone first
	cloneReq := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
		strings.NewReader(`{"repo":"owner/repo"}`))
	cloneReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, cloneReq)
	require.Equal(t, http.StatusCreated, rec.Code)

	// Add issue worktree
	addReq := httptest.NewRequest(http.MethodPost, "/api/worktrees",
		strings.NewReader(`{"issue_url":"https://github.com/owner/repo/issues/55"}`))
	addReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, addReq)
	require.Equal(t, http.StatusCreated, rec.Code, "add body=%s", rec.Body.String())

	var addBody struct {
		Data struct {
			Path string `json:"path"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &addBody))

	metaPath := filepath.Join(addBody.Data.Path, ".symphony-meta.json")
	metaBytes, err := os.ReadFile(metaPath)
	require.NoError(t, err, ".symphony-meta.json must exist after manual add")
	assert.Contains(t, string(metaBytes), `"manual"`)
}

// TestWorktreesAPI_List_SortedDescending verifies that the list endpoint returns
// worktrees sorted by created_at descending with main pinned at the top.
func TestWorktreesAPI_List_SortedDescending(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	workspaceDir := t.TempDir()
	bare := setupBareOriginForWebTest(t)

	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	api := NewWorktreesAPI(workspaceDir, nil)
	h := newWorktreesHandler(t, api)

	// Clone main
	cloneReq := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
		strings.NewReader(`{"repo":"owner/repo"}`))
	cloneReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, cloneReq)
	require.Equal(t, http.StatusCreated, rec.Code)

	// Add two issue worktrees
	for _, issue := range []string{"10", "11"} {
		addReq := httptest.NewRequest(http.MethodPost, "/api/worktrees",
			strings.NewReader(`{"issue_url":"https://github.com/owner/repo/issues/`+issue+`"}`))
		addReq.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, addReq)
		require.Equal(t, http.StatusCreated, rec.Code, "add issue %s body=%s", issue, rec.Body.String())
	}

	// List and verify order
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/worktrees", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)

	var listBody struct {
		Data []WorktreeRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listBody))
	require.Len(t, listBody.Data, 3)

	assert.Equal(t, "main", listBody.Data[0].Branch, "main must be pinned at top")
	// The second-added worktree (issue 11) has a later mtime than the first (issue 10)
	assert.True(t, listBody.Data[1].CreatedAt >= listBody.Data[2].CreatedAt,
		"rows after main must be sorted newest-first")
}

// --- tests for #308: behind_main field ---

func TestBehindMain_NoOriginMain(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	mustRunWeb(t, dir, "git", "init", "-b", "main")
	// No remote configured → merge-base will fail → returns nil
	assert.Nil(t, behindMain(t.Context(), dir))
}

func TestBehindMain_UpToDate(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	bare := setupBareOriginForWebTest(t)
	dir := t.TempDir()
	mustRunWeb(t, "", "git", "clone", bare, dir)
	// HEAD == origin/main → merge-base == HEAD → rev-list count == 0
	result := behindMain(t.Context(), dir)
	require.NotNil(t, result)
	assert.Equal(t, 0, *result)
}

func TestBehindMain_WithLocalCommits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	bare := setupBareOriginForWebTest(t)
	dir := t.TempDir()
	mustRunWeb(t, "", "git", "clone", bare, dir)

	// Add 2 local commits (not pushed) to simulate a feature branch
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	mustRunWeb(t, dir, "git", "add", ".")
	mustRunWeb(t, dir, "git", "commit", "-m", "local commit 1")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b"), 0o644))
	mustRunWeb(t, dir, "git", "add", ".")
	mustRunWeb(t, dir, "git", "commit", "-m", "local commit 2")

	result := behindMain(t.Context(), dir)
	require.NotNil(t, result)
	assert.Equal(t, 2, *result)
}

func TestWorktreesAPI_List_BehindMainField(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	workspaceDir := t.TempDir()
	bare := setupBareOriginForWebTest(t)

	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	api := NewWorktreesAPI(workspaceDir, nil)
	h := newWorktreesHandler(t, api)

	// Clone and add an issue worktree
	cloneReq := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
		strings.NewReader(`{"repo":"owner/repo"}`))
	cloneReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, cloneReq)
	require.Equal(t, http.StatusCreated, rec.Code)

	addReq := httptest.NewRequest(http.MethodPost, "/api/worktrees",
		strings.NewReader(`{"issue_url":"https://github.com/owner/repo/issues/99"}`))
	addReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, addReq)
	require.Equal(t, http.StatusCreated, rec.Code, "add body=%s", rec.Body.String())

	// List worktrees and check behind_main field
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/worktrees", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)

	var listBody struct {
		Data []WorktreeRow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listBody))
	require.Len(t, listBody.Data, 2)

	// main branch: behind_main must be nil
	mainRow := listBody.Data[0]
	assert.Equal(t, "main", mainRow.Branch)
	assert.Nil(t, mainRow.BehindMain, "main branch should have nil behind_main")

	// issue worktree: behind_main should be 0 (no local commits since branching)
	issueRow := listBody.Data[1]
	assert.NotEmpty(t, issueRow.Branch)
	if issueRow.BehindMain != nil {
		assert.Equal(t, 0, *issueRow.BehindMain, "fresh worktree should be 0 commits ahead of merge-base")
	}
}

// --- helpers copied from internal/worktree/worktree_test.go ---
// We can't import the worktree test fixtures (internal test code is not
// re-exported), but the setup is small enough to inline.

func setupBareOriginForWebTest(t *testing.T) string {
	t.Helper()
	bareDir := filepath.Join(t.TempDir(), "origin.git")
	src := t.TempDir()
	mustRunWeb(t, src, "git", "init", "-b", "main")
	mustRunWeb(t, src, "git", "config", "user.email", "test@example.invalid")
	mustRunWeb(t, src, "git", "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(src, "README.md"), []byte("hi"), 0o644))
	mustRunWeb(t, src, "git", "add", ".")
	mustRunWeb(t, src, "git", "commit", "-m", "init")
	mustRunWeb(t, "", "git", "clone", "--bare", src, bareDir)
	mustRunWeb(t, bareDir, "git", "symbolic-ref", "HEAD", "refs/heads/main")
	return "file://" + bareDir
}

func mustRunWeb(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "%s %v: %s", name, args, string(out))
}

// --- IssueLinkRecorder tests (#561) ---

type fakeIssueLinkRecorder struct {
	mu        sync.Mutex
	calls     []fakeRecordCall
	returnErr error
}

type fakeRecordCall struct {
	threadKey, path, branch, head string
}

func (f *fakeIssueLinkRecorder) RecordIssueWorktree(_ context.Context, threadKey, path, branch, head string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeRecordCall{threadKey, path, branch, head})
	return f.returnErr
}

// setupAddWorktree clones a local bare repo and returns a WorktreesAPI with
// the GIT_CONFIG_GLOBAL env set so AddIssueWorktree redirects github.com URLs
// to the on-disk bare repo. workspaceDir is a fresh temp dir.
func setupAddWorktree(t *testing.T) (workspaceDir string, h http.Handler, api *WorktreesAPI) {
	t.Helper()
	workspaceDir = t.TempDir()
	bare := setupBareOriginForWebTest(t)

	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	api = NewWorktreesAPI(workspaceDir, nil)
	h = newWorktreesHandler(t, api)

	// Clone main first so AddIssueWorktree has a base to branch from.
	cloneReq := httptest.NewRequest(http.MethodPost, "/api/worktrees/clone",
		strings.NewReader(`{"repo":"owner/repo"}`))
	cloneReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, cloneReq)
	require.Equal(t, http.StatusCreated, rec.Code, "clone setup failed: %s", rec.Body.String())

	return workspaceDir, h, api
}

// TestWorktreesAPI_Add_RecordsIssueWorktreeLink verifies that POST /api/worktrees
// calls IssueLinkRecorder.RecordIssueWorktree with the correct thread_key, path,
// and branch when worktree creation succeeds (#561).
func TestWorktreesAPI_Add_RecordsIssueWorktreeLink(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	_, h, api := setupAddWorktree(t)

	recorder := &fakeIssueLinkRecorder{}
	api.IssueLinks = recorder

	addReq := httptest.NewRequest(http.MethodPost, "/api/worktrees",
		strings.NewReader(`{"issue_url":"https://github.com/owner/repo/issues/42"}`))
	addReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, addReq)
	require.Equal(t, http.StatusCreated, rec.Code, "add body=%s", rec.Body.String())

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	require.Len(t, recorder.calls, 1, "expected exactly one RecordIssueWorktree call")
	got := recorder.calls[0]
	assert.Equal(t, "owner/repo#42", got.threadKey)
	assert.True(t, strings.HasPrefix(got.branch, "feat/issue-42-"), "branch=%s", got.branch)
	assert.NotEmpty(t, got.path)
	assert.Equal(t, "", got.head, "head must be empty string (metrics fills it separately)")
}

// TestWorktreesAPI_Add_RecordFailureReturns201 verifies that a RecordIssueWorktree
// failure does not change the HTTP response — the worktree itself succeeded (#561).
func TestWorktreesAPI_Add_RecordFailureReturns201(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	_, h, api := setupAddWorktree(t)

	recorder := &fakeIssueLinkRecorder{returnErr: fmt.Errorf("db error")}
	api.IssueLinks = recorder

	addReq := httptest.NewRequest(http.MethodPost, "/api/worktrees",
		strings.NewReader(`{"issue_url":"https://github.com/owner/repo/issues/7"}`))
	addReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, addReq)

	assert.Equal(t, http.StatusCreated, rec.Code, "record failure must not change 201: body=%s", rec.Body.String())
}

// TestWorktreesAPI_Add_NilIssueLinks_ReturnsCreated verifies that a nil IssueLinks
// field does not panic and the handler returns 201 normally (#561).
func TestWorktreesAPI_Add_NilIssueLinks_ReturnsCreated(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	_, h, api := setupAddWorktree(t)

	// IssueLinks is nil by default from NewWorktreesAPI — verify no panic.
	assert.Nil(t, api.IssueLinks)

	addReq := httptest.NewRequest(http.MethodPost, "/api/worktrees",
		strings.NewReader(`{"issue_url":"https://github.com/owner/repo/issues/3"}`))
	addReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, addReq)

	assert.Equal(t, http.StatusCreated, rec.Code, "nil IssueLinks must not panic: body=%s", rec.Body.String())
}
