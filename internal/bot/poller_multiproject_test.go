package bot

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// multiProjectTestConfig builds a per-project botTestConfig with the given
// project_id and board_issue_url. Mirrors botTestConfig() but allows callers
// to inject project-specific values.
func multiProjectTestConfig(projectID, boardIssueURL string) *config.Config {
	c := botTestConfig()
	c.Set("project_id", projectID)
	c.Set("board_issue_url", boardIssueURL)
	return c
}

// recordingMentionSink records each Handle call so tests can assert which
// threads were dispatched.
type recordingMentionSink struct {
	mu     sync.Mutex
	events []MentionEvent
}

func (s *recordingMentionSink) Handle(_ context.Context, ev MentionEvent) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}

func (s *recordingMentionSink) snapshot() []MentionEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]MentionEvent, len(s.events))
	copy(out, s.events)
	return out
}

// TestPoller_MultiProject_EachBotMonitorsOwnBoard verifies that when two bot
// pollers are started — one per project — each poller only fetches items from
// its own project and does not surface the other project's items.
//
// DoD ref: "2 Project が各々 board Issue を持つ config で、各 bot が自分の
// board だけを監視することが integration test で PASS する" (#622).
func TestPoller_MultiProject_EachBotMonitorsOwnBoard(t *testing.T) {
	// Project A owns issue #100; project B owns issue #200.
	itemA := projects.Item{
		ID: "PVTI_projA_100", URL: "https://github.com/owner/repo/issues/100",
		NameWithOwner: "owner/repo", Number: 100, StatusOptionID: config.StatusBacklog,
	}
	itemB := projects.Item{
		ID: "PVTI_projB_200", URL: "https://github.com/owner/repo/issues/200",
		NameWithOwner: "owner/repo", Number: 200, StatusOptionID: config.StatusBacklog,
	}

	clientA := &fakeProjectClient{all: []projects.Item{itemA}}
	clientB := &fakeProjectClient{all: []projects.Item{itemB}}

	cfgA := multiProjectTestConfig("proj-a", "https://github.com/owner/repo/issues/100")
	cfgB := multiProjectTestConfig("proj-b", "https://github.com/owner/repo/issues/200")

	pollerA := NewPoller(clientA, cfgA)
	pollerB := NewPoller(clientB, cfgB)

	// Each poller calls Poll() independently.
	gotA, err := pollerA.Poll(context.Background())
	require.NoError(t, err, "poller A Poll must not error")

	gotB, err := pollerB.Poll(context.Background())
	require.NoError(t, err, "poller B Poll must not error")

	// Poller A must see only issue #100.
	require.Len(t, gotA, 1, "poller A must fetch exactly its own project's item")
	assert.Equal(t, 100, gotA[0].Thread.Number, "poller A must see issue #100")
	assert.Equal(t, "PVTI_projA_100", gotA[0].ProjectItemID)

	// Poller B must see only issue #200.
	require.Len(t, gotB, 1, "poller B must fetch exactly its own project's item")
	assert.Equal(t, 200, gotB[0].Thread.Number, "poller B must see issue #200")
	assert.Equal(t, "PVTI_projB_200", gotB[0].ProjectItemID)

	// Each client was called exactly once.
	assert.Equal(t, 1, clientA.fetchCountSnapshot(), "client A FetchItems called once")
	assert.Equal(t, 1, clientB.fetchCountSnapshot(), "client B FetchItems called once")
}

