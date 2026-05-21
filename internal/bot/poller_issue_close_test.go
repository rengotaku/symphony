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

// recordingCloseHandler captures IssueCloseHandler calls so the #232
// poller hook can be tested without standing up a real pool manager.
// Calls land on done so tests can wait deterministically rather than
// time.Sleep-polling the slice (the handler is invoked async by design).
type recordingCloseHandler struct {
	mu    sync.Mutex
	calls []closeCall
	done  chan struct{}
}

type closeCall struct {
	Owner       string
	Repo        string
	IssueNumber int
}

func newRecordingCloseHandler(buf int) *recordingCloseHandler {
	return &recordingCloseHandler{done: make(chan struct{}, buf)}
}

func (r *recordingCloseHandler) HandleIssueClose(_ context.Context, owner, repo string, issueNumber int) {
	r.mu.Lock()
	r.calls = append(r.calls, closeCall{Owner: owner, Repo: repo, IssueNumber: issueNumber})
	r.mu.Unlock()
	r.done <- struct{}{}
}

func (r *recordingCloseHandler) snapshot() []closeCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]closeCall(nil), r.calls...)
}

// TestPoller_Poll_ClosedItemFiresCloseHandler asserts the basic dispatch:
// a CLOSED item observed by FetchItems triggers HandleIssueClose(owner, repo, N)
// — the entry point #232 wires DestroyAllForIssue + ArchiveReviewWorktrees into.
func TestPoller_Poll_ClosedItemFiresCloseHandler(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID: "PVTI_closed", URL: "https://github.com/owner/repo/issues/42",
				NameWithOwner: "owner/repo", Number: 42, Title: "closed item",
				StatusOptionID: config.StatusBacklog, State: "CLOSED",
			},
		},
	}
	h := newRecordingCloseHandler(1)
	p := NewPoller(client, botTestConfig()).WithIssueCloseHandler(h)

	_, err := p.Poll(context.Background())
	require.NoError(t, err)

	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("close handler not called within timeout")
	}
	assert.Equal(t, []closeCall{{Owner: "owner", Repo: "repo", IssueNumber: 42}}, h.snapshot())
}

// TestPoller_Poll_ClosedItemNotEmitted asserts CLOSED items are filtered
// out of the Poll return slice. Downstream dispatch (mentions, first-thing,
// ready-flip) must not run for an issue that's already been torn down.
func TestPoller_Poll_ClosedItemNotEmitted(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID: "PVTI_closed", URL: "u", NameWithOwner: "owner/repo", Number: 42,
				StatusOptionID: config.StatusBacklog, State: "CLOSED",
			},
			{
				ID: "PVTI_open", URL: "u", NameWithOwner: "owner/repo", Number: 43,
				StatusOptionID: config.StatusBacklog, State: "OPEN",
			},
		},
	}
	h := newRecordingCloseHandler(1)
	p := NewPoller(client, botTestConfig()).WithIssueCloseHandler(h)

	items, err := p.Poll(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1, "only the OPEN item should be emitted")
	assert.Equal(t, 43, items[0].Thread.Number)
}

// TestPoller_Poll_ClosedItemIdempotent asserts the per-issue dedup: the
// same (owner, repo, number) observed in two consecutive Poll calls only
// fires the handler once. Re-firing every 60s would spam DestroyAllForIssue
// (idempotent but noisy) and ArchiveReviewWorktrees log lines.
func TestPoller_Poll_ClosedItemIdempotent(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID: "PVTI_closed", URL: "u", NameWithOwner: "owner/repo", Number: 42,
				StatusOptionID: config.StatusBacklog, State: "CLOSED",
			},
		},
	}
	h := newRecordingCloseHandler(2)
	p := NewPoller(client, botTestConfig()).WithIssueCloseHandler(h)

	_, err := p.Poll(context.Background())
	require.NoError(t, err)
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("first handler call missed")
	}
	// Second poll observes the same CLOSED item — must NOT re-fire.
	_, err = p.Poll(context.Background())
	require.NoError(t, err)
	select {
	case <-h.done:
		t.Fatal("close handler fired a second time for an already-handled issue")
	case <-time.After(200 * time.Millisecond):
	}
	assert.Len(t, h.snapshot(), 1)
}

// TestPoller_Poll_NilCloseHandlerSkipsClosed asserts the no-handler default:
// when no handler is wired, CLOSED items are still filtered out (so downstream
// dispatch is silent), but nothing panics. This is the SYMPHONY_POOL_ENABLED=false
// + bot-only config posture — the close detection is opt-in like the rest of
// the With* builders.
func TestPoller_Poll_NilCloseHandlerSkipsClosed(t *testing.T) {
	client := &fakeProjectClient{
		all: []projects.Item{
			{
				ID: "PVTI_closed", URL: "u", NameWithOwner: "owner/repo", Number: 42,
				StatusOptionID: config.StatusBacklog, State: "CLOSED",
			},
		},
	}
	p := NewPoller(client, botTestConfig()) // no WithIssueCloseHandler
	items, err := p.Poll(context.Background())
	require.NoError(t, err)
	assert.Empty(t, items, "CLOSED items must be filtered out even with no handler")
}
