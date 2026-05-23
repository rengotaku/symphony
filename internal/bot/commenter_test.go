package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssueResponseClient_PostsBodyToCorrectEndpoint(t *testing.T) {
	var capturedPath, capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		buf, _ := io.ReadAll(r.Body)
		capturedBody = string(buf)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	require.NoError(t, c.Post(context.Background(), thread, "hello"))

	assert.Equal(t, "/repos/owner/repo/issues/42/comments", capturedPath)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(capturedBody), &got))
	assert.Equal(t, "hello", got["body"])
}

func TestIssueResponseClient_FailsWith4xxBodyInError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"Validation failed"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	err := c.Post(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 1}, "hi")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "422")
	assert.Contains(t, err.Error(), "Validation failed")
}

func TestSanitizeLeak_MasksHostHomePath(t *testing.T) {
	sanitized, hits := SanitizeLeak("see /home/takuya/.symphony/foo for details")
	assert.Equal(t, "see ~/.symphony/foo for details", sanitized)
	require.Len(t, hits, 1)
	assert.Equal(t, "/home/takuya", hits[0])
}

func TestSanitizeLeak_MasksTokenAssignment(t *testing.T) {
	sanitized, hits := SanitizeLeak("export GITHUB_TOKEN=ghp_xxx")
	assert.Equal(t, "export GITHUB_TOKEN=***", sanitized)
	require.Len(t, hits, 1)
	assert.Equal(t, "GITHUB_TOKEN=ghp_xxx", hits[0])
}

func TestSanitizeLeak_CleanBodyUntouched(t *testing.T) {
	sanitized, hits := SanitizeLeak("ふつうの返信です")
	assert.Equal(t, "ふつうの返信です", sanitized)
	assert.Nil(t, hits)
}

// TestSanitizeLeak_WorktreePathQuote covers the #276 regression: a bot
// reply quoting a worktree path used to be blocked outright. It must now
// pass after the username is masked.
func TestSanitizeLeak_WorktreePathQuote(t *testing.T) {
	body := "worktree は /home/takuya/.symphony/symphony/symphony--feat-issue-270 です"
	sanitized, hits := SanitizeLeak(body)
	assert.Equal(t, "worktree は ~/.symphony/symphony/symphony--feat-issue-270 です", sanitized)
	require.Len(t, hits, 1)
}

// TestIssueResponseClient_SanitizesLeakyBody verifies that the leak guard
// is now a sanitizer: the request still fires and the posted body is the
// masked version (#276 — previously the entire reply was dropped).
func TestIssueResponseClient_SanitizesLeakyBody(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		capturedBody = string(buf)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	require.NoError(t, c.Post(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 1}, "see /home/takuya/secrets"))

	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(capturedBody), &got))
	assert.Equal(t, "see ~/secrets", got["body"])
}

func TestFormatFallback_NonEmptyAndNoLeak(t *testing.T) {
	body := FormatFallback("worktree resolve")
	assert.NotEmpty(t, strings.TrimSpace(body))
	_, hits := SanitizeLeak(body)
	assert.Empty(t, hits)
}

func TestFormatFallback_ContainsStage(t *testing.T) {
	body := FormatFallback("claude run")
	assert.Contains(t, body, "claude run")
}

func TestFormatFallback_WorktreeResolve_ContainsHint(t *testing.T) {
	body := FormatFallback("worktree resolve")
	assert.Contains(t, body, "worktree resolve")
	assert.Contains(t, body, "git worktree add")
}

func TestFormatFallback_GenericStage_NoWorktreeHint(t *testing.T) {
	body := FormatFallback("session acquire")
	assert.Contains(t, body, "session acquire")
	assert.NotContains(t, body, "git worktree add")
}

func TestSanitizeLeak_TokenNameAlone_Passes(t *testing.T) {
	cases := []string{
		"GH_TOKEN",
		"GITHUB_TOKEN の使い方を説明します",
		"set GITHUB_TOKEN in your environment",
		"you need a GITHUB_TOKEN to authenticate",
	}
	for _, c := range cases {
		sanitized, hits := SanitizeLeak(c)
		assert.Equal(t, c, sanitized, "body must be unchanged: %q", c)
		assert.Empty(t, hits, "no hits expected for token name alone: %q", c)
	}
}

