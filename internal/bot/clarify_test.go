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

// fakeWorktreeResolverClarify implements WorktreeResolver for Clarify tests.
type fakeWorktreeResolverClarify struct {
	path string
	err  error
}

func (f *fakeWorktreeResolverClarify) Resolve(_ context.Context, _ ThreadKey, _, _ string) (string, error) {
	return f.path, f.err
}

// fakeClarifyStore implements ClarifyStore for tests.
type fakeClarifyStore struct {
	rows      []metrics.Row
	insertErr error
}

func (f *fakeClarifyStore) Insert(_ context.Context, row metrics.Row) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.rows = append(f.rows, row)
	return nil
}

// fakePosterClarify records posts for assertions.
type fakePosterClarify struct {
	posts []struct {
		thread ThreadKey
		body   string
	}
}

func (f *fakePosterClarify) Post(_ context.Context, thread ThreadKey, body string) error {
	f.posts = append(f.posts, struct {
		thread ThreadKey
		body   string
	}{thread, body})
	return nil
}

func clarifyTestConfig() *config.Config {
	return func() *config.Config {
		c := &config.Config{}
		c.Set("gh_classic_token", "classic-token")
		c.Set("bot.models", map[string]string{"sonnet": "claude-sonnet-4-6"})
		c.Set("status_backlog_id", config.StatusBacklog)
		c.Set("status_in_review_id", config.StatusInReview)
		c.Set("status_failed_id", config.StatusFailed)
		c.Set("status_discussion_id", config.StatusDiscussion)
		return c
	}()
}

func clarifyTestMention() MentionEvent {
	return MentionEvent{
		Thread: ThreadKey{
			NameWithOwner: "owner/repo",
			Number:        10,
		},
		Source: ThreadKey{
			NameWithOwner: "owner/repo",
			Number:        10,
		},
		SourceKind:         SourceKindIssueConversation,
		CommentID:          1001,
		AuthorLogin:        "alice",
		HTMLURL:            "https://github.com/owner/repo/issues/10#issuecomment-1001",
		Body:               "@s:opus /clarify",
		IssueTitle:         "Test issue",
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_ft_001",
		SlashCmd:           "clarify",
	}
}

// TestClarifyRunner_StandaloneIssue_PromptHasNoParent verifies that a
// standalone issue (no parent_issue_url) passes only its own body to Claude
// and does not flip any project status.
func TestClarifyRunner_StandaloneIssue_PromptHasNoParent(t *testing.T) {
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
	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	worktreeDir := t.TempDir()
	r := &ClarifyRunner{
		cfg:    clarifyTestConfig(),
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("install-token"),
		worktrees:    &fakeWorktreeResolverClarify{path: worktreeDir},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedPrompt = opts.Prompt
			return runner.BotRunResult{Reply: "(1) 確認項目A\n(2) 確認項目B"}, nil
		},
	}

	err := r.Dispatch(context.Background(), clarifyTestMention())
	require.NoError(t, err)

	// Prompt should contain main issue body but no parent section header.
	assert.Contains(t, capturedPrompt, "standalone body")
	assert.NotContains(t, capturedPrompt, "## 親 issue:")

	// Progress comment + result comment should both be posted.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 /clarify 仕様レビューを開始しました")
	assert.Contains(t, poster.posts[1].body, clarifyCommentHeader)
	assert.Contains(t, poster.posts[1].body, "確認項目A")

	// Metrics should be recorded with clarify kind.
	require.Len(t, store.rows, 1)
	assert.Equal(t, "PVTI_ft_001", store.rows[0].ItemID)
	assert.Equal(t, clarifyKind, store.rows[0].IssueKind)
	assert.Equal(t, "success", store.rows[0].Status)
}

// TestClarifyRunner_SubIssue_IncludesParentAndSiblings verifies that a
// sub-issue fetch includes parent body and closed sibling bodies in the prompt.
func TestClarifyRunner_SubIssue_IncludesParentAndSiblings(t *testing.T) {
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
	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:    clarifyTestConfig(),
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("install-token"),
		worktrees:    &fakeWorktreeResolverClarify{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedPrompt = opts.Prompt
			return runner.BotRunResult{Reply: "(1) 確認事項"}, nil
		},
	}

	err := r.Dispatch(context.Background(), clarifyTestMention())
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
	assert.Contains(t, poster.posts[0].body, "🔄 /clarify 仕様レビューを開始しました")
	assert.Contains(t, poster.posts[1].body, clarifyCommentHeader)
}

// TestClarifyRunner_EmptyReply_PostsNoFindingsMessage verifies that an empty
// Claude reply triggers the "仕様判断ポイントは検出されませんでした" message.
func TestClarifyRunner_EmptyReply_PostsNoFindingsMessage(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: ""}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), clarifyTestMention()))
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 /clarify 仕様レビューを開始しました")
	assert.Contains(t, poster.posts[1].body, "仕様判断ポイントは検出されませんでした")
}

// TestClarifyRunner_RunError_PostsFailureComment verifies that a Claude run
// error posts a ⚠️ failure comment but does NOT flip status (clarify never
// changes Project v2 status).
func TestClarifyRunner_RunError_PostsFailureComment(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, fmt.Errorf("claude crashed")
		},
	}

	err := r.Dispatch(context.Background(), clarifyTestMention())
	require.Error(t, err)

	// Progress comment + failure comment.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0].body, "🔄 /clarify 仕様レビューを開始しました")
	assert.Contains(t, poster.posts[1].body, "/clarify 仕様レビューが失敗しました")

	// Error row recorded.
	require.Len(t, store.rows, 1)
	assert.Equal(t, "error", store.rows[0].Status)
	assert.Equal(t, clarifyKind, store.rows[0].IssueKind)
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

