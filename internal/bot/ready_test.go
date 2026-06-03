package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// fakeReadyFlipStore is an in-memory ReadyFlipStore for tests.
type fakeReadyFlipStore struct {
	statuses map[string]string
}

func newFakeReadyFlipStore() *fakeReadyFlipStore {
	return &fakeReadyFlipStore{statuses: make(map[string]string)}
}

func (s *fakeReadyFlipStore) GetLastSeenStatus(_ context.Context, key ThreadKey) (string, error) {
	return s.statuses[key.String()], nil
}

func (s *fakeReadyFlipStore) SetLastSeenStatus(_ context.Context, key ThreadKey, status string) error {
	s.statuses[key.String()] = status
	return nil
}

func newTestReadyFlipRunner(t *testing.T, reactions []ghReaction, poster CommentPoster) (*ReadyFlipRunner, *fakeReadyFlipStore) {
	t.Helper()
	store := newFakeReadyFlipStore()
	cfg := &config.Config{}
	cfg.Set("gh_classic_token", "test-token")
	cfg.Set("status_ready_id", "ready-id")
	cfg.Set("bot.allowed_authors", []string{"alice"})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reactions)
	}))
	t.Cleanup(srv.Close)

	runner := NewReadyFlipRunner(cfg, store, poster)
	runner.hc = &http.Client{Transport: &rewriteToServer{target: srv.URL}}
	return runner, store
}

func readyFlipTestItem() Item {
	return Item{
		ProjectItemID:  "item-rf-1",
		Thread:         ThreadKey{NameWithOwner: "o/r", Number: 7},
		StatusOptionID: "ready-id",
	}
}

// TestReadyFlipRunner_Dispatch_NoRocket_PostsWarningWithFooter verifies that
// when no 🚀 reaction is found, a warning comment with session footer is posted.
func TestReadyFlipRunner_Dispatch_NoRocket_PostsWarningWithFooter(t *testing.T) {
	poster := &fakePoster{}
	r, _ := newTestReadyFlipRunner(t, []ghReaction{
		{Content: "heart", User: &commentUser{Login: "alice"}},
	}, poster)

	err := r.Dispatch(context.Background(), readyFlipTestItem())
	require.NoError(t, err)

	require.Len(t, poster.posts, 1, "warning comment must be posted when no 🚀 reaction")
	assert.Contains(t, poster.posts[0], "🚀 reaction が見つかりません", "comment must guide the user")
	assert.Contains(t, poster.posts[0], "<sub>session:", "warning comment must include session footer")
}

// TestReadyFlipRunner_Dispatch_NoRocket_FooterDeterministic verifies that the
// session footer in the warning is stable for the same thread.
func TestReadyFlipRunner_Dispatch_NoRocket_FooterDeterministic(t *testing.T) {
	poster1 := &fakePoster{}
	poster2 := &fakePoster{}
	noReactions := []ghReaction{}
	r1, _ := newTestReadyFlipRunner(t, noReactions, poster1)
	r2, _ := newTestReadyFlipRunner(t, noReactions, poster2)

	item := readyFlipTestItem()
	ctx := context.Background()
	require.NoError(t, r1.Dispatch(ctx, item))
	require.NoError(t, r2.Dispatch(ctx, item))

	require.Len(t, poster1.posts, 1)
	require.Len(t, poster2.posts, 1)
	assert.Equal(t, poster1.posts[0], poster2.posts[0], "same thread must produce identical footer (deterministic)")
}

// TestReadyFlipRunner_Dispatch_RocketExists_NoWarning verifies that when a
// 🚀 reaction from an allowed user is present, no warning is posted.
func TestReadyFlipRunner_Dispatch_RocketExists_NoWarning(t *testing.T) {
	poster := &fakePoster{}
	r, _ := newTestReadyFlipRunner(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, poster)

	err := r.Dispatch(context.Background(), readyFlipTestItem())
	require.NoError(t, err)

	assert.Empty(t, poster.posts, "no warning comment when 🚀 reaction is present")
}