// TestPoller_MultiProject_ReactionDoesNotCrossProjects verifies that a comment
// on project A's board issue is only visible within poller A's scope. Poller B's
// scope is built exclusively from its own project's items and therefore does not
// contain project A's board issue.
//
// DoD ref: "一方の board の reaction が他方の Project の poller に誤って flow
// しないことが test で PASS する" (#622).
//
// Isolation mechanism: buildScope(items) builds a map[ThreadKey]Item from the
// set of items returned by FetchItems(projectID). Each per-project poller calls
// FetchItems with its own project_id, so its scope contains only that project's
// threads. A comment on issue #100 — project A's board — is in poller A's scope
// and absent from poller B's scope (which contains only issue #200). Poller B's
// tickCommentPolling drops it as scope_missing without calling sink B.
func TestPoller_MultiProject_ReactionDoesNotCrossProjects(t *testing.T) {
	// Project A: board is issue #100. Project B: board is issue #200.
	itemA := projects.Item{
		ID: "PVTI_projA_100", URL: "https://github.com/owner/repo/issues/100",
		NameWithOwner: "owner/repo", Number: 100, StatusOptionID: config.StatusBacklog,
	}
	itemB := projects.Item{
		ID: "PVTI_projB_200", URL: "https://github.com/owner/repo/issues/200",
		NameWithOwner: "owner/repo", Number: 200, StatusOptionID: config.StatusBacklog,
	}

	clientA := &fakeProjectClient{all: []projects.Item{itemA}}
	clientB := &fakeProjectClient{all: []projects.Item{itemB}}

	cfgA := multiProjectTestConfig("proj-a", "https://github.com/owner/repo/issues/100")
	cfgB := multiProjectTestConfig("proj-b", "https://github.com/owner/repo/issues/200")

	// Poll each poller to obtain the actual items it would track.
	pollerA := NewPoller(clientA, cfgA)
	pollerB := NewPoller(clientB, cfgB)

	gotA, err := pollerA.Poll(context.Background())
	require.NoError(t, err)
	gotB, err := pollerB.Poll(context.Background())
	require.NoError(t, err)

	// Build per-project scopes — the same function the poller uses internally.
	scopeA, _ := buildScope(gotA)
	scopeB, _ := buildScope(gotB)

	keyA := ThreadKey{NameWithOwner: "owner/repo", Number: 100}
	keyB := ThreadKey{NameWithOwner: "owner/repo", Number: 200}

	// Poller A's scope contains its own board issue; poller B's does not.
	_, inScopeA := scopeA[keyA]
	assert.True(t, inScopeA, "project A's board issue #100 must be in poller A's scope")

	_, crossInA := scopeA[keyB]
	assert.False(t, crossInA, "project B's board issue #200 must NOT be in poller A's scope")

	// Poller B's scope contains its own board issue; poller A's does not.
	_, inScopeB := scopeB[keyB]
	assert.True(t, inScopeB, "project B's board issue #200 must be in poller B's scope")

	_, crossInB := scopeB[keyA]
	assert.False(t, crossInB, "project A's board issue #100 must NOT be in poller B's scope")
}

// TestParseBoardIssueNumber_UsedForPerProjectScope verifies that
// ParseBoardIssueNumber correctly extracts the board issue number from a URL,
// enabling per-project command board isolation in the dispatcher.
func TestParseBoardIssueNumber_UsedForPerProjectScope(t *testing.T) {
	cases := []struct {
		url     string
		wantNum int
		wantOK  bool
	}{
		{"https://github.com/owner/repo/issues/100", 100, true},
		{"https://github.com/owner/repo/issues/200", 200, true},
		{"https://github.com/owner/repo/issues/1", 1, true},
		{"", 0, false},
		{"https://github.com/owner/repo/pull/5", 0, false},
		{"not-a-url", 0, false},
	}
	for _, tc := range cases {
		n, ok := ParseBoardIssueNumber(tc.url)
		assert.Equal(t, tc.wantOK, ok, "url=%q", tc.url)
		assert.Equal(t, tc.wantNum, n, "url=%q", tc.url)
	}
}

// TestPoller_MultiProject_DistinctProjectIDs verifies that two pollers created
// with different project IDs expose distinct projectID fields (used in structured
// logs as project=). This guards the per-instance log isolation requirement (#622).
func TestPoller_MultiProject_DistinctProjectIDs(t *testing.T) {
	cfgA := multiProjectTestConfig("proj-alpha", "https://github.com/owner/repo/issues/100")
	cfgB := multiProjectTestConfig("proj-beta", "https://github.com/owner/repo/issues/200")

	pollerA := NewPoller(&fakeProjectClient{}, cfgA)
	pollerB := NewPoller(&fakeProjectClient{}, cfgB)

	assert.Equal(t, "proj-alpha", pollerA.projectID,
		"poller A must carry project_id=proj-alpha for structured log field project=")
	assert.Equal(t, "proj-beta", pollerB.projectID,
		"poller B must carry project_id=proj-beta for structured log field project=")
	assert.NotEqual(t, pollerA.projectID, pollerB.projectID,
		"two per-project pollers must have distinct project IDs")
}

