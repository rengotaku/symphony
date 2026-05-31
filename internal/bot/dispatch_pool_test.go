package bot

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/runner/pool"
)

// fakePoolDispatcher records DispatchWithFallback calls and returns canned
// results. Mirrors the existing dispatch_test.go fakes so #231's pool path
// can be exercised without bwrap.
type fakePoolDispatcher struct {
	mu sync.Mutex
	// calls captures the inputs to every DispatchWithFallback invocation.
	calls []poolCall
	// destroys captures every Destroy invocation. Ordered with calls
	// by append-time so #222 tests can assert "Destroy then Dispatch."
	destroys []poolDestroy
	// res / src / err are returned to the dispatcher. fallbackCount counts
	// invocations of the supplied FallbackFunc — tests assert it stays 0 on
	// the pool-served path and == 1 on the fallback path.
	res            pool.Result
	src            pool.DispatchSource
	err            error
	fallbackCount  atomic.Int32
	invokeFallback bool // when true, the fake calls the closure to simulate fallback
}

type poolCall struct {
	Key    pool.Key
	Prompt string
	Hooks  pool.DispatchHooks
}

// poolDestroy captures one Destroy invocation so the #222 mode-switch
// tests can assert order (Destroy before the follow-up DispatchWithFallback)
// and that the right reason string is plumbed through.
type poolDestroy struct {
	Key    pool.Key
	Reason string
}

func (f *fakePoolDispatcher) DispatchWithFallback(
	ctx context.Context,
	key pool.Key,
	prompt string,
	fallback pool.FallbackFunc,
	hooks pool.DispatchHooks,
) (pool.Result, pool.DispatchSource, error) {
	f.mu.Lock()
	f.calls = append(f.calls, poolCall{Key: key, Prompt: prompt, Hooks: hooks})
	f.mu.Unlock()
	if f.invokeFallback {
		f.fallbackCount.Add(1)
		res, err := fallback(ctx, key, prompt)
		return res, f.src, err
	}
	return f.res, f.src, f.err
}

func (f *fakePoolDispatcher) Destroy(_ context.Context, key pool.Key, reason string) pool.CloseReport {
	f.mu.Lock()
	f.destroys = append(f.destroys, poolDestroy{Key: key, Reason: reason})
	f.mu.Unlock()
	return pool.CloseReport{}
}

// TestDispatcher_PoolPath_RoutesViaDispatchWithFallback asserts that when
// DispatcherDeps.Pool is wired, the dispatcher (1) builds a pool.Key from
// the mention's thread + streaming flag, (2) calls DispatchWithFallback with
// the rendered prompt, and (3) posts the pool's AssistantText to the source
// thread without invoking the bot runner directly.
func TestDispatcher_PoolPath_RoutesViaDispatchWithFallback(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-new"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "must-not-run"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "pool says hi"},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, fpd.calls, 1, "pool path must be taken exactly once")
	call := fpd.calls[0]
	assert.Equal(t, "owner", call.Key.Owner)
	assert.Equal(t, "repo", call.Key.Repo)
	assert.Equal(t, 7, call.Key.IssueNumber)
	assert.Equal(t, pool.PhaseQA, call.Key.Phase, "Backlog → PhaseQA (non-streaming)")

	require.Len(t, poster.posts, 1)
	assert.Equal(t, "pool says hi", poster.posts[0])
	assert.Empty(t, run.inputs, "bot runner must not be invoked on the pool-served path")
	assert.Empty(t, wt.calls, "worktree resolver must not run on the pool-served path")
	assert.Equal(t, 0, sess.calls, "session resolver must not run on the pool-served path")
	assert.Equal(t, int32(0), fpd.fallbackCount.Load())
}

// TestDispatcher_PoolPath_ReviewMapsToPhaseReview asserts that In Review
// mentions (streaming=true) route to pool.PhaseReview, while everything else
// stays on PhaseQA. This is the dispatcher-side half of the #77 streaming
// derivation.
func TestDispatcher_PoolPath_ReviewMapsToPhaseReview(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-new"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "review reply"},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusInReview
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, fpd.calls, 1)
	assert.Equal(t, pool.PhaseReview, fpd.calls[0].Key.Phase)
}

