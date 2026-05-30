package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/runner"
)

// nissueTestConfig returns a minimal config for NissueRunner tests.
func nissueTestConfig() *config.Config {
	c := &config.Config{}
	c.Set("gh_classic_token", "classic-token")
	c.Set("bot.models", map[string]string{"sonnet": "claude-sonnet-4-6"})
	return c
}

// nissueTestMention returns a MentionEvent for /nissue tests.
func nissueTestMention() MentionEvent {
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
		CommentID:          2001,
		AuthorLogin:        "alice",
		HTMLURL:            "https://github.com/owner/repo/issues/10#issuecomment-2001",
		Body:               "@s /nissue",
		IssueTitle:         "Spike: design the nissue handler",
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_nissue_001",
		SlashCmd:           "nissue",
	}
}

// claudeNissueReply is a canned Claude response in the nissue structured format
// with a parent issue inferred.
const claudeNissueReply = `以下が新しいIssueの情報です。

=== NISSUE TITLE ===
Implement /nissue handler
=== END NISSUE TITLE ===

=== NISSUE PARENT ===
5
=== END NISSUE PARENT ===

=== NISSUE BODY ===
## 背景

スレッドの議論から新しいIssueを切り出します。

## 要件

- /nissue コマンドを実装する
- スレッド文脈から Issue を生成する

## 受け入れ条件

- [ ] テストが PASS すること
=== END NISSUE BODY ===`

// claudeNissueReplyNoParent is a canned reply with no parent issue.
const claudeNissueReplyNoParent = `=== NISSUE TITLE ===
Standalone new issue
=== END NISSUE TITLE ===

=== NISSUE PARENT ===

=== END NISSUE PARENT ===

=== NISSUE BODY ===
This is the body of the new standalone issue.
=== END NISSUE BODY ===`

// stubbedRunFn returns a runFn that always returns the given reply.
func stubbedRunFn(reply string) func(context.Context, runner.BotRunOptions) (runner.BotRunResult, error) {
	return func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{Reply: reply, ExitCode: 0}, nil
	}
}

// errRunFn returns a runFn that always returns the given error.
func errRunFn(err error) func(context.Context, runner.BotRunOptions) (runner.BotRunResult, error) {
	return func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{}, err
	}
}

// tokenSrc is a convenience wrapper for installationTokenSourceFunc.
func tokenSrc(tok string) InstallationTokenSource {
	return installationTokenSourceFunc(func(_ context.Context) (string, error) {
		return tok, nil
	})
}

// redirectTransport rewrites every request's host to the given base URL so
// tests can intercept GitHub API calls without changing request paths.
type redirectTransport struct {
	base string
}

func (t *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = "http"
	host := strings.TrimPrefix(t.base, "http://")
	host = strings.TrimPrefix(host, "https://")
	cloned.URL.Host = host
	return http.DefaultTransport.RoundTrip(cloned)
}

// --- unit tests for parseNissueOutput ---

func TestParseNissueOutput_WithParent(t *testing.T) {
	out, err := parseNissueOutput(claudeNissueReply)
	require.NoError(t, err)
	assert.Equal(t, "Implement /nissue handler", out.Title)
	assert.Equal(t, 5, out.ParentNumber)
	assert.Contains(t, out.Body, "背景")
}

func TestParseNissueOutput_NoParent(t *testing.T) {
	out, err := parseNissueOutput(claudeNissueReplyNoParent)
	require.NoError(t, err)
	assert.Equal(t, "Standalone new issue", out.Title)
	assert.Equal(t, 0, out.ParentNumber)
	assert.Contains(t, out.Body, "standalone issue")
}

func TestParseNissueOutput_MissingTitle(t *testing.T) {
	reply := "=== NISSUE BODY ===\nsome body\n=== END NISSUE BODY ==="
	_, err := parseNissueOutput(reply)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TITLE")
}

func TestParseNissueOutput_MissingBody(t *testing.T) {
	reply := "=== NISSUE TITLE ===\nsome title\n=== END NISSUE TITLE ==="
	_, err := parseNissueOutput(reply)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "BODY")
}

