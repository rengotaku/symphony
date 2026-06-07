package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/metrics"
)

func TestHasAllowedRocketReaction(t *testing.T) {
	t.Run("rocket from allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "alice"}},
		}
		assert.True(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("rocket from non-allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "stranger"}},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("non-rocket from allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "heart", User: &commentUser{Login: "alice"}},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("rocket case-insensitive author", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "ALICE"}},
		}
		assert.True(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("empty reactions", func(t *testing.T) {
		assert.False(t, HasAllowedRocketReaction(nil, []string{"alice"}))
	})
	t.Run("missing user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: nil},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
}

// rocketTestEnv encapsulates a fake GitHub backend and tracks observed calls
// so each test can assert on the side effects of FailedResetRunner.ResetOnFailed.
type rocketTestEnv struct {
	mu               sync.Mutex
	reactions        []ghReaction
	body             string
	patchedBodies    []string
	getCalls         int
	patchCalls       int
	reactionsCalls   int
	deletedReactions []int64 // reaction IDs deleted via DELETE /reactions/:id
	srv              *httptest.Server
}

func newRocketTestEnv(t *testing.T, reactions []ghReaction, body string) *rocketTestEnv {
	t.Helper()
	env := &rocketTestEnv{reactions: reactions, body: body}
	env.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.mu.Lock()
		defer env.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/reactions"):
			env.reactionsCalls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(env.reactions)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/reactions/"):
			// Parse reaction ID from path: /repos/{o}/{r}/issues/{n}/reactions/{id}
			parts := strings.Split(r.URL.Path, "/")
			var id int64
			if len(parts) > 0 {
				_, _ = fmt.Sscan(parts[len(parts)-1], &id)
			}
			env.deletedReactions = append(env.deletedReactions, id)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/issues/"):
			env.getCalls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"body": env.body})
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/issues/"):
			env.patchCalls++
			b, _ := io.ReadAll(r.Body)
			var p map[string]string
			_ = json.Unmarshal(b, &p)
			env.patchedBodies = append(env.patchedBodies, p["body"])
			env.body = p["body"]
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(env.srv.Close)
	return env
}

func (e *rocketTestEnv) httpClient() *http.Client {
	return &http.Client{Transport: &rewriteToServer{target: e.srv.URL}}
}

// newInMemoryEvents opens an in-memory SQLite store and returns an EventRecorder
// backed by it. The store is closed automatically via t.Cleanup.
func newInMemoryEvents(t *testing.T) *EventRecorder {
	t.Helper()
	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })
	return NewEventRecorder(ms)
}

// ---- FailedResetRunner tests ----

func newTestFailedResetEnv(t *testing.T, body string, reactions []ghReaction) *rocketTestEnv {
	t.Helper()
	return newRocketTestEnv(t, reactions, body)
}

func newTestFailedResetRunner(t *testing.T, env *rocketTestEnv, poster CommentPoster, events *EventRecorder) *FailedResetRunner {
	t.Helper()
	cfg := &config.Config{}
	cfg.Set("gh_classic_token", "test-token")
	cfg.Set("bot.allowed_authors", []string{"alice"})
	r := NewFailedResetRunner(cfg, poster, events)
	r.WithHTTPClient(env.httpClient())
	// Default: no open PR (PR check must not block existing happy-path tests).
	r.WithFindOpenPRFn(func(_ context.Context, _ string, _ int) (string, error) {
		return "", nil
	})
	return r
}