// TestDispatcher_PoolPath_FallbackInvocation asserts that when the fake
// pool runs the FallbackFunc closure (simulating an Absent / Dead pool),
// the closure resolves worktree + session and calls the bot runner with
// ResumeFallback=true. The dispatcher then posts the resulting AssistantText.
func TestDispatcher_PoolPath_FallbackInvocation(t *testing.T) {
	sess := &fakeSessionResolver{id: "fallback-uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-fb"}
	run := &fakeRunner{out: BotRunOutput{Reply: "from fallback"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		invokeFallback: true,
		src:            pool.DispatchSourceFallback,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	assert.Equal(t, int32(1), fpd.fallbackCount.Load())
	require.Len(t, run.inputs, 1)
	assert.True(t, run.inputs[0].ResumeFallback, "fallback closure must set ResumeFallback=true")
	assert.Equal(t, "fallback-uuid", run.inputs[0].SessionID)
	assert.Equal(t, "/tmp/wt-fb", run.inputs[0].WorktreePath)
	require.Len(t, poster.posts, 1)
	assert.Equal(t, "from fallback", poster.posts[0])
}

// TestDispatcher_PoolPath_BreakerOpenPostsFallback asserts that
// ErrBreakerOpen from DispatchWithFallback short-circuits to the
// user-facing fallback comment without re-running the closure.
func TestDispatcher_PoolPath_BreakerOpenPostsFallback(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		src: pool.DispatchSourceFallback,
		err: pool.ErrBreakerOpen,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	assert.ErrorIs(t, err, pool.ErrBreakerOpen)

	require.Len(t, poster.posts, 1, "breaker open must still surface a user-visible fallback comment")
	assert.Contains(t, poster.posts[0], "pool breaker open", "fallback body must name the stage that failed")
	assert.Empty(t, run.inputs, "breaker-open path must not invoke the bot runner")
}

// TestDispatcher_PoolPath_DispatchErrorPostsFallback covers the generic
// pool-dispatch error path (process-died-mid-turn + fallback also failed).
// The dispatcher must surface a fallback comment and return the wrapped
// error to the poller's log.
func TestDispatcher_PoolPath_DispatchErrorPostsFallback(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	bang := errors.New("pool dispatch boom")
	fpd := &fakePoolDispatcher{
		src: pool.DispatchSourceFallback,
		err: bang,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	assert.ErrorIs(t, err, bang)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "pool dispatch")
}

// TestDispatcher_PoolPath_EmptyReplyPostsFallback covers the #231 (4B)
// salvage-OFF compromise: an empty AssistantText from the pool is never a
// "claude self-acted" turn (the pool path doesn't bind the record-action
// hook files), so it must surface as a user-visible fallback comment.
func TestDispatcher_PoolPath_EmptyReplyPostsFallback(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: ""},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "pool empty reply")
}

// TestDispatcher_PoolPath_RawAPIErrorGuard_BlocksPost verifies the last-resort
// output guard (#280 / #276): when AssistantText contains a raw Anthropic API
// error pattern ("Failed to authenticate. API Error: ..."), the dispatcher must
// NOT post it to GitHub and must instead call postFallback. This guard catches
// any path that lets authentication errors slip through as assistant replies.
func TestDispatcher_PoolPath_RawAPIErrorGuard_BlocksPost(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{
			AssistantText: "Failed to authenticate. API Error: 401 Invalid authentication credentials",
		},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "raw API error guard must return an error to the poller")

	require.Len(t, poster.posts, 1, "must post exactly one fallback comment")
	// The fallback comment must NOT contain the raw authentication error text.
	rawErrText := "Failed to authenticate. API Error:"
	assert.NotContains(t, poster.posts[0], rawErrText,
		"fallback comment must not expose raw authentication error text to GitHub")
}

