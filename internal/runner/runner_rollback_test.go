package runner

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/projects"
)

// stubRollbackHandler is a ReadyRollbackHandler that returns a fixed (performed, err) pair.
type stubRollbackHandler struct {
	performed bool
	err       error
	calls     int
}

func (s *stubRollbackHandler) Rollback(_ context.Context, _ string, _ int) (bool, error) {
	s.calls++
	return s.performed, s.err
}

func newTestItem() projects.Item {
	return projects.Item{
		ID:            "item1",
		NameWithOwner: "owner/repo",
		Number:        42,
		Title:         "feat: test",
	}
}

// TestRunner_handleNoMarkerRollback_GuardFired is the core Bug 2 regression test.
// When the idempotency guard fires (performed=false, err=nil), handleNoMarkerRollback
// must return true so the caller returns ErrRolledBackToBacklog.
// Before the fix, the caller fell through to the failure path (returning a
// non-ErrRolledBackToBacklog error), causing the poller to set status=Failed and
// allowing the Failed→Ready loop to accumulate Failed items indefinitely.
func TestRunner_handleNoMarkerRollback_GuardFired(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)

	handler := &stubRollbackHandler{performed: false, err: nil}
	r = r.WithReadyRollbackHandler(handler)

	got := r.handleNoMarkerRollback(context.Background(), newTestItem())

	assert.True(t, got, "guard-fired rollback must return true so caller returns ErrRolledBackToBacklog")
	assert.Equal(t, 1, handler.calls, "Rollback must be called exactly once")
}

// TestRunner_handleNoMarkerRollback_FirstRollback verifies the happy path: first
// rollback (performed=true) still returns true.
func TestRunner_handleNoMarkerRollback_FirstRollback(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)

	handler := &stubRollbackHandler{performed: true, err: nil}
	r = r.WithReadyRollbackHandler(handler)

	got := r.handleNoMarkerRollback(context.Background(), newTestItem())

	assert.True(t, got, "first rollback must return true so caller returns ErrRolledBackToBacklog")
}

// TestRunner_handleNoMarkerRollback_HandlerError verifies that a rollback handler
// error causes handleNoMarkerRollback to return false (fall through to the normal
// pre-claude failure comment path).
func TestRunner_handleNoMarkerRollback_HandlerError(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)

	handler := &stubRollbackHandler{performed: false, err: errors.New("network error")}
	r = r.WithReadyRollbackHandler(handler)

	got := r.handleNoMarkerRollback(context.Background(), newTestItem())

	assert.False(t, got, "handler error must return false (fall through to failure path)")
}

// TestRunner_handleNoMarkerRollback_NilHandler verifies that when no rollback
// handler is wired, handleNoMarkerRollback returns false.
func TestRunner_handleNoMarkerRollback_NilHandler(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)

	got := r.handleNoMarkerRollback(context.Background(), newTestItem())

	assert.False(t, got, "nil handler must return false (fall through to failure path)")
}