// TestFailedResetRunner_ResetOnFailed_HappyPath verifies that a 🚀 fast-path
// run (bot.backlog_rocket.flip event recorded) deletes the reaction, records
// the reset event, and posts a notification comment. No body PATCH occurs.
func TestFailedResetRunner_ResetOnFailed_HappyPath(t *testing.T) {
	env := newTestFailedResetEnv(t, "# Spec\n\nDo the thing.", []ghReaction{
		{ID: 42, Content: "rocket", User: &commentUser{Login: "alice"}},
	})
	poster := &fakePoster{}
	events := newInMemoryEvents(t)
	r := newTestFailedResetRunner(t, env, poster, events)
	ctx := context.Background()

	// Gate: record the flip event to simulate a 🚀 fast-path run.
	thread := ThreadKey{NameWithOwner: "o/repo", Number: 7}
	events.Record(ctx, thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	err := r.ResetOnFailed(ctx, "o/repo", 7)
	require.NoError(t, err)

	// Reaction deleted.
	require.Len(t, env.deletedReactions, 1, "🚀 reaction must be deleted")
	assert.Equal(t, int64(42), env.deletedReactions[0])

	// No body PATCH: marker removal is no longer performed.
	assert.Equal(t, 0, env.patchCalls, "body must NOT be PATCHed: marker removal has been removed")

	// Reset event recorded.
	hasEv, err2 := events.HasEventOfType(ctx, thread, "bot.backlog_rocket.reset")
	require.NoError(t, err2)
	assert.True(t, hasEv, "bot.backlog_rocket.reset event must be recorded")

	// Notification comment posted.
	require.Len(t, poster.posts, 1, "notification comment must be posted")
	assert.Contains(t, poster.posts[0], "🚀 reaction", "comment must mention 🚀")
	assert.Contains(t, poster.posts[0], "付け直して", "comment must guide the user to re-apply")
	assert.NotContains(t, poster.posts[0], "tasks", "comment must not mention tasks")
	assert.Contains(t, poster.posts[0], "<sub>session:", "notification comment must include session footer")
}

// TestFailedResetRunner_ResetOnFailed_SkipsWhenNoFlipEvent verifies that
// when no bot.backlog_rocket.flip event exists (not a 🚀 fast-path run),
// ResetOnFailed is a no-op.
func TestFailedResetRunner_ResetOnFailed_SkipsWhenNoFlipEvent(t *testing.T) {
	env := newTestFailedResetEnv(t, "# Spec\n\nDo the thing. (no flip event)", []ghReaction{
		{ID: 99, Content: "rocket", User: &commentUser{Login: "alice"}},
	})
	poster := &fakePoster{}
	events := newInMemoryEvents(t) // no events recorded → no flip event
	r := newTestFailedResetRunner(t, env, poster, events)

	err := r.ResetOnFailed(context.Background(), "o/repo", 7)
	require.NoError(t, err)

	assert.Empty(t, env.deletedReactions, "no reaction deleted when no flip event")
	assert.Equal(t, 0, env.patchCalls, "no PATCH when no flip event")
	assert.Empty(t, poster.posts, "no comment when no flip event")
}

// TestFailedResetRunner_ResetOnFailed_NoReaction verifies that when no allowed
// 🚀 reaction is present but a flip event exists, the reset event is still
// recorded and the notification is posted.
func TestFailedResetRunner_ResetOnFailed_NoReaction(t *testing.T) {
	env := newTestFailedResetEnv(t, "# Spec\n\nDo the thing.", []ghReaction{
		{ID: 1, Content: "heart", User: &commentUser{Login: "alice"}},
	})
	poster := &fakePoster{}
	events := newInMemoryEvents(t)
	r := newTestFailedResetRunner(t, env, poster, events)
	ctx := context.Background()

	thread := ThreadKey{NameWithOwner: "o/repo", Number: 7}
	events.Record(ctx, thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	err := r.ResetOnFailed(ctx, "o/repo", 7)
	require.NoError(t, err)

	assert.Empty(t, env.deletedReactions, "no reaction deleted when no 🚀 found")
	assert.Equal(t, 0, env.patchCalls, "no body PATCH expected")

	hasEv, _ := events.HasEventOfType(ctx, thread, "bot.backlog_rocket.reset")
	assert.True(t, hasEv, "reset event still recorded")
	assert.Len(t, poster.posts, 1, "notification still posted")
}

// TestFailedResetRunner_ResetOnFailed_SkipsWhenOpenPRExists verifies that when
// an open PR already exists for the issue, ResetOnFailed is a no-op: it does
// not delete the 🚀 reaction, does not record a reset event, and does not post
// a notification (#583).
func TestFailedResetRunner_ResetOnFailed_SkipsWhenOpenPRExists(t *testing.T) {
	env := newTestFailedResetEnv(t, "# Spec\n\nDo the thing.", []ghReaction{
		{ID: 42, Content: "rocket", User: &commentUser{Login: "alice"}},
	})
	poster := &fakePoster{}
	events := newInMemoryEvents(t)
	r := newTestFailedResetRunner(t, env, poster, events)
	r.WithFindOpenPRFn(func(_ context.Context, _ string, _ int) (string, error) {
		return "https://github.com/o/repo/pull/99", nil
	})
	ctx := context.Background()

	thread := ThreadKey{NameWithOwner: "o/repo", Number: 7}
	events.Record(ctx, thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	err := r.ResetOnFailed(ctx, "o/repo", 7)
	require.NoError(t, err)

	assert.Empty(t, env.deletedReactions, "🚀 reaction must NOT be deleted when open PR exists")
	assert.Equal(t, 0, env.patchCalls, "body must NOT be PATCHed when open PR exists")
	assert.Empty(t, poster.posts, "no notification comment when open PR exists")

	hasEv, evErr := events.HasEventOfType(ctx, thread, "bot.backlog_rocket.reset")
	require.NoError(t, evErr)
	assert.False(t, hasEv, "reset event must NOT be recorded when open PR exists")
}

// TestFailedResetRunner_ResetOnFailed_FindPRError_FallsBackToReset verifies
// that when the PR-existence check returns an error, ResetOnFailed falls back
// to the normal reset behaviour (reaction removed, event recorded,
// notification posted) rather than silently swallowing the failure (#583).
func TestFailedResetRunner_ResetOnFailed_FindPRError_FallsBackToReset(t *testing.T) {
	env := newTestFailedResetEnv(t, "# Spec\n\nDo the thing.", []ghReaction{
		{ID: 42, Content: "rocket", User: &commentUser{Login: "alice"}},
	})
	poster := &fakePoster{}
	events := newInMemoryEvents(t)
	r := newTestFailedResetRunner(t, env, poster, events)
	r.WithFindOpenPRFn(func(_ context.Context, _ string, _ int) (string, error) {
		return "", errors.New("gh: command not found")
	})
	ctx := context.Background()

	thread := ThreadKey{NameWithOwner: "o/repo", Number: 7}
	events.Record(ctx, thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	err := r.ResetOnFailed(ctx, "o/repo", 7)
	require.NoError(t, err)

	// Must fall back to the normal reset: reaction deleted, no body PATCH.
	require.Len(t, env.deletedReactions, 1, "🚀 reaction must be deleted on fallback")
	assert.Equal(t, int64(42), env.deletedReactions[0])
	assert.Equal(t, 0, env.patchCalls, "no body PATCH expected on fallback")

	hasEv, evErr := events.HasEventOfType(ctx, thread, "bot.backlog_rocket.reset")
	require.NoError(t, evErr)
	assert.True(t, hasEv, "reset event must be recorded on fallback")
	require.Len(t, poster.posts, 1, "notification comment must be posted on fallback")
}

// TestDeleteIssueReaction_HappyPath verifies the API call shape.
func TestDeleteIssueReaction_HappyPath(t *testing.T) {
	var called bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		assert.Equal(t, "/repos/o/r/issues/7/reactions/42", r.URL.Path)
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	hc := &http.Client{Transport: &rewriteToServer{target: srv.URL}}
	err := DeleteIssueReaction(context.Background(), hc, "o", "r", 7, 42)
	require.NoError(t, err)
	assert.True(t, called)
}

// TestDeleteIssueReaction_Non2xx verifies non-204 propagates as an error.
func TestDeleteIssueReaction_Non2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	hc := &http.Client{Transport: &rewriteToServer{target: srv.URL}}
	err := DeleteIssueReaction(context.Background(), hc, "o", "r", 7, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

// Ensure fmt is used (avoids unused import error when fmt.Sscan is only in handler).
var _ = fmt.Sscan
