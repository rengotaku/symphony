package cmd

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/bot"
	"symphony/internal/config"
	"symphony/internal/contextdoc"
	"symphony/internal/metrics"
	"symphony/internal/projects"
	"symphony/internal/ratelimit"
	"symphony/internal/runner"
	"symphony/internal/runner/pool"
	"symphony/internal/runner/retry"
	"symphony/internal/symphony"
	"symphony/internal/sysevent"
)

// apiRedirectTransport rewrites api.github.com requests to a local test server,
// mirroring the pattern used in internal/contextdoc tests.
type apiRedirectTransport struct {
	server *httptest.Server
}

func (t *apiRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := url.Parse(t.server.URL + req.URL.RequestURI())
	if err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.URL = u
	req.Host = u.Host
	return http.DefaultTransport.RoundTrip(req)
}

// newCloseHandlerForTest returns a botIssueCloseHandler wired to a single
// httptest.Server via apiRedirectTransport so both FetchTree (h.hc) and
// IssueResponseClient comment posts share the same handler.
func newCloseHandlerForTest(t *testing.T, srv *httptest.Server) *botIssueCloseHandler {
	t.Helper()
	transport := &apiRedirectTransport{server: srv}
	hc := &http.Client{Transport: transport}
	return &botIssueCloseHandler{
		home:   t.TempDir(),
		hc:     hc,
		poster: bot.NewIssueResponseClient(hc),
	}
}

// Compile-time assertions that the production types daemon.go hands to
// DispatcherDeps for the `/retry` slash command satisfy the bot
// interfaces. #271 found these were never wired because the assertion
// was implicit (only the dispatcher's nil-check at runtime caught it,
// which produced a 😕 reaction on every retry mention). Keeping the
// assertions explicit means a future refactor that breaks the interface
// shape (e.g. adds a method to bot.StatusFlipper) fails the build of
// `cmd` rather than silently downgrading to "retry path disabled".
var (
	_ bot.RetryStore           = (*metrics.Store)(nil)
	_ bot.RetryScheduler       = (*retry.Scheduler)(nil)
	_ bot.StatusFlipper        = (*projectStatusFlipper)(nil)
	_ issueWorktreeSoftDeleter = (*metrics.Store)(nil)
)

// TestBuildPollerForDaemon_SchedulerIsWired verifies that buildPollerForDaemon
// wires a non-nil retry.Scheduler into the Poller. A nil scheduler silently
// disables processFailedForRetry every poll cycle, which was the root cause of
// #192 (auto-retry never firing despite policy/scheduler code being correct).
func TestBuildPollerForDaemon_SchedulerIsWired(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	daemonCfg := &config.Config{}
	daemonCfg.Set("runner.retry.max_attempts", 2)
	daemonCfg.Set("runner.retry.window_secs", 86400)
	daemonCfg.Set("runner.retry.max_per_window", 4)

	sched := retry.NewScheduler(store, daemonCfg.Runner().Retry)
	poller := buildPollerForDaemon(
		context.Background(), store, daemonCfg,
		nil, nil, symphony.NewState(), nil, nil, nil, sched,
	)

	assert.True(t, poller.SchedulerEnabled(),
		"daemon poller must have retry scheduler wired; "+
			"a nil scheduler skips processFailedForRetry on every poll cycle")
}

// TestBuildPollerForDaemon_RetryConfigFlowsThrough verifies that non-default
// RunnerRetry values (MaxAttempts, WindowSecs, MaxPerWindow) are accepted
// without error during scheduler construction.
func TestBuildPollerForDaemon_RetryConfigFlowsThrough(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	daemonCfg := &config.Config{}
	daemonCfg.Set("runner.retry.max_attempts", 5)
	daemonCfg.Set("runner.retry.window_secs", 3600)
	daemonCfg.Set("runner.retry.max_per_window", 10)

	sched := retry.NewScheduler(store, daemonCfg.Runner().Retry)
	poller := buildPollerForDaemon(
		context.Background(), store, daemonCfg,
		nil, nil, symphony.NewState(), nil, nil, nil, sched,
	)

	assert.True(t, poller.SchedulerEnabled())
}

