package bot

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/runner"
)

// fakeSessionResolver tracks Acquire calls and returns canned values.
// worktrees captures the worktreePath arg the dispatcher forwarded so #40
// re-open tests can assert the resolver receives the resolved cwd (not the
// Status it used to receive, which was the source of the cache-key bug).
type fakeSessionResolver struct {
	mu        sync.Mutex
	id        string
	isResume  bool
	err       error
	calls     int
	worktrees []string
}

func (f *fakeSessionResolver) Acquire(_ context.Context, _ ThreadKey, worktreePath string) (sessionID string, isResume bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.worktrees = append(f.worktrees, worktreePath)
	return f.id, f.isResume, f.err
}

type fakeWorktreeResolver struct {
	mu     sync.Mutex
	path   string
	err    error
	calls  []string
	tokens []string
}

func (f *fakeWorktreeResolver) Resolve(_ context.Context, _ ThreadKey, status, token string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, status)
	f.tokens = append(f.tokens, token)
	f.mu.Unlock()
	return f.path, f.err
}

type fakeRunner struct {
	mu     sync.Mutex
	out    BotRunOutput
	err    error
	inputs []BotRunInput
	// seqOut / seqErr override out / err on a per-call basis when set.
	// Index N is consumed on the (N+1)th Run() call; callers must size
	// the slices to cover every expected call. Used by #50 salvage tests
	// that need different results for the first turn vs the retry.
	seqOut []BotRunOutput
	seqErr []error
}

func (f *fakeRunner) Run(_ context.Context, in BotRunInput) (BotRunOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	idx := len(f.inputs)
	f.inputs = append(f.inputs, in)
	if idx < len(f.seqOut) || idx < len(f.seqErr) {
		var out BotRunOutput
		var err error
		if idx < len(f.seqOut) {
			out = f.seqOut[idx]
		}
		if idx < len(f.seqErr) {
			err = f.seqErr[idx]
		}
		return out, err
	}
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
		Body:               "@symphony\nping",
		CreatedAt:          time.Now(),
		IssueTitle:         "Test issue",
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_test_item",
	}
}

// TestDispatcher_FirstMention_PassesSessionIDFlag asserts the dispatcher
// sends `--session-id` (i.e. IsResume=false) on the first turn for a
// thread that has no prior session row.
func TestDispatcher_FirstMention_PassesSessionIDFlag(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-new", isResume: false}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "hello!", ExitCode: 0}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 1)
	assert.Equal(t, "uuid-new", run.inputs[0].SessionID)
	assert.False(t, run.inputs[0].IsResume, "first mention must use --session-id, not --resume")
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "hello!", "reply body must contain the claude response")
}

// TestDispatcher_ResumeMention_PassesResumeFlag asserts subsequent mentions
// use --resume (IsResume=true).
func TestDispatcher_ResumeMention_PassesResumeFlag(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-existing", isResume: true}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "second answer", ExitCode: 0}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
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
	run := &fakeRunner{err: errors.New("claude crashed")}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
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
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInReview
	require.NoError(t, d.Handle(context.Background(), ev))
	require.Equal(t, []string{config.StatusInReview}, wt.calls)
}

// TestDispatcher_PromptCarriesTriggerVerbatim spot-checks that the prompt
// builder is actually invoked with the trigger event so the runner sees
// something containing the user's question. The minimal prompt now omits
// issue body / history (claude --resume holds prior context, first-turn
// body lookup is via gh api inside the sandbox), so we only verify the
// thread key, label, and trigger body land verbatim.
func TestDispatcher_PromptCarriesTriggerVerbatim(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.Len(t, run.inputs, 1)
	prompt := run.inputs[0].Prompt
	assert.Contains(t, prompt, "owner/repo#7", "thread surfaced as reply target")
	assert.Contains(t, prompt, "(issue)", "issue mentions are labelled 'issue'")
	assert.Contains(t, prompt, "@alice:", "trigger author surfaced verbatim")
	assert.Contains(t, prompt, "ping", "trigger body surfaced verbatim")
}

// TestDispatcher_SessionAcquireError_PostsFallback ensures the user sees a
// warning even when the session store itself is unhealthy.
func TestDispatcher_SessionAcquireError_PostsFallback(t *testing.T) {
	sess := &fakeSessionResolver{err: errors.New("db read-only")}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
}