// TestIssueResponseClient_AddMentionReaction_PRConversation verifies the
// PR-conversation surface hits /repos/.../issues/comments/{id}/reactions
// (not the issue-comments endpoint, even though both share the path
// prefix) with content=eyes.
func TestIssueResponseClient_AddMentionReaction_PRConversation(t *testing.T) {
	var capturedPath, capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		buf, _ := io.ReadAll(r.Body)
		capturedBody = string(buf)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":99,"content":"eyes"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Thread:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		SourceKind: SourceKindPRConversation,
		CommentID:  555,
	}
	require.NoError(t, c.AddMentionReaction(context.Background(), ev))

	assert.Equal(t, "/repos/owner/repo/issues/comments/555/reactions", capturedPath)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(capturedBody), &got))
	assert.Equal(t, "eyes", got["content"])
}

// TestIssueResponseClient_AddMentionReaction_PRReviewLine verifies the
// review-line surface hits /repos/.../pulls/comments/{id}/reactions so
// the 👀 appears on the diff-line comment instead of the conversation tab.
func TestIssueResponseClient_AddMentionReaction_PRReviewLine(t *testing.T) {
	var capturedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":99,"content":"eyes"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Thread:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		SourceKind: SourceKindPRReviewLine,
		CommentID:  777,
	}
	require.NoError(t, c.AddMentionReaction(context.Background(), ev))
	assert.Equal(t, "/repos/owner/repo/pulls/comments/777/reactions", capturedPath)
}

// TestIssueResponseClient_AddMentionReaction_IssueConversation verifies that
// Issue-conversation mentions now also receive a 👀 reaction (#109, #46
// policy change). The endpoint is /repos/.../issues/comments/{id}/reactions
// with content=eyes — identical to the PR-conversation path.
func TestIssueResponseClient_AddMentionReaction_IssueConversation(t *testing.T) {
	var capturedPath, capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		buf, _ := io.ReadAll(r.Body)
		capturedBody = string(buf)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":99,"content":"eyes"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Thread:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind: SourceKindIssueConversation,
		CommentID:  333,
	}
	require.NoError(t, c.AddMentionReaction(context.Background(), ev))

	assert.Equal(t, "/repos/owner/repo/issues/comments/333/reactions", capturedPath)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(capturedBody), &got))
	assert.Equal(t, "eyes", got["content"])
}

// TestIssueResponseClient_AddMentionReaction_TreatsAlreadyReactedAsSuccess
// covers GitHub returning 200 instead of 201 when the same (user,content)
// already exists on the comment — must not be reported as an error so
// retries on flapping dispatches don't trip the warn-log.
func TestIssueResponseClient_AddMentionReaction_TreatsAlreadyReactedAsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":99,"content":"eyes"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		SourceKind: SourceKindPRConversation,
		CommentID:  111,
	}
	require.NoError(t, c.AddMentionReaction(context.Background(), ev))
}

// TestIssueResponseClient_AddMentionReaction_FailsWithBodyInError surfaces
// the GitHub error payload so a `reactions:write` scope miss is easy to
// diagnose in the warn-log.
func TestIssueResponseClient_AddMentionReaction_FailsWithBodyInError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		SourceKind: SourceKindPRConversation,
		CommentID:  111,
	}
	err := c.AddMentionReaction(context.Background(), ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
	assert.Contains(t, err.Error(), "not accessible")
}

// TestIssueResponseClient_AddCooldownReaction_PRConversation asserts the
// PR-conversation cooldown surface posts content=confused to the
// issues/comments reactions endpoint (#87).
func TestIssueResponseClient_AddCooldownReaction_PRConversation(t *testing.T) {
	var capturedPath, capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		buf, _ := io.ReadAll(r.Body)
		capturedBody = string(buf)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":99,"content":"confused"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Thread:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		SourceKind: SourceKindPRConversation,
		CommentID:  555,
	}
	require.NoError(t, c.AddCooldownReaction(context.Background(), ev))

	assert.Equal(t, "/repos/owner/repo/issues/comments/555/reactions", capturedPath)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(capturedBody), &got))
	assert.Equal(t, "confused", got["content"])
}

// TestIssueResponseClient_AddCooldownReaction_PRReviewLine asserts the
// review-line cooldown surface uses the /pulls/comments endpoint so the
// 😕 appears on the diff thread, not the conversation tab.
func TestIssueResponseClient_AddCooldownReaction_PRReviewLine(t *testing.T) {
	var capturedPath, capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		buf, _ := io.ReadAll(r.Body)
		capturedBody = string(buf)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":99,"content":"confused"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Thread:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		SourceKind: SourceKindPRReviewLine,
		CommentID:  777,
	}
	require.NoError(t, c.AddCooldownReaction(context.Background(), ev))
	assert.Equal(t, "/repos/owner/repo/pulls/comments/777/reactions", capturedPath)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(capturedBody), &got))
	assert.Equal(t, "confused", got["content"])
}

