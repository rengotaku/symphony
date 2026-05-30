package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/runner"
)

// fakeSyncStore implements SyncStore for tests.
type fakeSyncStore struct {
	proposalID  string
	commentID   int64
	points      []SyncPoint
	setErr      error
	clearCalled bool
}

func (f *fakeSyncStore) GetSyncProposal(_ context.Context, _ ThreadKey) (proposalID string, commentID int64, points []SyncPoint, err error) {
	return f.proposalID, f.commentID, f.points, nil
}

func (f *fakeSyncStore) SetSyncProposal(_ context.Context, _ ThreadKey, proposalID string, commentID int64, points []SyncPoint) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.proposalID = proposalID
	f.commentID = commentID
	f.points = points
	return nil
}

func (f *fakeSyncStore) ClearSyncProposal(_ context.Context, _ ThreadKey) error {
	f.clearCalled = true
	return nil
}

func syncTestConfig() *config.Config {
	return func() *config.Config {
		c := &config.Config{}
		c.Set("gh_classic_token", "classic-token")
		c.Set("bot.models", map[string]string{"opus": "claude-opus-4-7"})
		c.Set("bot.mention_aliases", []string{"symphony"})
		return c
	}()
}

func syncTestThread() ThreadKey {
	return ThreadKey{NameWithOwner: "owner/repo", Number: 42}
}

// TestParseSyncSlashArgs verifies that valid slash-arg sub-commands parse correctly
// and that unknown / malformed ones are rejected. ParseSyncSlashArgs operates on
// the SlashArgs string already extracted by ParseMention (#195), so the inputs
// here are *just* the sub-command tokens — never the full mention.
func TestParseSyncSlashArgs(t *testing.T) {
	t.Run("bare sync (empty args)", func(t *testing.T) {
		nums, isReject, isApproval, ok := ParseSyncSlashArgs("")
		assert.True(t, ok, "empty args must parse as bare /sync")
		assert.False(t, isApproval, "empty args must not be an approval")
		assert.Nil(t, nums)
		assert.False(t, isReject)
	})

	t.Run("approve all", func(t *testing.T) {
		nums, isReject, isApproval, ok := ParseSyncSlashArgs("approve all")
		require.True(t, ok)
		assert.True(t, isApproval)
		assert.Nil(t, nums)
		assert.False(t, isReject)
	})

	t.Run("approve 1,3", func(t *testing.T) {
		nums, isReject, isApproval, ok := ParseSyncSlashArgs("approve 1,3")
		require.True(t, ok)
		assert.True(t, isApproval)
		assert.Equal(t, []int{1, 3}, nums)
		assert.False(t, isReject)
	})

	t.Run("reject all", func(t *testing.T) {
		nums, isReject, isApproval, ok := ParseSyncSlashArgs("reject all")
		require.True(t, ok)
		assert.True(t, isApproval)
		assert.Nil(t, nums)
		assert.True(t, isReject)
	})

	t.Run("approve single number", func(t *testing.T) {
		nums, isReject, isApproval, ok := ParseSyncSlashArgs("approve 2")
		require.True(t, ok)
		assert.True(t, isApproval)
		assert.Equal(t, []int{2}, nums)
		assert.False(t, isReject)
	})
}

// TestParseSyncSlashArgs_Invalid verifies unknown/malformed args are rejected.
func TestParseSyncSlashArgs_Invalid(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{"not ascending", "approve 3,1"},
		{"duplicates", "approve 1,1,3"},
		{"unknown sub-command", "foobar"},
		{"approve with empty list", "approve "},
		{"approve with non-number", "approve abc"},
		{"reject with extra", "reject some"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, ok := ParseSyncSlashArgs(tc.args)
			assert.False(t, ok, "expected ok=false for args: %q", tc.args)
		})
	}
}

