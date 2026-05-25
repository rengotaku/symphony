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

// SessionClearer resets the per-thread Claude session so the next mention
// starts a fresh conversation rather than resuming the old one. This is
// the backend for the `/clear` slash command (#326).
type SessionClearer interface {
	ClearSession(ctx context.Context, key ThreadKey) error
}

// SessionManager assigns a stable Claude session UUID to each thread so the
// `claude -p --session-id <uuid>` / `--resume <uuid>` dispatch can continue
// the same conversation across mention events.
//
// Per parent #12 Decision Log #7 a thread's session_id is generated once
// per worktree cwd: as long as the worktree path matches what was used to
// create the session, subsequent calls return the cached UUID. Re-issuing
// a UUID would orphan the JSONL transcript Claude stored under
// `~/.claude/projects/<encoded-cwd>/<old-uuid>.jsonl`.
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

// ClearSession resets the session by setting session_id to "" in the store.
// The next GetOrCreate call sees the empty ID and mints a fresh UUID, causing
// the dispatcher to pass --session-id (not --resume) to claude — effectively
// starting a blank conversation for the thread.
func (m *SessionManager) ClearSession(ctx context.Context, key ThreadKey) error {
	st, _, err := m.store.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("session get: %w", err)
	}
	st.ThreadKey = key
	st.SessionID = ""
	if err := m.store.UpsertSession(ctx, st); err != nil {
		return fmt.Errorf("session clear: %w", err)
	}
	return nil
}

// GetOrCreate returns the persisted session_id for a thread, generating and
// storing a new UUID on first call (or whenever the bound worktree path has
// shifted). The returned UUID is suitable to pass to
// `claude -p --session-id <uuid>` (initial dispatch) or `--resume <uuid>`
// (subsequent dispatches).
//
// worktreePath is the cwd the dispatcher will run claude in. Claude stores
// its JSONL transcript under `~/.claude/projects/<encoded-cwd>/<session-id>.jsonl`,
// so the session_id must be bound to a specific cwd: when the persisted
// WorktreePath differs from the incoming one — i.e. the thread has
// transitioned Backlog ⇄ In Review and WorktreeManager has rotated the
// worktree (see worktree.go) — the cached session_id is discarded and a
// fresh UUID is minted. Without this, `claude --resume <old-uuid>` looks
// for the transcript at the new cwd's projects dir and exits with
// `No conversation found with session ID: <uuid>` (#40).
//
// The caller MUST resolve the worktree path first; the dispatcher does so
// before calling Acquire (see dispatch.go).
func (m *SessionManager) GetOrCreate(ctx context.Context, key ThreadKey, worktreePath string) (string, error) {
	st, _, err := m.store.Get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("session get: %w", err)
	}
	if st.SessionID != "" && st.WorktreePath == worktreePath {
		return st.SessionID, nil
	}
	st.ThreadKey = key
	st.SessionID = m.newID()
	st.WorktreePath = worktreePath
	if err := m.store.UpsertSession(ctx, st); err != nil {
		return "", fmt.Errorf("session upsert: %w", err)
	}
	return st.SessionID, nil
}
