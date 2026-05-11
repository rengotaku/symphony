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
		Body:               "@symphony\nping",
		CreatedAt:          time.Now(),
		IssueTitle:         "Test issue",
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_test_item",
	}
}

// fakeProjectStatusUpdater records every UpdateStatus call so tests can
// assert the Processing transition order. failOn picks the 1-based call
// index that should return an error (0 disables).
type fakeProjectStatusUpdater struct {
	mu     sync.Mutex
	calls  []fakeStatusCall
	failOn int
	err    error
}

type fakeStatusCall struct {
	ProjectID string
	ItemID    string
	FieldID   string
	OptionID  string
}

func (f *fakeProjectStatusUpdater) UpdateStatus(_ context.Context, projectID, itemID, fieldID, optionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeStatusCall{ProjectID: projectID, ItemID: itemID, FieldID: fieldID, OptionID: optionID})
	if f.failOn > 0 && len(f.calls) == f.failOn {
		if f.err != nil {
			return f.err
		}
		return errors.New("status update boom")
	}
	return nil
}

func (f *fakeProjectStatusUpdater) snapshot() []fakeStatusCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeStatusCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func dispatchDepsWithStatus(sess *fakeSessionResolver, wt *fakeWorktreeResolver, iss *fakeIssues, run *fakeRunner, poster *fakePoster, ps *fakeProjectStatusUpdater) DispatcherDeps {
	return DispatcherDeps{
		Sessions:                sess,
		Worktrees:               wt,
		Issues:                  iss,
		Runner:                  run,
		Poster:                  poster,
		ProjectStatus:           ps,
		ProjectID:               "PVT_proj",
		StatusFieldID:           "PVTSSF_status",
		ProjectStatusProcessing: "OPT_processing",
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
	// sampleEvent uses StatusBacklog → ModeIssueOps post-#30. The system role
	// is now Issue Ops, not the legacy Q&A-only.
	assert.True(t, strings.Contains(prompt, "Issue Ops"), "system role present")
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
	iss := &fakeIssues{}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster})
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
		Sessions: &sess, Worktrees: &wt, Issues: &fakeIssues{}, Runner: run, Poster: poster,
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

func (r *orderingWorktreeResolver) Resolve(_ context.Context, _ ThreadKey, _ string) (string, error) {
	r.record()
	return r.path, nil
}

// TestDispatcher_Processing_TransitionsAndRestores verifies #29's
// happy-path: Status flips to Processing before Q&A and back to the
// original after a successful reply.
func TestDispatcher_Processing_TransitionsAndRestores(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, iss, run, poster, ps))
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	calls := ps.snapshot()
	require.Len(t, calls, 2, "expected one transition to Processing and one restore")
	assert.Equal(t, "OPT_processing", calls[0].OptionID, "first transition must be to Processing")
	assert.Equal(t, "PVT_proj", calls[0].ProjectID)
	assert.Equal(t, "PVTI_test_item", calls[0].ItemID)
	assert.Equal(t, "PVTSSF_status", calls[0].FieldID)
	assert.Equal(t, config.StatusBacklog, calls[1].OptionID, "restore must target the event's original status")
	assert.Equal(t, "PVTI_test_item", calls[1].ItemID)
}

// TestDispatcher_Processing_RestoresInReviewStatus verifies the original
// Status is preserved per-event: an In Review item must restore to In
// Review, not a hardcoded Backlog default.
func TestDispatcher_Processing_RestoresInReviewStatus(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInReview

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, iss, run, poster, ps))
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := ps.snapshot()
	require.Len(t, calls, 2)
	assert.Equal(t, "OPT_processing", calls[0].OptionID)
	assert.Equal(t, config.StatusInReview, calls[1].OptionID, "restore must preserve In Review")
}

// TestDispatcher_Processing_RestoresOnRunFailure verifies the defer-restore
// fires when claude crashes — the item must not be left stuck in Processing.
func TestDispatcher_Processing_RestoresOnRunFailure(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{err: errors.New("claude crashed")}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, iss, run, poster, ps))
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "Handle returns the underlying error")

	calls := ps.snapshot()
	require.Len(t, calls, 2, "restore must fire even on failure")
	assert.Equal(t, "OPT_processing", calls[0].OptionID)
	assert.Equal(t, config.StatusBacklog, calls[1].OptionID)
}

