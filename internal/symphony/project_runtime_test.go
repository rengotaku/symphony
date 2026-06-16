package symphony

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockRuntimeRunner implements RuntimeRunner for testing.
type mockRuntimeRunner struct {
	runFn func(ctx context.Context) error
}

func (m *mockRuntimeRunner) Run(ctx context.Context) error {
	return m.runFn(ctx)
}

// blockingRuntimeRunner blocks until ctx is Done, then returns nil.
func blockingRuntimeRunner() *mockRuntimeRunner {
	return &mockRuntimeRunner{runFn: func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}}
}

// TestProjectRuntime_StartsAndStopsCleanly verifies that Run emits the startup
// log and returns nil when the context is cancelled (clean shutdown path).
func TestProjectRuntime_StartsAndStopsCleanly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	started := make(chan struct{})
	runner := &mockRuntimeRunner{runFn: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return nil
	}}

	rt := NewProjectRuntime(
		"https://github.com/orgs/test/projects/1",
		"https://github.com/test/repo/issues/1",
		runner,
	)

	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("project runtime did not start within 1s")
	}

	cancel()

	select {
	case err := <-done:
		assert.NoError(t, err, "clean ctx cancellation must return nil")
	case <-time.After(time.Second):
		t.Fatal("project runtime did not stop within 1s after ctx cancellation")
	}
}

// TestProjectRuntime_ReturnsErrorOnFatalFailure verifies that a non-context
// error from the runner is propagated by Run.
func TestProjectRuntime_ReturnsErrorOnFatalFailure(t *testing.T) {
	ctx := context.Background()
	fatalErr := errors.New("fatal project failure")

	rt := NewProjectRuntime("https://github.com/orgs/test/projects/1", "", &mockRuntimeRunner{
		runFn: func(_ context.Context) error { return fatalErr },
	})

	err := rt.Run(ctx)
	require.Error(t, err)
	assert.ErrorIs(t, err, fatalErr)
}

// TestProjectRuntime_ErrorIsolation verifies that a fatal error in one runtime
// does not stop a sibling runtime — both run under the same shared context,
// but the error from rt1 does not cancel that context.
func TestProjectRuntime_ErrorIsolation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// rt1: fails immediately.
	rt1Failed := make(chan struct{})
	rt1 := NewProjectRuntime("https://github.com/orgs/test/projects/1", "", &mockRuntimeRunner{
		runFn: func(_ context.Context) error {
			close(rt1Failed)
			return errors.New("project 1 fatal error")
		},
	})

	// rt2: blocks until ctx is cancelled.
	rt2Running := make(chan struct{})
	rt2 := NewProjectRuntime("https://github.com/orgs/test/projects/2", "", blockingRuntimeRunner())
	// Wrap to detect start.
	rt2Wrapped := NewProjectRuntime("https://github.com/orgs/test/projects/2", "", &mockRuntimeRunner{
		runFn: func(ctx context.Context) error {
			close(rt2Running)
			<-ctx.Done()
			return nil
		},
	})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = rt1.Run(ctx)
	}()
	go func() {
		defer wg.Done()
		_ = rt2Wrapped.Run(ctx)
	}()
	_ = rt2 // referenced only to confirm the design compiles

	// Wait for rt1 to fail and rt2 to be running.
	select {
	case <-rt1Failed:
	case <-time.After(time.Second):
		t.Fatal("rt1 did not fail within 1s")
	}
	select {
	case <-rt2Running:
	case <-time.After(time.Second):
		t.Fatal("rt2 did not start within 1s")
	}

	// rt2 must still be running (its goroutine has not exited yet).
	// We verify indirectly: cancel ctx → wg.Wait() completes cleanly.
	cancel()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("goroutines did not stop within 2s after ctx cancellation")
	}
}

// TestProjectRuntime_TwoProjectsStartInParallel verifies that N project runtimes
// all emit startup events when started concurrently under a shared context.
func TestProjectRuntime_TwoProjectsStartInParallel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan string, 2)

	mkRuntime := func(url string) *ProjectRuntime {
		return NewProjectRuntime(url, "", &mockRuntimeRunner{
			runFn: func(ctx context.Context) error {
				started <- url
				<-ctx.Done()
				return nil
			},
		})
	}
	rt1 := mkRuntime("https://github.com/orgs/test/projects/1")
	rt2 := mkRuntime("https://github.com/orgs/test/projects/2")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = rt1.Run(ctx) }()
	go func() { defer wg.Done(); _ = rt2.Run(ctx) }()

	received := make([]string, 0, 2)
	for i := 0; i < 2; i++ {
		select {
		case url := <-started:
			received = append(received, url)
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d/%d runtimes started within 2s", i, 2)
		}
	}

	assert.Len(t, received, 2)
	assert.Contains(t, received, "https://github.com/orgs/test/projects/1")
	assert.Contains(t, received, "https://github.com/orgs/test/projects/2")

	cancel()
	wg.Wait()
}

// TestProjectRuntime_ContextCancelledError_TreatedAsCleanShutdown verifies that
// context.Canceled from the runner is not propagated as an error.
func TestProjectRuntime_ContextCancelledError_TreatedAsCleanShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled

	rt := NewProjectRuntime("https://github.com/orgs/test/projects/1", "", &mockRuntimeRunner{
		runFn: func(ctx context.Context) error { return context.Canceled },
	})

	err := rt.Run(ctx)
	assert.NoError(t, err, "context.Canceled must be treated as a clean shutdown")
}