// TestIssueResponseClient_AddCooldownReaction_IssueConversation_Posts is
// the inverse of the AddMentionReaction Issue-conversation NO-OP: cooldown
// silent-drops happen on Issue threads too and Project Status does NOT
// transition on a gated skip, so Issue conversation MUST get the 😕
// reaction (otherwise the user sees no feedback at all).
func TestIssueResponseClient_AddCooldownReaction_IssueConversation_Posts(t *testing.T) {
	var capturedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":99,"content":"confused"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Thread:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind: SourceKindIssueConversation,
		CommentID:  333,
	}
	require.NoError(t, c.AddCooldownReaction(context.Background(), ev))
	assert.Equal(t, "/repos/owner/repo/issues/comments/333/reactions", capturedPath)
}

// TestIssueResponseClient_AddCooldownReaction_TreatsAlreadyReactedAsSuccess
// covers GitHub returning 200 on a repeated POST. A 3-burst inside the
// cooldown window will hit the same comment 3 times — the API is
// idempotent on (user, content, comment_id) so the second and third must
// not surface as errors that pollute the warn-log.
func TestIssueResponseClient_AddCooldownReaction_TreatsAlreadyReactedAsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":99,"content":"confused"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		SourceKind: SourceKindPRConversation,
		CommentID:  111,
	}
	require.NoError(t, c.AddCooldownReaction(context.Background(), ev))
}

// TestIssueResponseClient_AddCooldownReaction_FailsWithBodyInError surfaces
// the GitHub error payload so a missing `reactions:write` scope is easy
// to diagnose in the warn-log.
func TestIssueResponseClient_AddCooldownReaction_FailsWithBodyInError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 42},
		SourceKind: SourceKindPRConversation,
		CommentID:  111,
	}
	err := c.AddCooldownReaction(context.Background(), ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
	assert.Contains(t, err.Error(), "not accessible")
}

// TestIssueResponseClient_AddCooldownReaction_NoOpWithoutCommentID keeps
// synthesized events (no CommentID, e.g. flow-runner injected) from
// hitting GitHub at all.
func TestIssueResponseClient_AddCooldownReaction_NoOpWithoutCommentID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("must not POST when CommentID is zero")
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	ev := MentionEvent{
		Source:     ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind: SourceKindPRConversation,
		CommentID:  0,
	}
	require.NoError(t, c.AddCooldownReaction(context.Background(), ev))
}

// TestIssueResponseClient_PostReviewReply_PostsToCorrectEndpoint verifies
// that PostReviewReply hits /repos/.../pulls/{N}/comments/{id}/replies
// so the reply lands inside the diff thread rather than the PR conversation.
func TestIssueResponseClient_PostReviewReply_PostsToCorrectEndpoint(t *testing.T) {
	var capturedPath, capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		buf, _ := io.ReadAll(r.Body)
		capturedBody = string(buf)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":42}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 7}
	require.NoError(t, c.PostReviewReply(context.Background(), pr, 9999, "reply body"))

	assert.Equal(t, "/repos/owner/repo/pulls/7/comments/9999/replies", capturedPath)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(capturedBody), &got))
	assert.Equal(t, "reply body", got["body"])
}

// TestIssueResponseClient_PostReviewReply_RejectsZeroID verifies that a
// zero in_reply_to id is rejected before any HTTP call is made.
func TestIssueResponseClient_PostReviewReply_RejectsZeroID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("server must not be hit with zero in_reply_to id")
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	err := c.PostReviewReply(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 1}, 0, "body")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "in_reply_to id required")
}

func TestSanitizeLeak_TokenWithValue_Masks(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"GH_TOKEN=ghp_xxxxxxxxxxxx", "GH_TOKEN=***"},
		{`export FOO_SECRET="abc123"`, `export FOO_SECRET=***`},
		{"MY_API_KEY: ghp_abcdefg", "MY_API_KEY: ***"},
		{"export GITHUB_TOKEN=foo", "export GITHUB_TOKEN=***"},
	}
	for _, tc := range cases {
		sanitized, hits := SanitizeLeak(tc.in)
		assert.Equal(t, tc.want, sanitized, "body must be masked: %q", tc.in)
		assert.NotEmpty(t, hits, "hits expected for: %q", tc.in)
	}
}
