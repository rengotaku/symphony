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
		StatusFirstThingID: config.StatusFirstThing,
		StatusDiscussionID: config.StatusDiscussion,
	}
}

// fakeFirstThingProjectUpdater records FlipStatus calls and returns CurrentStatus.
type fakeFirstThingProjectUpdater struct {
	currentStatus string
	currentErr    error
	flips         []struct {
		itemID   string
		optionID string
	}
	flipErr error
}

func (f *fakeFirstThingProjectUpdater) CurrentStatus(_ context.Context, _ string) (string, error) {
	return f.currentStatus, f.currentErr
}

func (f *fakeFirstThingProjectUpdater) FlipStatus(_ context.Context, itemID, optionID string) error {
	f.flips = append(f.flips, struct {
		itemID   string
		optionID string
	}{itemID, optionID})
	return f.flipErr
}

// fakePosterFTWithErr can be configured to fail on a specific post index.
type fakePosterFTWithErr struct {
	posts []struct {
		thread ThreadKey
		body   string
	}
	failOnIndex int // -1 = never fail
}

func (f *fakePosterFTWithErr) Post(_ context.Context, thread ThreadKey, body string) error {
	idx := len(f.posts)
	f.posts = append(f.posts, struct {
		thread ThreadKey
		body   string
	}{thread, body})
	if f.failOnIndex >= 0 && idx == f.failOnIndex {
		return fmt.Errorf("poster: simulated failure at index %d", idx)
	}
	return nil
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
	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing}
	worktreeDir := t.TempDir()
	r := &FirstThingRunner{
		cfg:    ftTestConfig(),
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("install-token"),
		worktrees:      &fakeWorktreeResolverFT{path: worktreeDir},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedPrompt = opts.Prompt
			return runner.BotRunResult{Reply: "(1) 確認項目A\n(2) 確認項目B"}, nil
		},
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.NoError(t, err)

	// Prompt should contain main issue body but no parent section header.
	assert.Contains(t, capturedPrompt, "standalone body")
	assert.NotContains(t, capturedPrompt, "## 親 issue:")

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

	// Success path: Discussion transition should be attempted.
	require.Len(t, updater.flips, 1)
	assert.Equal(t, config.StatusDiscussion, updater.flips[0].optionID)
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
	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing}
	r := &FirstThingRunner{
		cfg:    ftTestConfig(),
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("install-token"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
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
// empty Claude reply triggers the "仕様判断ポイントは検出されませんでした" message.
func TestFirstThingRunner_EmptyReply_PostsNoAmbiguityMessage(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing}
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: ""}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 First thing 自動検証を開始しました")
	assert.Contains(t, poster.posts[1].body, "仕様判断ポイントは検出されませんでした")
}

// TestFirstThingRunner_RunError_RollsBackToBacklog verifies that a Claude
// run error causes a Backlog rollback and a ⚠️ comment. The cap is NOT set
// so re-flip triggers re-verification.
func TestFirstThingRunner_RunError_RollsBackToBacklog(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	updater := &fakeFirstThingProjectUpdater{}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, fmt.Errorf("claude crashed")
		},
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.Error(t, err)

	// Progress comment + rollback comment.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 First thing 自動検証を開始しました")
	assert.Contains(t, poster.posts[1].body, "Backlog に戻しました")

	// Backlog rollback mutation must be called.
	require.Len(t, updater.flips, 1)
	assert.Equal(t, config.StatusBacklog, updater.flips[0].optionID)

	// Error row recorded; status='error' so HasFirstThingRun returns false → no cap.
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
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing},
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
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: worktreeDir},
		newSessionID:   uuid.NewString,
		projectUpdater: &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing},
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
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: wt},
		newSessionID:   uuid.NewString,
		projectUpdater: &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing},
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedWorktreePath = opts.WorktreePath
			return runner.BotRunResult{Reply: "ok"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))
	assert.Equal(t, wt, capturedWorktreePath,
		"WorktreePath passed to runner must equal the path returned by WorktreeResolver")
}

// TestFirstThingRunner_SuccessTransitionsToDiscussion verifies that a
// successful verification run transitions the item to Discussion status.
func TestFirstThingRunner_SuccessTransitionsToDiscussion(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing}
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "決断ポイント"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	// Discussion flip must be called exactly once.
	require.Len(t, updater.flips, 1)
	assert.Equal(t, config.StatusDiscussion, updater.flips[0].optionID)
	assert.Equal(t, "PVTI_ft_001", updater.flips[0].itemID)
}

// TestFirstThingRunner_SuccessRaceConditionGuard verifies that if the user
// manually changed the status during a long run, the Discussion transition is
// skipped.
func TestFirstThingRunner_SuccessRaceConditionGuard(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	// Simulate user moving item to a different status during the run.
	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusDiscussion}
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "ok"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	// No flip — user's manual change must be respected.
	assert.Empty(t, updater.flips)
}

// TestFirstThingRunner_TokenMintFailure_StaysAtFirstThing verifies that
// token mint failures (category b) do not post any comment and do not
// attempt a rollback.
func TestFirstThingRunner_TokenMintFailure_StaysAtFirstThing(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	updater := &fakeFirstThingProjectUpdater{}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		tokenSource:    stubTokenSourceWithError("mint error"),
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.Error(t, err)

	// No comment posted (token mint happens before progress comment).
	assert.Empty(t, poster.posts)
	// No rollback attempted.
	assert.Empty(t, updater.flips)
	// No metrics row (Claude never ran).
	assert.Empty(t, store.rows)
}