// TestPartialApproval verifies that only approved points are applied when
// a partial approval command is submitted.
func TestPartialApproval(t *testing.T) {
	// Set up a GitHub API mock that returns the issue body and accepts PATCH.
	var patchedBody string
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{
				Body: "# Title\n\n## 採用方針\n\nOld content 1\n\n## 対応内容\n\nOld content 2\n\n## その他\n\nOld content 3",
			})
		case http.MethodPatch:
			var payload struct {
				Body string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
				patchedBody = payload.Body
			}
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: patchedBody})
		}
	}))
	defer ghServer.Close()

	poster := &fakeTasksPoster{getIDReply: 7777}
	store := &fakeSyncStore{
		points: []SyncPoint{
			{Num: 1, Section: "採用方針", NewContent: "New content 1"},
			{Num: 2, Section: "対応内容", NewContent: "New content 2"},
			{Num: 3, Section: "その他", NewContent: "New content 3"},
		},
	}

	cfg := syncTestConfig()
	r := &SyncRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, nil
		},
	}

	ev := MentionEvent{
		Thread:    syncTestThread(),
		Body:      "@symphony:opus /sync approve 1,3",
		SlashCmd:  "sync",
		SlashArgs: "approve 1,3",
	}

	err := r.Handle(ctx, ev)
	require.NoError(t, err)

	// Points 1 and 3 should be applied; point 2 should remain old.
	assert.Contains(t, patchedBody, "New content 1", "point 1 must be applied")
	assert.NotContains(t, patchedBody, "New content 2", "point 2 must NOT be applied")
	assert.Contains(t, patchedBody, "New content 3", "point 3 must be applied")

	// Proposal should be cleared.
	assert.True(t, store.clearCalled, "proposal should be cleared after apply")
}

// ctx is the background context used by sync tests.
var ctx = context.Background()

// TestReplaceBodySection verifies the section replacement helper.
func TestReplaceBodySection(t *testing.T) {
	body := "## 採用方針\n\nOld content\n\n## 対応内容\n\nOther section"
	result := replaceBodySection(body, "採用方針", "New content")
	assert.Contains(t, result, "New content")
	assert.NotContains(t, result, "Old content")
	assert.Contains(t, result, "## 対応内容")
}

// TestReplaceBodySection_KeyValueFallback verifies that **Key:** value lines are
// updated when no ## header for the section exists (e.g. **Status:** at the top).
func TestReplaceBodySection_KeyValueFallback(t *testing.T) {
	body := "**Status:** 議論中\n\n## Goal\n\nContent here."
	result := replaceBodySection(body, "Status", "**Status:** 対応中")
	assert.Contains(t, result, "**Status:** 対応中")
	assert.NotContains(t, result, "**Status:** 議論中")
	assert.Contains(t, result, "## Goal")
}

// TestReplaceBodySection_KeyValueFallback_NoMatch verifies body is returned
// unchanged when neither ## header nor **Key:** line exists.
func TestReplaceBodySection_KeyValueFallback_NoMatch(t *testing.T) {
	body := "**Status:** 議論中\n\n## Goal\n\nContent here."
	result := replaceBodySection(body, "NonExistent", "new value")
	assert.Equal(t, body, result)
}

// TestBuildSyncPrompt_NoHardcodedSectionNameExamples verifies the prompt does not
// prescribe specific section names (Decision Log #1: セクション名をハードコードしない方針).
func TestBuildSyncPrompt_NoHardcodedSectionNameExamples(t *testing.T) {
	got := BuildSyncPrompt("## 現状\n\nContent.", []ghIssueComment{})
	// These hardcoded examples were causing over-refusal (NO SYNC NEEDED).
	assert.NotContains(t, got, "期待動作", "prompt must not hardcode 期待動作 as example")
	assert.NotContains(t, got, "DoD", "prompt must not hardcode DoD as example")
	// Core format instructions must remain.
	assert.Contains(t, got, "=== NO SYNC NEEDED ===")
	assert.Contains(t, got, "SYNC POINT")
}

