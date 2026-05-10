package bot

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// fakeSessionStore is a minimal in-memory SessionStore for unit tests.
// It records UpsertSession calls so we can assert the manager only writes
// when it actually generated a new UUID.
type fakeSessionStore struct {
	state    map[string]ThreadState
	upserts  int
	getError error
	upsErr   error
}

func newFakeSessionStore() *fakeSessionStore {
	return &fakeSessionStore{state: map[string]ThreadState{}}
}

func (f *fakeSessionStore) Get(_ context.Context, key ThreadKey) (ThreadState, bool, error) {
	if f.getError != nil {
		return ThreadState{ThreadKey: key}, false, f.getError
	}
	if st, ok := f.state[key.String()]; ok {
		return st, true, nil
	}
	return ThreadState{ThreadKey: key}, false, nil
}

func (f *fakeSessionStore) UpsertSession(_ context.Context, st ThreadState) error {
	if f.upsErr != nil {
		return f.upsErr
	}
	f.upserts++
	f.state[st.ThreadKey.String()] = st
	return nil
}

func TestSessionManager_GeneratesOnFirstCallOnly(t *testing.T) {
	store := newFakeSessionStore()
	calls := 0
	mgr := &SessionManager{store: store, newID: func() string {
		calls++
		return "uuid-fixed-1"
	}}
	key := ThreadKey{NameWithOwner: "o/r", Number: 1}

	id1, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog)
	require.NoError(t, err)
	// Production: WorktreeManager runs after SessionManager and writes the
	// row's Status. Simulate that here so the second SessionManager call
	// sees the same Status it was invoked with — otherwise the cache miss
	// is on Status, not on SessionID, and the test would no longer cover
	// "second call must return cached UUID".
	st := store.state[key.String()]
	st.Status = config.StatusBacklog
	store.state[key.String()] = st

	id2, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog)
	require.NoError(t, err)

	assert.Equal(t, "uuid-fixed-1", id1)
	assert.Equal(t, id1, id2, "second call must return cached UUID")
	assert.Equal(t, 1, calls, "newID must be invoked exactly once")
	assert.Equal(t, 1, store.upserts, "second call must NOT re-upsert")
}

func TestSessionManager_PersistsThroughStore(t *testing.T) {
	store := newFakeSessionStore()
	mgr := &SessionManager{store: store, newID: func() string { return "persisted-uuid" }}
	key := ThreadKey{NameWithOwner: "o/r", Number: 7}

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog)
	require.NoError(t, err)

	saved := store.state[key.String()]
	assert.Equal(t, "persisted-uuid", got)
	assert.Equal(t, "persisted-uuid", saved.SessionID)
	assert.Equal(t, key, saved.ThreadKey)
}

func TestSessionManager_HonorsExistingSessionID(t *testing.T) {
	store := newFakeSessionStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 9}
	store.state[key.String()] = ThreadState{ThreadKey: key, SessionID: "preexisting", Status: config.StatusBacklog}

	mgr := &SessionManager{store: store, newID: func() string {
		t.Fatalf("must not generate when SessionID already set")
		return ""
	}}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog)
	require.NoError(t, err)
	assert.Equal(t, "preexisting", got)
	assert.Equal(t, 0, store.upserts, "no write when SessionID already set")
}

func TestSessionManager_PropagatesGetError(t *testing.T) {
	store := newFakeSessionStore()
	store.getError = errors.New("db boom")
	mgr := &SessionManager{store: store, newID: func() string { return "x" }}

	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 1}, config.StatusBacklog)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session get")
}

// TestSessionManager_StatusChangeMintsNewSession is the #40 regression guard:
// a thread that already has a session_id from Backlog must NOT reuse it
// after the item transitions to In Review. Reusing it would make the
// dispatcher pass `--resume <old-uuid>` while the worktree cwd has shifted
// to the symphony PR worktree, where Claude's projects dir has no matching
// JSONL → exit 1 with "No conversation found with session ID".
func TestSessionManager_StatusChangeMintsNewSession(t *testing.T) {
	store := newFakeSessionStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 11}
	store.state[key.String()] = ThreadState{
		ThreadKey: key,
		SessionID: "backlog-uuid",
		Status:    config.StatusBacklog,
	}

	mgr := &SessionManager{store: store, newID: func() string { return "in-review-uuid" }}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview)
	require.NoError(t, err)
	assert.Equal(t, "in-review-uuid", got, "status change must mint a fresh session_id")
	assert.Equal(t, 1, store.upserts, "new session_id must be persisted")

	saved := store.state[key.String()]
	assert.Equal(t, "in-review-uuid", saved.SessionID)
}

// TestSessionManager_SameStatusReusesSession is the symmetric guard: as
// long as the persisted Status matches the incoming status, the cached
// session_id is honored — even if WorktreePath has been written. Without
// this we would rotate session_id on every mention and lose Claude's
// memory of the conversation.
func TestSessionManager_SameStatusReusesSession(t *testing.T) {
	store := newFakeSessionStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 12}
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		SessionID:    "stable-uuid",
		Status:       config.StatusInReview,
		WorktreePath: "/some/path",
	}

	mgr := &SessionManager{store: store, newID: func() string {
		t.Fatalf("must not mint a new UUID when status is unchanged")
		return ""
	}}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview)
	require.NoError(t, err)
	assert.Equal(t, "stable-uuid", got)
	assert.Equal(t, 0, store.upserts, "no write when status is unchanged and session exists")
}