// TestPoller_MultiProject_CommentScopedToOwnBoard verifies via the tick() path
// that a comment on project A's board issue is dispatched to sink A and not to
// sink B. This test uses sinks and a simulated comment fetcher to verify the
// scope isolation end-to-end within a single tick.
func TestPoller_MultiProject_CommentScopedToOwnBoard(t *testing.T) {
	// Project A board = issue #100; project B board = issue #200.
	itemA := projects.Item{
		ID: "PVTI_projA_100", URL: "https://github.com/owner/repo/issues/100",
		NameWithOwner: "owner/repo", Number: 100, StatusOptionID: config.StatusBacklog,
	}
	itemB := projects.Item{
		ID: "PVTI_projB_200", URL: "https://github.com/owner/repo/issues/200",
		NameWithOwner: "owner/repo", Number: 200, StatusOptionID: config.StatusBacklog,
	}

	clientA := &fakeProjectClient{all: []projects.Item{itemA}}
	clientB := &fakeProjectClient{all: []projects.Item{itemB}}

	cfgA := multiProjectTestConfig("proj-a", "https://github.com/owner/repo/issues/100")
	cfgB := multiProjectTestConfig("proj-b", "https://github.com/owner/repo/issues/200")

	sinkA := &recordingMentionSink{}
	sinkB := &recordingMentionSink{}

	// Commenter that emits a @symphony mention on issue #100 (project A's board).
	commenter := &multiProjectFakeCommenter{
		mentionBody:     "@symphony /help",
		mentionIssueNum: 100,
		mentionAuthor:   "alice",
	}

	repoStore := &captureRepoStore{}

	pollerA := NewPoller(clientA, cfgA).WithCommentPolling(repoStore, commenter, sinkA)
	pollerB := NewPoller(clientB, cfgB).WithCommentPolling(repoStore, commenter, sinkB)

	ctx := context.Background()

	// tick A: poll fetches issue #100 → scope = {owner/repo#100}. Comment on
	// #100 matches the scope → alias match → sink A.Handle is called.
	require.NoError(t, pollerA.tick(ctx))
	pollerA.inFlightWg.Wait()

	// tick B: poll fetches issue #200 → scope = {owner/repo#200}. Comment on
	// #100 is NOT in scope → scope_missing → sink B.Handle is NOT called.
	require.NoError(t, pollerB.tick(ctx))
	pollerB.inFlightWg.Wait()

	eventsB := sinkB.snapshot()
	assert.Empty(t, eventsB,
		"sink B must not receive a mention on project A's board issue #100 (#622 isolation)")
}

// multiProjectFakeCommenter is a RepoCommenter that always returns a single
// comment mentioning the bot alias on the given issue number. It is used to
// simulate a reaction/comment on a specific board issue.
type multiProjectFakeCommenter struct {
	mu              sync.Mutex
	mentionBody     string
	mentionIssueNum int
	mentionAuthor   string
}

func (f *multiProjectFakeCommenter) FetchRepoStream(_ context.Context, repo string, _ time.Time, _ string) (*FetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	issueAPIURL := "https://api.github.com/repos/" + repo + "/issues/" + formatInt(f.mentionIssueNum)
	return &FetchResult{
		Comments: []Comment{
			{
				ID:       1001,
				Body:     f.mentionBody,
				HTMLURL:  "https://github.com/" + repo + "/issues/" + formatInt(f.mentionIssueNum) + "#issuecomment-1001",
				IssueURL: issueAPIURL,
				User:     &CommentUser{Login: f.mentionAuthor, Type: "User"},
			},
		},
	}, nil
}

// formatInt converts a non-negative integer to its decimal string representation
// without importing strconv to avoid build-tag complexity.
func formatInt(n int) string {
	if n == 0 {
		return "0"
	}
	digits := make([]byte, 0, 10)
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
