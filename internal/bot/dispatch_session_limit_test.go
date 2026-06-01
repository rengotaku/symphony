package bot

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/detectionevent"
	"symphony/internal/runner"
	"symphony/internal/runner/pool"
)

// TestDispatcher_SessionLimitError_DoesNotIncrementTurnCounter asserts the
// primary DoD requirement for #457: when the runner returns ErrClaudeSessionLimit
// the dispatcher must NOT call RecordQuotaTurn — that turn represented "no real
// work" and must not consume the per-window budget.
func TestDispatcher_SessionLimitError_DoesNotIncrementTurnCounter(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   5,
	})
	run := &fakeRunner{err: runner.ErrClaudeSessionLimit}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "session limit must propagate as an error so the poller logs it")

	assert.Equal(t, 0, guard.recordedTurns,
		"session limit must NOT call RecordQuotaTurn (turns_in_window must stay at 5)")
}

// TestDispatcher_NonSessionLimitError_StillReturnsError asserts that a normal
// runner error (not session limit) also does NOT increment the counter — errors
// in general never call recordTurn, and this must not regress.
func TestDispatcher_NonSessionLimitError_StillReturnsError(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   3,
	})
	run := &fakeRunner{err: fmt.Errorf("claude crashed: exit 1")}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "non-session-limit runner error must also propagate")
	assert.Equal(t, 0, guard.recordedTurns,
		"runner error (any) must NOT record a turn — only successful runs do")
}

// TestDispatcher_SuccessfulRun_StillIncrements asserts regression safety:
// a successful claude run still increments turns_in_window exactly once.
func TestDispatcher_SuccessfulRun_StillIncrements(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   5,
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "pong"}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	assert.Equal(t, 1, guard.recordedTurns, "successful run must record exactly one turn")
	assert.Equal(t, 6, guard.recordedTurnsArg, "turns_in_window must advance from 5 to 6")
}

// TestDispatcher_SessionLimit_ConsecutiveDoNotExhaustTurnCap is the DoD
// scenario from #457: 8 consecutive session limit errors produce 0 turn
// increments; 12 subsequent normal responses produce 12 increments; total
// = 12/20, NOT 20/20 — the cap is not exhausted.
func TestDispatcher_SessionLimit_ConsecutiveDoNotExhaustTurnCap(t *testing.T) {
	const maxTurns = 20
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   0,
	})

	// Phase 1: 8 session limit errors — each must NOT increment the counter.
	for i := range 8 {
		run := &fakeRunner{err: runner.ErrClaudeSessionLimit}
		poster := &fakePoster{}
		d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
		err := d.Handle(context.Background(), sampleEvent())
		require.Error(t, err, "session limit turn %d must return error", i+1)
	}
	assert.Equal(t, 0, guard.recordedTurns,
		"8 session limit errors must produce 0 RecordQuotaTurn calls")

	// Phase 2: 12 normal responses — each must increment the counter.
	guard.recordedTurns = 0 // reset call counter for phase 2 clarity
	for i := range 12 {
		run := &fakeRunner{out: BotRunOutput{Reply: fmt.Sprintf("reply %d", i+1)}}
		poster := &fakePoster{}
		d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
		require.NoError(t, d.Handle(context.Background(), sampleEvent()), "normal turn %d must succeed", i+1)
	}
	assert.Equal(t, 12, guard.recordedTurns,
		"12 normal responses must produce 12 RecordQuotaTurn calls")

	// Verify the final TurnsInWindow is 12, not 20.
	finalState := guard.state[guard.keyOf(QuotaKey{Thread: thread7, Mode: sampleEventQuotaMode()})]
	assert.Equal(t, 12, finalState.TurnsInWindow,
		"final turns_in_window must be 12 (not 20) — turn cap not exhausted")
	assert.Less(t, finalState.TurnsInWindow, maxTurns,
		"session must NOT be exhausted after 8 session limits + 12 normal turns")
}

