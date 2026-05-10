package bot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGuard is the in-memory GuardStore used by the dispatcher tests in
// this file. It records every mutation so tests can assert on call order
// (e.g. "was MarkWarningPosted called exactly once?").
type fakeGuard struct {
	mu                  sync.Mutex
	state               map[string]ThreadState
	recordedTurns       int
	recordedTotalIn     int64
	recordedTotalOut    int64
	recordedTurnsArg    int
	recordedWindowStart time.Time
	recordedLastResp    time.Time
	warningCalls        int
	costCapCalls        int
	resetCalls          int
	getErr              error
}

func newFakeGuard() *fakeGuard {
	return &fakeGuard{state: map[string]ThreadState{}}
}

func (f *fakeGuard) Get(_ context.Context, key ThreadKey) (ThreadState, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return ThreadState{ThreadKey: key}, false, f.getErr
	}
	st, ok := f.state[key.String()]
	if !ok {
		return ThreadState{ThreadKey: key}, false, nil
	}
	return st, true, nil
}

func (f *fakeGuard) RecordTurn(_ context.Context, key ThreadKey, turnsInWindow int, windowStartedAt, lastResponseAt time.Time, totalIn, totalOut int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordedTurns++
	f.recordedTurnsArg = turnsInWindow
	f.recordedWindowStart = windowStartedAt
	f.recordedLastResp = lastResponseAt
	f.recordedTotalIn = totalIn
	f.recordedTotalOut = totalOut
	st := f.state[key.String()]
	st.ThreadKey = key
	st.TurnsInWindow = turnsInWindow
	st.WindowStartedAt = windowStartedAt
	st.LastResponseAt = lastResponseAt
	st.TotalInputTokens = totalIn
	st.TotalOutputTokens = totalOut
	f.state[key.String()] = st
	return nil
}

func (f *fakeGuard) MarkWarningPosted(_ context.Context, key ThreadKey, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.warningCalls++
	st := f.state[key.String()]
	st.ThreadKey = key
	st.WarningPostedAt = at
	f.state[key.String()] = st
	return nil
}

func (f *fakeGuard) MarkCostCapNotified(_ context.Context, key ThreadKey, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.costCapCalls++
	st := f.state[key.String()]
	st.ThreadKey = key
	st.CostCapNotifiedAt = at
	f.state[key.String()] = st
	return nil
}

func (f *fakeGuard) ResetWindow(_ context.Context, key ThreadKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resetCalls++
	st := f.state[key.String()]
	st.WarningPostedAt = time.Time{}
	f.state[key.String()] = st
	return nil
}

// fixedNow is a deterministic time source for the guarded dispatcher tests.
func fixedNow(t time.Time) func() time.Time { return func() time.Time { return t } }

func newGuardedDispatcher(guard *fakeGuard, run *fakeRunner, poster *fakePoster, throttle Throttle, costCap CostCap, now time.Time) *Dispatcher {
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Issues:    &fakeIssues{},
		Runner:    run,
		Poster:    poster,
		Guard:     guard,
		Throttle:  throttle,
		CostCap:   costCap,
	})
	return d.WithNow(fixedNow(now))
}

// TestDispatcher_BotComment_NotEvenSeen asserts the comment-extraction
// layer drops bot-authored comments before they ever reach the dispatcher.
// This is the load-bearing infinite-loop guard from #21 ("無限ループ防止")
// — it is structurally impossible for the bot to react to its own posts.
func TestDispatcher_BotComment_NotEvenSeen(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 7}
	cases := []struct {
		name string
		user *CommentUser
	}{
		{"bot suffix login", &CommentUser{Login: "symphony-bot-rengotaku[bot]", Type: "User"}},
		{"author type bot", &CommentUser{Login: "any-name", Type: "Bot"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			comments := []Comment{{
				ID:   100,
				Body: "@symphony",
				User: c.user,
			}}
			out := ExtractMentions(thread, comments, 0, []string{"@symphony"})
			assert.Empty(t, out, "bot-authored mentions must be filtered out before the dispatcher sees them")
		})
	}
}

// TestDispatcher_Cooldown_SkipsAndDoesNotPost asserts that a mention
// arriving inside the cooldown is dropped silently — the user is NOT
// spammed with a comment for every connection inside the burst.
func TestDispatcher_Cooldown_SkipsAndDoesNotPost(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.state["owner/repo#7"] = ThreadState{
		ThreadKey:      ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		LastResponseAt: now.Add(-30 * time.Second), // inside the 60s cooldown
	}
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	assert.Empty(t, run.inputs, "claude must not run while the cooldown is active")
	assert.Empty(t, poster.posts, "no comment must be posted on cooldown skip")
	assert.Equal(t, 0, guard.recordedTurns, "no turn is recorded when the run is skipped")
}