// TestParseSyncPoints verifies Claude output is parsed into SyncPoints.
func TestParseSyncPoints(t *testing.T) {
	output := `=== SYNC POINT 1: 採用方針 ===
Summary: brief description
New content for this section:
---
Updated content here
---
=== END ===

=== SYNC POINT 2: 対応内容 ===
Summary: brief description
New content for this section:
---
Another update
---
=== END ===`

	points := parseSyncPoints(output)
	require.Len(t, points, 2)
	assert.Equal(t, 1, points[0].Num)
	assert.Equal(t, "採用方針", points[0].Section)
	assert.Contains(t, points[0].NewContent, "Updated content here")
	assert.Equal(t, 2, points[1].Num)
	assert.Equal(t, "対応内容", points[1].Section)
}

// syncCommentUser is a helper to build commentUser for tests.
func syncHumanUser() *commentUser { return &commentUser{Login: "alice", Type: "User"} }
func syncBotUser() *commentUser   { return &commentUser{Login: "symphony-bot[bot]", Type: "Bot"} }

// validSyncReply returns a Claude response with two SYNC POINTs.
func validSyncReply() string {
	return `=== SYNC POINT 1: 現状 ===
---
Updated 現状 content.
---
=== END ===

=== SYNC POINT 2: スコープ ===
---
Updated スコープ content.
---
=== END ===`
}

// syncGHServer builds a test HTTP server returning issueBody for GET /issues/42
// and comments for GET /issues/42/comments.
func syncGHServer(t *testing.T, issueBody string, comments []ghIssueComment) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/comments") {
			_ = json.NewEncoder(w).Encode(comments)
			return
		}
		_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: issueBody})
	}))
}

// syncRunnerForTest builds a minimal SyncRunner wired to the given server and mocks.
func syncRunnerForTest(t *testing.T, srv *httptest.Server, store SyncStore, poster TasksCommentPoster, runFn func(context.Context, runner.BotRunOptions) (runner.BotRunResult, error)) *SyncRunner {
	t.Helper()
	return &SyncRunner{
		cfg:    syncTestConfig(),
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: srv,
		}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn:        runFn,
	}
}

// syncBareEv returns a bare "@symphony:opus /sync" mention event — i.e. the
// dispatcher has already routed a slash-only /sync (no SlashArgs).
func syncBareEv() MentionEvent {
	return MentionEvent{
		Thread:   syncTestThread(),
		Body:     "@symphony:opus /sync",
		SlashCmd: "sync",
	}
}

// TestBuildSyncPrompt verifies that BuildSyncPrompt includes the template,
// issue body, and comment bodies in the output.
func TestBuildSyncPrompt(t *testing.T) {
	issueBody := "## 現状\n\nSome current state.\n\n## スコープ\n\nScope content."
	comments := []ghIssueComment{
		{ID: 101, Body: "First discussion comment", User: syncHumanUser(), CreatedAt: time.Now()},
		{ID: 102, Body: "Second discussion comment", User: syncHumanUser(), CreatedAt: time.Now()},
	}

	got := BuildSyncPrompt(issueBody, comments)

	// Template instructions must be present.
	assert.Contains(t, got, "=== NO SYNC NEEDED ===", "sentinel instruction must be in template")
	assert.Contains(t, got, "SYNC POINT", "output format instruction must be in template")

	// Issue body must be present.
	assert.Contains(t, got, "Some current state.")
	assert.Contains(t, got, "Scope content.")

	// Comments must be present.
	assert.Contains(t, got, "First discussion comment")
	assert.Contains(t, got, "Second discussion comment")

	// Template must come before the issue body.
	templateEnd := strings.Index(got, "---")
	issueBodyStart := strings.Index(got, "# Issue 本文")
	assert.Greater(t, issueBodyStart, templateEnd, "template must precede issue body")
}