// TestSessionResolver_DetectsResumeOnExistingRow exercises the production
// SessionResolver wired against a fake SessionStore: a row that already
// has a session_id bound to the same worktree path should report
// isResume=true without minting a new UUID.
func TestSessionResolver_DetectsResumeOnExistingRow(t *testing.T) {
	store := &dispatchFakeSessionStore{rows: map[string]ThreadState{}}
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	store.rows[key.String()] = ThreadState{ThreadKey: key, SessionID: "fixed-uuid", WorktreePath: "/tmp/wt"}
	mgr := NewSessionManager(store)

	res := NewSessionResolver(mgr, store)
	id, isResume, err := res.Acquire(context.Background(), key, "/tmp/wt")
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
	id, isResume, err := res.Acquire(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 2}, "/tmp/wt")
	require.NoError(t, err)
	assert.Equal(t, "minted-uuid", id)
	assert.False(t, isResume, "first call must be reported as fresh, not resume")
}

// TestSessionResolver_WorktreeChangeReportsFreshNotResume is the #40
// re-open regression guard at the resolver layer. A row whose session_id
// was bound to a previous worktree path must NOT be reported as resume
// when the next mention arrives after the cwd has rotated — otherwise
// the dispatcher passes `--resume <stale-uuid>` and Claude exits 1 with
// "No conversation found with session ID" because the JSONL lives at the
// old worktree's projects dir.
func TestSessionResolver_WorktreeChangeReportsFreshNotResume(t *testing.T) {
	store := &dispatchFakeSessionStore{rows: map[string]ThreadState{}}
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 3}
	store.rows[key.String()] = ThreadState{ThreadKey: key, SessionID: "backlog-uuid", WorktreePath: "/tmp/wt-backlog"}

	mgr := NewSessionManager(store)
	mgr.newID = func() string { return "in-review-uuid" }

	res := NewSessionResolver(mgr, store)
	id, isResume, err := res.Acquire(context.Background(), key, "/tmp/wt-pr")
	require.NoError(t, err)
	assert.Equal(t, "in-review-uuid", id, "worktree path change must rotate session_id")
	assert.False(t, isResume, "rotated session_id must be reported as fresh — `--resume` would target a non-existent JSONL")
}

// TestDispatcher_ForwardsWorktreePathToSessionResolver is a thin contract
// test pinning the wiring: the dispatcher must resolve the worktree first
// and hand the resolved path to the session resolver so the production
// resolver can detect cwd rotation (#40 re-open).
func TestDispatcher_ForwardsWorktreePathToSessionResolver(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-resolved"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInReview
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Equal(t, []string{"/tmp/wt-resolved"}, sess.worktrees, "dispatcher must forward the resolved worktree path to the session resolver")
}

// TestDispatcher_ResolvesWorktreeBeforeSession enforces the ordering
// invariant introduced by the #40 re-open fix: worktree must be resolved
// first so the session resolver can key its cache on the resolved cwd.
// Reversing the order would put the cwd-rotation invalidation back into
// a state where the session resolver sees the old path and returns a
// stale UUID.
func TestDispatcher_ResolvesWorktreeBeforeSession(t *testing.T) {
	var order []string
	sess := orderingSessionResolver{id: "uuid", record: func() { order = append(order, "session") }}
	wt := orderingWorktreeResolver{path: "/tmp/wt", record: func() { order = append(order, "worktree") }}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: &sess, Worktrees: &wt, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	assert.Equal(t, []string{"worktree", "session"}, order, "worktree must resolve before session so the resolver can key on the resolved cwd")
}

type orderingSessionResolver struct {
	id     string
	record func()
}

func (r *orderingSessionResolver) Acquire(_ context.Context, _ ThreadKey, _ string) (sessionID string, isResume bool, err error) {
	r.record()
	return r.id, false, nil
}

type orderingWorktreeResolver struct {
	path   string
	record func()
}

func (r *orderingWorktreeResolver) Resolve(_ context.Context, _ ThreadKey, _, _ string) (string, error) {
	r.record()
	return r.path, nil
}