// TestDispatcher_PoolPath_CommandBoardFooter_AppendedForListedIssue verifies that
// when the dispatcher is configured with a command-board issue number that matches
// the mention's thread, the no-direct-PR footer is appended to the pool prompt.
func TestDispatcher_PoolPath_CommandBoardFooter_AppendedForListedIssue(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-cb"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}

	ev := sampleEvent() // thread.Number == 7 (see sampleEvent in dispatch_test.go)

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		Pool:                     fpd,
		CommandBoardIssueNumbers: []int{7, 100},
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, fpd.calls, 1)
	assert.Contains(t, fpd.calls[0].Prompt, noDirectPRFooter,
		"prompt must contain the no-direct-PR footer for a command-board issue")
}

// TestDispatcher_PoolPath_CommandBoardFooter_NotAppendedForOtherIssue verifies
// that the no-direct-PR footer is NOT appended when the thread is not in the
// command-board list.
func TestDispatcher_PoolPath_CommandBoardFooter_NotAppendedForOtherIssue(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-other"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}

	ev := sampleEvent() // thread.Number == 7

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		Pool:                     fpd,
		CommandBoardIssueNumbers: []int{326, 100}, // 7 not in list
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, fpd.calls, 1)
	assert.NotContains(t, fpd.calls[0].Prompt, noDirectPRFooter,
		"prompt must NOT contain the no-direct-PR footer for a non-command-board issue")
}

// TestDispatcher_PoolPath_CommandBoardFooter_NotAppendedWhenListEmpty verifies
// that the no-direct-PR footer is NOT appended when CommandBoardIssueNumbers is empty.
func TestDispatcher_PoolPath_CommandBoardFooter_NotAppendedWhenListEmpty(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-empty"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
		// CommandBoardIssueNumbers intentionally omitted (nil/empty)
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, fpd.calls, 1)
	assert.NotContains(t, fpd.calls[0].Prompt, noDirectPRFooter,
		"prompt must NOT contain the no-direct-PR footer when no command-board issues configured")
}

// TestDispatcher_PoolPath_RawAPIErrorGuard_DoesNotBlockNormalReply ensures that
// normal assistant replies that happen to contain the word "authenticate" are
// not accidentally blocked by the output guard.
func TestDispatcher_PoolPath_RawAPIErrorGuard_DoesNotBlockNormalReply(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		// Normal reply that mentions authentication but is NOT a raw API error.
		res: pool.Result{AssistantText: "You need to authenticate via OAuth."},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.Len(t, poster.posts, 1)
	assert.Equal(t, "You need to authenticate via OAuth.", poster.posts[0])
}

// TestDispatcher_PoolPath_RawAPIErrorGuard_DoesNotBlockQuotedError verifies
// that an analysis reply which quotes "Failed to authenticate. API Error:"
// inside a code fence (not at the start of the text) is NOT blocked by the
// output guard. This is the false-positive case fixed in #541.
func TestDispatcher_PoolPath_RawAPIErrorGuard_DoesNotBlockQuotedError(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		// Realistic analysis reply: the error string appears in a quoted JSON
		// snippet mid-text, not at the start of the reply.
		res: pool.Result{
			AssistantText: "## 調査結果\n\n原因は Claude API 認証失敗です。\n\n```json\n" +
				`{"result":"Failed to authenticate. API Error: 401 Invalid authentication credentials"}` +
				"\n```\n\n対処方法: トークンを更新してください。",
		},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()),
		"analysis reply quoting error string mid-text must not be blocked")
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "Failed to authenticate. API Error:",
		"the quoted error text must appear in the posted reply")
}

// TestDispatcher_PoolPath_RawAPIErrorGuard_BlocksLeadingErrorText verifies
// that a reply whose trimmed text starts with "Failed to authenticate. API
// Error:" is blocked by the output guard (B-2 regression test for #541).
func TestDispatcher_PoolPath_RawAPIErrorGuard_BlocksLeadingErrorText(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{
			AssistantText: "Failed to authenticate. API Error: 401 Invalid authentication credentials",
		},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "bare API error at start of text must be blocked")
	require.Len(t, poster.posts, 1)
	assert.NotContains(t, poster.posts[0], "Failed to authenticate. API Error:",
		"fallback comment must not expose raw authentication error text")
}