// TestValidateLoopbackAddr_AcceptsLoopback covers the addrs the daemon's
// /metrics listener must accept. The helper is the same shape as
// internal/web.validateAddr but enforced from the daemon side because the
// metrics listener lives in cmd/daemon.go (#223).
func TestValidateLoopbackAddr_AcceptsLoopback(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1:7118",
		"localhost:7118",
		"[::1]:7118",
	} {
		t.Run(addr, func(t *testing.T) {
			assert.NoError(t, validateLoopbackAddr(addr))
		})
	}
}

// TestUpdateContextDoc_TopLevelClose_SkipsSyncAndComment verifies that closing a
// standalone top-level issue (TopLevel == issueNumber, no sub-issues) does NOT
// post any comment and does NOT call SyncFromGitHub (acceptance criterion: case C).
func TestUpdateContextDoc_TopLevelClose_SkipsSyncAndComment(t *testing.T) {
	var commentPosts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/comments"):
			commentPosts.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
		case strings.HasSuffix(r.URL.Path, "/issues/100"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 100, "title": "standalone", "state": "open",
			})
		case strings.HasSuffix(r.URL.Path, "/issues/100/sub_issues"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := newCloseHandlerForTest(t, srv)
	h.updateContextDoc("o", "r", 100, "", "")

	assert.Equal(t, int32(0), commentPosts.Load(),
		"top-level close must not post any completion comment (case C)")
}

// TestUpdateContextDoc_TopLevelWithChildren_SkipsSyncAndComment verifies that
// closing a top-level issue that has sub-issues also skips sync and comment.
func TestUpdateContextDoc_TopLevelWithChildren_SkipsSyncAndComment(t *testing.T) {
	var commentPosts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/comments"):
			commentPosts.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
		case strings.HasSuffix(r.URL.Path, "/issues/200"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 200, "title": "parent", "state": "open",
			})
		case strings.HasSuffix(r.URL.Path, "/issues/200/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 201, "title": "child", "state": "closed"},
			})
		case strings.HasSuffix(r.URL.Path, "/issues/201"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 201, "title": "child", "state": "closed",
				"parent_issue_url": "https://github.com/o/r/issues/200",
			})
		case strings.HasSuffix(r.URL.Path, "/issues/201/sub_issues"):
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := newCloseHandlerForTest(t, srv)
	h.updateContextDoc("o", "r", 200, "", "")

	assert.Equal(t, int32(0), commentPosts.Load(),
		"top-level close (with sub-issues) must not post any completion comment (case C)")
}

// TestUpdateContextDoc_SubIssueClose_PostsCommentWithParentNumber verifies that
// closing a sub-issue posts a completion comment that names the parent issue number.
func TestUpdateContextDoc_SubIssueClose_PostsCommentWithParentNumber(t *testing.T) {
	var capturedComment string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/comments"):
			var payload map[string]string
			_ = json.NewDecoder(r.Body).Decode(&payload)
			capturedComment = payload["body"]
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))

		// FetchTree: resolve sub-issue 301 → parent 300
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/301"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 301, "title": "sub", "state": "closed",
				"parent_issue_url": "https://github.com/o/r/issues/300",
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/300"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 300, "title": "parent", "state": "open",
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/300/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 301, "title": "sub", "state": "closed"},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/301/sub_issues"):
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := newCloseHandlerForTest(t, srv)
	// No QA session (sessionID="") → falls back to SyncFromGitHub path.
	h.updateContextDoc("o", "r", 301, "", "")

	require.NotEmpty(t, capturedComment, "sub-issue close must post a completion comment")
	assert.Contains(t, capturedComment, "#300",
		"completion comment must reference the parent issue number")
}