// TestDispatcher_UnsupportedStatusAbortsAndPostsFallback verifies the #30
// early-abort: a mention on an item whose Status is neither Backlog nor
// In Review (e.g. In Progress, Done) must NOT default to a mode. The run
// is aborted before claude executes, and a fallback comment lets the user
// know.
func TestDispatcher_UnsupportedStatusAbortsAndPostsFallback(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "must-not-run"}}
	poster := &fakePoster{}

	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInProgress

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	err := d.Handle(context.Background(), ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status resolve")
	require.Empty(t, run.inputs, "claude must not run for unsupported status")
	require.Len(t, poster.posts, 1, "user must see a fallback")
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
}

// TestDispatcher_BacklogUsesSimpleStreaming verifies that Backlog events
// flow Streaming=false into the runner. #77 collapsed the prior Mode enum
// (qa/issue_ops/pr_ops) into a single Streaming bool derived directly
// from Project v2 Status — Backlog stays on the simple wall-clock path.
func TestDispatcher_BacklogUsesSimpleStreaming(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 1)
	assert.False(t, run.inputs[0].Streaming, "Backlog event must run on the simple path (Streaming=false)")
}

// TestDispatcher_ForwardsModelAlias verifies #55's unidirectional
// propagation: the model alias parsed by the poller (MentionEvent.ModelAlias)
// reaches the runner via BotRunInput.ModelAlias verbatim. The dispatcher
// must not rewrite or drop it — that guarantee is what keeps the
// user-visible mention and the actually-billed model in sync.
func TestDispatcher_ForwardsModelAlias(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	ev := sampleEvent()
	ev.ModelAlias = "opus"

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, run.inputs, 1)
	assert.Equal(t, "opus", run.inputs[0].ModelAlias, "ModelAlias must propagate unchanged from event to runner input")
}

// TestDispatcher_ForwardsModelAliasOnSalvageRetry confirms the salvage
// retry path also carries the alias — otherwise a retried mention would
// silently downgrade to the default model.
func TestDispatcher_ForwardsModelAliasOnSalvageRetry(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-r"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{
		seqOut: []BotRunOutput{
			{ExitCode: 0, NoAction: true},
			{Reply: "対応しました", ExitCode: 0},
		},
		seqErr: []error{
			fmt.Errorf("%w (exit=0)", runner.ErrBotRunNoAction),
			nil,
		},
	}
	poster := &fakePoster{}

	ev := sampleEvent()
	ev.ModelAlias = "opus"

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, run.inputs, 2)
	assert.Equal(t, "opus", run.inputs[0].ModelAlias)
	assert.Equal(t, "opus", run.inputs[1].ModelAlias, "salvage retry must reuse the user-specified model")
}

// TestDispatcher_InReviewUsesStreaming is the In Review counterpart.
// Long Edit / Bash / `make ci` loops need Streaming=true so the watchdog
// (not a 5-minute wall-clock) governs the run.
func TestDispatcher_InReviewUsesStreaming(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInReview

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, run.inputs, 1)
	assert.True(t, run.inputs[0].Streaming, "In Review event must run on the streaming path (Streaming=true)")
}

// TestDispatcher_NoActionFirstTurn_RetriesAndSucceedsOnReply verifies the
// #50 salvage happy-path-A: the first claude turn ends with no recorded
// action (ErrBotRunNoAction), the dispatcher fires one --resume retry
// with the salvage prompt, that retry produces a normal reply, and the
// reply is posted. No fallback comment is emitted.
func TestDispatcher_NoActionFirstTurn_RetriesAndSucceedsOnReply(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-x"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{
		seqOut: []BotRunOutput{
			{ExitCode: 0, NoAction: true},
			{Reply: "対応できませんでした。理由: 権限不足", ExitCode: 0},
		},
		seqErr: []error{
			fmt.Errorf("%w (exit=0)", runner.ErrBotRunNoAction),
			nil,
		},
	}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 2, "salvage retry must invoke runner twice")
	assert.False(t, run.inputs[0].IsResume, "first call must use --session-id")
	assert.True(t, run.inputs[1].IsResume, "retry must use --resume")
	assert.Contains(t, run.inputs[1].Prompt, "直前のターンで GitHub/git の書き込み",
		"retry prompt must be the structured salvage prompt, not the original mention")
	require.Len(t, poster.posts, 1, "exactly one comment posted (the retry's reply)")
	assert.Contains(t, poster.posts[0], "対応できませんでした")
	for _, body := range poster.posts {
		assert.NotContains(t, body, "応答生成に失敗", "no fallback when retry recovered the reply")
	}
}

