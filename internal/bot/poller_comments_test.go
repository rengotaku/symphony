package bot

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// fakeRepoCommenter records FetchRepoStream invocations and returns canned
// results keyed by repo. Tests queue per-repo result lists; an exhausted
// queue returns an empty 304-like response so accidental over-polling does
// not crash tests.
type fakeRepoCommenter struct {
	mu      sync.Mutex
	results map[string][]FetchResult
	calls   []fakeRepoFetchCall
}

type fakeRepoFetchCall struct {
	Repo  string
	Since time.Time
	ETag  string
}

func newFakeRepoCommenter() *fakeRepoCommenter {
	return &fakeRepoCommenter{results: map[string][]FetchResult{}}
}

func (f *fakeRepoCommenter) queue(repo string, r FetchResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[repo] = append(f.results[repo], r)
}

func (f *fakeRepoCommenter) FetchRepoStream(_ context.Context, repo string, since time.Time, etag string) (*FetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeRepoFetchCall{Repo: repo, Since: since, ETag: etag})
	rs := f.results[repo]
	if len(rs) == 0 {
		return &FetchResult{NotModified: true}, nil
	}
	r := rs[0]
	f.results[repo] = rs[1:]
	return &r, nil
}

func (f *fakeRepoCommenter) callsSnapshot() []fakeRepoFetchCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeRepoFetchCall, len(f.calls))
	copy(out, f.calls)
	return out
}

// memRepoStore is a process-local stand-in for the SQLite-backed RepoStore.
// Using a plain map keeps the focus on the poll/upsert/skip logic in
// poller.go.
type memRepoStore struct {
	mu      sync.Mutex
	rows    map[string]RepoCursor
	upserts []RepoCursor
}

func newMemRepoStore() *memRepoStore {
	return &memRepoStore{rows: map[string]RepoCursor{}}
}

func (s *memRepoStore) Get(_ context.Context, repo string) (RepoCursor, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.rows[repo]
	if !ok {
		return RepoCursor{Repo: repo}, false, nil
	}
	return c, true, nil
}

func (s *memRepoStore) Upsert(_ context.Context, c RepoCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[c.Repo] = c
	s.upserts = append(s.upserts, c)
	return nil
}

type captureSink struct {
	mu     sync.Mutex
	events []MentionEvent
}

func (s *captureSink) Handle(_ context.Context, ev MentionEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return nil
}

func (s *captureSink) snapshot() []MentionEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]MentionEvent, len(s.events))
	copy(out, s.events)
	return out
}

func botProjectClient(items ...projects.Item) *fakeProjectClient {
	return &fakeProjectClient{all: items}
}

func backlogItem(thread ThreadKey) projects.Item {
	return projects.Item{
		ID:             "PVTI_" + thread.String(),
		URL:            "https://github.com/" + thread.NameWithOwner + "/issues/" + strconv.Itoa(thread.Number),
		Title:          "issue " + strconv.Itoa(thread.Number),
		NameWithOwner:  thread.NameWithOwner,
		Number:         thread.Number,
		StatusOptionID: config.StatusBacklog,
	}
}

func issueAPIURL(thread ThreadKey) string {
	return "https://api.github.com/repos/" + thread.NameWithOwner + "/issues/" + strconv.Itoa(thread.Number)
}

// TestPoller_RepoStream_FirstPollSeedsCursor verifies that when a repo has
// no prior cursor row, the poller calls FetchRepoStream with `since == now`
// (not the zero time, which would re-fetch all history) and writes the
// cursor row even though no events were emitted.
func TestPoller_RepoStream_FirstPollSeedsCursor(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pc := botProjectClient(backlogItem(thread))
	repos := newMemRepoStore()
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{StatusCode: 200, NewETag: `W/"e1"`})
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	calls := commenter.callsSnapshot()
	require.Len(t, calls, 1)
	assert.Equal(t, "owner/repo", calls[0].Repo)
	assert.False(t, calls[0].Since.IsZero(), "first poll must seed since to a non-zero timestamp")
	assert.Equal(t, "", calls[0].ETag, "first poll has no ETag yet")

	c, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, c.LastPolledAt.IsZero(), "cursor must be written even when no comments arrived")
	assert.Equal(t, `W/"e1"`, c.LastETag)
	assert.Empty(t, sink.snapshot())
}