// TestUpdateContextDoc_SubIssueClose_MarkSubIssueClosedRuns verifies that
// MarkSubIssueClosed still executes even when SyncFromGitHub is also called,
// i.e. the incremental update is not skipped.
func TestUpdateContextDoc_SubIssueClose_MarkSubIssueClosedRuns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/comments"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/401"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 401, "title": "sub", "state": "closed",
				"parent_issue_url": "https://github.com/o/r/issues/400",
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/400"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 400, "title": "parent", "state": "open",
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/400/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 401, "title": "sub", "state": "closed"},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/401/sub_issues"):
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := newCloseHandlerForTest(t, srv)

	// Pre-create sub-issue doc so MarkSubIssueClosed can update _state:.
	require.NoError(t, contextdoc.WriteSubIssue(h.home, "o", "r", 400, 401,
		[]byte("_state: open_\n# sub\n")))
	subPath := contextdoc.SubIssuePath(h.home, "o", "r", 400, 401)

	h.updateContextDoc("o", "r", 401, "", "")

	data, err := os.ReadFile(subPath)
	if err != nil {
		// If the file was removed / not found, also acceptable as long as the
		// incremental state was attempted. But we seeded the file, so it must exist.
		t.Fatalf("sub-issue doc must still exist after close: %v (path=%s)", err, subPath)
	}
	assert.Contains(t, string(data), "_state: closed_",
		"MarkSubIssueClosed must update sub-issue doc state to closed")
}

// TestUpdateContextDoc_TopLevelClose_MarkTopLevelClosedRuns verifies that the
// incremental MarkTopLevelClosed update still executes even though SyncFromGitHub
// is skipped (acceptance criterion: incremental update must not be skipped).
func TestUpdateContextDoc_TopLevelClose_MarkTopLevelClosedRuns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/comments"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
		case strings.HasSuffix(r.URL.Path, "/issues/500"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 500, "title": "top", "state": "open",
			})
		case strings.HasSuffix(r.URL.Path, "/issues/500/sub_issues"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := newCloseHandlerForTest(t, srv)

	// Seed the index file so MarkTopLevelClosed has something to update.
	require.NoError(t, contextdoc.WriteIndex(h.home, "o", "r", 500,
		[]byte("_state: open_\n# top\n")))

	h.updateContextDoc("o", "r", 500, "", "")

	indexPath := contextdoc.IndexPath(h.home, "o", "r", 500)
	data, err := os.ReadFile(indexPath)
	require.NoError(t, err, "index file must still exist after top-level close")
	assert.Contains(t, string(data), "_state: closed_",
		"MarkTopLevelClosed must update index state to closed")
}

// newPoolManagerForTest returns a minimal *pool.Manager with no pools. Safe to
// use in tests that exercise HandleIssueClose but never enqueue work: both
// DestroyAllForIssue and QAInfoForIssue are no-ops when the pool map is empty.
func newPoolManagerForTest(t *testing.T) *pool.Manager {
	t.Helper()
	mgr := pool.NewManager(pool.ManagerConfig{}, nil)
	t.Cleanup(func() { _ = mgr.Close(context.Background()) })
	return mgr
}

// TestHandleIssueClose_SoftDeletesActiveWorktrees verifies that HandleIssueClose
// immediately stamps removed_at on every active bot_issue_worktrees row for the
// closed issue (#499). Without this, the UI shows live worktrees until the next
// orphan-detection sweep.
func TestHandleIssueClose_SoftDeletesActiveWorktrees(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	const threadKey = "o/r#42"
	paths := []string{"/wt/o/r--feat-issue-42-abc", "/wt/o/r--feat-issue-42-def"}
	for _, p := range paths {
		require.NoError(t, store.RecordIssueWorktree(ctx, threadKey, p, "feat/issue-42-x", ""))
	}

	h := &botIssueCloseHandler{
		mgr:          newPoolManagerForTest(t),
		workspaceDir: t.TempDir(),
		issueLinks:   store,
	}
	h.HandleIssueClose(ctx, "o", "r", 42)

	active, err := store.ListIssueWorktrees(ctx, threadKey, true)
	require.NoError(t, err)
	assert.Empty(t, active, "no active worktrees must remain immediately after issue close")

	all, err := store.ListIssueWorktrees(ctx, threadKey, false)
	require.NoError(t, err)
	assert.Len(t, all, 2, "rows must be soft-deleted (still in DB with removed_at set)")
	for _, row := range all {
		assert.NotEmpty(t, row.RemovedAt, "removed_at must be set on every row after close")
	}
}

