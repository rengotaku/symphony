package bot

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// SessionStore is the subset of *ThreadStore the SessionManager depends on.
// Splitting it out keeps the manager unit-testable without spinning up a
// real SQLite database for every assertion.
type SessionStore interface {
	Get(ctx context.Context, key ThreadKey) (ThreadState, bool, error)
	UpsertSession(ctx context.Context, st ThreadState) error
}

// SessionManager assigns a stable Claude session UUID to each thread so the
// `claude -p --session-id <uuid>` / `--resume <uuid>` dispatch can continue
// the same conversation across mention events.
//
// Per parent #12 Decision Log #7 a thread's session_id is generated exactly
// once and persisted to the bot_threads table; subsequent calls return the
// cached value. Re-issuing a UUID would orphan the JSONL transcript Claude
// stored under ~/.claude/projects/<cwd-hash>/<old-uuid>.jsonl.
type SessionManager struct {
	store SessionStore
	// newID is overridable so tests can assert against a deterministic UUID.
	// In production it is uuid.NewString.
	newID func() string
}

// NewSessionManager wires a SessionManager backed by the given store. The
// store typically points at the same SQLite handle the comment poller uses.
func NewSessionManager(store SessionStore) *SessionManager {
	return &SessionManager{store: store, newID: uuid.NewString}
}

// GetOrCreate returns the persisted session_id for a thread, generating and
// storing a new UUID on first call. The returned UUID is suitable to pass to
// `claude -p --session-id <uuid>` (initial dispatch) or `--resume <uuid>`
// (subsequent dispatches).
//
// status is the Project v2 Status the dispatcher resolved for this mention
// (Backlog / In Review). When the persisted Status differs from the incoming
// one — i.e. the thread has transitioned Backlog ⇄ In Review since the last
// dispatch — the cached session_id is discarded and a fresh UUID is minted.
//
// The reason: Claude stores its JSONL transcript under
// `~/.claude/projects/<encoded-cwd>/<session-id>.jsonl`, and a status change
// moves the worktree cwd (Backlog throwaway → symphony PR worktree, or vice
// versa, see worktree.go:109). `claude --resume <old-uuid>` would then look
// for the transcript at the new cwd's projects dir and exit with
// `No conversation found with session ID: <uuid>`. Resetting on status
// change keeps the session lifecycle symmetric with the worktree's (#40).
func (m *SessionManager) GetOrCreate(ctx context.Context, key ThreadKey, status string) (string, error) {
	st, _, err := m.store.Get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("session get: %w", err)
	}
	if st.SessionID != "" && st.Status == status {
		return st.SessionID, nil
	}
	st.ThreadKey = key
	st.SessionID = m.newID()
	if err := m.store.UpsertSession(ctx, st); err != nil {
		return "", fmt.Errorf("session upsert: %w", err)
	}
	return st.SessionID, nil
}
