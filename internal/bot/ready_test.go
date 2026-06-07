package bot

import (
	"context"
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

func newTestReadyFlipRunner(t *testing.T) (*ReadyFlipRunner, *fakeReadyFlipStore) {
	t.Helper()
	store := newFakeReadyFlipStore()
	cfg := &config.Config{}
	cfg.Set("status_ready_id", "ready-id")
	return NewReadyFlipRunner(cfg, store), store
}

func readyFlipTestItem() Item {
	return Item{
		ProjectItemID:  "item-rf-1",
		Thread:         ThreadKey{NameWithOwner: "o/r", Number: 7},
		StatusOptionID: "ready-id",
	}
}

// TestReadyFlipRunner_Dispatch_Passthrough verifies that a manual Backlog→Ready
// transition (no 🚀 reaction check) completes without error and updates
// last_seen_status. This is the authorised route after rocket guard removal.
func TestReadyFlipRunner_Dispatch_Passthrough(t *testing.T) {
	r, store := newTestReadyFlipRunner(t)
	item := readyFlipTestItem()

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)

	lastSeen, getErr := store.GetLastSeenStatus(context.Background(), item.Thread)
	require.NoError(t, getErr)
	assert.Equal(t, "ready-id", lastSeen, "last_seen_status must be set to ready-id after dispatch")
}

// TestReadyFlipRunner_Dispatch_ReentryGuard verifies that a second Dispatch call
// for the same item (already in Ready) is suppressed without error.
func TestReadyFlipRunner_Dispatch_ReentryGuard(t *testing.T) {
	r, store := newTestReadyFlipRunner(t)
	item := readyFlipTestItem()
	ctx := context.Background()

	// First dispatch sets last_seen_status.
	require.NoError(t, r.Dispatch(ctx, item))

	// Manually verify last_seen_status was set.
	lastSeen, _ := store.GetLastSeenStatus(ctx, item.Thread)
	require.Equal(t, "ready-id", lastSeen)

	// Second dispatch must be a no-op (re-entry guard fires).
	require.NoError(t, r.Dispatch(ctx, item))
}

// TestReadyFlipRunner_Dispatch_InvalidNameWithOwner verifies that a malformed
// NameWithOwner returns an error without touching the store.
func TestReadyFlipRunner_Dispatch_InvalidNameWithOwner(t *testing.T) {
	r, store := newTestReadyFlipRunner(t)
	item := readyFlipTestItem()
	item.Thread.NameWithOwner = "bad-format"

	err := r.Dispatch(context.Background(), item)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid NameWithOwner")

	// Store must remain untouched.
	lastSeen, _ := store.GetLastSeenStatus(context.Background(), item.Thread)
	assert.Empty(t, lastSeen, "store must not be modified when NameWithOwner is invalid")
}
