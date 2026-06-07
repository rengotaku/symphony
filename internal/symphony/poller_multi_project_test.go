package symphony

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/projects"
)

// TestMultiProject_IndependentDispatch verifies that two Pollers backed by
// separate per-project States and a shared ConcurrencyTracker can each
// independently dispatch their own Ready items when the global limit allows it.
// The "project=" label distinguishes log lines emitted by each poller.
func TestMultiProject_IndependentDispatch(t *testing.T) {
	dispatched := make(chan string, 10)
	blockCh := make(chan struct{})

	clientA := &mockClient{
		items: []projects.Item{
			{ID: "a-item1", URL: "https://github.com/owner/repo-a/issues/1", Title: "task-a"},
		},
	}
	clientB := &mockClient{
		items: []projects.Item{
			{ID: "b-item1", URL: "https://github.com/owner/repo-b/issues/2", Title: "task-b"},
		},
	}

	rA := &blockingRunner{dispatched: dispatched, blockCh: blockCh}
	rB := &blockingRunner{dispatched: dispatched, blockCh: blockCh}

	tracker := NewConcurrencyTracker()
	cfg := testConfig()
	cfg.Set("symphony.max_concurrent_runs", 3) // high enough for both

	pollerA := NewPoller(clientA, rA, NewState(), cfg).
		WithProjectLabel("https://github.com/orgs/test/projects/1").
		WithConcurrencyTracker(tracker)
	pollerB := NewPoller(clientB, rB, NewState(), cfg).
		WithProjectLabel("https://github.com/orgs/test/projects/2").
		WithConcurrencyTracker(tracker)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, pollerA.poll(ctx))
	require.NoError(t, pollerB.poll(ctx))

	// Both projects must be able to dispatch their item independently.
	var got []string
	deadline := time.After(2 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case id := <-dispatched:
			got = append(got, id)
		case <-deadline:
			t.Fatalf("timed out waiting for dispatch %d/2", i+1)
		}
	}
	assert.ElementsMatch(t, []string{"a-item1", "b-item1"}, got,
		"both projects must dispatch their Ready item independently")
	assert.Equal(t, 2, tracker.Len(), "tracker must reflect both in-flight items")

	close(blockCh)
	pollerA.wg.Wait()
	pollerB.wg.Wait()
	assert.Equal(t, 0, tracker.Len(), "tracker must reach zero after all items complete")
}

// TestMultiProject_GlobalMaxConcurrentRuns verifies that the shared
// ConcurrencyTracker enforces max_concurrent_runs across all projects:
// once the global limit is reached by one poller, a second poller cannot
// dispatch additional items even though its own per-project State is empty.
func TestMultiProject_GlobalMaxConcurrentRuns(t *testing.T) {
	dispatched := make(chan string, 10)
	blockCh := make(chan struct{})

	// pollerA has 2 Ready items; pollerB has 1 Ready item; global limit = 2.
	clientA := &mockClient{
		items: []projects.Item{
			{ID: "a-item1", URL: "https://github.com/owner/repo-a/issues/1", Title: "task-a1"},
			{ID: "a-item2", URL: "https://github.com/owner/repo-a/issues/2", Title: "task-a2"},
		},
	}
	clientB := &mockClient{
		items: []projects.Item{
			{ID: "b-item1", URL: "https://github.com/owner/repo-b/issues/3", Title: "task-b1"},
		},
	}

	rA := &blockingRunner{dispatched: dispatched, blockCh: blockCh}
	rB := &blockingRunner{dispatched: dispatched, blockCh: blockCh}

	tracker := NewConcurrencyTracker()
	cfg := testConfig()
	cfg.Set("symphony.max_concurrent_runs", 2)

	pollerA := NewPoller(clientA, rA, NewState(), cfg).
		WithProjectLabel("https://github.com/orgs/test/projects/1").
		WithConcurrencyTracker(tracker)
	pollerB := NewPoller(clientB, rB, NewState(), cfg).
		WithProjectLabel("https://github.com/orgs/test/projects/2").
		WithConcurrencyTracker(tracker)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// pollerA dispatches up to 2 items (the global limit).
	require.NoError(t, pollerA.poll(ctx))

	// Wait for both pollerA items to be in-flight before polling B.
	deadline := time.After(2 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case <-dispatched:
		case <-deadline:
			t.Fatalf("pollerA item %d did not dispatch in time", i+1)
		}
	}
	assert.Equal(t, 2, tracker.Len(), "tracker must show 2 in-flight after pollerA")

	// pollerB polls now: global limit=2 is already exhausted, so nothing dispatches.
	require.NoError(t, pollerB.poll(ctx))

	select {
	case id := <-dispatched:
		t.Fatalf("pollerB dispatched %q despite global limit=2 being exhausted", id)
	case <-time.After(200 * time.Millisecond):
		// expected: pollerB was blocked by the global ConcurrencyTracker
	}

	close(blockCh)
	pollerA.wg.Wait()
	pollerB.wg.Wait()
	assert.Equal(t, 0, tracker.Len(), "tracker must reach zero after all items complete")
}
