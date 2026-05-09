package bot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// fakeProjectClient is a hand-rolled stub for ProjectClient. It records the
// optionIDs the poller asked for and returns whatever items the test set up,
// pre-filtered the same way the real GraphQL layer would (so tests describe
// the *backend* state, not the post-filter state).
//
// The mutex + polled channel let async tests (Start) observe the very first
// FetchItems call without busy-waiting on a racy slice field.
type fakeProjectClient struct {
	mu         sync.Mutex
	all        []projects.Item
	lastFilter []string
	polled     chan struct{}
	err        error
}

func (f *fakeProjectClient) FetchItems(_ context.Context, _ string, filterOptionIDs ...string) ([]projects.Item, error) {
	f.mu.Lock()
	f.lastFilter = append([]string(nil), filterOptionIDs...)
	if f.polled != nil {
		select {
		case <-f.polled:
		default:
			close(f.polled)
		}
	}
	if f.err != nil {
		err := f.err
		f.mu.Unlock()
		return nil, err
	}
	all := f.all
	f.mu.Unlock()

	if len(filterOptionIDs) == 0 {
		return all, nil
	}
	allow := make(map[string]bool, len(filterOptionIDs))
	for _, id := range filterOptionIDs {
		allow[id] = true
	}
	out := make([]projects.Item, 0, len(all))
	for _, it := range all {
		if allow[it.StatusOptionID] {
			out = append(out, it)
		}
	}
	return out, nil
}

func (f *fakeProjectClient) filterSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.lastFilter...)
}

func (f *fakeProjectClient) filterIsNil() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastFilter == nil
}

func botTestConfig() *config.Config {
	return &config.Config{
		ProjectID:         "proj-id",
		BotEnabled:        true,
		BotPollInterval:   100 * time.Millisecond,
		BotMentionAliases: []string{"@symphony"},
		// BotEngagementLabel intentionally empty here: legacy tests in this
		// file pre-date #29's opt-in filter and expect every project item to
		// flow through. Tests exercising the filter set it explicitly.
	}
}

func TestPoller_Poll_ReturnsBacklogItems(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID:             "PVTI_backlog",
				URL:            "https://github.com/owner/repo/issues/1",
				NameWithOwner:  "owner/repo",
				Number:         1,
				Title:          "backlog item",
				StatusOptionID: config.StatusBacklog,
			},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "PVTI_backlog", items[0].ProjectItemID)
	assert.Equal(t, ThreadKey{NameWithOwner: "owner/repo", Number: 1}, items[0].Thread)
	assert.Equal(t, "owner/repo#1", items[0].Thread.String())
	assert.Equal(t, config.StatusBacklog, items[0].StatusOptionID)
}

func TestPoller_Poll_ReturnsInReviewItems(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID:             "PVTI_review",
				URL:            "https://github.com/owner/repo/pull/9",
				NameWithOwner:  "owner/repo",
				Number:         9,
				Title:          "in-review PR",
				StatusOptionID: config.StatusInReview,
			},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "PVTI_review", items[0].ProjectItemID)
	assert.Equal(t, ThreadKey{NameWithOwner: "owner/repo", Number: 9}, items[0].Thread)
}

// TestPoller_Poll_ExcludesOtherStatuses verifies that statuses outside of
// {Backlog, In Review} are filtered at the GraphQL layer (i.e. the poller
// requests only those option IDs) per parent #12 Decision Log #2.
func TestPoller_Poll_ExcludesOtherStatuses(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "a", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
			{ID: "b", URL: "https://github.com/o/r/issues/2", NameWithOwner: "o/r", Number: 2, StatusOptionID: config.StatusReady},
			{ID: "c", URL: "https://github.com/o/r/issues/3", NameWithOwner: "o/r", Number: 3, StatusOptionID: config.StatusInProgress},
			{ID: "d", URL: "https://github.com/o/r/issues/4", NameWithOwner: "o/r", Number: 4, StatusOptionID: config.StatusInReview},
			{ID: "e", URL: "https://github.com/o/r/issues/5", NameWithOwner: "o/r", Number: 5, StatusOptionID: config.StatusDone},
			{ID: "f", URL: "https://github.com/o/r/issues/6", NameWithOwner: "o/r", Number: 6, StatusOptionID: config.StatusFailed},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	gotIDs := make([]string, len(items))
	for i, it := range items {
		gotIDs[i] = it.ProjectItemID
	}
	assert.ElementsMatch(t, []string{"a", "d"}, gotIDs, "only Backlog and In Review must be returned")

	// Defensive: the poller is also expected to *request* Backlog and In
	// Review at the GraphQL layer rather than rely on post-filtering. This
	// keeps payload size sane even on busy projects.
	assert.ElementsMatch(t, []string{config.StatusBacklog, config.StatusInReview}, client.filterSnapshot())
}