// TestPoller_RepoStream_EmitsMentionAndAdvancesCursor verifies the happy
// path: a 200 with one mention comment fires the sink, enriches with item
// metadata, and advances last_seen_comment_id past every fetched comment.
func TestPoller_RepoStream_EmitsMentionAndAdvancesCursor(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	pc := botProjectClient(backlogItem(thread))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
		LastETag:     `W/"prev"`,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e2"`,
		Comments: []Comment{
			{
				ID:        200,
				Body:      "@symphony\nping",
				IssueURL:  issueAPIURL(thread),
				HTMLURL:   "https://github.com/owner/repo/issues/9#issuecomment-200",
				CreatedAt: time.Now(),
				User:      &CommentUser{Login: "alice"},
			},
			{
				ID:       201,
				Body:     "no mention",
				IssueURL: issueAPIURL(thread),
				User:     &CommentUser{Login: "bob"},
			},
		},
	})
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, int64(200), events[0].CommentID)
	assert.Equal(t, "alice", events[0].AuthorLogin)
	assert.Equal(t, thread, events[0].Thread)
	assert.Equal(t, "issue 9", events[0].IssueTitle, "MentionEvent must carry item.Title")
	assert.Equal(t, config.StatusBacklog, events[0].ItemStatusOptionID)
	assert.Equal(t, "PVTI_owner/repo#9", events[0].ProjectItemID)

	c, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(201), c.LastSeenCommentID, "cursor must advance to the highest fetched comment id, not just the matching one")
	assert.Equal(t, `W/"e2"`, c.LastETag)
}

// TestPoller_RepoStream_DropsOutOfScopeComments verifies that comments on
// issues whose Status is NOT Backlog/In Review are silently skipped, even
// when they mention the bot. This is the in-scope guard for #31's repo-
// stream architecture: the stream returns *every* repo issue, so the
// poller must filter by ThreadKey membership in the Project items map.
func TestPoller_RepoStream_DropsOutOfScopeComments(t *testing.T) {
	inScope := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	outOfScope := ThreadKey{NameWithOwner: "owner/repo", Number: 99}
	pc := botProjectClient(backlogItem(inScope)) // only #1 in Backlog/In Review
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
		LastETag:     `W/"prev"`,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e3"`,
		Comments: []Comment{
			{ID: 300, Body: "@symphony\nin scope", IssueURL: issueAPIURL(inScope), User: &CommentUser{Login: "alice"}},
			{ID: 301, Body: "@symphony\nout of scope", IssueURL: issueAPIURL(outOfScope), User: &CommentUser{Login: "alice"}},
		},
	})
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1, "only the in-scope thread comment must dispatch")
	assert.Equal(t, int64(300), events[0].CommentID)

	c, _, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	assert.Equal(t, int64(301), c.LastSeenCommentID, "cursor watermark must include out-of-scope comments so they are not re-evaluated next tick")
}

