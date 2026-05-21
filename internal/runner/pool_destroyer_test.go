package runner

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// recordingPoolDestroyer captures DestroyQAPool calls so #232's
// Discussion→Ready hook can be tested without standing up a real pool.
type recordingPoolDestroyer struct {
	mu    sync.Mutex
	calls []destroyCall
	err   error
}

type destroyCall struct {
	Owner       string
	Repo        string
	IssueNumber int
	Reason      string
}

func (r *recordingPoolDestroyer) DestroyQAPool(_ context.Context, owner, repo string, issueNumber int, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, destroyCall{Owner: owner, Repo: repo, IssueNumber: issueNumber, Reason: reason})
	return r.err
}

// TestWithPoolManager_StoresDestroyer locks in the With* opt pattern
// (mirrors WithSessionLookup etc.) — the runner must take ownership of the
// supplied destroyer and surface it on subsequent calls.
func TestWithPoolManager_StoresDestroyer(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "t"})
	require.NoError(t, err)
	d := &recordingPoolDestroyer{}
	got := r.WithPoolDestroyer(d)
	assert.Same(t, r, got, "WithPoolDestroyer must be a builder returning r")
	assert.Equal(t, d, r.poolDestroyer)
}

// TestDestroyQAPoolBeforeArchive_WiresThrough asserts the helper that the
// PhaseImpl flow calls in runner.go forwards (owner, repo, issueNumber)
// verbatim and uses the canonical "phase-transition" reason. The order
// guarantee (destroy *before* archive) is enforced by code placement in
// runner.Run; this test pins down the destroyer-call argument shape so
// the wiring can't drift silently.
func TestDestroyQAPoolBeforeArchive_WiresThrough(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "t"})
	require.NoError(t, err)
	d := &recordingPoolDestroyer{}
	r.WithPoolDestroyer(d)

	r.destroyQAPoolBestEffort(context.Background(), "owner", "repo", 7)

	require.Len(t, d.calls, 1)
	assert.Equal(t, destroyCall{
		Owner: "owner", Repo: "repo", IssueNumber: 7, Reason: "phase-transition",
	}, d.calls[0])
}

// TestDestroyQAPoolBeforeArchive_NilDestroyerIsNoop guards the
// SYMPHONY_POOL_ENABLED=false default path: when no destroyer is wired,
// the helper must be a quiet no-op (the existing legacy bwrap flow has no
// pool to destroy).
func TestDestroyQAPoolBeforeArchive_NilDestroyerIsNoop(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "t"})
	require.NoError(t, err)
	// No WithPoolDestroyer call. Must not panic, must complete.
	done := make(chan struct{})
	go func() {
		r.destroyQAPoolBestEffort(context.Background(), "owner", "repo", 7)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("destroyQAPoolBestEffort blocked with nil destroyer")
	}
}

// TestDestroyQAPoolBeforeArchive_ErrorIsBestEffort asserts that a destroyer
// error never aborts the surrounding archive. Per #232 'やってはいけないこと':
// "destroy 経路の戻り値 error で issue close 処理を abort する" — same
// best-effort posture applies to the phase-transition hook (an orphaned
// pool process is preferable to refusing to start the impl phase).
func TestDestroyQAPoolBeforeArchive_ErrorIsBestEffort(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "t"})
	require.NoError(t, err)
	d := &recordingPoolDestroyer{err: errors.New("pool gone bad")}
	r.WithPoolDestroyer(d)

	// destroyQAPoolBestEffort returns void by design; assert it completes.
	r.destroyQAPoolBestEffort(context.Background(), "owner", "repo", 7)
	require.Len(t, d.calls, 1)
}