// TestDispatcher_NoActionFirstTurn_RetrySelfActsNoExtraPost verifies the
// salvage happy-path-B: the retry posts a comment itself via Bash
// (NoAction=false, empty Reply) — the dispatcher must NOT post anything
// additional, since the user has already been notified.
func TestDispatcher_NoActionFirstTurn_RetrySelfActsNoExtraPost(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-y"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{
		seqOut: []BotRunOutput{
			{ExitCode: 0, NoAction: true},
			{ExitCode: 0, NoAction: false}, // retry self-acted via Bash, empty reply
		},
		seqErr: []error{
			fmt.Errorf("%w (exit=0)", runner.ErrBotRunNoAction),
			nil,
		},
	}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 2)
	assert.Empty(t, poster.posts, "claude self-acted; dispatcher must not double-post")
}

// TestDispatcher_NoActionPersistsThroughRetry_PostsFallback verifies the
// terminal case: both the first turn and the salvage retry exit with
// ErrBotRunNoAction. The dispatcher must give up after exactly one retry
// (no infinite loop) and post the generic fallback so the user is never
// left staring at a silent thread.
func TestDispatcher_NoActionPersistsThroughRetry_PostsFallback(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-z"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{
		seqOut: []BotRunOutput{
			{ExitCode: 0, NoAction: true},
			{ExitCode: 0, NoAction: true},
		},
		seqErr: []error{
			fmt.Errorf("%w (exit=0)", runner.ErrBotRunNoAction),
			fmt.Errorf("%w (exit=0)", runner.ErrBotRunNoAction),
		},
	}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "salvage retry")

	require.Len(t, run.inputs, 2, "exactly one retry (no infinite loop)")
	require.Len(t, poster.posts, 1, "user must see the fallback once")
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
}

// TestDispatcher_FirstTurnSelfActs_NoRetryNoExtraPost verifies the
// "claude self-acted on the first turn" path: the runner returns
// success with NoAction=false and an empty reply (claude called
// `gh issue comment` itself). The dispatcher must NOT post anything
// additional and must NOT trigger the salvage retry.
func TestDispatcher_FirstTurnSelfActs_NoRetryNoExtraPost(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-self"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{ExitCode: 0, NoAction: false}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 1, "no retry when first turn already succeeded")
	assert.Empty(t, poster.posts, "claude already commented via Bash; dispatcher must stay silent")
}

// TestDispatcher_HardClaudeError_SkipsSalvageRetry verifies that errors
// other than ErrBotRunNoAction (timeout, exec crash, …) skip the salvage
// retry entirely and go straight to the fallback. Retrying a crashed
// run would just burn another claude turn for nothing.
func TestDispatcher_HardClaudeError_SkipsSalvageRetry(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-crash"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{err: errors.New("bot claude run: exit=137: signal: killed")}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "claude run")
	assert.NotContains(t, err.Error(), "salvage retry", "hard error must not trigger salvage retry")

	require.Len(t, run.inputs, 1, "no retry on hard claude error")
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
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

// shortenAuth401Cooldown replaces the 5-second 401 retry cooldown with 1ms for
// the lifetime of the test to keep the test suite fast without sacrificing the
// correctness guarantee that the cooldown fires.
func shortenAuth401Cooldown(t *testing.T) {
	t.Helper()
	orig := auth401Cooldown
	auth401Cooldown = 1 * time.Millisecond
	t.Cleanup(func() { auth401Cooldown = orig })
}

// TestDispatcher_ClaudeAuth401_RetriesWithResume is the DoD test for #158:
// when the first Run returns ErrClaudeAuth401, the dispatcher must retry
// with IsResume=true (--resume) up to 2 times before falling back. On a
// successful retry the reply is posted and no fallback comment appears.
func TestDispatcher_ClaudeAuth401_RetriesWithResume(t *testing.T) {
	shortenAuth401Cooldown(t)
	sess := &fakeSessionResolver{id: "uuid-401", isResume: true}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{
		seqOut: []BotRunOutput{
			{},                                 // first call: 401 error
			{Reply: "recovered!", ExitCode: 0}, // retry: success
		},
		seqErr: []error{
			fmt.Errorf("%w (session=uuid-401)", runner.ErrClaudeAuth401),
			nil,
		},
	}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 2, "must invoke runner twice: initial + 1 retry")
	assert.True(t, run.inputs[1].IsResume, "retry must use --resume")
	assert.Equal(t, "uuid-401", run.inputs[1].SessionID, "retry must preserve session_id")
	require.Len(t, poster.posts, 1, "exactly one reply comment posted")
	assert.Contains(t, poster.posts[0], "recovered!", "reply body must contain the claude response")
}