// TestPoller_RepoStream_LogsScopeMissingWarn verifies #270: when a bot
// mention on an Issue is dropped because the parent Issue is not in scope
// (typically a GraphQL eventual-consistency hiccup), the poller emits a
// WarnContext log with comment_id, issue_number, and the cursor watermark
// at the time of the drop so operators can grep for lost mentions.
func TestPoller_RepoStream_LogsScopeMissingWarn(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	origDefault := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(origDefault) })

	inScope := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	outOfScope := ThreadKey{NameWithOwner: "owner/repo", Number: 99}
	pc := botProjectClient(backlogItem(inScope))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo",
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastETag:          `W/"prev"`,
		LastSeenCommentID: 100,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e3"`,
		Comments: []Comment{
			{
				ID:       301,
				Body:     "@symphony\nlost mention",
				IssueURL: issueAPIURL(outOfScope),
				HTMLURL:  "https://github.com/owner/repo/issues/99#issuecomment-301",
				User:     &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	require.Empty(t, sink.snapshot(), "out-of-scope mention must not dispatch")

	out := buf.String()
	assert.Contains(t, out, "Issue mention scope missing, dropped", "warn log message must be present")
	assert.Contains(t, out, "comment_id=301", "warn log must include comment_id")
	assert.Contains(t, out, "issue_number=99", "warn log must include issue_number")
	assert.Contains(t, out, "cursor_was=100", "warn log must include the cursor watermark before this tick")
	assert.Contains(t, out, "author=alice", "warn log must include the comment author for triage")
}

// TestPoller_RepoStream_304DoesNotCallSink verifies that a 304 response
// short-circuits without dispatching any MentionEvent and that the
// cursor's LastSeenCommentID is preserved.
func TestPoller_RepoStream_304DoesNotCallSink(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	pc := botProjectClient(backlogItem(thread))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo",
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastETag:          `W/"prev"`,
		LastSeenCommentID: 50,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{StatusCode: 304, NotModified: true, NewETag: `W/"prev"`, PollInterval: 60 * time.Second})
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "304 must not produce events")
	c, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(50), c.LastSeenCommentID, "304 must preserve last_seen_comment_id")
}

// TestPoller_RepoStream_DoesNotReEmitSeenComments simulates GitHub's
// `since` rounding: the same comment ID re-appears in a subsequent 200
// response, but the > LastSeenCommentID guard keeps the sink from firing
// twice.
func TestPoller_RepoStream_DoesNotReEmitSeenComments(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	pc := botProjectClient(backlogItem(thread))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:              "owner/repo",
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastETag:          `W/"prev"`,
		LastSeenCommentID: 200,
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e3"`,
		Comments: []Comment{
			{ID: 200, Body: "@symphony\nalready seen", IssueURL: issueAPIURL(thread), User: &CommentUser{Login: "alice"}},
			{ID: 201, Body: "@symphony\nnew one", IssueURL: issueAPIURL(thread), User: &CommentUser{Login: "alice"}},
		},
	})
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, int64(201), events[0].CommentID)
}

// TestPoller_RepoStream_PollsEachDistinctRepo verifies that when the
// Project spans multiple repositories the poller issues exactly one
// FetchRepoStream call per *distinct* repo per tick (O(repos), not
// O(threads)). This is the parent #12 Decision Log (6) reduction.
func TestPoller_RepoStream_PollsEachDistinctRepo(t *testing.T) {
	t1 := ThreadKey{NameWithOwner: "owner/alpha", Number: 1}
	t2 := ThreadKey{NameWithOwner: "owner/alpha", Number: 2}
	t3 := ThreadKey{NameWithOwner: "owner/beta", Number: 7}
	pc := botProjectClient(backlogItem(t1), backlogItem(t2), backlogItem(t3))
	repos := newMemRepoStore()
	commenter := newFakeRepoCommenter()
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	calls := commenter.callsSnapshot()
	require.Len(t, calls, 2, "expected one FetchRepoStream call per distinct repo, not per thread")
	got := []string{calls[0].Repo, calls[1].Repo}
	assert.ElementsMatch(t, []string{"owner/alpha", "owner/beta"}, got)
}

// TestPoller_RepoStream_DegradesWhenDepsNil keeps existing #17-style
// callers working: NewPoller without WithCommentPolling must not call into
// RepoCommenter / RepoCursorStore.
func TestPoller_RepoStream_DegradesWhenDepsNil(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pc := botProjectClient(backlogItem(thread))
	cfg := botTestConfig()

	p := NewPoller(pc, cfg) // no WithCommentPolling
	require.NoError(t, p.tick(context.Background()))

	// If the poller had tried to comment-poll, a nil RepoCommenter would
	// have panicked. Reaching here is the assertion.
}