// TestFirstThingRunner_WorktreeResolveFail_RollsBackToBacklog verifies that
// worktree resolve failures (category c) trigger Backlog rollback.
func TestFirstThingRunner_WorktreeResolveFail_RollsBackToBacklog(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	updater := &fakeFirstThingProjectUpdater{}
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{err: fmt.Errorf("resolve failed")},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.Error(t, err)

	// Rollback to Backlog called.
	require.Len(t, updater.flips, 1)
	assert.Equal(t, config.StatusBacklog, updater.flips[0].optionID)
	// ⚠️ rollback comment posted (no progress comment for resolve failure).
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0].body, "Backlog に戻しました")
}

// TestFirstThingRunner_RollbackFails_LogsAndReturnsError verifies that when
// the rollback mutation itself fails, the error is returned and no ⚠️ comment
// is posted.
func TestFirstThingRunner_RollbackFails_LogsAndReturnsError(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	updater := &fakeFirstThingProjectUpdater{flipErr: fmt.Errorf("rollback API down")}
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{err: fmt.Errorf("resolve failed")},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	require.Error(t, err)

	// No rollback comment when flip itself fails (First thing 滞留).
	assert.Empty(t, poster.posts)
}

// TestFirstThingRunner_DoubleFailure_RollbackOKCommentFails verifies D9:
// rollback succeeds but ⚠️ comment post fails → slog.Warn only, metrics recorded.
func TestFirstThingRunner_DoubleFailure_RollbackOKCommentFails(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	updater := &fakeFirstThingProjectUpdater{}
	store := &fakeFirstThingStore{}
	// Progress (index 0) succeeds; rollback ⚠️ comment (index 1) fails.
	poster := &fakePosterFTWithErr{failOnIndex: 1}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, fmt.Errorf("claude crashed")
		},
	}

	err := r.Dispatch(context.Background(), ftTestItem())
	// Original Claude error propagated.
	require.Error(t, err)
	assert.Contains(t, err.Error(), "claude crashed")

	// Rollback was still attempted.
	require.Len(t, updater.flips, 1)
	assert.Equal(t, config.StatusBacklog, updater.flips[0].optionID)

	// Metrics error row recorded.
	require.Len(t, store.rows, 1)
	assert.Equal(t, "error", store.rows[0].Status)
}

// TestFirstThingRunner_DecisionCountPersisted verifies that the decision_count
// field in the metrics row reflects the number of "### 決断ポイント" headings in
// Claude's reply.
func TestFirstThingRunner_DecisionCountPersisted(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	replyWith2Points := "### 決断ポイント 1: foo\n\n> 引用A\n\n**問題**: ...\n\n---\n\n### 決断ポイント 2: bar\n\n> 引用B\n\n**問題**: ..."

	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: replyWith2Points}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	require.Len(t, store.rows, 1)
	assert.Equal(t, 2, store.rows[0].DecisionCount,
		"decision_count must equal the number of ### 決断ポイント headings in Claude's reply")
}

// TestFirstThingRunner_EmptyOutputPath verifies that a reply with 0 decision
// points (the sentinel "仕様判断ポイントは検出されませんでした") results in
// decision_count=0 persisted to metrics.
func TestFirstThingRunner_EmptyOutputPath(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "仕様判断ポイントは検出されませんでした。"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	require.Len(t, store.rows, 1)
	assert.Equal(t, 0, store.rows[0].DecisionCount,
		"decision_count must be 0 when Claude returns the empty sentinel")
	// Result comment must contain the Claude reply verbatim.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[1].body, "仕様判断ポイントは検出されませんでした")
}

// TestFirstThingRunner_OverCapWarning verifies that a reply with 4 or more
// "### 決断ポイント" headings stores the count and does NOT block posting.
func TestFirstThingRunner_OverCapWarning(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	buildReply := func(n int) string {
		var sb strings.Builder
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&sb, "### 決断ポイント %d: 論点%d\n\n> 引用%d\n\n**問題**: ...\n\n---\n\n", i, i, i)
		}
		return sb.String()
	}

	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           t.TempDir(),
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("tok"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: buildReply(4)}, nil
		},
	}

	// Over-cap must not block posting — soft validation only.
	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	require.Len(t, store.rows, 1)
	assert.Equal(t, 4, store.rows[0].DecisionCount,
		"decision_count must reflect actual count even when over cap")
	// Comment is still posted (no block on over-cap).
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[1].body, firstThingCommentHeader)
	// Discussion transition still happens.
	require.Len(t, updater.flips, 1)
	assert.Equal(t, config.StatusDiscussion, updater.flips[0].optionID)
}

// TestCountFirstThingDecisionPoints tests the decision point counter directly.
func TestCountFirstThingDecisionPoints(t *testing.T) {
	cases := []struct {
		reply string
		want  int
	}{
		{"仕様判断ポイントは検出されませんでした。", 0},
		{"", 0},
		{"### 決断ポイント 1: foo\n\n> 引用\n\n**問題**: ...", 1},
		{"### 決断ポイント 1: foo\n### 決断ポイント 2: bar\n### 決断ポイント 3: baz", 3},
		{"### 決断ポイント 1\n### 決断ポイント 2\n### 決断ポイント 3\n### 決断ポイント 4", 4},
	}
	for _, tc := range cases {
		got := countFirstThingDecisionPoints(tc.reply)
		assert.Equal(t, tc.want, got, "reply=%q", tc.reply)
	}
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

// stubTokenSourceWithError returns an InstallationTokenSource that always
// returns the given error — used to simulate token mint failures (category b).
func stubTokenSourceWithError(msg string) InstallationTokenSource {
	return installationTokenSourceFunc(func(_ context.Context) (string, error) {
		return "", fmt.Errorf("%s", msg)
	})
}
