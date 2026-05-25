package bot

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// commandBoardTestConfig is a botTestConfig() flavored to include
// StatusCommandBoardID so the poller picks Commands items into scope. Mirrors
// the production defaults: cfg.StatusCommandBoardID is set via the env tag
// (Load()), so tests that bypass Load() must populate it explicitly.
func commandBoardTestConfig() *config.Config {
	cfg := botTestConfig()
	cfg.StatusCommandBoardID = config.StatusCommands
	return cfg
}

// TestPoller_Poll_ReturnsCommandsItems verifies that Commands-status items
// (#354) are included in Poll() results so mention dispatch can reach them.
func TestPoller_Poll_ReturnsCommandsItems(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID:             "PVTI_cmd_1",
				URL:            "https://github.com/owner/repo/issues/326",
				NameWithOwner:  "owner/repo",
				Number:         326,
				Title:          "Claude command board",
				StatusOptionID: config.StatusCommands,
			},
		},
	}
	p := NewPoller(client, commandBoardTestConfig())

	items, err := p.Poll(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "PVTI_cmd_1", items[0].ProjectItemID)
	assert.Equal(t, config.StatusCommands, items[0].StatusOptionID)
}

// TestPoller_Poll_CommandsExcludedWhenUnconfigured guards backward
// compatibility: when StatusCommandBoardID is empty (operator has not opted
// in), Commands items must NOT enter the poller scope so the GraphQL filter
// behaves exactly as it did pre-#354.
func TestPoller_Poll_CommandsExcludedWhenUnconfigured(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID: "PVTI_bl_1", URL: "https://github.com/o/r/issues/1",
				NameWithOwner: "o/r", Number: 1, StatusOptionID: config.StatusBacklog,
			},
			{
				ID: "PVTI_cmd_1", URL: "https://github.com/o/r/issues/2",
				NameWithOwner: "o/r", Number: 2, StatusOptionID: config.StatusCommands,
			},
		},
	}
	// botTestConfig() intentionally leaves StatusCommandBoardID="".
	p := NewPoller(client, botTestConfig())

	items, err := p.Poll(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1, "Commands item must be excluded when StatusCommandBoardID is empty")
	assert.Equal(t, "PVTI_bl_1", items[0].ProjectItemID)

	assert.NotContains(t, client.filterSnapshot(), config.StatusCommands,
		"Commands status must not appear in the GraphQL filter when unconfigured")
}

// TestPoller_Poll_CommandsInFilterWhenConfigured verifies that the GraphQL
// filter passed to FetchItems includes the Commands status when configured.
// This is the symptom-level fix for the silent-drop regression noted in
// the issue: without Commands in the filter, the poller fetches Project v2
// items in non-Commands statuses only and mentions on Commands threads get
// dropped at cursor advance.
func TestPoller_Poll_CommandsInFilterWhenConfigured(t *testing.T) {
	client := &fakeProjectClient{}
	p := NewPoller(client, commandBoardTestConfig())

	_, err := p.Poll(context.Background())
	require.NoError(t, err)

	assert.Contains(t, client.filterSnapshot(), config.StatusCommands,
		"Commands status must be requested at the GraphQL layer when configured")
}

// TestPoller_Tick_CommandsSkipsBacklogRocket verifies that Commands items do
// NOT trigger the BacklogRocket dispatcher — the implementation flow
// (skip-tasks marker insertion + Backlog→Ready flip) must NOT run for
// command-board issues.
func TestPoller_Tick_CommandsSkipsBacklogRocket(t *testing.T) {
	cmdItem := projects.Item{
		ID:             "PVTI_cmd_skip_bl",
		URL:            "https://github.com/owner/repo/issues/326",
		NameWithOwner:  "owner/repo",
		Number:         326,
		StatusOptionID: config.StatusCommands,
	}
	client := &fakeProjectClient{all: []projects.Item{cmdItem}}
	dispatcher := &recordingBacklogRocketDispatcher{}

	p := NewPoller(client, commandBoardTestConfig()).
		WithBacklogRocketDispatcher(dispatcher)

	require.NoError(t, p.tick(context.Background()))
	p.inFlightWg.Wait()

	assert.Empty(t, dispatcher.calls(),
		"BacklogRocket must not fire for Commands-status items")
}