// TestDispatcher_TurnCap_PostsWarningOnceAndSkips asserts the per-window
// turn cap behaviour from #21:
//  1. exceed the cap → warning is posted exactly once
//  2. subsequent mentions inside the same window are silently dropped
func TestDispatcher_TurnCap_PostsWarningOnceAndSkips(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.state["owner/repo#7"] = ThreadState{
		ThreadKey:       ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
	}
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)

	// 1st mention → warning posted
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "上限")
	assert.Equal(t, 1, guard.warningCalls)

	// 2nd mention inside the same window → silent
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	assert.Len(t, poster.posts, 1, "warning must be posted exactly once per window")
	assert.Equal(t, 1, guard.warningCalls)
	assert.Empty(t, run.inputs, "claude must not run while the turn cap is breached")
}

// TestDispatcher_CostCap_NotifiesOnceAndSkips covers the token cap path:
// the first cap-exceeding mention posts a notice and persists
// cost_cap_notified_at; subsequent mentions are silent.
func TestDispatcher_CostCap_NotifiesOnceAndSkips(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.state["owner/repo#7"] = ThreadState{
		ThreadKey:        ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		TotalInputTokens: DefaultBotTokenCapInput,
	}
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)

	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "上限")
	assert.Equal(t, 1, guard.costCapCalls)
	assert.Empty(t, run.inputs, "claude must not run when the cost cap is breached")

	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	assert.Len(t, poster.posts, 1, "cap notice must be posted exactly once")
	assert.Equal(t, 1, guard.costCapCalls)
}

// TestDispatcher_HappyPath_RecordsTurnAndAccumulatesTokens asserts that
// a successful run advances the turn counter and accumulates token usage
// against the thread state. Without this the cost-cap guard never fires.
func TestDispatcher_HappyPath_RecordsTurnAndAccumulatesTokens(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.state["owner/repo#7"] = ThreadState{
		ThreadKey:         ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		LastResponseAt:    now.Add(-2 * time.Minute),
		WindowStartedAt:   now.Add(-time.Hour),
		TurnsInWindow:     3,
		TotalInputTokens:  10_000,
		TotalOutputTokens: 2_000,
	}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok", InputTokens: 5_000, OutputTokens: 1_500}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Equal(t, 1, guard.recordedTurns)
	assert.Equal(t, 4, guard.recordedTurnsArg, "turn count increments")
	assert.Equal(t, int64(15_000), guard.recordedTotalIn, "input tokens accumulate")
	assert.Equal(t, int64(3_500), guard.recordedTotalOut, "output tokens accumulate")
	assert.Equal(t, now, guard.recordedLastResp, "last_response_at uses dispatcher's clock")
}

// TestDispatcher_WindowRoll_ResetsWarningFlag asserts that when the 24h
// window expires, the dispatcher tells the store to clear the warning
// flag so the next breach posts a fresh warning.
func TestDispatcher_WindowRoll_ResetsWarningFlag(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.state["owner/repo#7"] = ThreadState{
		ThreadKey:       ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		LastResponseAt:  now.Add(-25 * time.Hour),
		WindowStartedAt: now.Add(-25 * time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
		WarningPostedAt: now.Add(-24 * time.Hour),
	}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	assert.Equal(t, 1, guard.resetCalls, "expired window must reset the warning flag")
	assert.Equal(t, 1, guard.recordedTurnsArg, "turn count restarts at 1 after roll")
	assert.Equal(t, now, guard.recordedWindowStart)
}

// TestDispatcher_GuardReadFailure_ProceedsUnguarded asserts that a
// transient store read error does not black-hole the user: the
// dispatcher logs and falls through to the legacy unguarded path.
func TestDispatcher_GuardReadFailure_ProceedsUnguarded(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.getErr = errors.New("db locked")
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 1, "claude must still run on a transient guard read error")
	require.Len(t, poster.posts, 1)
	assert.Equal(t, "ok", poster.posts[0])
}

// TestDispatcher_ConfigOverride_TightCooldownFires asserts that a
// shorter cooldown threshold (e.g. set via SYMPHONY_BOT_COOLDOWN) is
// honored end-to-end through ThrottleFromConfig.
func TestDispatcher_ConfigOverride_TightCooldownFires(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.state["owner/repo#7"] = ThreadState{
		ThreadKey:      ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		LastResponseAt: now.Add(-90 * time.Second),
	}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	tight := Throttle{Cooldown: 5 * time.Minute, MaxTurns: 20, WindowWidth: 24 * time.Hour}
	d := newGuardedDispatcher(guard, run, poster, tight, DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	assert.Empty(t, run.inputs, "tighter cooldown override must skip a turn the default would have allowed")
}