// TestDispatcher_Processing_TransitionFailureAbortsRun: when the initial
// Processing transition fails, Q&A must NOT proceed (#29: 排他制御が崩れる
// ため早期 abort). The fallback comment is posted so the user knows.
func TestDispatcher_Processing_TransitionFailureAbortsRun(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "should-never-post"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{failOn: 1, err: errors.New("graphql forbidden")}

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, iss, run, poster, ps))
	err := d.Handle(context.Background(), sampleEvent())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "processing transition")
	require.Empty(t, run.inputs, "claude must not run when Processing transition fails")
	require.Len(t, ps.snapshot(), 1, "no restore call when initial transition failed")
	require.Len(t, poster.posts, 1, "user-facing fallback should be posted")
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
}

// TestDispatcher_Processing_DisabledWhenStatusUpdaterMissing: legacy callers
// that constructed DispatcherDeps without ProjectStatus must keep working.
func TestDispatcher_Processing_DisabledWhenStatusUpdaterMissing(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.Len(t, run.inputs, 1)
	require.Len(t, poster.posts, 1)
}

// TestDispatcher_Processing_SkippedWhenAlreadyProcessing guards against a
// (rare) race where the event was generated for an item already in
// Processing — we must not transition, must not run claude, and must not
// post anything. The next polling tick will re-pick the mention if the
// item is no longer Processing by then.
//
// Pre-#30 this test asserted "no transition but still run claude"; #30 mode
// dispatch tightened the contract to "skip the entire run" because
// Processing has no mode and the dispatcher refuses to default.
func TestDispatcher_Processing_SkippedWhenAlreadyProcessing(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	ev := sampleEvent()
	ev.ItemStatusOptionID = "OPT_processing" // matches ProjectStatusProcessing

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, iss, run, poster, ps))
	require.NoError(t, d.Handle(context.Background(), ev))
	assert.Empty(t, ps.snapshot(), "no transition/restore when already Processing")
	assert.Empty(t, run.inputs, "claude must not run when source status is Processing")
	assert.Empty(t, poster.posts, "no comment when skipping")
}

// TestDispatcher_UnsupportedStatusAbortsAndPostsFallback verifies the #30
// early-abort: a mention on an item whose Status is neither Backlog nor
// In Review (e.g. In Progress, Done) must NOT default to a mode. The run
// is aborted before claude executes, and a fallback comment lets the user
// know.
func TestDispatcher_UnsupportedStatusAbortsAndPostsFallback(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "must-not-run"}}
	poster := &fakePoster{}

	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInProgress

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster})
	err := d.Handle(context.Background(), ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mode resolve")
	require.Empty(t, run.inputs, "claude must not run for unsupported status")
	require.Len(t, poster.posts, 1, "user must see a fallback")
	assert.Contains(t, poster.posts[0], "応答生成に失敗")
}

// TestDispatcher_BacklogPromptCarriesIssueOpsRole verifies that Backlog
// events flow Mode=ModeIssueOps into BuildPrompt, producing the Issue Ops
// system role rather than the legacy Q&A-only one.
func TestDispatcher_BacklogPromptCarriesIssueOpsRole(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 1)
	prompt := run.inputs[0].Prompt
	assert.Contains(t, prompt, "Issue Ops", "Backlog event must produce Issue Ops role")
	assert.Contains(t, prompt, "addSubIssue", "Backlog event must include sub-issue capability")
}

// TestDispatcher_InReviewPromptCarriesPROpsRole is the In Review counterpart.
func TestDispatcher_InReviewPromptCarriesPROpsRole(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInReview

	d := NewDispatcher(DispatcherDeps{Sessions: sess, Worktrees: wt, Issues: iss, Runner: run, Poster: poster})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, run.inputs, 1)
	prompt := run.inputs[0].Prompt
	assert.Contains(t, prompt, "PR Ops", "In Review event must produce PR Ops role")
	assert.Contains(t, prompt, "git push", "In Review event must include push capability")
}

// TestDispatcher_Processing_SkippedWhenItemIDMissing: a synthesized event
// without ProjectItemID must not attempt a transition.
func TestDispatcher_Processing_SkippedWhenItemIDMissing(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	iss := &fakeIssues{body: "body"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	ev := sampleEvent()
	ev.ProjectItemID = ""

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, iss, run, poster, ps))
	require.NoError(t, d.Handle(context.Background(), ev))
	assert.Empty(t, ps.snapshot(), "no transition without ProjectItemID")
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