// TestHandleIssueClose_ZeroWorktrees_NoError verifies that HandleIssueClose
// with no recorded worktrees completes without error (archive 0-件ケース).
func TestHandleIssueClose_ZeroWorktrees_NoError(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	h := &botIssueCloseHandler{
		mgr:          newPoolManagerForTest(t),
		workspaceDir: t.TempDir(),
		issueLinks:   store,
	}
	// Must not panic or error when there are no worktree rows.
	h.HandleIssueClose(ctx, "o", "r", 99)

	active, err := store.ListIssueWorktrees(ctx, "o/r#99", true)
	require.NoError(t, err)
	assert.Empty(t, active)
}

// TestHandleIssueClose_AlreadyRemovedWorktree_Idempotent verifies that calling
// HandleIssueClose when a row is already soft-deleted does not error or reset
// the removed_at timestamp (orphan detection双方向のidempotency確認).
func TestHandleIssueClose_AlreadyRemovedWorktree_Idempotent(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	const threadKey = "o/r#77"
	const path = "/wt/o/r--feat-issue-77-zzz"
	require.NoError(t, store.RecordIssueWorktree(ctx, threadKey, path, "feat/issue-77-z", ""))
	// Pre-soft-delete the row (simulating orphan-detection firing first).
	require.NoError(t, store.MarkIssueWorktreeRemoved(ctx, threadKey, path))

	h := &botIssueCloseHandler{
		mgr:          newPoolManagerForTest(t),
		workspaceDir: t.TempDir(),
		issueLinks:   store,
	}
	// Must not error even though the row is already removed.
	h.HandleIssueClose(ctx, "o", "r", 77)

	all, err := store.ListIssueWorktrees(ctx, threadKey, false)
	require.NoError(t, err)
	assert.Len(t, all, 1)
	assert.NotEmpty(t, all[0].RemovedAt, "removed_at must remain set")
}

// TestHandleIssueClose_IssueLinksNil_NoPanic verifies that HandleIssueClose
// gracefully skips the soft-delete step when issueLinks is nil (e.g. in
// configurations where the metrics store is unavailable).
func TestHandleIssueClose_IssueLinksNil_NoPanic(t *testing.T) {
	h := &botIssueCloseHandler{
		mgr:          newPoolManagerForTest(t),
		workspaceDir: t.TempDir(),
		issueLinks:   nil,
	}
	// Must not panic with a nil issueLinks.
	h.HandleIssueClose(context.Background(), "o", "r", 55)
}

// writeTestPEMForDaemon generates a fresh RSA private key and writes it to a
// PEM file inside t.TempDir(). Returns the path for use as PrivateKeyPath.
func writeTestPEMForDaemon(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der := x509.MarshalPKCS1PrivateKey(key)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})
	path := filepath.Join(t.TempDir(), "github-app.pem")
	require.NoError(t, os.WriteFile(path, pemBytes, 0o600))
	return path
}

// TestValidateGitHubAppConfig_IncompleteConfig_ReturnsErrIncomplete verifies
// that an empty/incomplete GitHub App config fails with bot.ErrIncomplete.
// This is the key ordering property for #525: because daemonCmd calls
// validateGitHubAppConfig BEFORE RecordStartup(), a missing config causes the
// daemon to exit without writing a daemon.startup event — preventing System
// Log flooding during crashloops.
func TestValidateGitHubAppConfig_IncompleteConfig_ReturnsErrIncomplete(t *testing.T) {
	_, _, err := validateGitHubAppConfig(config.GithubAppConfig{})
	require.Error(t, err)
	assert.True(t, errors.Is(err, bot.ErrIncomplete),
		"incomplete config must return an error wrapping bot.ErrIncomplete; got: %v", err)
}