// TestDispatcher_ClaudeAuth401_ExhaustsRetries_PostsFallback verifies the
// DoD: after max retries (2) the dispatcher gives up and posts the generic
// fallback so the user is never left staring at a silent thread.
func TestDispatcher_ClaudeAuth401_ExhaustsRetries_PostsFallback(t *testing.T) {
	shortenAuth401Cooldown(t)
	sess := &fakeSessionResolver{id: "uuid-401x", isResume: true}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	// 3 calls: initial + 2 retries, all returning 401
	auth401Err := fmt.Errorf("%w (session=uuid-401x)", runner.ErrClaudeAuth401)
	run := &fakeRunner{
		seqOut: []BotRunOutput{{}, {}, {}},
		seqErr: []error{auth401Err, auth401Err, auth401Err},
	}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "Handle must return error after retry exhaustion")
	assert.Contains(t, err.Error(), "401 retry")

	assert.LessOrEqual(t, len(run.inputs), 3, "at most initial + 2 retries")
	require.Len(t, poster.posts, 1, "fallback comment must be posted")
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
}

// TestDispatcher_ClaudeAuth401_UsesResumeTrue verifies the DoD contract that
// --resume is used (IsResume=true) for all 401 retry calls regardless of
// whether the original call used --session-id.
func TestDispatcher_ClaudeAuth401_UsesResumeTrue(t *testing.T) {
	shortenAuth401Cooldown(t)
	sess := &fakeSessionResolver{id: "uuid-fresh", isResume: false} // first-ever mention
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{
		seqOut: []BotRunOutput{
			{},
			{Reply: "ok"},
		},
		seqErr: []error{
			fmt.Errorf("%w", runner.ErrClaudeAuth401),
			nil,
		},
	}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 2)
	assert.False(t, run.inputs[0].IsResume, "initial call may be --session-id")
	assert.True(t, run.inputs[1].IsResume, "401 retry must always use --resume")
}

// TestDispatcher_ClaudeAuth401_IsDistinctFromSalvageRetry verifies that a
// 401 error is NOT routed through the salvage retry path: the salvage path
// is for ErrBotRunNoAction (empty reply with no action), while 401 is a
// separate error class that must use the auth401Retry path.
func TestDispatcher_ClaudeAuth401_IsDistinctFromSalvageRetry(t *testing.T) {
	shortenAuth401Cooldown(t)
	sess := &fakeSessionResolver{id: "uuid-dist"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{
		seqOut: []BotRunOutput{{}, {Reply: "ok"}},
		seqErr: []error{fmt.Errorf("%w", runner.ErrClaudeAuth401), nil},
	}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 2)
	// Salvage retry uses BuildSalvageRetryPrompt; 401 retry uses ev.Body.
	// Verify the retry prompt is NOT the salvage prompt.
	assert.NotContains(t, run.inputs[1].Prompt,
		"直前のターンで GitHub/git の書き込み",
		"401 retry must NOT use the salvage prompt")
}

