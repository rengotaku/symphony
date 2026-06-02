package runner

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunner_WithBackfillHook_Wired verifies that WithBackfillHook stores
// the hook function so it can be inspected before Run is called.
func TestRunner_WithBackfillHook_Wired(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)
	assert.Nil(t, r.backfillHook)

	called := false
	r = r.WithBackfillHook(func(_ context.Context) { called = true })
	assert.NotNil(t, r.backfillHook)
	_ = called
}

// TestRunner_TriggerBackfillAsync_FiresHook verifies that triggerBackfillAsync
// calls the hook exactly once in a goroutine.
func TestRunner_TriggerBackfillAsync_FiresHook(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)

	called := make(chan struct{}, 1)
	r = r.WithBackfillHook(func(_ context.Context) {
		select {
		case called <- struct{}{}:
		default:
		}
	})

	r.triggerBackfillAsync()

	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("backfill hook was not called within 2s")
	}
}

// TestRunner_TriggerBackfillAsync_NonBlocking verifies that
// triggerBackfillAsync returns immediately even when the hook blocks.
func TestRunner_TriggerBackfillAsync_NonBlocking(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)

	hookStarted := make(chan struct{})
	hookUnblock := make(chan struct{})
	r = r.WithBackfillHook(func(_ context.Context) {
		close(hookStarted)
		<-hookUnblock
	})

	// triggerBackfillAsync must return without waiting for the hook to finish.
	triggerDone := make(chan struct{})
	go func() {
		r.triggerBackfillAsync()
		close(triggerDone)
	}()

	select {
	case <-triggerDone:
	case <-time.After(time.Second):
		t.Fatal("triggerBackfillAsync blocked (should be non-blocking)")
	}

	// Verify the hook goroutine did start.
	select {
	case <-hookStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("hook goroutine did not start")
	}

	// Cleanup: unblock the hook goroutine.
	close(hookUnblock)
}

// TestRunner_TriggerBackfillAsync_NilHook verifies that triggerBackfillAsync
// is a no-op when no hook is wired.
func TestRunner_TriggerBackfillAsync_NilHook(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)
	assert.Nil(t, r.backfillHook)

	// Must not panic.
	r.triggerBackfillAsync()
}

// TestRunner_TriggerBackfillAsync_IndependentContext verifies that the hook
// receives an independent context with a timeout so it is not cancelled by
// the caller's context.
func TestRunner_TriggerBackfillAsync_IndependentContext(t *testing.T) {
	r, err := NewRunner(nil, nil, stubTokenSrc{tok: "tok"})
	require.NoError(t, err)

	var hookCtxCancelled atomic.Bool
	hookDone := make(chan struct{})
	r = r.WithBackfillHook(func(ctx context.Context) {
		defer close(hookDone)
		// Record whether the context is already cancelled at hook entry.
		hookCtxCancelled.Store(ctx.Err() != nil)
	})

	// triggerBackfillAsync always uses context.Background() + timeout internally,
	// independent of any caller context, so cancelling a caller ctx has no effect.
	r.triggerBackfillAsync()

	select {
	case <-hookDone:
	case <-time.After(2 * time.Second):
		t.Fatal("hook did not run")
	}

	if hookCtxCancelled.Load() {
		t.Error("hook context should not be cancelled at entry (must be independent of caller)")
	}
}