// TestClarifyRunner_SessionID_IsUUID verifies that the session ID passed
// to runFn is a valid UUID (Claude CLI rejects non-UUID session IDs).
func TestClarifyRunner_SessionID_IsUUID(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	var capturedSessionID string
	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedSessionID = opts.SessionID
			return runner.BotRunResult{Reply: "ok"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), clarifyTestMention()))

	_, err := uuid.Parse(capturedSessionID)
	assert.NoError(t, err, "sessionID must be a valid UUID, got: %q", capturedSessionID)
}

// TestClarifyRunner_ProgressComment_OrderedBeforeResult verifies that the
// progress comment is posted before the verification result comment.
func TestClarifyRunner_ProgressComment_OrderedBeforeResult(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	worktreeDir := t.TempDir()
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{path: worktreeDir},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "検証結果"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), clarifyTestMention()))

	require.Len(t, poster.posts, 2, "expected progress comment + result comment")
	assert.Contains(t, poster.posts[0].body, "🔄 /clarify 仕様レビューを開始しました",
		"first post must be progress comment")
	assert.Contains(t, poster.posts[1].body, clarifyCommentHeader,
		"second post must be result comment")
	assert.Contains(t, poster.posts[1].body, "検証結果")
}

// TestClarifyRunner_UsesWorktreePath verifies that the WorktreeResolver is
// called and its path is passed to the Claude runner as WorktreePath.
func TestClarifyRunner_UsesWorktreePath(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	wt := t.TempDir()
	var capturedWorktreePath string
	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{path: wt},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedWorktreePath = opts.WorktreePath
			return runner.BotRunResult{Reply: "ok"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), clarifyTestMention()))
	assert.Equal(t, wt, capturedWorktreePath,
		"WorktreePath passed to runner must equal the path returned by WorktreeResolver")
}

// TestClarifyRunner_TokenMintFailure_NoCommentNoMetrics verifies that token
// mint failures abort before any GitHub-visible side effects.
func TestClarifyRunner_TokenMintFailure_NoCommentNoMetrics(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		worktrees:    &fakeWorktreeResolverClarify{path: t.TempDir()},
		newSessionID: uuid.NewString,
		tokenSource:  stubTokenSourceWithError("mint error"),
	}

	err := r.Dispatch(context.Background(), clarifyTestMention())
	require.Error(t, err)

	// No comment posted (token mint happens before progress comment).
	assert.Empty(t, poster.posts)
	// No metrics row (Claude never ran).
	assert.Empty(t, store.rows)
}

// TestClarifyRunner_WorktreeResolveFail_PostsFailure verifies that worktree
// resolve failures emit a ⚠️ comment and propagate the error.
func TestClarifyRunner_WorktreeResolveFail_PostsFailure(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{err: fmt.Errorf("resolve failed")},
		newSessionID: uuid.NewString,
	}

	err := r.Dispatch(context.Background(), clarifyTestMention())
	require.Error(t, err)

	// ⚠️ failure comment posted (no progress comment for resolve failure).
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0].body, "/clarify 仕様レビューが失敗しました")
}

// TestClarifyRunner_DecisionCountPersisted verifies that decision_count
// reflects the number of "### 決断ポイント" headings in Claude's reply.
func TestClarifyRunner_DecisionCountPersisted(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	replyWith2Points := "### 決断ポイント 1: foo\n\n> 引用A\n\n**問題**: ...\n\n---\n\n### 決断ポイント 2: bar\n\n> 引用B\n\n**問題**: ..."

	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: replyWith2Points}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), clarifyTestMention()))

	require.Len(t, store.rows, 1)
	assert.Equal(t, 2, store.rows[0].DecisionCount,
		"decision_count must equal the number of ### 決断ポイント headings in Claude's reply")
}

// TestClarifyRunner_EmptyOutputPath verifies that a reply with 0 decision
// points results in decision_count=0 persisted to metrics.
func TestClarifyRunner_EmptyOutputPath(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 10, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "仕様判断ポイントは検出されませんでした。"}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), clarifyTestMention()))

	require.Len(t, store.rows, 1)
	assert.Equal(t, 0, store.rows[0].DecisionCount,
		"decision_count must be 0 when Claude returns the empty sentinel")
	// Result comment must contain the Claude reply verbatim.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[1].body, "仕様判断ポイントは検出されませんでした")
}

// TestClarifyRunner_OverCapWarning verifies that a reply with 4+ "### 決断
// ポイント" headings stores the count and does NOT block posting.
func TestClarifyRunner_OverCapWarning(t *testing.T) {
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

	store := &fakeClarifyStore{}
	poster := &fakePosterClarify{}
	r := &ClarifyRunner{
		cfg:          clarifyTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		worktrees:    &fakeWorktreeResolverClarify{path: t.TempDir()},
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: buildReply(4)}, nil
		},
	}

	// Over-cap must not block posting — soft validation only.
	require.NoError(t, r.Dispatch(context.Background(), clarifyTestMention()))

	require.Len(t, store.rows, 1)
	assert.Equal(t, 4, store.rows[0].DecisionCount,
		"decision_count must reflect actual count even when over cap")
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[1].body, clarifyCommentHeader)
}

// TestCountClarifyDecisionPoints tests the decision point counter directly.
func TestCountClarifyDecisionPoints(t *testing.T) {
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
		got := countClarifyDecisionPoints(tc.reply)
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
// returns the given error — used to simulate token mint failures.
func stubTokenSourceWithError(msg string) InstallationTokenSource {
	return installationTokenSourceFunc(func(_ context.Context) (string, error) {
		return "", fmt.Errorf("%s", msg)
	})
}
