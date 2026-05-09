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

// fakeCommenter records FetchSince invocations and returns canned results.
// One call queues one result; an exhausted queue returns an empty 304-like
// response so accidental over-polling does not crash tests.
type fakeCommenter struct {
	mu      sync.Mutex
	results []FetchResult
	calls   []fakeFetchCall
}

type fakeFetchCall struct {
	Thread ThreadKey
	Since  time.Time
	ETag   string
}

func (f *fakeCommenter) FetchSince(_ context.Context, thread ThreadKey, since time.Time, etag string) (*FetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeFetchCall{Thread: thread, Since: since, ETag: etag})
	if len(f.results) == 0 {
		return &FetchResult{NotModified: true}, nil
	}
	r := f.results[0]
	f.results = f.results[1:]
	return &r, nil
}

// memThreadStore is a process-local stand-in for the SQLite-backed
// ThreadStore. Using a plain map sharpens the focus of these tests on the
// poll/upsert/skip logic in poller.go.
type memThreadStore struct {
	mu      sync.Mutex
	rows    map[string]ThreadState
	upserts []ThreadState
}

func newMemThreadStore() *memThreadStore {
	return &memThreadStore{rows: map[string]ThreadState{}}
}

func (s *memThreadStore) Get(_ context.Context, key ThreadKey) (ThreadState, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.rows[key.String()]
	if !ok {
		return ThreadState{ThreadKey: key}, false, nil
	}
	return st, true, nil
}

func (s *memThreadStore) Upsert(_ context.Context, st ThreadState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[st.ThreadKey.String()] = st
	s.upserts = append(s.upserts, st)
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
		URL:            "https://github.com/" + thread.NameWithOwner + "/issues/" + itoaNumber(thread.Number),
		NameWithOwner:  thread.NameWithOwner,
		Number:         thread.Number,
		StatusOptionID: config.StatusBacklog,
	}
}

func itoaNumber(n int) string {
	// fmt.Sprintf is fine; this helper exists only to keep the call sites
	// terse and avoid an unused import elsewhere.
	return string(rune('0' + n%10)) // good enough for tiny n in tests
}

// TestPoller_CommentPolling_FirstPollSeedsCursor verifies that when a thread
// has no prior cursor row, the poller calls FetchSince with `since == now`
// (not the zero time, which would re-fetch all history) and writes the
// cursor row even though no events were emitted.
func TestPoller_CommentPolling_FirstPollSeedsCursor(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pc := botProjectClient(backlogItem(thread))
	threads := newMemThreadStore()
	commenter := &fakeCommenter{
		results: []FetchResult{
			{StatusCode: 200, NewETag: `W/"e1"`, Comments: nil},
		},
	}
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(threads, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	require.Len(t, commenter.calls, 1)
	call := commenter.calls[0]
	assert.Equal(t, thread, call.Thread)
	assert.False(t, call.Since.IsZero(), "first poll must seed since to a non-zero timestamp")
	assert.Equal(t, "", call.ETag, "first poll has no ETag yet")

	st, ok, err := threads.Get(context.Background(), thread)
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, st.LastPolledAt.IsZero(), "cursor must be written even when no comments arrived")
	assert.Equal(t, `W/"e1"`, st.LastETag)
	assert.Empty(t, sink.snapshot())
}

// TestPoller_CommentPolling_EmitsMentionAndAdvancesCursor verifies the happy
// path: a 200 with one mention comment fires the sink and stores the new
// last_seen_comment_id.
func TestPoller_CommentPolling_EmitsMentionAndAdvancesCursor(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	pc := botProjectClient(backlogItem(thread))
	threads := newMemThreadStore()
	// Pre-seed the cursor so the poller treats this as a non-first poll.
	require.NoError(t, threads.Upsert(context.Background(), ThreadState{
		ThreadKey:    thread,
		LastPolledAt: time.Now().Add(-1 * time.Hour),
		LastETag:     `W/"prev"`,
	}))
	commenter := &fakeCommenter{
		results: []FetchResult{
			{
				StatusCode: 200,
				NewETag:    `W/"e2"`,
				Comments: []Comment{
					{ID: 200, Body: "@symphony-bot-rengotaku ping", User: &CommentUser{Login: "alice"}, CreatedAt: time.Now()},
					{ID: 201, Body: "no mention", User: &CommentUser{Login: "bob"}, CreatedAt: time.Now()},
				},
			},
		},
	}
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(threads, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, int64(200), events[0].CommentID)
	assert.Equal(t, "alice", events[0].AuthorLogin)

	st, ok, err := threads.Get(context.Background(), thread)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(201), st.LastSeenCommentID, "cursor must advance to the highest fetched comment id, not just the matching one")
	assert.Equal(t, `W/"e2"`, st.LastETag)
}

// TestPoller_CommentPolling_304DoesNotCallSink verifies that a 304 response
// short-circuits without dispatching any MentionEvent and that the cursor's
// LastSeenCommentID is preserved.
func TestPoller_CommentPolling_304DoesNotCallSink(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	pc := botProjectClient(backlogItem(thread))
	threads := newMemThreadStore()
	require.NoError(t, threads.Upsert(context.Background(), ThreadState{
		ThreadKey:         thread,
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastETag:          `W/"prev"`,
		LastSeenCommentID: 50,
	}))
	commenter := &fakeCommenter{
		results: []FetchResult{
			{StatusCode: 304, NotModified: true, NewETag: `W/"prev"`, PollInterval: 60 * time.Second},
		},
	}
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(threads, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "304 must not produce events")
	st, ok, err := threads.Get(context.Background(), thread)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(50), st.LastSeenCommentID, "304 must preserve last_seen_comment_id")
}

// TestPoller_CommentPolling_DoesNotReEmitSeenComments simulates GitHub's
// `since` rounding: the same comment ID re-appears in a subsequent 200
// response, but ExtractMentions's `> minCommentID` guard plus the poller's
// cursor must keep the sink from firing twice.
func TestPoller_CommentPolling_DoesNotReEmitSeenComments(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	pc := botProjectClient(backlogItem(thread))
	threads := newMemThreadStore()
	require.NoError(t, threads.Upsert(context.Background(), ThreadState{
		ThreadKey:         thread,
		LastPolledAt:      time.Now().Add(-1 * time.Hour),
		LastETag:          `W/"prev"`,
		LastSeenCommentID: 200,
	}))
	commenter := &fakeCommenter{
		results: []FetchResult{
			{
				StatusCode: 200,
				NewETag:    `W/"e3"`,
				Comments: []Comment{
					{ID: 200, Body: "@symphony-bot-rengotaku already seen", User: &CommentUser{Login: "alice"}},
					{ID: 201, Body: "@symphony-bot-rengotaku new one", User: &CommentUser{Login: "alice"}},
				},
			},
		},
	}
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(threads, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, int64(201), events[0].CommentID)
}

// TestPoller_CommentPolling_DegradesWhenDepsNil keeps existing #17-style
// callers working: NewPoller without WithCommentPolling must not call into
// Commenter / ThreadCursorStore.
func TestPoller_CommentPolling_DegradesWhenDepsNil(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pc := botProjectClient(backlogItem(thread))
	cfg := botTestConfig()

	p := NewPoller(pc, cfg) // no WithCommentPolling
	require.NoError(t, p.tick(context.Background()))

	// If the poller had tried to comment-poll, a nil Commenter would have
	// panicked. Reaching here is the assertion.
}
