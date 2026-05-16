package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/runner"
)

// fakeWorktreeResolverFT implements WorktreeResolver for FirstThing tests.
type fakeWorktreeResolverFT struct {
	path string
	err  error
}

func (f *fakeWorktreeResolverFT) Resolve(_ context.Context, _ ThreadKey, _, _ string) (string, error) {
	return f.path, f.err
}

// fakeFirstThingStore implements FirstThingStore for tests.
type fakeFirstThingStore struct {
	hasRun    bool
	hasErr    error
	rows      []metrics.Row
	insertErr error
}

func (f *fakeFirstThingStore) HasFirstThingRun(_ context.Context, _ string) (bool, error) {
	return f.hasRun, f.hasErr
}

func (f *fakeFirstThingStore) Insert(_ context.Context, row metrics.Row) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.rows = append(f.rows, row)
	return nil
}

// fakePosterFT records posts for assertions.
type fakePosterFT struct {
	posts []struct {
		thread ThreadKey
		body   string
	}
}

func (f *fakePosterFT) Post(_ context.Context, thread ThreadKey, body string) error {
	f.posts = append(f.posts, struct {
		thread ThreadKey
		body   string
	}{thread, body})
	return nil
}

func ftTestConfig() *config.Config {
	return &config.Config{
		GHClassicToken:     "classic-token",
		BotModels:          map[string]string{"sonnet": "claude-sonnet-4-6"},
		StatusFirstThingID: "eb310bc8",
	}
}

func ftTestItem() Item {
	return Item{
		ProjectItemID:  "PVTI_ft_001",
		URL:            "https://github.com/owner/repo/issues/10",
		Title:          "Test issue",
		StatusOptionID: "eb310bc8",
		Thread: ThreadKey{
			NameWithOwner: "owner/repo",
			Number:        10,
		},
	}
}

// TestFirstThingRunner_AlreadyRan verifies that when the item has already been
// verified, Dispatch skips silently (no comment posted, no Claude run).
func TestFirstThingRunner_AlreadyRan(t *testing.T) {
	store := &fakeFirstThingStore{hasRun: true}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:       ftTestConfig(),
		store:     store,
		poster:    poster,
		worktrees: &fakeWorktreeResolverFT{path: t.TempDir()},
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.NoError(t, err)

	// No comment should be posted — silent skip prevents repeated warning spam
	// when the poller dispatches every tick while the item stays in First thing.
	assert.Empty(t, poster.posts, "already-ran items must not post any comment")
}

// TestFirstThingRunner_StandaloneIssue_PromptHasNoParent verifies that a
// standalone issue (no parent_issue_url) passes only its own body to Claude.
func TestFirstThingRunner_StandaloneIssue_PromptHasNoParent(t *testing.T) {
	// GitHub API returns no parent_issue_url.
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{
			Number: 10,
			Title:  "Test issue",
			Body:   "standalone body",
		})
	}))
	defer ghServer.Close()

	var capturedPrompt string
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	worktreeDir := t.TempDir()
	r := &FirstThingRunner{
		cfg:    ftTestConfig(),
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("install-token"),
		worktrees:    &fakeWorktreeResolverFT{path: worktreeDir},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedPrompt = opts.Prompt
			return runner.BotRunResult{Reply: "(1) 確認項目A\n(2) 確認項目B"}, nil
		},
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.NoError(t, err)

	// Prompt should contain main issue body but no parent section.
	assert.Contains(t, capturedPrompt, "standalone body")
	assert.NotContains(t, capturedPrompt, "親 issue")

	// Progress comment + result comment should both be posted.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 First thing 自動検証を開始しました")
	assert.Contains(t, poster.posts[1].body, firstThingCommentHeader)
	assert.Contains(t, poster.posts[1].body, "確認項目A")

	// Metrics should be recorded.
	require.Len(t, store.rows, 1)
	assert.Equal(t, "PVTI_ft_001", store.rows[0].ItemID)
	assert.Equal(t, firstThingKind, store.rows[0].IssueKind)
	assert.Equal(t, "success", store.rows[0].Status)
}

// TestFirstThingRunner_SubIssue_IncludesParentAndSiblings verifies that a
// sub-issue fetch includes parent body and closed sibling bodies in the prompt.
func TestFirstThingRunner_SubIssue_IncludesParentAndSiblings(t *testing.T) {
	callCount := 0
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		callCount++
		path := req.URL.Path
		switch {
		case strings.HasSuffix(path, "/issues/10"):
			// Main issue — has parent_issue_url
			_ = json.NewEncoder(w).Encode(ghIssuePayload{
				Number:         10,
				Title:          "Sub: login",
				Body:           "sub issue body",
				ParentIssueURL: "https://github.com/owner/repo/issues/5",
			})
		case strings.HasSuffix(path, "/issues/5"):
			// Parent issue
			_ = json.NewEncoder(w).Encode(ghIssuePayload{
				Number: 5,
				Title:  "Auth system",
				Body:   "parent issue body",
			})
		case strings.Contains(path, "/sub_issues"):
			// Closed siblings
			subs := []ghSubIssuePayload{
				{Number: 7, Title: "Sub: logout", Body: "logout done body", State: "closed"},
				{Number: 8, Title: "Sub: register", Body: "register open body", State: "open"},
			}
			_ = json.NewEncoder(w).Encode(subs)
		default:
			http.NotFound(w, req)
		}
	}))
	defer ghServer.Close()

	var capturedPrompt string
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:    ftTestConfig(),
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("install-token"),
		worktrees:    &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedPrompt = opts.Prompt
			return runner.BotRunResult{Reply: "(1) 確認事項"}, nil
		},
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.NoError(t, err)

	// Prompt must include sub issue body, parent body, and ONLY closed sibling.
	assert.Contains(t, capturedPrompt, "sub issue body")
	assert.Contains(t, capturedPrompt, "parent issue body")
	assert.Contains(t, capturedPrompt, "logout done body")
	assert.NotContains(t, capturedPrompt, "register open body") // open sibling excluded

	// Parent (#5) appears only in the parent section, NOT duplicated as a sibling entry.
	assert.Contains(t, capturedPrompt, "## 親 issue: owner/repo#5")
	assert.NotContains(t, capturedPrompt, "完了済み兄弟 sub-issue (1/1): owner/repo#5")

	// Progress comment + result comment should both be posted.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 First thing 自動検証を開始しました")
	assert.Contains(t, poster.posts[1].body, firstThingCommentHeader)
}