// TestPoller_Poll_SkipsItemsMissingThread defends in depth: the GraphQL
// layer should already drop DraftIssues, but Poll must not crash if a row
// somehow lacks NameWithOwner / Number.
func TestPoller_Poll_SkipsItemsMissingThread(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "valid", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
			{ID: "no-repo", URL: "", NameWithOwner: "", Number: 0, StatusOptionID: config.StatusBacklog},
			{ID: "no-number", URL: "https://github.com/o/r/issues/0", NameWithOwner: "o/r", Number: 0, StatusOptionID: config.StatusInReview},
		},
	}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "valid", items[0].ProjectItemID)
}

// TestPoller_Poll_FiltersByEngagementLabel verifies #29's opt-in rule:
// items inside the project scope but without the configured label are
// dropped before reaching the dispatcher.
func TestPoller_Poll_FiltersByEngagementLabel(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "labeled", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog, Labels: []string{"symphony", "bug"}},
			{ID: "no-label", URL: "https://github.com/o/r/issues/2", NameWithOwner: "o/r", Number: 2, StatusOptionID: config.StatusBacklog, Labels: []string{"bug"}},
			{ID: "wrong-label", URL: "https://github.com/o/r/issues/3", NameWithOwner: "o/r", Number: 3, StatusOptionID: config.StatusInReview, Labels: []string{"chore"}},
			{ID: "no-labels-empty", URL: "https://github.com/o/r/issues/4", NameWithOwner: "o/r", Number: 4, StatusOptionID: config.StatusBacklog, Labels: nil},
			{ID: "labeled-review", URL: "https://github.com/o/r/issues/5", NameWithOwner: "o/r", Number: 5, StatusOptionID: config.StatusInReview, Labels: []string{"symphony"}},
		},
	}
	cfg := botTestConfig()
	cfg.BotEngagementLabel = "symphony"

	p := NewPoller(client, cfg)
	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	gotIDs := make([]string, len(items))
	for i, it := range items {
		gotIDs[i] = it.ProjectItemID
	}
	assert.ElementsMatch(t, []string{"labeled", "labeled-review"}, gotIDs,
		"only items carrying the engagement label must pass through")
}

// TestPoller_Poll_NoLabelConfigured_ReturnsAll: when EngagementLabel is empty,
// the filter is disabled — older deployments must keep working.
func TestPoller_Poll_NoLabelConfigured_ReturnsAll(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "a", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog, Labels: nil},
			{ID: "b", URL: "https://github.com/o/r/issues/2", NameWithOwner: "o/r", Number: 2, StatusOptionID: config.StatusInReview, Labels: []string{"foo"}},
		},
	}
	cfg := botTestConfig()
	cfg.BotEngagementLabel = ""

	p := NewPoller(client, cfg)
	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	assert.Len(t, items, 2)
}

// TestPoller_Poll_LabelChange verifies that changing the configured label
// changes which items pass through, with no other code change required.
func TestPoller_Poll_LabelChange(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "x", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog, Labels: []string{"symphony"}},
			{ID: "y", URL: "https://github.com/o/r/issues/2", NameWithOwner: "o/r", Number: 2, StatusOptionID: config.StatusBacklog, Labels: []string{"ai-on"}},
		},
	}
	cfg := botTestConfig()
	cfg.BotEngagementLabel = "ai-on"

	p := NewPoller(client, cfg)
	items, err := p.Poll(context.Background())

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "y", items[0].ProjectItemID)
}

func TestPoller_Poll_PropagatesFetchError(t *testing.T) {
	want := errors.New("graphql boom")
	client := &fakeProjectClient{err: want}
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())

	assert.Nil(t, items)
	require.Error(t, err)
	assert.ErrorIs(t, err, want)
}

// TestStart_DisabledDoesNotPoll verifies that with cfg.BotEnabled=false the
// daemon-side helper does not start a poller and reports "not started".
// This is the runtime gate referenced by parent #12 ("default off").
func TestStart_DisabledDoesNotPoll(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "a", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
		},
	}
	cfg := botTestConfig()
	cfg.BotEnabled = false

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started, _ := Start(ctx, client, cfg)

	assert.False(t, started, "Start must report not-started when BotEnabled=false")
	// Give any (incorrectly) launched goroutine a moment to call FetchItems
	// so we can detect it; without a sleep this test would always pass even
	// if the gate broke.
	time.Sleep(50 * time.Millisecond)
	assert.True(t, client.filterIsNil(), "FetchItems must not be called when bot is disabled")
}

// TestStart_EnabledRunsPoll verifies that with cfg.BotEnabled=true Start
// returns true and the poller invokes the project client at least once.
func TestStart_EnabledRunsPoll(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{ID: "a", URL: "https://github.com/o/r/issues/1", NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog},
		},
		polled: make(chan struct{}),
	}
	cfg := botTestConfig()
	cfg.BotPollInterval = time.Hour // only the immediate startup poll matters

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started, done := Start(ctx, client, cfg)
	require.True(t, started)

	select {
	case <-client.polled:
	case <-time.After(2 * time.Second):
		t.Fatal("bot poller did not call FetchItems on startup")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("bot poller did not exit on cancel")
	}

	assert.ElementsMatch(t,
		[]string{config.StatusBacklog, config.StatusInReview},
		client.filterSnapshot(),
		"FetchItems must be called with the bot's status filter",
	)
}