// TestDispatcher_PoolPath_SessionLimitDoesNotIncrementTurnCounter asserts
// that when the pool returns a result with IsSessionLimit=true (pool process
// hit the context limit), the pool path also does NOT call RecordQuotaTurn.
// This covers the edge case where Claude generated partial AssistantText before
// hitting the limit — the partial text must not be posted and must not count.
func TestDispatcher_PoolPath_SessionLimitDoesNotIncrementTurnCounter(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   5,
	})

	fpd := &fakePoolDispatcher{
		// Pool process hit session limit: IsSessionLimit=true, AssistantText
		// is non-empty (partial output before the limit). The fix must detect
		// IsSessionLimit and skip recordTurn even with non-empty text.
		res: pool.Result{
			AssistantText:  "partial response before session limit",
			IsSessionLimit: true,
		},
		src: pool.DispatchSourcePool,
	}
	run := &fakeRunner{out: BotRunOutput{Reply: "must-not-run"}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    run,
		Poster:    poster,
		Guard:     guard,
		Pool:      fpd,
		Throttle:  DefaultThrottle(),
		CostCap:   DefaultCostCap(),
	}).WithNow(fixedNow(now))

	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "pool session limit must propagate as an error")

	assert.Equal(t, 0, guard.recordedTurns,
		"pool session limit must NOT call RecordQuotaTurn")
}

// TestDispatcher_SessionLimitError_RecordsSessionLimitOnlySkipReason asserts
// #517: when the direct runner returns ErrClaudeSessionLimit, the dispatcher
// must call RecordSkipReason with reason="session_limit_only".
func TestDispatcher_SessionLimitError_RecordsSessionLimitOnlySkipReason(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   5,
	})
	run := &fakeRunner{err: runner.ErrClaudeSessionLimit}
	poster := &fakePoster{}

	capture := &skipReasonCapture{}
	rec := detectionevent.NewRecorder(capture)

	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    run,
		Poster:    poster,
		Guard:     guard,
		Throttle:  DefaultThrottle(),
		CostCap:   DefaultCostCap(),
		Detection: rec,
	}).WithNow(fixedNow(now))

	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "session limit must propagate as an error")

	calls := capture.snapshot()
	require.Len(t, calls, 1, "RecordSkipReason must fire once on session limit")
	assert.Equal(t, "issue_comment", calls[0].kind)
	assert.Equal(t, "100", calls[0].externalID, "externalID derives from CommentID=100")
	assert.Equal(t, detectionevent.SkipReasonSessionLimitOnly, calls[0].reason)
}

// TestDispatcher_PoolPath_SessionLimit_RecordsSessionLimitOnlySkipReason asserts
// #517: when the pool returns IsSessionLimit=true, the dispatcher also calls
// RecordSkipReason with reason="session_limit_only".
func TestDispatcher_PoolPath_SessionLimit_RecordsSessionLimitOnlySkipReason(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   5,
	})

	fpd := &fakePoolDispatcher{
		res: pool.Result{
			AssistantText:  "partial response before session limit",
			IsSessionLimit: true,
		},
		src: pool.DispatchSourcePool,
	}
	run := &fakeRunner{out: BotRunOutput{Reply: "must-not-run"}}
	poster := &fakePoster{}

	capture := &skipReasonCapture{}
	rec := detectionevent.NewRecorder(capture)

	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    run,
		Poster:    poster,
		Guard:     guard,
		Pool:      fpd,
		Throttle:  DefaultThrottle(),
		CostCap:   DefaultCostCap(),
		Detection: rec,
	}).WithNow(fixedNow(now))

	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "pool session limit must propagate as an error")

	calls := capture.snapshot()
	require.Len(t, calls, 1, "RecordSkipReason must fire once on pool session limit")
	assert.Equal(t, "issue_comment", calls[0].kind)
	assert.Equal(t, "100", calls[0].externalID)
	assert.Equal(t, detectionevent.SkipReasonSessionLimitOnly, calls[0].reason)
}