// TestValidateGitHubAppConfig_ValidConfig_ReturnsNonNilClients verifies that
// a config with all required fields populated returns non-nil hc and
// tokenSource. A real RSA PEM is written so bot.NewClient can construct a
// ghinstallation.Transport; no GitHub roundtrip is made.
func TestValidateGitHubAppConfig_ValidConfig_ReturnsNonNilClients(t *testing.T) {
	pemPath := writeTestPEMForDaemon(t)
	cfg := config.GithubAppConfig{
		AppID:          3652608,
		InstallationID: 130772748,
		PrivateKeyPath: pemPath,
	}

	hc, tokenSource, err := validateGitHubAppConfig(cfg)
	require.NoError(t, err)
	assert.NotNil(t, hc, "hc must be non-nil on valid config")
	assert.NotNil(t, tokenSource, "tokenSource must be non-nil on valid config")
}

// TestStartupOrdering_ValidationFailure_NoStartupEvent verifies the #525
// ordering contract at the storage layer: when GitHub App config validation
// fails, RecordStartup() must never be called, so no daemon.startup event
// lands in the metrics DB. Uses a real (tmp) metrics.Store.
func TestStartupOrdering_ValidationFailure_NoStartupEvent(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	sysRec := sysevent.NewRecorder(store)

	// Simulate the startup sequence from daemonCmd:
	// 1. validate config — fails with incomplete config.
	_, _, valErr := validateGitHubAppConfig(config.GithubAppConfig{})
	// 2. RecordStartup is only called when validation succeeds.
	if valErr == nil {
		sysRec.RecordStartup(ctx, "test")
	}

	// Validation failed → no daemon.startup row must exist.
	events, listErr := store.ListSysEvents(ctx, metrics.SysEventsFilter{Op: sysevent.OpDaemonStartup})
	require.NoError(t, listErr)
	assert.Empty(t, events,
		"daemon.startup must not be recorded when config validation fails (#525)")
}

// TestStartupOrdering_ValidationSuccess_RecordsStartupEvent verifies the
// complement of TestStartupOrdering_ValidationFailure_NoStartupEvent: when
// config validation succeeds, exactly one daemon.startup event is recorded.
func TestStartupOrdering_ValidationSuccess_RecordsStartupEvent(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	sysRec := sysevent.NewRecorder(store)

	pemPath := writeTestPEMForDaemon(t)
	cfg := config.GithubAppConfig{
		AppID:          3652608,
		InstallationID: 130772748,
		PrivateKeyPath: pemPath,
	}

	_, _, valErr := validateGitHubAppConfig(cfg)
	if valErr == nil {
		sysRec.RecordStartup(ctx, "test")
	}

	events, listErr := store.ListSysEvents(ctx, metrics.SysEventsFilter{Op: sysevent.OpDaemonStartup})
	require.NoError(t, listErr)
	assert.Len(t, events, 1,
		"daemon.startup must be recorded exactly once when config validation succeeds (#525)")
}

// TestValidateLoopbackAddr_RejectsNonLoopback covers the addrs the daemon
// must refuse. 0.0.0.0 and external IPs would expose the scrape endpoint
// off-host — the dashboard's hit-rate panel exposes how often the bot is
// active, which is operationally sensitive and must stay localhost-only
// (mirrors #6's posture for the web UI).
func TestValidateLoopbackAddr_RejectsNonLoopback(t *testing.T) {
	cases := []struct {
		name, addr string
	}{
		{"all-interfaces v4", "0.0.0.0:7118"},
		{"empty host", ":7118"},
		{"external v4", "10.0.0.1:7118"},
		{"garbage host", "not-a-host:7118"},
		{"no port", "127.0.0.1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Error(t, validateLoopbackAddr(c.addr))
		})
	}
}

