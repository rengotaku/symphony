package bot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// fakeSessionResolver tracks Acquire calls and returns canned values.
type fakeSessionResolver struct {
	mu       sync.Mutex
	id       string
	isResume bool
	err      error
	calls    int
}

func (f *fakeSessionResolver) Acquire(_ context.Context, _ ThreadKey) (sessionID string, isResume bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.id, f.isResume, f.err
}

type fakeWorktreeResolver struct {
	path  string
	err   error
	calls []string
}

func (f *fakeWorktreeResolver) Resolve(_ context.Context, _ ThreadKey, status string) (string, error) {
	f.calls = append(f.calls, status)
	return f.path, f.err
}

type fakeIssues struct {
	body     string
	bodyErr  error
	comments []Comment
	commErr  error
	calls    int
}

func (f *fakeIssues) FetchIssueBody(_ context.Context, _ ThreadKey) (string, error) {
	f.calls++
	return f.body, f.bodyErr
}

func (f *fakeIssues) FetchRecentComments(_ context.Context, _ ThreadKey, _ int) ([]Comment, error) {
	return f.comments, f.commErr
}

type fakeRunner struct {
	mu     sync.Mutex
	out    BotRunOutput
	err    error
	inputs []BotRunInput
}

func (f *fakeRunner) Run(_ context.Context, in BotRunInput) (BotRunOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, in)
	return f.out, f.err
}

type fakePoster struct {
	mu     sync.Mutex
	posts  []string
	err    error
	failOn int // post index (1-based) to fail on; 0 means never
	count  int
}

func (f *fakePoster) Post(_ context.Context, _ ThreadKey, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	f.posts = append(f.posts, body)
	if f.failOn > 0 && f.count == f.failOn {
		return errors.New("post boom")
	}
	return f.err
}

func sampleEvent() MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		CommentID:          100,
		AuthorLogin:        "alice",
		Body:               "@symphony-bot-rengotaku ping",
		CreatedAt:          time.Now(),
		IssueTitle:         "Test issue",
		ItemStatusOptionID: config.StatusBacklog,
	}
}

// TestDispatcher_FirstMention_PassesSessionIDFlag asserts the dispatcher
// sends `--session-id` (i.e. IsResume=false) on the first turn for a
// thread that has no prior session row.
func TestDispatcher_FirstMention_PassesSessionIDFlag(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-new", isResume: false}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "issue body", comments: []Comment{{ID: 1, Body: "older", User: &CommentUser{Login: "bob"}}}}
	run := &fakeRunner{out: BotRunOutput{Reply: "hello!", ExitCode: 0}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 1)
	assert.Equal(t, "uuid-new", run.inputs[0].SessionID)
	assert.False(t, run.inputs[0].IsResume, "first mention must use --session-id, not --resume")
	require.Len(t, poster.posts, 1)
	assert.Equal(t, "hello!", poster.posts[0])
}

// TestDispatcher_ResumeMention_PassesResumeFlag asserts subsequent mentions
// use --resume (IsResume=true).
func TestDispatcher_ResumeMention_PassesResumeFlag(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-existing", isResume: true}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "second answer", ExitCode: 0}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 1)
	assert.Equal(t, "uuid-existing", run.inputs[0].SessionID)
	assert.True(t, run.inputs[0].IsResume, "second mention must use --resume")
}

// TestDispatcher_ClaudeFailure_PostsFallbackComment guards the DoD: when
// claude run fails, a "⚠️ 応答生成に失敗しました" warning is posted so the
// user is not left waiting silently.
func TestDispatcher_ClaudeFailure_PostsFallbackComment(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-x"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{err: errors.New("claude crashed")}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "Handle returns the underlying error so the poller logs it")
	assert.Contains(t, err.Error(), "claude crashed")
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
}

// TestDispatcher_PassesItemStatusToWorktreeResolver guards #19 contract:
// Backlog vs In Review status drives a different worktree path.
func TestDispatcher_PassesItemStatusToWorktreeResolver(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster})
	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInReview
	require.NoError(t, d.Handle(context.Background(), ev))
	require.Equal(t, []string{config.StatusInReview}, wt.calls)
}

// TestDispatcher_DegradesOnIssueFetchFailure asserts that body/history fetch
// errors do NOT trigger fallback — the prompt builder degrades gracefully.
func TestDispatcher_DegradesOnIssueFetchFailure(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{bodyErr: errors.New("boom"), commErr: errors.New("boom")}
	run := &fakeRunner{out: BotRunOutput{Reply: "fallback-ish answer"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.Len(t, poster.posts, 1, "successful claude run posts the actual reply, not the fallback")
	assert.Equal(t, "fallback-ish answer", poster.posts[0])
}

// TestDispatcher_PromptCarriesIssueAndTriggerSpot-checks that the prompt
// builder is actually invoked with the trigger event so the runner sees
// something containing the user's question.
func TestDispatcher_PromptCarriesIssueAndTrigger(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "issue body content"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.Len(t, run.inputs, 1)
	prompt := run.inputs[0].Prompt
	assert.Contains(t, prompt, "issue body content")
	assert.Contains(t, prompt, "@alice")
	assert.True(t, strings.Contains(prompt, "Q&A only"), "system role present")
}

// TestDispatcher_SessionAcquireError_PostsFallback ensures the user sees a
// warning even when the session store itself is unhealthy.
func TestDispatcher_SessionAcquireError_PostsFallback(t *testing.T) {
	sess := &fakeSessionResolver{err: errors.New("db read-only")}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{}
	run := &fakeRunner{}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
}

// TestSessionResolver_DetectsResumeOnExistingRow exercises the production
// SessionResolver wired against a fake SessionStore: a row that already
// has a session_id should report isResume=true without minting a new UUID.
func TestSessionResolver_DetectsResumeOnExistingRow(t *testing.T) {
	store := &dispatchFakeSessionStore{rows: map[string]ThreadState{}}
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	store.rows[key.String()] = ThreadState{ThreadKey: key, SessionID: "fixed-uuid"}
	mgr := NewSessionManager(store)

	res := NewSessionResolver(mgr, store)
	id, isResume, err := res.Acquire(context.Background(), key)
	require.NoError(t, err)
	assert.Equal(t, "fixed-uuid", id)
	assert.True(t, isResume, "row with session_id present must be reported as resume")
}

// TestSessionResolver_DetectsFreshSessionOnFirstCall asserts the inverse:
// no row → isResume=false, and a UUID is minted.
func TestSessionResolver_DetectsFreshSessionOnFirstCall(t *testing.T) {
	store := &dispatchFakeSessionStore{rows: map[string]ThreadState{}}
	mgr := NewSessionManager(store)
	mgr.newID = func() string { return "minted-uuid" }

	res := NewSessionResolver(mgr, store)
	id, isResume, err := res.Acquire(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 2})
	require.NoError(t, err)
	assert.Equal(t, "minted-uuid", id)
	assert.False(t, isResume, "first call must be reported as fresh, not resume")
}

// dispatchFakeSessionStore is a tiny in-memory SessionStore so the resolver tests
// do not need SQLite. It mirrors the contract used by SessionManager.
type dispatchFakeSessionStore struct {
	mu   sync.Mutex
	rows map[string]ThreadState
}

func (f *dispatchFakeSessionStore) Get(_ context.Context, key ThreadKey) (ThreadState, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.rows[key.String()]
	if !ok {
		return ThreadState{ThreadKey: key}, false, nil
	}
	return st, true, nil
}

func (f *dispatchFakeSessionStore) UpsertSession(_ context.Context, st ThreadState) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[st.ThreadKey.String()] = st
	return nil
}
