package symphony

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// mockClient implements ProjectClient for testing.
type mockClient struct {
	items         []projects.Item
	updateHistory []updateCall
	fetchErr      error
	updateErr     error
}

type updateCall struct {
	itemID   string
	optionID string
}

func (m *mockClient) FetchItems(_ context.Context, _ string, _ ...string) ([]projects.Item, error) {
	return m.items, m.fetchErr
}

func (m *mockClient) UpdateStatus(_ context.Context, _, itemID, _, optionID string) error {
	m.updateHistory = append(m.updateHistory, updateCall{itemID: itemID, optionID: optionID})
	return m.updateErr
}

// mockRunner records Run calls.
type mockRunner struct {
	called []string
	err    error
}

func (r *mockRunner) Run(_ context.Context, item projects.Item) error {
	r.called = append(r.called, item.ID)
	return r.err
}

func testConfig() *config.Config {
	return &config.Config{
		GHClassicToken: "test",
		PollInterval:   100 * time.Millisecond,
		ProjectID:      "proj-id",
		StatusFieldID:  "field-id",
	}
}

func TestOnce_DryRun_ListsItems(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "Fix bug"},
			{ID: "item2", URL: "https://github.com/owner2/repo2/issues/2", Title: "Add feature"},
		},
	}
	runner := &mockRunner{}

	items, err := Once(context.Background(), client, testConfig(), runner, true)

	require.NoError(t, err)
	assert.Len(t, items, 2)
	assert.Empty(t, client.updateHistory, "dry-run must not update status")
	assert.Empty(t, runner.called, "dry-run must not invoke runner")
}

func TestOnce_ProcessesFirstItem(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "Fix bug"},
		},
	}
	runner := &mockRunner{}

	items, err := Once(context.Background(), client, testConfig(), runner, false)

	require.NoError(t, err)
	assert.Len(t, items, 1)
	require.Len(t, client.updateHistory, 2)
	assert.Equal(t, config.StatusInProgress, client.updateHistory[0].optionID)
	assert.Equal(t, config.StatusInReview, client.updateHistory[1].optionID)
	assert.Equal(t, []string{"item1"}, runner.called)
}

func TestOnce_NoItems(t *testing.T) {
	client := &mockClient{items: []projects.Item{}}
	runner := &mockRunner{}

	items, err := Once(context.Background(), client, testConfig(), runner, false)

	require.NoError(t, err)
	assert.Empty(t, items)
	assert.Empty(t, client.updateHistory)
}

func TestOnce_RunnerFailure_SetsStatusFailed(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "Broken task"},
		},
	}
	runner := &mockRunner{err: errors.New("claude crashed")}

	_, err := Once(context.Background(), client, testConfig(), runner, false)

	assert.Error(t, err)
	require.Len(t, client.updateHistory, 2)
	assert.Equal(t, config.StatusInProgress, client.updateHistory[0].optionID)
	assert.Equal(t, config.StatusFailed, client.updateHistory[1].optionID)
}

// TestPoller_MultiRepoItems verifies that items from multiple repos are handled correctly.
func TestPoller_MultiRepoItems(t *testing.T) {
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo-a/issues/10", NameWithOwner: "owner/repo-a", Number: 10, Title: "task-a"},
			{ID: "item2", URL: "https://github.com/owner/repo-b/issues/20", NameWithOwner: "owner/repo-b", Number: 20, Title: "task-b"},
		},
	}
	runner := &mockRunner{}

	items, err := Once(context.Background(), client, testConfig(), runner, true)

	require.NoError(t, err)
	assert.Len(t, items, 2)

	urls := make([]string, len(items))
	for i, it := range items {
		urls[i] = it.URL
	}
	assert.Contains(t, urls, "https://github.com/owner/repo-a/issues/10")
	assert.Contains(t, urls, "https://github.com/owner/repo-b/issues/20")
}

func TestPoller_MaxConcurrency(t *testing.T) {
	dispatched := make(chan string, 10)
	client := &mockClient{
		items: []projects.Item{
			{ID: "item1", URL: "https://github.com/owner/repo/issues/1", Title: "task-1"},
			{ID: "item2", URL: "https://github.com/owner/repo/issues/2", Title: "task-2"},
		},
	}

	blockCh := make(chan struct{})
	runner := &blockingRunner{dispatched: dispatched, blockCh: blockCh}
	state := NewState()
	cfg := testConfig()
	poller := NewPoller(client, runner, state, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() { _ = poller.Run(ctx) }()

	select {
	case id := <-dispatched:
		assert.Equal(t, "item1", id)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for item dispatch")
	}

	// Second item must NOT be dispatched while the first is still running.
	select {
	case id := <-dispatched:
		t.Fatalf("second item %s dispatched while first still running", id)
	case <-time.After(200 * time.Millisecond):
		// expected: no dispatch
	}

	close(blockCh)
}

type blockingRunner struct {
	dispatched chan<- string
	blockCh    <-chan struct{}
}

func (r *blockingRunner) Run(_ context.Context, item projects.Item) error {
	r.dispatched <- item.ID
	<-r.blockCh
	return nil
}