// TestFirstThingRunner_EmptyReply_PostsNoAmbiguityMessage verifies that an
// empty Claude reply triggers the "not found" message instead of an empty comment.
func TestFirstThingRunner_EmptyReply_PostsNoAmbiguityMessage(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:          ftTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: ""}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 First thing 自動検証を開始しました")
	assert.Contains(t, poster.posts[1].body, "不明点は検出されませんでした")
}

// TestFirstThingRunner_RunError_PostsErrorComment verifies that a Claude
// run error causes an error comment and does NOT flip the status.
func TestFirstThingRunner_RunError_PostsErrorComment(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:          ftTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, fmt.Errorf("claude crashed")
		},
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.Error(t, err)

	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 First thing 自動検証を開始しました")
	assert.Contains(t, poster.posts[1].body, "⚠️ First thing 検証中にエラー")
	assert.Contains(t, poster.posts[1].body, "cause: claude crashed")

	// Error run is still recorded in metrics so the cap fires on re-flip.
	require.Len(t, store.rows, 1)
	assert.Equal(t, "error", store.rows[0].Status)
}

// TestParseGHIssueURL tests URL parsing.
func TestParseGHIssueURL(t *testing.T) {
	cases := []struct {
		url     string
		number  int
		owner   string
		repo    string
		wantErr bool
	}{
		{
			url:    "https://github.com/owner/repo/issues/42",
			number: 42, owner: "owner", repo: "repo",
		},
		{
			url:    "https://github.com/org/project/issues/1",
			number: 1, owner: "org", repo: "project",
		},
		{url: "https://github.com/owner/repo/pulls/5", wantErr: true},
		{url: "not-a-url", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.url, func(t *testing.T) {
			num, owner, repo, err := parseGHIssueURL(tc.url)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.number, num)
			assert.Equal(t, tc.owner, owner)
			assert.Equal(t, tc.repo, repo)
		})
	}
}

// TestFirstThingRunner_SessionID_IsUUID verifies that the session ID passed
// to runFn is a valid UUID (Claude CLI rejects non-UUID session IDs).
func TestFirstThingRunner_SessionID_IsUUID(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	var capturedSessionID string
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:          ftTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedSessionID = opts.SessionID
			return runner.BotRunResult{Reply: "ok"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	_, err := uuid.Parse(capturedSessionID)
	assert.NoError(t, err, "sessionID must be a valid UUID, got: %q", capturedSessionID)
}

// TestFirstThingRunner_ProgressComment_OrderedBeforeResult verifies that the
// progress comment is posted before the verification result comment.
func TestFirstThingRunner_ProgressComment_OrderedBeforeResult(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	worktreeDir := t.TempDir()
	r := &FirstThingRunner{
		cfg:          ftTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverFT{path: worktreeDir},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "検証結果"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	require.Len(t, poster.posts, 2, "expected progress comment + result comment")
	assert.Contains(t, poster.posts[0].body, "🔄 First thing 自動検証を開始しました",
		"first post must be progress comment")
	assert.Contains(t, poster.posts[1].body, firstThingCommentHeader,
		"second post must be result comment")
	assert.Contains(t, poster.posts[1].body, "検証結果")
}

// TestFirstThingRunner_UsesWorktreePath verifies that the WorktreeResolver is
// called and its path is passed to the Claude runner as WorktreePath.
func TestFirstThingRunner_UsesWorktreePath(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	wt := t.TempDir()
	var capturedWorktreePath string
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:          ftTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverFT{path: wt},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedWorktreePath = opts.WorktreePath
			return runner.BotRunResult{Reply: "ok"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))
	assert.Equal(t, wt, capturedWorktreePath,
		"WorktreePath passed to runner must equal the path returned by WorktreeResolver")
}

// testServerRedirectTransport rewrites requests to api.github.com to the
// test server so the runner's HTTP client hits the fake GitHub API.
type testServerRedirectTransport struct {
	server *httptest.Server
}

func (t *testServerRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Rewrite api.github.com requests to the test server.
	if strings.Contains(req.URL.Host, "api.github.com") || req.URL.Host == "" {
		req = req.Clone(req.Context())
		req.URL.Scheme = "http"
		req.URL.Host = t.server.Listener.Addr().String()
	} else if strings.HasPrefix(req.URL.String(), t.server.URL) {
		// Already pointing at test server — use as-is but strip scheme/host for path.
		req = req.Clone(req.Context())
	}
	return http.DefaultTransport.RoundTrip(req)
}