// TestPoller_Tick_CommandsSkipsFirstThing verifies that Commands items do
// NOT trigger the FirstThing dispatcher — Commands threads are not
// implementation tasks and must not be sent for first-thing verification.
func TestPoller_Tick_CommandsSkipsFirstThing(t *testing.T) {
	cmdItem := projects.Item{
		ID:             "PVTI_cmd_skip_ft",
		URL:            "https://github.com/owner/repo/issues/327",
		NameWithOwner:  "owner/repo",
		Number:         327,
		StatusOptionID: config.StatusCommands,
	}
	client := &fakeProjectClient{all: []projects.Item{cmdItem}}
	dispatcher := &fakeFirstThingDispatcher{}

	p := NewPoller(client, commandBoardTestConfig()).WithFirstThingDispatcher(dispatcher)

	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, dispatcher.dispatched,
		"FirstThing must not fire for Commands-status items")
}

// TestPoller_Tick_CommandsSkipsReadyFlip verifies that Commands items do NOT
// trigger the ReadyFlip dispatcher — they are not part of the Ready flow.
func TestPoller_Tick_CommandsSkipsReadyFlip(t *testing.T) {
	cmdItem := projects.Item{
		ID:             "PVTI_cmd_skip_rf",
		URL:            "https://github.com/owner/repo/issues/350",
		NameWithOwner:  "owner/repo",
		Number:         350,
		StatusOptionID: config.StatusCommands,
	}
	client := &fakeProjectClient{all: []projects.Item{cmdItem}}
	dispatcher := &fakeReadyFlipDispatcher{}

	p := NewPoller(client, commandBoardTestConfig()).WithReadyFlipDispatcher(dispatcher)

	require.NoError(t, p.tick(context.Background()))
	p.inFlightWg.Wait()

	assert.Empty(t, dispatcher.dispatched,
		"ReadyFlip must not fire for Commands-status items")
}

// TestPoller_Tick_CommandsInCommentScope verifies the positive case: a
// Commands item's repository IS included in comment polling scope so
// @-mentions on command-board issues still reach the mention dispatcher.
// This is the central requirement of #354 — drop everything except
// mention response.
func TestPoller_Tick_CommandsInCommentScope(t *testing.T) {
	cmdItem := projects.Item{
		ID:             "PVTI_cmd_scope",
		URL:            "https://github.com/owner/repo/issues/326",
		NameWithOwner:  "owner/repo",
		Number:         326,
		Title:          "Claude command board",
		StatusOptionID: config.StatusCommands,
	}
	client := &fakeProjectClient{all: []projects.Item{cmdItem}}

	polledRepos := &captureRepoStore{}
	comments := &fakeMentionFetcher{}
	p := NewPoller(client, commandBoardTestConfig()).
		WithCommentPolling(polledRepos, comments, LogSink{})

	require.NoError(t, p.tick(context.Background()))

	assert.True(t, polledRepos.wasQueried("owner/repo"),
		"Commands item's repo must appear in comment polling scope")
}

// TestQuotaModeFromStatus_Commands verifies that the Commands status maps
// to QuotaModeQA. Without this, the dispatcher's quotaModeFromStatus call
// hard-errors on every Commands-thread mention and the user sees a
// `status resolve` fallback comment instead of an answer.
func TestQuotaModeFromStatus_Commands(t *testing.T) {
	mode, err := quotaModeFromStatus(config.StatusCommands)
	require.NoError(t, err)
	assert.Equal(t, QuotaModeQA, mode,
		"Commands status must map to QuotaModeQA (Q&A bucket, not IssueOps)")
}

// TestAllConfiguredStatusIDs_IncludesCommands verifies that the DB-poller
// scope (used by tickCommentPolling / itemsForTick) includes the Commands
// status when configured.
func TestAllConfiguredStatusIDs_IncludesCommands(t *testing.T) {
	p := NewPoller(&fakeProjectClient{}, commandBoardTestConfig())
	assert.Contains(t, p.allConfiguredStatusIDs(), config.StatusCommands)
}

// TestAllConfiguredStatusIDs_ExcludesCommandsWhenEmpty verifies backward
// compatibility: when StatusCommandBoardID is empty, the Commands ID is
// pruned by nonEmpty() and does not bloat the SQL IN-clause.
func TestAllConfiguredStatusIDs_ExcludesCommandsWhenEmpty(t *testing.T) {
	p := NewPoller(&fakeProjectClient{}, botTestConfig())
	assert.NotContains(t, p.allConfiguredStatusIDs(), config.StatusCommands)
}