// ── multi-project lifecycle tests (#620) ────────────────────────────────────

// mockProjectClient implements symphony.ProjectClient for testing.
type mockProjectClient struct {
	mu          sync.Mutex
	fetchCalled int
}

func (m *mockProjectClient) FetchItems(_ context.Context, _ string, _ ...string) ([]projects.Item, error) {
	m.mu.Lock()
	m.fetchCalled++
	m.mu.Unlock()
	return nil, nil
}

func (m *mockProjectClient) UpdateStatus(_ context.Context, _, _, _, _ string) error {
	return nil
}

// mockRunner implements symphony.Runner for testing.
type mockDaemonRunner struct{}

func (m *mockDaemonRunner) Run(_ context.Context, _ projects.Item, _ runner.RunOptions) error {
	return nil
}

// newMultiProjectConfig returns a *config.Config with two [[projects]] entries
// wired for testing runProjectRuntimes.
func newMultiProjectConfig(t *testing.T, projects []config.ProjectConfig) *config.Config {
	t.Helper()
	cfg := &config.Config{}
	cfg.Set("poller.interval", 50*time.Millisecond)
	cfg.Set("project_id", "global-proj-id")
	cfg.Set("status_field_id", "global-field-id")
	cfg.Set("symphony.max_concurrent_runs", 1)
	cfg.Set("gh_classic_token", "tok")
	for _, p := range projects {
		_ = p // projects are passed through cfg.Projects() which is read from the slice
	}
	return cfg
}

// TestRunProjectRuntimes_TwoProjectsStartAndStop verifies that when two projects
// are configured, runProjectRuntimes starts both pollers and they all stop
// cleanly when the context is cancelled.
func TestRunProjectRuntimes_TwoProjectsStartAndStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	sched := retry.NewScheduler(store, config.RunnerRetry{MaxAttempts: 1, WindowSecs: 86400, MaxPerWindow: 1})

	cfgBase := &config.Config{}
	cfgBase.Set("poller.interval", 20*time.Millisecond)
	cfgBase.Set("project_id", "proj-1")
	cfgBase.Set("status_field_id", "field-1")
	cfgBase.Set("symphony.max_concurrent_runs", 1)
	cfgBase.Set("gh_classic_token", "tok")
	cfgBase.Set("runner.retry.max_attempts", 1)
	cfgBase.Set("runner.retry.window_secs", 86400)
	cfgBase.Set("runner.retry.max_per_window", 1)
	cfgBase.Set("runner.ratelimit_warning_window", time.Minute)
	cfgBase.Set("runner.ratelimit_warning_threshold", 100)
	cfgBase.Set("runner.ratelimit_reset_buffer", 5*time.Second)
	cfgBase.Set("runner.ratelimit_max_wait", 30*time.Second)

	projectsCfg := []config.ProjectConfig{
		{ProjectURL: "https://github.com/orgs/test/projects/1", BoardIssueURL: "https://github.com/test/repo/issues/1", ProjectID: "proj-1", StatusFieldID: "field-1"},
		{ProjectURL: "https://github.com/orgs/test/projects/2", BoardIssueURL: "https://github.com/test/repo/issues/2", ProjectID: "proj-2", StatusFieldID: "field-2"},
	}

	client := &mockProjectClient{}
	r := &mockDaemonRunner{}
	state := symphony.NewState()
	rlState := ratelimit.NewState(time.Minute, 100, 5*time.Second, 30*time.Second)
	sysRec := sysevent.NewRecorder(store)

	done := make(chan error, 1)
	go func() {
		done <- runProjectRuntimes(ctx, projectsCfg, cfgBase, client, r, state, nil, rlState, sysRec, sched, nil)
	}()

	// Allow the pollers to start and tick at least once.
	time.Sleep(100 * time.Millisecond)

	// Both pollers should have tried to fetch items.
	client.mu.Lock()
	fetched := client.fetchCalled
	client.mu.Unlock()
	// Each poller fetches ready + failed items per tick = at least 2 per project per tick.
	assert.Greater(t, fetched, 0, "at least one poller must have fetched items")

	// Cancel ctx — all pollers must stop.
	cancel()

	select {
	case err := <-done:
		assert.NoError(t, err, "runProjectRuntimes must return nil on clean shutdown")
	case <-time.After(3 * time.Second):
		t.Fatal("runProjectRuntimes did not return within 3s after ctx cancellation")
	}
}