// TestSyncGenerateProposal_NoProgressComment verifies that #262: no "🔄 Sync 提案生成を開始しました"
// text comment is posted before Claude runs. The startup ACK is now a 👀 reaction added by
// the dispatcher before routing to the SyncRunner, so SyncRunner itself must not post anything.
func TestSyncGenerateProposal_NoProgressComment(t *testing.T) {
	srv := syncGHServer(t, "## 現状\n\nOld state.", []ghIssueComment{
		{ID: 1, Body: "important discussion", User: syncHumanUser()},
	})
	defer srv.Close()

	poster := &fakeTasksPoster{getIDReply: 100}
	store := &fakeSyncStore{}

	r := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{Reply: validSyncReply()}, nil
	})

	require.NoError(t, r.Handle(ctx, syncBareEv()))

	// No text comment (progress or otherwise) must be posted by SyncRunner itself.
	// The startup ACK is now a 👀 reaction added by the dispatcher.
	for _, p := range poster.posts {
		assert.NotContains(t, p, "🔄 Sync 提案生成を開始しました",
			"progress text comment must not be posted by SyncRunner (use 👀 reaction instead)")
	}
	// Final proposal must still land via PostGetID.
	require.NotEmpty(t, poster.getIDCalls, "proposal comment must still be posted")
}

// TestSyncGenerateProposal_Success verifies that a valid SYNC POINT response
// results in a "📝 Sync 提案" comment posted via PostGetID, and the proposal
// is persisted in the store.
func TestSyncGenerateProposal_Success(t *testing.T) {
	srv := syncGHServer(t, "## 現状\n\nOld state.", []ghIssueComment{
		{ID: 1, Body: "let's update the section", User: syncHumanUser()},
	})
	defer srv.Close()

	poster := &fakeTasksPoster{getIDReply: 555}
	store := &fakeSyncStore{}

	r := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{Reply: validSyncReply()}, nil
	})

	require.NoError(t, r.Handle(ctx, syncBareEv()))

	// Proposal comment posted via PostGetID.
	require.Len(t, poster.getIDCalls, 1)
	assert.Contains(t, poster.getIDCalls[0], "📝 Sync 提案")
	assert.Contains(t, poster.getIDCalls[0], "現状")

	// Store must have the points.
	require.Len(t, store.points, 2)
	assert.Equal(t, int64(555), store.commentID)
}

// TestSyncGenerateProposal_NoOpSentinel verifies that when Claude returns
// "=== NO SYNC NEEDED ===" the runner posts a "反映済み" message and does NOT
// post a proposal (decision 2).
func TestSyncGenerateProposal_NoOpSentinel(t *testing.T) {
	srv := syncGHServer(t, "## 現状\n\nUp to date.", []ghIssueComment{
		{ID: 1, Body: "all good already", User: syncHumanUser()},
	})
	defer srv.Close()

	poster := &fakeTasksPoster{}
	store := &fakeSyncStore{}

	r := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{Reply: "=== NO SYNC NEEDED ==="}, nil
	})

	require.NoError(t, r.Handle(ctx, syncBareEv()))

	// Must post the "反映済み" message.
	require.NotEmpty(t, poster.posts)
	found := false
	for _, p := range poster.posts {
		if strings.Contains(p, "反映済み") {
			found = true
			break
		}
	}
	assert.True(t, found, "expected 反映済み message; got: %v", poster.posts)

	// No proposal must be stored or posted via PostGetID.
	assert.Empty(t, poster.getIDCalls)
	assert.Nil(t, store.points)
}