// TestDispatcher_ConcurrentSameThread_QueuedAndProcessed verifies the #339
// per-thread FIFO queue: when two goroutines call Handle concurrently on
// the same thread, the second waits for the first to finish and then
// proceeds (pre-#339 the second was silent-dropped with 😕). Both replies
// must be posted, in order.
func TestDispatcher_ConcurrentSameThread_QueuedAndProcessed(t *testing.T) {
	starts := []chan struct{}{make(chan struct{}), make(chan struct{})}
	unblocks := []chan struct{}{make(chan struct{}), make(chan struct{})}

	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	poster := &fakePoster{}

	run := &queuedFakeRunner{
		starts:   starts,
		unblocks: unblocks,
		outs: []BotRunOutput{
			{Reply: "first reply"},
			{Reply: "second reply"},
		},
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})

	ev1 := sampleEvent()
	ev2 := sampleEvent()
	ev2.CommentID = ev1.CommentID + 1 // distinct comment id, same thread

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		require.NoError(t, d.Handle(context.Background(), ev1))
	}()
	<-starts[0]

	wg.Add(1)
	go func() {
		defer wg.Done()
		require.NoError(t, d.Handle(context.Background(), ev2))
	}()

	// Second mention must stay blocked at mu.Lock() — no claude run yet.
	require.Never(t, func() bool {
		return run.runCalls.Load() > 1
	}, 100*time.Millisecond, 10*time.Millisecond,
		"second mention must wait while first holds the thread mutex")
	require.Equal(t, int32(1), run.runCalls.Load())
	posterLen := func() int {
		poster.mu.Lock()
		defer poster.mu.Unlock()
		return len(poster.posts)
	}
	require.Equal(t, 0, posterLen(), "first reply not yet posted (runner still blocked)")

	// Release the first turn; the second goroutine must now enter Run().
	close(unblocks[0])
	<-starts[1]
	require.Eventually(t, func() bool {
		return posterLen() == 1
	}, time.Second, 10*time.Millisecond, "first reply posted after first runner returns")

	// Release the second turn.
	close(unblocks[1])
	wg.Wait()

	poster.mu.Lock()
	defer poster.mu.Unlock()
	require.Len(t, poster.posts, 2, "both queued mentions must produce a reply")
	assert.Contains(t, poster.posts[0], "first reply", "first reply body must contain the claude response")
	assert.Contains(t, poster.posts[1], "second reply", "second reply body must contain the claude response")
	assert.Equal(t, int32(2), run.runCalls.Load())
}

// TestDispatcher_ConcurrentDifferentThreads_BothRun verifies that the
// in-process mutex is per-thread: two concurrent mentions on different
// threads must both proceed independently without blocking each other.
func TestDispatcher_ConcurrentDifferentThreads_BothRun(t *testing.T) {
	unblock1 := make(chan struct{})
	unblock2 := make(chan struct{})
	started1 := make(chan struct{})
	started2 := make(chan struct{})

	run1 := &blockingFakeRunner{started: started1, unblock: unblock1, out: BotRunOutput{Reply: "thread1"}}
	run2 := &blockingFakeRunner{started: started2, unblock: unblock2, out: BotRunOutput{Reply: "thread2"}}

	poster1 := &fakePoster{}
	poster2 := &fakePoster{}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}

	d1 := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run1, Poster: poster1})
	d2 := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Runner: run2, Poster: poster2})

	ev1 := sampleEvent() // thread owner/repo#7
	ev2 := sampleEvent()
	ev2.Thread = ThreadKey{NameWithOwner: "owner/repo", Number: 8} // different thread

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		require.NoError(t, d1.Handle(context.Background(), ev1))
	}()
	go func() {
		defer wg.Done()
		require.NoError(t, d2.Handle(context.Background(), ev2))
	}()

	// Both runners must start (different mutexes, no blocking).
	<-started1
	<-started2
	assert.Equal(t, int32(1), run1.runCalls.Load(), "thread 1 must start its run")
	assert.Equal(t, int32(1), run2.runCalls.Load(), "thread 2 must start its run independently")

	close(unblock1)
	close(unblock2)
	wg.Wait()
}

// blockingFakeRunner is a test double whose Run() signals started then
// blocks until unblock is closed, letting tests verify concurrent behaviour.
type blockingFakeRunner struct {
	started  chan struct{}
	unblock  chan struct{}
	out      BotRunOutput
	runCalls atomic.Int32
}

func (b *blockingFakeRunner) Run(_ context.Context, _ BotRunInput) (BotRunOutput, error) {
	b.runCalls.Add(1)
	close(b.started)
	<-b.unblock
	return b.out, nil
}

// queuedFakeRunner is a test double for the #339 per-thread queue test.
// Each Run() consumes one (starts, unblocks, outs) slot in arrival order,
// so callers can sequence multiple sequential turns through the same
// runner without colliding on a single shared `started` channel.
type queuedFakeRunner struct {
	starts   []chan struct{}
	unblocks []chan struct{}
	outs     []BotRunOutput
	runCalls atomic.Int32
}

func (q *queuedFakeRunner) Run(_ context.Context, _ BotRunInput) (BotRunOutput, error) {
	idx := int(q.runCalls.Add(1)) - 1
	close(q.starts[idx])
	<-q.unblocks[idx]
	return q.outs[idx], nil
}