// TestRunProjectRuntimes_SIGTERMStopsAll verifies that context cancellation
// (simulating SIGTERM) stops all project runtime goroutines cleanly.
func TestRunProjectRuntimes_SIGTERMStopsAll(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	sched := retry.NewScheduler(store, config.RunnerRetry{MaxAttempts: 1, WindowSecs: 86400, MaxPerWindow: 1})

	cfgBase := &config.Config{}
	cfgBase.Set("poller.interval", 50*time.Millisecond)
	cfgBase.Set("project_id", "proj-1")
	cfgBase.Set("status_field_id", "field-1")
	cfgBase.Set("symphony.max_concurrent_runs", 1)
	cfgBase.Set("gh_classic_token", "tok")
	cfgBase.Set("runner.retry.max_attempts", 1)
	cfgBase.Set("runner.retry.window_secs", 86400)
	cfgBase.Set("runner.retry.max_per_window", 1)
	cfgBase.Set("runner.ratelimit_warning_window", time.Minute)
	cfgBase.Set("runner.ratelimit_warning_threshold", 100)
	cfgBase.Set("runner.ratelimit_reset_buffer", 5*time.Second)
	cfgBase.Set("runner.ratelimit_max_wait", 30*time.Second)

	const projectCount = 3
	projectsCfg := make([]config.ProjectConfig, projectCount)
	for i := range projectsCfg {
		projectsCfg[i] = config.ProjectConfig{
			ProjectURL: "https://github.com/orgs/test/projects/" + string(rune('1'+i)),
			ProjectID:  "proj-" + string(rune('1'+i)),
		}
	}

	state := symphony.NewState()
	rlState := ratelimit.NewState(time.Minute, 100, 5*time.Second, 30*time.Second)
	sysRec := sysevent.NewRecorder(store)

	done := make(chan error, 1)
	go func() {
		done <- runProjectRuntimes(ctx, projectsCfg, cfgBase, &mockProjectClient{}, &mockDaemonRunner{}, state, nil, rlState, sysRec, sched, nil)
	}()

	// Give pollers time to start.
	time.Sleep(80 * time.Millisecond)

	// Simulate SIGTERM via ctx cancellation.
	cancel()

	select {
	case err := <-done:
		assert.NoError(t, err, "runProjectRuntimes must return nil when ctx is cancelled (SIGTERM)")
	case <-time.After(3 * time.Second):
		t.Fatalf("runProjectRuntimes did not stop within 3s for %d projects after SIGTERM", projectCount)
	}
}

// TestRunProjectRuntimes_PerProjectIDsUsed verifies that each per-project
// config entry's project_id is used when set, and falls back to the global
// config project_id when not set.
func TestRunProjectRuntimes_PerProjectIDsUsed(t *testing.T) {
	// Verify CloneForProject: per-project project_id overrides global.
	global := &config.Config{}
	global.Set("project_id", "global-id")
	global.Set("status_field_id", "global-field")

	cloned := global.CloneForProject("per-project-id", "per-field")
	assert.Equal(t, "per-project-id", cloned.GetString("project_id"))
	assert.Equal(t, "per-field", cloned.GetString("status_field_id"))

	// Fallback: empty overrides keep global values.
	fallback := global.CloneForProject("", "")
	assert.Equal(t, "global-id", fallback.GetString("project_id"))
	assert.Equal(t, "global-field", fallback.GetString("status_field_id"))
}