// --- unit test for buildNissuePrompt ---

func TestBuildNissuePrompt_EmbedsContext(t *testing.T) {
	comments := []ghIssueComment{
		{ID: 1, Body: "first comment body", CreatedAt: time.Now(), User: &commentUser{Login: "alice", Type: "User"}},
		{ID: 2, Body: "bot reply body", CreatedAt: time.Now(), User: &commentUser{Login: "symphony[bot]", Type: "Bot"}},
	}
	prompt := buildNissuePrompt("Issue Title", "Issue body text", comments)

	assert.Contains(t, prompt, "NISSUE TITLE")
	assert.Contains(t, prompt, "NISSUE PARENT")
	assert.Contains(t, prompt, "NISSUE BODY")
	assert.Contains(t, prompt, "Issue Title")
	assert.Contains(t, prompt, "Issue body text")
	assert.Contains(t, prompt, "first comment body")
	assert.Contains(t, prompt, "bot reply body")
}

// --- NissueRunner integration tests ---

// TestNissueRunner_GoldenPath_NoBody verifies the golden path: @s /nissue with
// no body — fetches thread context, Claude generates an issue, GitHub creates it,
// success event is recorded, and a success comment is posted.
func TestNissueRunner_GoldenPath_NoBody(t *testing.T) {
	var (
		createIssueCalled bool
		createdTitle      string
		createdBody       string
	)

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/issues/10") &&
			!strings.Contains(req.URL.Path, "comments") && !strings.Contains(req.URL.Path, "sub_issues"):
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: "Original issue body"})
		case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/issues/10/comments"):
			_ = json.NewEncoder(w).Encode([]ghIssueComment{
				{ID: 1, Body: "First comment", CreatedAt: time.Now(), User: &commentUser{Login: "alice", Type: "User"}},
			})
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/issues"):
			createIssueCalled = true
			var payload map[string]string
			_ = json.NewDecoder(req.Body).Decode(&payload)
			createdTitle = payload["title"]
			createdBody = payload["body"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ghCreateIssueResponse{Number: 42})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"message":"not found","path":"%s"}`, req.URL.Path)
		}
	}))
	defer ghServer.Close()

	ms, err := openTestMetricsStore(t)
	require.NoError(t, err)
	rec := NewEventRecorder(ms)
	poster := &fakePosterClarify{}

	nr := NewNissueRunner(nissueTestConfig(), t.TempDir(), poster, tokenSrc("install-tok"))
	nr.hc = &http.Client{Transport: &redirectTransport{base: ghServer.URL}}
	nr.WithEventRecorder(rec).WithRunFn(stubbedRunFn(claudeNissueReplyNoParent))

	ev := nissueTestMention()
	require.NoError(t, nr.Dispatch(context.Background(), ev))

	assert.True(t, createIssueCalled, "POST /issues must be called")
	assert.Equal(t, "Standalone new issue", createdTitle)
	assert.Contains(t, createdBody, "standalone issue")

	require.NotEmpty(t, poster.posts)
	assert.Contains(t, poster.posts[0].body, "https://github.com/owner/repo/issues/42")

	events, listErr := ms.ListBotEvents(context.Background(), ev.Thread.String(), 20)
	require.NoError(t, listErr)
	var names []string
	for _, e := range events {
		names = append(names, e.Event)
	}
	assert.Contains(t, names, "bot.nissue.created")
}

// TestNissueRunner_ParentInferred_SubIssueLinkCreated verifies that when Claude
// infers a parent issue number, the new issue is linked as a sub-issue.
func TestNissueRunner_ParentInferred_SubIssueLinkCreated(t *testing.T) {
	var (
		subIssueLinkCalled bool
		linkParentNumber   string
	)

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := req.URL.Path
		switch {
		case req.Method == http.MethodGet && strings.Contains(path, "/issues/10") &&
			!strings.Contains(path, "comments") && !strings.Contains(path, "sub_issues"):
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: "Issue body with parent #5"})
		case req.Method == http.MethodGet && strings.Contains(path, "/issues/10/comments"):
			_ = json.NewEncoder(w).Encode([]ghIssueComment{})
		case req.Method == http.MethodPost && strings.HasSuffix(path, "/issues"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ghCreateIssueResponse{Number: 99})
		case req.Method == http.MethodGet && strings.Contains(path, "/issues/99") &&
			!strings.Contains(path, "comments") && !strings.Contains(path, "sub_issues"):
			_ = json.NewEncoder(w).Encode(ghIssueNodePayload{NodeID: "I_kwDO_node_99"})
		case req.Method == http.MethodPost && strings.Contains(path, "/sub_issues"):
			subIssueLinkCalled = true
			// Extract parent number: /repos/owner/repo/issues/{parent}/sub_issues
			parts := strings.Split(path, "/")
			for i, p := range parts {
				if p == "issues" && i+2 < len(parts) && parts[i+2] == "sub_issues" {
					linkParentNumber = parts[i+1]
				}
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghServer.Close()

	ms, err := openTestMetricsStore(t)
	require.NoError(t, err)
	rec := NewEventRecorder(ms)
	poster := &fakePosterClarify{}

	nr := NewNissueRunner(nissueTestConfig(), t.TempDir(), poster, tokenSrc("install-tok"))
	nr.hc = &http.Client{Transport: &redirectTransport{base: ghServer.URL}}
	nr.WithEventRecorder(rec).WithRunFn(stubbedRunFn(claudeNissueReply))

	ev := nissueTestMention()
	require.NoError(t, nr.Dispatch(context.Background(), ev))

	assert.True(t, subIssueLinkCalled, "POST /sub_issues must be called when parent is inferred")
	assert.Equal(t, "5", linkParentNumber, "sub-issue must be linked to parent #5")

	require.NotEmpty(t, poster.posts)
	assert.Contains(t, poster.posts[0].body, "親Issue #5 にリンク済み")

	events, listErr := ms.ListBotEvents(context.Background(), ev.Thread.String(), 20)
	require.NoError(t, listErr)
	var names []string
	for _, e := range events {
		names = append(names, e.Event)
	}
	assert.Contains(t, names, "bot.nissue.created")
}

// TestNissueRunner_ArgsIgnored verifies that SlashArgs are silently ignored —
// /nissue takes no arguments per spec (#464).
func TestNissueRunner_ArgsIgnored(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/issues/10") &&
			!strings.Contains(req.URL.Path, "comments"):
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: "Issue body"})
		case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/issues/10/comments"):
			_ = json.NewEncoder(w).Encode([]ghIssueComment{})
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/issues"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ghCreateIssueResponse{Number: 77})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghServer.Close()

	poster := &fakePosterClarify{}
	nr := NewNissueRunner(nissueTestConfig(), t.TempDir(), poster, tokenSrc("tok"))
	nr.hc = &http.Client{Transport: &redirectTransport{base: ghServer.URL}}
	nr.WithRunFn(stubbedRunFn(claudeNissueReplyNoParent))

	ev := nissueTestMention()
	ev.SlashArgs = "some-unexpected-arg" // must be ignored
	require.NoError(t, nr.Dispatch(context.Background(), ev))

	require.NotEmpty(t, poster.posts)
	assert.Contains(t, poster.posts[0].body, "https://github.com/owner/repo/issues/77")
}

// TestNissueRunner_ClaudeRunFails_FiresFailedEvent verifies that when the
// Claude run fails, bot.nissue.failed is recorded and a failure comment is posted.
func TestNissueRunner_ClaudeRunFails_FiresFailedEvent(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/issues/10") &&
			!strings.Contains(req.URL.Path, "comments"):
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: "Issue body"})
		case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/issues/10/comments"):
			_ = json.NewEncoder(w).Encode([]ghIssueComment{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghServer.Close()

	ms, err := openTestMetricsStore(t)
	require.NoError(t, err)
	rec := NewEventRecorder(ms)
	poster := &fakePosterClarify{}

	nr := NewNissueRunner(nissueTestConfig(), t.TempDir(), poster, tokenSrc("tok"))
	nr.hc = &http.Client{Transport: &redirectTransport{base: ghServer.URL}}
	nr.WithEventRecorder(rec).
		WithRunFn(errRunFn(errors.New("claude backend unavailable")))

	ev := nissueTestMention()
	err = nr.Dispatch(context.Background(), ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "claude run")

	events, listErr := ms.ListBotEvents(context.Background(), ev.Thread.String(), 20)
	require.NoError(t, listErr)
	var names []string
	for _, e := range events {
		names = append(names, e.Event)
	}
	assert.Contains(t, names, "bot.nissue.failed")

	require.NotEmpty(t, poster.posts)
	assert.Contains(t, poster.posts[0].body, "/nissue")
}

// TestNissueRunner_EmptyClaudeReply_FiresFailedEvent verifies that an empty
// Claude reply records bot.nissue.failed and posts a failure comment.
func TestNissueRunner_EmptyClaudeReply_FiresFailedEvent(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/issues/10") &&
			!strings.Contains(req.URL.Path, "comments"):
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: "Issue body"})
		case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/issues/10/comments"):
			_ = json.NewEncoder(w).Encode([]ghIssueComment{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghServer.Close()

	ms, err := openTestMetricsStore(t)
	require.NoError(t, err)
	rec := NewEventRecorder(ms)
	poster := &fakePosterClarify{}

	nr := NewNissueRunner(nissueTestConfig(), t.TempDir(), poster, tokenSrc("tok"))
	nr.hc = &http.Client{Transport: &redirectTransport{base: ghServer.URL}}
	nr.WithEventRecorder(rec).WithRunFn(stubbedRunFn(""))

	ev := nissueTestMention()
	err = nr.Dispatch(context.Background(), ev)
	require.Error(t, err)

	events, listErr := ms.ListBotEvents(context.Background(), ev.Thread.String(), 20)
	require.NoError(t, listErr)
	var names []string
	for _, e := range events {
		names = append(names, e.Event)
	}
	assert.Contains(t, names, "bot.nissue.failed")
}

// --- Dispatcher routing tests ---

// TestDispatcher_NissueCmd_RoutesToNissueDispatcher verifies that the
// dispatcher routes a /nissue mention to the configured NissueDispatcher.
func TestDispatcher_NissueCmd_RoutesToNissueDispatcher(t *testing.T) {
	dispatched := false
	fakeNissue := &fakeNissueDispatcher{
		dispatchFn: func(_ context.Context, ev MentionEvent) error {
			dispatched = true
			assert.Equal(t, "nissue", ev.SlashCmd)
			return nil
		},
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:         &fakeSessionResolver{id: "s"},
		Worktrees:        &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:           &fakeRunner{out: BotRunOutput{Reply: "ok"}},
		Poster:           &fakePoster{},
		NissueDispatcher: fakeNissue,
	})

	ev := nissueTestMention()
	require.NoError(t, d.Handle(context.Background(), ev))
	assert.True(t, dispatched, "NissueDispatcher.Dispatch must be called for /nissue")
}

// TestDispatcher_NissueCmd_NilDispatcher_PostsFallback verifies that when
// NissueDispatcher is nil, the dispatcher posts a fallback and returns an error.
func TestDispatcher_NissueCmd_NilDispatcher_PostsFallback(t *testing.T) {
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "s"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    poster,
		// NissueDispatcher: nil (intentionally not set)
	})

	ev := nissueTestMention()
	err := d.Handle(context.Background(), ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nissue")

	poster.mu.Lock()
	posts := poster.posts
	poster.mu.Unlock()
	require.NotEmpty(t, posts, "fallback comment must be posted when NissueDispatcher is nil")
}

// --- test helper types ---

// fakeNissueDispatcher records calls for dispatcher integration tests.
type fakeNissueDispatcher struct {
	dispatchFn func(ctx context.Context, ev MentionEvent) error
}

func (f *fakeNissueDispatcher) Dispatch(ctx context.Context, ev MentionEvent) error {
	if f.dispatchFn != nil {
		return f.dispatchFn(ctx, ev)
	}
	return nil
}