// TestSyncGenerateProposal_Malformed verifies that when Claude returns a
// response without any SYNC POINT blocks, the fallback posts the raw response
// inside a <details> fold (decision 4).
func TestSyncGenerateProposal_Malformed(t *testing.T) {
	srv := syncGHServer(t, "## 現状\n\nOld.", []ghIssueComment{
		{ID: 1, Body: "some comment", User: syncHumanUser()},
	})
	defer srv.Close()

	poster := &fakeTasksPoster{}
	store := &fakeSyncStore{}
	freeForm := "Here is my answer without any SYNC POINT blocks."

	r := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{Reply: freeForm}, nil
	})

	require.NoError(t, r.Handle(ctx, syncBareEv()))

	// The fallback post must contain <details> and the raw response.
	require.NotEmpty(t, poster.posts)
	var fallback string
	for _, p := range poster.posts {
		if strings.Contains(p, "<details>") {
			fallback = p
			break
		}
	}
	require.NotEmpty(t, fallback, "expected <details> fallback post; got: %v", poster.posts)
	assert.Contains(t, fallback, freeForm)
	assert.Contains(t, fallback, "</details>")
}

// TestSyncGenerateProposal_EarlyReturn verifies that when there are no human
// comments since the last checkpoint, Claude is not called and a guidance
// message is posted instead (decision 5).
func TestSyncGenerateProposal_EarlyReturn(t *testing.T) {
	t.Run("no comments at all", func(t *testing.T) {
		srv := syncGHServer(t, "## 現状\n\nBody.", []ghIssueComment{})
		defer srv.Close()

		poster := &fakeTasksPoster{}
		store := &fakeSyncStore{}
		runCalled := false

		r := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			runCalled = true
			return runner.BotRunResult{}, nil
		})

		require.NoError(t, r.Handle(ctx, syncBareEv()))

		assert.False(t, runCalled, "Claude must not be called when no human comments")
		assert.Empty(t, poster.getIDCalls, "no proposal should be posted")
		require.NotEmpty(t, poster.posts)
		assert.Contains(t, poster.posts[0], "コメントがありません")
	})

	t.Run("only bot comments", func(t *testing.T) {
		srv := syncGHServer(t, "## 現状\n\nBody.", []ghIssueComment{
			{ID: 1, Body: "bot response", User: syncBotUser()},
		})
		defer srv.Close()

		poster := &fakeTasksPoster{}
		store := &fakeSyncStore{}
		runCalled := false

		r := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			runCalled = true
			return runner.BotRunResult{}, nil
		})

		require.NoError(t, r.Handle(ctx, syncBareEv()))

		assert.False(t, runCalled, "Claude must not be called when only bot comments exist")
		require.NotEmpty(t, poster.posts)
		assert.Contains(t, poster.posts[0], "コメントがありません")
	})
}

// TestSyncGenerateProposal_OverwritePending verifies that when a pending
// proposal already exists, the new proposal comment includes an overwrite
// notice at the beginning (decision 3).
func TestSyncGenerateProposal_OverwritePending(t *testing.T) {
	srv := syncGHServer(t, "## 現状\n\nOld.", []ghIssueComment{
		{ID: 1, Body: "new discussion", User: syncHumanUser()},
	})
	defer srv.Close()

	poster := &fakeTasksPoster{getIDReply: 888}
	// Pre-populate the store with a pending proposal (commentID=999).
	store := &fakeSyncStore{
		proposalID: "old-proposal-id",
		commentID:  999,
		points: []SyncPoint{
			{Num: 1, Section: "現状", NewContent: "Old proposal content"},
		},
	}

	r := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{Reply: validSyncReply()}, nil
	})

	require.NoError(t, r.Handle(ctx, syncBareEv()))

	// New proposal must be posted.
	require.Len(t, poster.getIDCalls, 1)
	newProposal := poster.getIDCalls[0]

	// Overwrite notice must be at the beginning of the new proposal.
	assert.True(t, strings.HasPrefix(newProposal, "> ⚠️"),
		"new proposal must start with overwrite notice; got: %q", newProposal)
	assert.Contains(t, newProposal, "上書き")
	assert.Contains(t, newProposal, "999") // old comment ID must appear
}

