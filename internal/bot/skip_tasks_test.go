package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

func TestHasSkipTasksMarker(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		body := "# Title\n\nContent.\n\n<!-- symphony:skip-tasks -->"
		assert.True(t, HasSkipTasksMarker(body))
	})
	t.Run("absent", func(t *testing.T) {
		assert.False(t, HasSkipTasksMarker("# Title\n\nContent."))
	})
	t.Run("empty body", func(t *testing.T) {
		assert.False(t, HasSkipTasksMarker(""))
	})
}

func TestUpsertSkipTasksMarker_AppendsWhenAbsent(t *testing.T) {
	body := "# Title\n\nContent."
	result := UpsertSkipTasksMarker(body)
	assert.Contains(t, result, SkipTasksMarker)
	assert.True(t, strings.HasPrefix(result, "# Title"))
	assert.Equal(t, 1, strings.Count(result, SkipTasksMarker))
}

func TestUpsertSkipTasksMarker_IdempotentWhenPresent(t *testing.T) {
	body := "# Title\n\nContent.\n\n" + SkipTasksMarker
	result := UpsertSkipTasksMarker(body)
	assert.Equal(t, body, result, "body unchanged when marker already present")
	assert.Equal(t, 1, strings.Count(result, SkipTasksMarker))
}

func TestUpsertSkipTasksMarker_EmptyBody(t *testing.T) {
	result := UpsertSkipTasksMarker("")
	assert.Equal(t, SkipTasksMarker, result)
}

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
// so each test can assert on the side effects of BacklogRocketRunner.Dispatch.
type rocketTestEnv struct {
	mu             sync.Mutex
	reactions      []ghReaction
	body           string
	patchedBodies  []string
	getCalls       int
	patchCalls     int
	reactionsCalls int
	srv            *httptest.Server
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

// fakeProjectUpdater records FlipStatus calls.
type fakeProjectUpdater struct {
	mu    sync.Mutex
	flips []fakeFlip
	err   error
}

type fakeFlip struct {
	itemID   string
	optionID string
}

func (u *fakeProjectUpdater) FlipStatus(_ context.Context, itemID, optionID string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.flips = append(u.flips, fakeFlip{itemID: itemID, optionID: optionID})
	return u.err
}

func newTestRocketRunner(t *testing.T, env *rocketTestEnv, poster CommentPoster, updater BacklogRocketProjectUpdater) *BacklogRocketRunner {
	t.Helper()
	cfg := &config.Config{
		GHClassicToken:    "test-token",
		StatusReadyID:     "ready-id",
		BotAllowedAuthors: []string{"alice"},
	}
	r := NewBacklogRocketRunner(cfg, poster, updater)
	r.WithHTTPClient(env.httpClient())
	return r
}

func rocketTestItem() Item {
	return Item{
		ProjectItemID:  "item-1",
		URL:            "https://github.com/o/r/issues/7",
		Title:          "feat: x",
		StatusOptionID: config.StatusBacklog,
		Thread:         ThreadKey{NameWithOwner: "o/r", Number: 7},
	}
}

func TestBacklogRocketRunner_Dispatch_NoRocket(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "heart", User: &commentUser{Login: "alice"}},
	}, "# Title")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH when no rocket")
	assert.Empty(t, updater.flips, "no flip when no rocket")
	assert.Empty(t, poster.posts)
}

func TestBacklogRocketRunner_Dispatch_RocketFromNonAllowed(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "stranger"}},
	}, "# Title")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH when rocket is from non-allowed user")
	assert.Empty(t, updater.flips)
}

func TestBacklogRocketRunner_Dispatch_HappyPath(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Title\n\nImplement feature X.")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	require.Equal(t, 1, env.patchCalls, "exactly one PATCH")
	assert.Contains(t, env.patchedBodies[0], SkipTasksMarker)
	require.Len(t, updater.flips, 1)
	assert.Equal(t, "item-1", updater.flips[0].itemID)
	assert.Equal(t, "ready-id", updater.flips[0].optionID)
	// #257: ack comment is posted immediately on 🚀 detection.
	require.Len(t, poster.posts, 1, "ack comment must be posted when 🚀 is detected")
	assert.Contains(t, poster.posts[0], "受理")
}

func TestBacklogRocketRunner_Dispatch_Idempotent(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Title\n\nDone.\n\n"+SkipTasksMarker)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH when marker already present")
	assert.Empty(t, updater.flips, "no flip when marker already present")
}

func TestBacklogRocketRunner_Dispatch_EmptyBodyPostsWarning(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	require.Equal(t, 1, env.patchCalls, "marker still added even when body is empty")
	require.Len(t, updater.flips, 1, "still flips to Ready when body is empty")
	// #257: ack comment + empty body warning = 2 posts.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0], "受理", "first post is the ack comment")
	assert.Contains(t, poster.posts[1], "issue body が空")
}

// TestBacklogRocketRunner_Dispatch_AckComment verifies that an ack comment is
// posted immediately when a 🚀 reaction is detected (#257), before the body
// PATCH and status flip.
func TestBacklogRocketRunner_Dispatch_AckComment(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Implement X")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	require.Len(t, poster.posts, 1, "exactly one ack comment must be posted")
	assert.Contains(t, poster.posts[0], "受理", "ack comment must contain 受理")
	assert.Contains(t, poster.posts[0], "処理中", "ack comment must tell user processing is underway")
}

// TestBacklogRocketRunner_Dispatch_AckFailureDoesNotBlockFlip verifies that a
// poster error when posting the ack comment does not prevent the status flip
// from completing (#257).
func TestBacklogRocketRunner_Dispatch_AckFailureDoesNotBlockFlip(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Implement X")
	poster := &fakePoster{err: errors.New("network error")}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err, "ack post failure must not propagate as Dispatch error")

	require.Equal(t, 1, env.patchCalls, "body must still be PATCHed after ack failure")
	require.Len(t, updater.flips, 1, "status must still be flipped after ack failure")
}
