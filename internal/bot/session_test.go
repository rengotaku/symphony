package bot

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

	id1, err := mgr.GetOrCreate(context.Background(), key)
	require.NoError(t, err)
	id2, err := mgr.GetOrCreate(context.Background(), key)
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

	got, err := mgr.GetOrCreate(context.Background(), key)
	require.NoError(t, err)

	saved := store.state[key.String()]
	assert.Equal(t, "persisted-uuid", got)
	assert.Equal(t, "persisted-uuid", saved.SessionID)
	assert.Equal(t, key, saved.ThreadKey)
}

func TestSessionManager_HonorsExistingSessionID(t *testing.T) {
	store := newFakeSessionStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 9}
	store.state[key.String()] = ThreadState{ThreadKey: key, SessionID: "preexisting"}

	mgr := &SessionManager{store: store, newID: func() string {
		t.Fatalf("must not generate when SessionID already set")
		return ""
	}}
	got, err := mgr.GetOrCreate(context.Background(), key)
	require.NoError(t, err)
	assert.Equal(t, "preexisting", got)
	assert.Equal(t, 0, store.upserts, "no write when SessionID already set")
}

func TestSessionManager_PropagatesGetError(t *testing.T) {
	store := newFakeSessionStore()
	store.getError = errors.New("db boom")
	mgr := &SessionManager{store: store, newID: func() string { return "x" }}

	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session get")
}