// TestSyncGenerateProposal_Max5Points verifies that parseSyncPoints passes
// through all blocks without capping (cap is enforced by prompt, not parser — decision 7).
func TestSyncGenerateProposal_Max5Points(t *testing.T) {
	var reply strings.Builder
	for i := 1; i <= 7; i++ {
		fmt.Fprintf(&reply, "=== SYNC POINT %d: セクション%d ===\n---\n内容%d\n---\n=== END ===\n\n", i, i, i)
	}

	points := parseSyncPoints(reply.String())
	assert.Len(t, points, 7, "parser must not cap sync points; cap is Claude's responsibility")
}

// TestSyncApprove_PatchFail_WarnMessageFormat verifies that when PatchIssueBody
// fails in the approve path, the user-visible message uses the "1行要約 + 再実行ヒント"
// format (G4): HTTP status code extracted, no raw body, includes re-run hint.
func TestSyncApprove_PatchFail_WarnMessageFormat(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{
				Body: "## 採用方針\n\nOld content",
			})
		case http.MethodPatch:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"Validation Failed","errors":["very long raw github response that must not appear in user message"]}`))
		}
	}))
	defer ghServer.Close()

	poster := &fakeTasksPoster{}
	store := &fakeSyncStore{
		points: []SyncPoint{
			{Num: 1, Section: "採用方針", NewContent: "New content"},
		},
	}

	r := syncRunnerForTest(t, ghServer, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{}, nil
	})

	ev := MentionEvent{
		Thread:    syncTestThread(),
		Body:      "@symphony:opus /sync approve all",
		SlashCmd:  "sync",
		SlashArgs: "approve all",
	}

	err := r.Handle(ctx, ev)
	require.NoError(t, err)

	// Must have posted the failure message.
	require.NotEmpty(t, poster.posts, "expected a failure WARN comment")
	warnPost := poster.posts[len(poster.posts)-1]

	// New format: contains HTTP status code summary.
	assert.Contains(t, warnPost, "400", "message must contain HTTP 400 status code")
	assert.Contains(t, warnPost, "再適用", "message must contain re-run hint")

	// Must NOT contain raw GitHub response body.
	assert.NotContains(t, warnPost, "Validation Failed", "raw GitHub body must not appear in user message")
	assert.NotContains(t, warnPost, "very long raw github response", "raw error details must not appear in user message")

	// Re-run hint must use the new /sync slash form (#215).
	assert.Contains(t, warnPost, "/sync approve all", "re-run hint must use /sync form")
	assert.NotContains(t, warnPost, "@symphony:opus sync approve all", "re-run hint must not use the pre-#195 form")
}

// TestSyncHandle_UnknownArgs verifies that a /sync mention with an unknown
// sub-command surfaces the canonical hint comment using the new /sync form,
// and does not silently swallow the request (#215 regression).
func TestSyncHandle_UnknownArgs(t *testing.T) {
	poster := &fakeTasksPoster{}
	store := &fakeSyncStore{}

	r := &SyncRunner{
		cfg:          syncTestConfig(),
		home:         t.TempDir(),
		logDir:       t.TempDir(),
		hc:           &http.Client{},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, nil
		},
	}

	ev := MentionEvent{
		Thread:    syncTestThread(),
		Body:      "@symphony:opus /sync foobar",
		SlashCmd:  "sync",
		SlashArgs: "foobar",
	}
	require.NoError(t, r.Handle(ctx, ev))

	require.Len(t, poster.posts, 1, "exactly one hint comment must be posted")
	hint := poster.posts[0]
	assert.Contains(t, hint, "規定形式と一致しません")
	assert.Contains(t, hint, "/sync", "hint must mention /sync slash form")
	assert.Contains(t, hint, "/sync approve all")
	assert.NotContains(t, hint, "@symphony:opus sync approve all",
		"hint must not include the dead pre-#195 form")
}

// TestSyncHandle_BareSlash verifies that the dispatched bare /sync event
// (SlashArgs="") drives proposal generation rather than falling through to
// the "規定形式と一致しません" hint (#215 regression — bare /sync was dead).
func TestSyncHandle_BareSlash(t *testing.T) {
	srv := syncGHServer(t, "## 現状\n\nOld state.", []ghIssueComment{
		{ID: 1, Body: "important discussion", User: syncHumanUser()},
	})
	defer srv.Close()

	poster := &fakeTasksPoster{getIDReply: 100}
	store := &fakeSyncStore{}
	runCalled := false

	r := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		runCalled = true
		return runner.BotRunResult{Reply: validSyncReply()}, nil
	})

	require.NoError(t, r.Handle(ctx, syncBareEv()))
	assert.True(t, runCalled, "Claude must be invoked for a bare /sync")
	require.NotEmpty(t, poster.getIDCalls, "a proposal comment must be posted")
	// Hint comment must NOT have been posted.
	for _, p := range poster.posts {
		assert.NotContains(t, p, "規定形式と一致しません",
			"bare /sync must not trigger the unknown-args hint")
	}
}

// TestFormatSyncProposal_ModelAlias verifies that the approval command prefix in
// the proposal comment reflects the invocation alias/model rather than the
// config-default alias:opus pair (fix for #286).
func TestFormatSyncProposal_ModelAlias(t *testing.T) {
	points := []SyncPoint{
		{Num: 1, Section: "現状", NewContent: "Updated content"},
	}
	aliases := []string{"symphony"}

	t.Run("sonnet model alias is echoed", func(t *testing.T) {
		ev := MentionEvent{
			Body:       "@symphony:sonnet /sync",
			ModelAlias: "sonnet",
		}
		got := formatSyncProposal(ev, points, aliases)
		assert.Contains(t, got, "@symphony:sonnet /sync approve all",
			"proposal must echo the invocation model alias (sonnet)")
		assert.NotContains(t, got, "@symphony:opus",
			"proposal must not hardcode opus when user invoked with sonnet")
	})

	t.Run("no model suffix when ev.ModelAlias is empty", func(t *testing.T) {
		ev := MentionEvent{
			Body:       "@symphony /sync",
			ModelAlias: "",
		}
		got := formatSyncProposal(ev, points, aliases)
		assert.Contains(t, got, "@symphony /sync approve all",
			"proposal must not append :opus when user did not specify a model")
		assert.NotContains(t, got, ":opus",
			"no model suffix must appear when ModelAlias is empty")
	})

	t.Run("short alias is echoed as-is", func(t *testing.T) {
		ev := MentionEvent{
			Body:       "@s /sync",
			ModelAlias: "",
		}
		aliasesWithShort := []string{"symphony", "s"}
		got := formatSyncProposal(ev, points, aliasesWithShort)
		assert.Contains(t, got, "@s /sync approve all",
			"proposal must echo the short alias the user actually typed")
		assert.NotContains(t, got, "@symphony",
			"proposal must not expand short alias to full alias")
	})
}

// TestInvocationPrefixFor verifies the helper that builds the @alias[:model] prefix.
func TestInvocationPrefixFor(t *testing.T) {
	aliases := []string{"symphony", "s"}

	cases := []struct {
		name       string
		body       string
		modelAlias string
		want       string
	}{
		{"opus explicit", "@symphony:opus /sync", "opus", "@symphony:opus"},
		{"sonnet explicit", "@symphony:sonnet /sync", "sonnet", "@symphony:sonnet"},
		{"no model suffix", "@symphony /sync", "", "@symphony"},
		{"short alias no model", "@s /sync", "", "@s"},
		{"short alias with model", "@s:sonnet /sync", "sonnet", "@s:sonnet"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := MentionEvent{Body: tc.body, ModelAlias: tc.modelAlias}
			got := invocationPrefixFor(ev, aliases)
			assert.Equal(t, tc.want, got)
		})
	}
}
