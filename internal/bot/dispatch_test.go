package bot

import (
	"context"
	"errors"
	"fmt"
	"sync"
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
	path  string
	err   error
	calls []string
}

func (f *fakeWorktreeResolver) Resolve(_ context.Context, _ ThreadKey, status string) (string, error) {
	f.calls = append(f.calls, status)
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

func dispatchDepsWithStatus(sess *fakeSessionResolver, wt *fakeWorktreeResolver, run *fakeRunner, poster *fakePoster, ps *fakeProjectStatusUpdater) DispatcherDeps {
	return DispatcherDeps{
		Sessions:                sess,
		Worktrees:               wt,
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
	assert.Equal(t, "hello!", poster.posts[0])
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
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, run, poster, ps))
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
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInReview

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, run, poster, ps))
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
	run := &fakeRunner{err: errors.New("claude crashed")}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, run, poster, ps))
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
	run := &fakeRunner{out: BotRunOutput{Reply: "should-never-post"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{failOn: 1, err: errors.New("graphql forbidden")}

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, run, poster, ps))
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
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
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
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	ev := sampleEvent()
	ev.ItemStatusOptionID = "OPT_processing" // matches ProjectStatusProcessing

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, run, poster, ps))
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

// TestDispatcher_Processing_SkippedWhenItemIDMissing: a synthesized event
// without ProjectItemID must not attempt a transition.
func TestDispatcher_Processing_SkippedWhenItemIDMissing(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	ps := &fakeProjectStatusUpdater{}

	ev := sampleEvent()
	ev.ProjectItemID = ""

	d := NewDispatcher(dispatchDepsWithStatus(sess, wt, run, poster, ps))
	require.NoError(t, d.Handle(context.Background(), ev))
	assert.Empty(t, ps.snapshot(), "no transition without ProjectItemID")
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