// TestDispatcher_PoolPath_RawAPIErrorGuard_BlocksLeadingWhitespaceError
// verifies that leading whitespace/newlines before the error string do not
// defeat the guard — TrimSpace must be applied before the prefix check (B-3
// regression test for #541).
func TestDispatcher_PoolPath_RawAPIErrorGuard_BlocksLeadingWhitespaceError(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{
			AssistantText: "\n\n  Failed to authenticate. API Error: 401 Invalid authentication credentials",
		},
		src: pool.DispatchSourcePool,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "error text after leading whitespace must still be blocked")
	require.Len(t, poster.posts, 1)
	assert.NotContains(t, poster.posts[0], "Failed to authenticate. API Error:",
		"fallback comment must not expose raw authentication error text")
}

// TestDispatcher_PoolPath_WorktreeResolveErrorStageLabel verifies that when
// the pool returns a Result with ErrorStage=ErrorStageWorktreeResolve the
// dispatcher uses that specific stage label in the fallback comment instead
// of the generic "pool dispatch" label. See #363.
func TestDispatcher_PoolPath_WorktreeResolveErrorStageLabel(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	resolveErr := errors.New("worktree broken")
	fpd := &fakePoolDispatcher{
		res: pool.Result{
			Err:        resolveErr,
			ErrorStage: pool.ErrorStageWorktreeResolve,
		},
		src: pool.DispatchSourceFallback,
		err: resolveErr,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], pool.ErrorStageWorktreeResolve,
		"fallback comment must name the specific stage, not the generic 'pool dispatch' label")
}

// TestDispatcher_PoolPath_RunnerErrorStageLabel verifies that ErrorStage set
// to ErrorStageRunner is surfaced in the fallback comment. See #363.
func TestDispatcher_PoolPath_RunnerErrorStageLabel(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	runErr := errors.New("runner boom")
	fpd := &fakePoolDispatcher{
		res: pool.Result{
			Err:        runErr,
			ErrorStage: pool.ErrorStageRunner,
		},
		src: pool.DispatchSourceFallback,
		err: runErr,
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], pool.ErrorStageRunner,
		"fallback comment must name the runner stage")
}

// TestDispatcher_PoolPath_EmptyErrorStage_FallsBackToPoolDispatchLabel
// verifies backward-compat: when ErrorStage is empty (e.g. old code or
// pool-path errors), the dispatcher still uses "pool dispatch" as the label.
func TestDispatcher_PoolPath_EmptyErrorStage_FallsBackToPoolDispatchLabel(t *testing.T) {
	sess := &fakeSessionResolver{id: "u"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{},
		src: pool.DispatchSourceFallback,
		err: errors.New("unknown"),
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
		Pool:      fpd,
	})
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "pool dispatch",
		"empty ErrorStage must fall back to 'pool dispatch' label")
}

// TestDispatcher_ModelAlias_BypassesPool verifies #364 G4: when a mention
// carries an explicit model alias (e.g. `@s:opus`), the dispatcher routes
// the turn through the legacy on-demand runner instead of the pool, so the
// per-turn model selection takes effect immediately. Pool processes have
// their --model flag fixed at spawn time; bypassing for override turns is
// the option-(c) approach from the Decision Log.
func TestDispatcher_ModelAlias_BypassesPool(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "pool reply"},
		src: pool.DispatchSourcePool,
	}

	ev := sampleEvent()
	ev.ModelAlias = "opus"

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster, Pool: fpd,
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Empty(t, fpd.calls, "pool must NOT be called when ModelAlias is set")
	require.Len(t, run.inputs, 1, "legacy runner must handle the turn")
	assert.Equal(t, "opus", run.inputs[0].ModelAlias)
}

// TestDispatcher_NoModelAlias_UsesPool verifies the complementary case: when
// there is no explicit model alias and a pool is wired, the pool path is used.
func TestDispatcher_NoModelAlias_UsesPool(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "pool reply"},
		src: pool.DispatchSourcePool,
	}

	ev := sampleEvent()
	// ev.ModelAlias is "" by default

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster, Pool: fpd,
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, fpd.calls, 1, "pool must be used when ModelAlias is empty")
	assert.Empty(t, run.inputs, "legacy runner must not be called when pool is used")
}

