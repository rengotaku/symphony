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
	wt := "/tmp/wt-backlog"

	id1, err := mgr.GetOrCreate(context.Background(), key, wt)
	require.NoError(t, err)

	id2, err := mgr.GetOrCreate(context.Background(), key, wt)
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
	wt := "/tmp/wt-7"

	got, err := mgr.GetOrCreate(context.Background(), key, wt)
	require.NoError(t, err)

	saved := store.state[key.String()]
	assert.Equal(t, "persisted-uuid", got)
	assert.Equal(t, "persisted-uuid", saved.SessionID)
	assert.Equal(t, wt, saved.WorktreePath, "session must persist the cwd it was bound to")
	assert.Equal(t, key, saved.ThreadKey)
}

func TestSessionManager_HonorsExistingSessionID(t *testing.T) {
	store := newFakeSessionStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 9}
	wt := "/tmp/wt-9"
	store.state[key.String()] = ThreadState{ThreadKey: key, SessionID: "preexisting", WorktreePath: wt, Status: config.StatusBacklog}

	mgr := &SessionManager{store: store, newID: func() string {
		t.Fatalf("must not generate when SessionID already set for the same worktree path")
		return ""
	}}
	got, err := mgr.GetOrCreate(context.Background(), key, wt)
	require.NoError(t, err)
	assert.Equal(t, "preexisting", got)
	assert.Equal(t, 0, store.upserts, "no write when SessionID already set for the same path")
}

func TestSessionManager_PropagatesGetError(t *testing.T) {
	store := newFakeSessionStore()
	store.getError = errors.New("db boom")
	mgr := &SessionManager{store: store, newID: func() string { return "x" }}

	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 1}, "/tmp/wt")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session get")
}

// TestSessionManager_WorktreePathChangeMintsNewSession is the #40 re-open
// regression guard: a thread whose persisted session_id was bound to a
// previous worktree (e.g. Backlog throwaway worktree) must NOT reuse it
// after the cwd has shifted (e.g. symphony PR worktree). Reusing it would
// make the dispatcher pass `--resume <old-uuid>` while Claude's
// `~/.claude/projects/<new-cwd>/` has no matching JSONL → exit 1 with
// "No conversation found with session ID".
func TestSessionManager_WorktreePathChangeMintsNewSession(t *testing.T) {
	store := newFakeSessionStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 11}
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		SessionID:    "backlog-uuid",
		WorktreePath: "/tmp/wt-backlog",
		Status:       config.StatusBacklog,
	}

	mgr := &SessionManager{store: store, newID: func() string { return "in-review-uuid" }}
	got, err := mgr.GetOrCreate(context.Background(), key, "/tmp/wt-pr")
	require.NoError(t, err)
	assert.Equal(t, "in-review-uuid", got, "cwd change must mint a fresh session_id")
	assert.Equal(t, 1, store.upserts, "new session_id must be persisted")

	saved := store.state[key.String()]
	assert.Equal(t, "in-review-uuid", saved.SessionID)
	assert.Equal(t, "/tmp/wt-pr", saved.WorktreePath, "new session_id must be bound to the new cwd")
}

// TestSessionManager_SamePathReusesSession is the symmetric guard: as
// long as the persisted WorktreePath matches the incoming path, the
// cached session_id is honored — even if Status has shifted (Status is
// no longer the cache key; only WorktreePath is). Without this we would
// rotate session_id on every mention and lose Claude's memory of the
// conversation.
func TestSessionManager_SamePathReusesSession(t *testing.T) {
	store := newFakeSessionStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 12}
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		SessionID:    "stable-uuid",
		Status:       config.StatusInReview,
		WorktreePath: "/some/path",
	}

	mgr := &SessionManager{store: store, newID: func() string {
		t.Fatalf("must not mint a new UUID when worktree path is unchanged")
		return ""
	}}
	got, err := mgr.GetOrCreate(context.Background(), key, "/some/path")
	require.NoError(t, err)
	assert.Equal(t, "stable-uuid", got)
	assert.Equal(t, 0, store.upserts, "no write when worktree path is unchanged and session exists")
}

// TestSessionManager_BindsToWorktreeOnFirstMint covers the case where the
// row pre-exists (e.g. cursor written by the poller before the dispatcher
// ran) but has no session_id yet: the mint must persist the bound
// worktree path so the next call's cache predicate works.
func TestSessionManager_BindsToWorktreeOnFirstMint(t *testing.T) {
	store := newFakeSessionStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 13}
	store.state[key.String()] = ThreadState{ThreadKey: key} // no session yet
	mgr := &SessionManager{store: store, newID: func() string { return "fresh" }}

	_, err := mgr.GetOrCreate(context.Background(), key, "/tmp/cwd")
	require.NoError(t, err)
	saved := store.state[key.String()]
	assert.Equal(t, "/tmp/cwd", saved.WorktreePath, "fresh mint must persist the cwd")
}