// TestDispatcher_PoolPath_FallbackPropagatesPhase verifies #364 G1 for the
// fallback path: when the pool's FallbackFunc closure routes a `@s` mention
// (ModelAlias="") through the legacy on-demand runner, the dispatcher must
// surface poolKey.Phase.String() as BotRunInput.PoolPhase so RunBot can
// resolve the same Opus default the pool would have used (instead of the
// legacy Sonnet fallback from ResolveModel(cfg, "")).
func TestDispatcher_PoolPath_FallbackPropagatesPhase(t *testing.T) {
	sess := &fakeSessionResolver{id: "fallback-uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-fb"}
	run := &fakeRunner{out: BotRunOutput{Reply: "fb"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		invokeFallback: true,
		src:            pool.DispatchSourceFallback,
	}

	ev := sampleEvent() // ModelAlias is "" by default → pool path → fallback closure

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster, Pool: fpd,
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Equal(t, int32(1), fpd.fallbackCount.Load(), "fallback must fire")
	require.Len(t, run.inputs, 1)
	// sampleEvent() is not a PR-review thread → streaming=false → PhaseQA.
	assert.Equal(t, pool.PhaseQA.String(), run.inputs[0].PoolPhase,
		"fallback closure must surface poolKey.Phase so RunBot can apply cfg model_qa default")
	assert.Empty(t, run.inputs[0].ModelAlias, "ModelAlias stays empty for plain @s mentions")
}

// TestDispatcher_FallbackPath_CommandBoardSetsDisableEditing verifies #346:
// when the mention's thread is in CommandBoardIssueNumbers and the dispatcher
// takes the fallback path, BotRunInput.DisableEditing must be true so RunBot
// passes --disallowed-tools to claude. This is the deterministic tool-level
// guard that backs up the prompt-level no-direct-PR footer (#355).
func TestDispatcher_FallbackPath_CommandBoardSetsDisableEditing(t *testing.T) {
	sess := &fakeSessionResolver{id: "fb-cb"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-cb"}
	run := &fakeRunner{out: BotRunOutput{Reply: "fb"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		invokeFallback: true,
		src:            pool.DispatchSourceFallback,
	}

	ev := sampleEvent() // thread.Number == 7

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		Pool:                     fpd,
		CommandBoardIssueNumbers: []int{7, 100},
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Equal(t, int32(1), fpd.fallbackCount.Load(), "fallback must fire")
	require.Len(t, run.inputs, 1)
	assert.True(t, run.inputs[0].DisableEditing,
		"command-board issue must route fallback into discussion-only mode")
}

// TestDispatcher_FallbackPath_NonCommandBoardLeavesDisableEditingFalse verifies
// the negative case: a non-command-board issue must NOT have DisableEditing
// set, so the fallback path keeps full editing capability for normal work.
func TestDispatcher_FallbackPath_NonCommandBoardLeavesDisableEditingFalse(t *testing.T) {
	sess := &fakeSessionResolver{id: "fb-non-cb"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-non-cb"}
	run := &fakeRunner{out: BotRunOutput{Reply: "fb"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		invokeFallback: true,
		src:            pool.DispatchSourceFallback,
	}

	ev := sampleEvent() // thread.Number == 7

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		Pool:                     fpd,
		CommandBoardIssueNumbers: []int{326, 100}, // 7 not in list
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Equal(t, int32(1), fpd.fallbackCount.Load(), "fallback must fire")
	require.Len(t, run.inputs, 1)
	assert.False(t, run.inputs[0].DisableEditing,
		"non-command-board issue must keep editing enabled")
}

// fakeCommandBoardChecker records every IsCommandBoard call and returns a
// caller-controlled boolean so dispatcher tests can exercise the #346
// label-detection branch without standing up a real HTTP server.
type fakeCommandBoardChecker struct {
	mu      sync.Mutex
	calls   []ThreadKey
	matches map[ThreadKey]bool
}

func (f *fakeCommandBoardChecker) IsCommandBoard(_ context.Context, t ThreadKey) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, t)
	return f.matches[t]
}

// TestDispatcher_PoolPath_CommandBoardChecker_LabelDetected verifies #346:
// even when the static env-numbers list does NOT contain the mention's issue
// number, the dispatcher honours a CommandBoardChecker that reports true
// (i.e. the issue carries the `claude-command-board` label). This is the
// path that handles newly-created command-board issues without an env
// update / daemon restart.
func TestDispatcher_PoolPath_CommandBoardChecker_LabelDetected(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-cb-label"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}

	ev := sampleEvent() // thread = owner/repo#7
	checker := &fakeCommandBoardChecker{matches: map[ThreadKey]bool{ev.Thread: true}}

	d := NewDispatcher(DispatcherDeps{
		Sessions:            sess,
		Worktrees:           wt,
		Runner:              run,
		Poster:              poster,
		Pool:                fpd,
		CommandBoardChecker: checker,
		// CommandBoardIssueNumbers intentionally empty — the legacy path
		// must NOT match #7 so we know the label checker carried the call.
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, fpd.calls, 1)
	assert.Contains(t, fpd.calls[0].Prompt, noDirectPRFooter,
		"label-only command-board match must still append the no-direct-PR footer")
	require.Len(t, checker.calls, 1, "label checker must be consulted exactly once")
	assert.Equal(t, ev.Thread, checker.calls[0])
}

// TestDispatcher_PoolPath_CommandBoardChecker_LabelMissing verifies the
// negative path: when the checker reports false (no label) and the env list
// does not match either, the prompt stays clean. Together with the previous
// test this proves the OR semantics of the two-tier detection.
func TestDispatcher_PoolPath_CommandBoardChecker_LabelMissing(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-cb-no-label"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}

	ev := sampleEvent()
	checker := &fakeCommandBoardChecker{matches: map[ThreadKey]bool{}}

	d := NewDispatcher(DispatcherDeps{
		Sessions:            sess,
		Worktrees:           wt,
		Runner:              run,
		Poster:              poster,
		Pool:                fpd,
		CommandBoardChecker: checker,
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, fpd.calls, 1)
	assert.NotContains(t, fpd.calls[0].Prompt, noDirectPRFooter,
		"absent label + absent env number must keep the prompt clean")
}

// TestDispatcher_CommandBoardChecker_ShortCircuitsOnEnvHit verifies the
// precedence rule: when the static env-numbers list already matches, the
// dispatcher must NOT call the checker (avoids unnecessary REST traffic on
// every mention of a long-known command-board issue).
func TestDispatcher_CommandBoardChecker_ShortCircuitsOnEnvHit(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-cb-shortcut"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}

	ev := sampleEvent() // thread = owner/repo#7
	checker := &fakeCommandBoardChecker{matches: map[ThreadKey]bool{ev.Thread: true}}

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		Pool:                     fpd,
		CommandBoardIssueNumbers: []int{7, 100}, // env list matches first
		CommandBoardChecker:      checker,
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, fpd.calls, 1)
	assert.Contains(t, fpd.calls[0].Prompt, noDirectPRFooter,
		"env-hit must still produce the footer")
	assert.Empty(t, checker.calls,
		"checker must not be consulted when env list already matched")
}

// TestDispatcher_FallbackPath_CommandBoardChecker_SetsDisableEditing verifies
// the label-only path also propagates DisableEditing through to RunBot on
// the fallback path — i.e. the tool-level guard (--disallowed-tools) fires
// for label-detected command-boards just as it does for env-listed ones.
func TestDispatcher_FallbackPath_CommandBoardChecker_SetsDisableEditing(t *testing.T) {
	sess := &fakeSessionResolver{id: "fb-cb-label"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-cb-label"}
	run := &fakeRunner{out: BotRunOutput{Reply: "fb"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		invokeFallback: true,
		src:            pool.DispatchSourceFallback,
	}

	ev := sampleEvent()
	checker := &fakeCommandBoardChecker{matches: map[ThreadKey]bool{ev.Thread: true}}

	d := NewDispatcher(DispatcherDeps{
		Sessions:            sess,
		Worktrees:           wt,
		Runner:              run,
		Poster:              poster,
		Pool:                fpd,
		CommandBoardChecker: checker,
	})
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Equal(t, int32(1), fpd.fallbackCount.Load(), "fallback must fire")
	require.Len(t, run.inputs, 1)
	assert.True(t, run.inputs[0].DisableEditing,
		"label-detected command-board must also route fallback into discussion-only mode")
}
