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

	"symphony/internal/detectionevent"
	"symphony/internal/metrics"
)

// skipReasonCapture is a test-local stub that captures UpdateDetectionEventSkipReason
// calls without touching a real database, so dispatch_guards tests can assert that
// RecordSkipReason fires with the correct arguments (#517).
type skipReasonCapture struct {
	mu    sync.Mutex
	calls []capturedSkipCall
}

type capturedSkipCall struct {
	kind, externalID, reason string
}

func (s *skipReasonCapture) InsertDetectionEvent(_ context.Context, _ metrics.DetectionEventInsert) error {
	return nil
}
func (s *skipReasonCapture) UpdateDetectionEventStarted(_ context.Context, _, _ string) error {
	return nil
}
func (s *skipReasonCapture) UpdateDetectionEventCompleted(_ context.Context, _, _ string) error {
	return nil
}
func (s *skipReasonCapture) UpdateDetectionEventSkipReason(_ context.Context, kind, externalID, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, capturedSkipCall{kind, externalID, reason})
	return nil
}

func (s *skipReasonCapture) snapshot() []capturedSkipCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]capturedSkipCall, len(s.calls))
	copy(out, s.calls)
	return out
}

// fakeGuard is the in-memory GuardStore used by the dispatcher tests in
// this file. It records every mutation so tests can assert on call order
// (e.g. "was MarkQuotaWarning called exactly once?").
//
// Since #60 the store is keyed by (thread, mode); the recordedXxx fields
// hold the most recent RecordQuotaTurn arguments for backwards-compatible
// assertions in tests that only exercise a single mode.
type fakeGuard struct {
	mu                  sync.Mutex
	state               map[string]QuotaState
	recordedTurns       int
	recordedTotalIn     int64
	recordedTotalOut    int64
	recordedTurnsArg    int
	recordedWindowStart time.Time
	recordedLastResp    time.Time
	recordedMode        QuotaMode
	warningCalls        int
	costCapCalls        int
	resetCalls          int
	getErr              error
}

func newFakeGuard() *fakeGuard {
	return &fakeGuard{state: map[string]QuotaState{}}
}

func (f *fakeGuard) keyOf(k QuotaKey) string {
	return k.Thread.String() + "|" + string(k.Mode)
}

func (f *fakeGuard) GetQuota(_ context.Context, key QuotaKey) (QuotaState, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return QuotaState{Key: key}, false, f.getErr
	}
	st, ok := f.state[f.keyOf(key)]
	if !ok {
		return QuotaState{Key: key}, false, nil
	}
	return st, true, nil
}

func (f *fakeGuard) RecordQuotaTurn(_ context.Context, key QuotaKey, turnsInWindow int, windowStartedAt, lastResponseAt time.Time, totalIn, totalOut int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordedTurns++
	f.recordedTurnsArg = turnsInWindow
	f.recordedWindowStart = windowStartedAt
	f.recordedLastResp = lastResponseAt
	f.recordedTotalIn = totalIn
	f.recordedTotalOut = totalOut
	f.recordedMode = key.Mode
	st := f.state[f.keyOf(key)]
	st.Key = key
	st.TurnsInWindow = turnsInWindow
	st.WindowStartedAt = windowStartedAt
	st.LastResponseAt = lastResponseAt
	st.TotalInputTokens = totalIn
	st.TotalOutputTokens = totalOut
	f.state[f.keyOf(key)] = st
	return nil
}

func (f *fakeGuard) MarkQuotaWarning(_ context.Context, key QuotaKey, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.warningCalls++
	st := f.state[f.keyOf(key)]
	st.Key = key
	st.WarningPostedAt = at
	f.state[f.keyOf(key)] = st
	return nil
}

func (f *fakeGuard) MarkQuotaCostCap(_ context.Context, key QuotaKey, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.costCapCalls++
	st := f.state[f.keyOf(key)]
	st.Key = key
	st.CostCapNotifiedAt = at
	f.state[f.keyOf(key)] = st
	return nil
}

func (f *fakeGuard) ResetQuotaWindow(_ context.Context, key QuotaKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resetCalls++
	st := f.state[f.keyOf(key)]
	st.WarningPostedAt = time.Time{}
	f.state[f.keyOf(key)] = st
	return nil
}

// seedQuota writes a starting QuotaState into the fake guard at the
// given (thread, mode) bucket. Used by the dispatcher tests below to
// pre-position counters before invoking Handle.
func (f *fakeGuard) seedQuota(thread ThreadKey, mode QuotaMode, state QuotaState) {
	state.Key = QuotaKey{Thread: thread, Mode: mode}
	f.state[f.keyOf(state.Key)] = state
}

// fixedNow is a deterministic time source for the guarded dispatcher tests.
func fixedNow(t time.Time) func() time.Time { return func() time.Time { return t } }

func newGuardedDispatcher(guard *fakeGuard, run *fakeRunner, poster *fakePoster, throttle Throttle, costCap CostCap, now time.Time) *Dispatcher {
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    run,
		Poster:    poster,
		Guard:     guard,
		Throttle:  throttle,
		CostCap:   costCap,
	})
	return d.WithNow(fixedNow(now))
}

// newGuardedDispatcherWithReactor mirrors newGuardedDispatcher but wires
// in a reactor so cooldown-reaction (#87) assertions can be made.
func newGuardedDispatcherWithReactor(guard *fakeGuard, run *fakeRunner, poster *fakePoster, reactor MentionReactor, throttle Throttle, costCap CostCap, now time.Time) *Dispatcher {
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    run,
		Poster:    poster,
		Reactor:   reactor,
		Guard:     guard,
		Throttle:  throttle,
		CostCap:   costCap,
	})
	return d.WithNow(fixedNow(now))
}

// thread7 is the canonical ThreadKey used by these tests; it lines up
// with sampleEvent() in dispatch_test.go.
var thread7 = ThreadKey{NameWithOwner: "owner/repo", Number: 7}

// sampleAutoTriggeredEvent returns a MentionEvent with AutoTriggered=true,
// simulating an internal system path (e.g. InReviewCIRunner). Used to test
// that cooldown still applies to non-user-origin mentions after #412 案D.
func sampleAutoTriggeredEvent() MentionEvent {
	ev := sampleEvent()
	ev.AutoTriggered = true
	return ev
}

// sampleEventBacklog returns the same MentionEvent as sampleEvent() —
// the Status is Backlog, so the dispatcher resolves Mode = IssueOps and
// the quota bucket is QuotaModeIssueOps.
func sampleEventQuotaMode() QuotaMode { return QuotaModeIssueOps }

// TestDispatcher_BotComment_NotEvenSeen asserts the comment-extraction
// layer drops bot-authored comments before they ever reach the dispatcher.
// This is the load-bearing infinite-loop guard from #21 ("無限ループ防止")
// — it is structurally impossible for the bot to react to its own posts.
func TestDispatcher_BotComment_NotEvenSeen(t *testing.T) {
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
			out := ExtractMentions(thread7, comments, 0, []string{"@symphony"}, nil, []string{"any-name"})
			assert.Empty(t, out, "bot-authored mentions must be filtered out before the dispatcher sees them")
		})
	}
}

// TestDispatcher_Cooldown_SkipsAndDoesNotPost asserts that an auto-triggered
// mention arriving inside the cooldown is dropped silently. After #412 案D
// the cooldown only applies to auto-triggered (non-user-origin) mentions.
func TestDispatcher_Cooldown_SkipsAndDoesNotPost(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: now.Add(-30 * time.Second), // inside the 60s cooldown
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleAutoTriggeredEvent()))

	assert.Empty(t, run.inputs, "claude must not run while the cooldown is active")
	assert.Empty(t, poster.posts, "no comment must be posted on cooldown skip")
	assert.Equal(t, 0, guard.recordedTurns, "no turn is recorded when the run is skipped")
}

// TestDispatcher_Cooldown_AddsConfusedReaction asserts #87: on a cooldown
// silent-drop for an auto-triggered mention the dispatcher invokes
// AddCooldownReaction. After #412 案D user-origin mentions bypass cooldown
// entirely, so only auto-triggered mentions can trigger the 😕 reaction.
func TestDispatcher_Cooldown_AddsConfusedReaction(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: now.Add(-30 * time.Second),
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}
	reactor := &fakeReactor{}

	d := newGuardedDispatcherWithReactor(guard, run, poster, reactor, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleAutoTriggeredEvent()))

	// #514 candidate B: entry 👀 fires first (fail-stop), then 😕 on cooldown drop.
	require.Len(t, reactor.snapshot(), 1, "entry 👀 reaction must fire exactly once before cooldown check")
	require.Len(t, reactor.cooldownSnapshot(), 1, "cooldown skip must trigger AddCooldownReaction exactly once")
	assert.Empty(t, poster.posts, "regression: cooldown skip must remain silent (no reply / fallback comment)")
	assert.Empty(t, run.inputs, "regression: cooldown skip must not invoke claude")
}

// TestDispatcher_Cooldown_ReactionFailureStillSilentDrops asserts the
// best-effort contract: even when AddCooldownReaction returns an error
// (5xx on the reaction endpoint, missing `reactions:write` scope, …) the
// dispatcher must still silently drop the auto-triggered mention without
// posting a fallback comment. A reaction failure is cosmetic and must not
// regress the silent-drop guarantee.
func TestDispatcher_Cooldown_ReactionFailureStillSilentDrops(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: now.Add(-30 * time.Second),
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}
	reactor := &fakeReactor{cooldownErr: errors.New("HTTP 503")}

	d := newGuardedDispatcherWithReactor(guard, run, poster, reactor, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleAutoTriggeredEvent()))

	require.Len(t, reactor.cooldownSnapshot(), 1)
	assert.Empty(t, poster.posts, "reaction failure must NOT degrade into a fallback comment")
	assert.Empty(t, run.inputs)
}

// TestDispatcher_Cooldown_RecordsCooldownDroppedEvent asserts #413: on a
// cooldown silent-drop the dispatcher records a bot.dispatch.cooldown_dropped
// event with observability fields needed to analyse mention timing vs
// LastResponseAt (parent #412 論点 #1).
func TestDispatcher_Cooldown_RecordsCooldownDroppedEvent(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	lastResponseAt := now.Add(-30 * time.Second)
	mentionCreatedAt := now.Add(-5 * time.Second)

	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: lastResponseAt,
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}
	reactor := &fakeReactor{}

	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })
	eventRec := NewEventRecorder(ms)

	ev := sampleAutoTriggeredEvent()
	ev.CreatedAt = mentionCreatedAt

	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    run,
		Poster:    poster,
		Reactor:   reactor,
		Guard:     guard,
		Throttle:  DefaultThrottle(),
		CostCap:   DefaultCostCap(),
		Events:    eventRec,
	})
	d = d.WithNow(fixedNow(now))

	require.NoError(t, d.Handle(context.Background(), ev))

	ctx := context.Background()
	events, err := ms.ListBotEvents(ctx, thread7.String(), 0)
	require.NoError(t, err)

	var dropped *metrics.BotEvent
	for i := range events {
		if events[i].Event == "bot.dispatch.cooldown_dropped" {
			e := events[i]
			dropped = &e
			break
		}
	}
	require.NotNil(t, dropped, "bot.dispatch.cooldown_dropped must be recorded on cooldown drop")
	assert.Equal(t, ev.CommentID, dropped.CommentID, "comment_id must match the mention")

	body := dropped.Body
	assert.True(t, strings.Contains(body, "last_response_at="), "body must contain last_response_at: %s", body)
	assert.True(t, strings.Contains(body, "cooldown_remaining_sec="), "body must contain cooldown_remaining_sec: %s", body)
	assert.True(t, strings.Contains(body, "mention_created_at="), "body must contain mention_created_at: %s", body)
	assert.True(t, strings.Contains(body, "mention_vs_last_response_sec="), "body must contain mention_vs_last_response_sec: %s", body)

	// remaining = 60s cooldown - 30s elapsed = 30s
	assert.True(t, strings.Contains(body, "cooldown_remaining_sec=30"), "cooldown_remaining_sec must be 30: %s", body)
	// mention_created_at is 5s before now, lastResponseAt is 30s before now
	// mentionVsLastResp = mentionCreatedAt - lastResponseAt = (-5s) - (-30s) = +25s
	assert.True(t, strings.Contains(body, "mention_vs_last_response_sec=25"), "mention_vs_last_response_sec must be 25: %s", body)

	// Regression: existing behaviour unchanged
	assert.Empty(t, run.inputs, "claude must not run on cooldown drop")
	assert.Empty(t, poster.posts, "no reply comment on cooldown drop")
}

// TestDispatcher_QueuedMention_BypassesCooldown asserts #339 + cooldown fix:
// a mention that had to wait behind an in-flight one (TryLock failed → queued)
// must NOT be dropped by the cooldown that the in-flight mention triggered.
func TestDispatcher_QueuedMention_BypassesCooldown(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	// Seed cooldown active: last response was 30s ago (inside 60s cooldown).
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: now.Add(-30 * time.Second),
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "queued reply"}}
	poster := &fakePoster{}
	reactor := &fakeReactor{}

	d := newGuardedDispatcherWithReactor(guard, run, poster, reactor, DefaultThrottle(), DefaultCostCap(), now)

	// Hold the thread mutex directly to simulate an in-flight mention so that
	// the next Handle call will block on Lock() (TryLock fails → queued=true).
	mu := d.threadMutex(thread7)
	mu.Lock()

	done := make(chan error, 1)
	go func() {
		done <- d.Handle(context.Background(), sampleEvent())
	}()

	// Give the goroutine time to reach Lock() and block.
	time.Sleep(20 * time.Millisecond)

	// Release the mutex — Handle unblocks, TryLock had failed → queued=true.
	mu.Unlock()

	require.NoError(t, <-done)

	// The queued mention must have bypassed cooldown and invoked claude.
	assert.Len(t, run.inputs, 1, "queued mention must bypass cooldown and invoke claude")
	assert.Empty(t, reactor.cooldownSnapshot(), "no 😕 reaction on queued mention")
}

// TestDispatcher_UserMention_BypassesCooldownAfterRecentResponse asserts
// #412 案D: a user-origin mention (AutoTriggered=false, the default) is
// never dropped by the cooldown guard, even when LastResponseAt was just
// 1 second ago. This is the exact scenario that slipped through the #350
// fix — the poller detected the mention right after the mutex was released
// (TryLock succeeded → queued=false) but inside the 60s cooldown window.
func TestDispatcher_UserMention_BypassesCooldownAfterRecentResponse(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	// Seed cooldown active with response just 1 second ago (the exact bug scenario).
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: now.Add(-1 * time.Second),
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "user reply"}}
	poster := &fakePoster{}
	reactor := &fakeReactor{}

	d := newGuardedDispatcherWithReactor(guard, run, poster, reactor, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	assert.Len(t, run.inputs, 1, "user-origin mention must bypass cooldown and invoke claude")
	assert.Empty(t, reactor.cooldownSnapshot(), "no 😕 reaction on user-origin mention bypass")
}

// TestDispatcher_AutoTriggeredMention_RespectsCooldown asserts #412 案D
// complement: cooldown suppression only applies to user-origin mentions.
// An auto-triggered mention (AutoTriggered=true, e.g. InReviewCIRunner)
// must still be dropped when inside the cooldown window.
func TestDispatcher_AutoTriggeredMention_RespectsCooldown(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: now.Add(-30 * time.Second), // inside the 60s cooldown
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}
	reactor := &fakeReactor{}

	d := newGuardedDispatcherWithReactor(guard, run, poster, reactor, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleAutoTriggeredEvent()))

	assert.Empty(t, run.inputs, "auto-triggered mention must still be dropped by cooldown")
	require.Len(t, reactor.cooldownSnapshot(), 1, "auto-triggered mention must get 😕 reaction on cooldown drop")
}

// TestDispatcher_TurnCap_PostsWarningOnceAndSkips asserts the per-window
// turn cap behaviour from #21:
//  1. exceed the cap → warning is posted exactly once
//  2. subsequent mentions inside the same window are silently dropped
func TestDispatcher_TurnCap_PostsWarningOnceAndSkips(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
	})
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
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		TotalInputTokens: DefaultBotTokenCapInput,
	})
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
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:    now.Add(-2 * time.Minute),
		WindowStartedAt:   now.Add(-time.Hour),
		TurnsInWindow:     3,
		TotalInputTokens:  10_000,
		TotalOutputTokens: 2_000,
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "ok", InputTokens: 5_000, OutputTokens: 1_500}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Equal(t, 1, guard.recordedTurns)
	assert.Equal(t, 4, guard.recordedTurnsArg, "turn count increments")
	assert.Equal(t, int64(15_000), guard.recordedTotalIn, "input tokens accumulate")
	assert.Equal(t, int64(3_500), guard.recordedTotalOut, "output tokens accumulate")
	assert.Equal(t, now, guard.recordedLastResp, "last_response_at uses dispatcher's clock")
	assert.Equal(t, sampleEventQuotaMode(), guard.recordedMode, "turn lands in the resolved mode's bucket")
}

// TestDispatcher_WindowRoll_ResetsWarningFlag asserts that when the 24h
// window expires, the dispatcher tells the store to clear the warning
// flag so the next breach posts a fresh warning.
func TestDispatcher_WindowRoll_ResetsWarningFlag(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-25 * time.Hour),
		WindowStartedAt: now.Add(-25 * time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
		WarningPostedAt: now.Add(-24 * time.Hour),
	})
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
	assert.Contains(t, poster.posts[0], "ok", "reply body must contain the claude response")
}

// TestDispatcher_ConfigOverride_TightCooldownFires asserts that a
// shorter cooldown threshold (e.g. set via SYMPHONY_BOT_COOLDOWN) is
// honored end-to-end through ThrottleFromConfig. Uses an auto-triggered
// event because user-origin mentions bypass cooldown (#412 案D).
func TestDispatcher_ConfigOverride_TightCooldownFires(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: now.Add(-90 * time.Second),
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	tight := Throttle{Cooldown: 5 * time.Minute, MaxTurns: 20, WindowWidth: 24 * time.Hour}
	d := newGuardedDispatcher(guard, run, poster, tight, DefaultCostCap(), now)
	require.NoError(t, d.Handle(context.Background(), sampleAutoTriggeredEvent()))

	assert.Empty(t, run.inputs, "tighter cooldown override must skip a turn the default would have allowed")
}

// TestDispatcher_ModeBuckets_IndependentCounters asserts that turns
// recorded under one mode do NOT affect another mode's bucket. This is
// the load-bearing #60 guarantee: PR Ops consuming turns must not
// freeze Q&A and vice versa.
func TestDispatcher_ModeBuckets_IndependentCounters(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	// pr_ops bucket already at the cap; issue_ops bucket is fresh.
	guard.seedQuota(thread7, QuotaModePROps, QuotaState{
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)

	// sampleEvent uses Status=Backlog → mode=issue_ops, so the pr_ops
	// cap must not interfere.
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, run.inputs, 1, "issue_ops mention must not be gated by pr_ops counters")
	assert.Equal(t, QuotaModeIssueOps, guard.recordedMode, "turn lands in issue_ops bucket")
	assert.Equal(t, 1, guard.recordedTurnsArg)
}

// TestDispatcher_PerModeOverride_TightCapFiresInOneMode_NotAnother
// covers the per-mode cap override surface: setting a tighter
// max_turns_per_window on PR Ops only must not affect the Issue Ops
// path on the same thread.
func TestDispatcher_PerModeOverride_TightCapFiresInOneMode_NotAnother(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	// issue_ops bucket is at 5 turns. Default cap is 20 — would allow.
	// Per-mode override below sets issue_ops cap to 5 — should now block.
	guard.seedQuota(thread7, QuotaModeIssueOps, QuotaState{
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   5,
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	tight := Throttle{Cooldown: time.Minute, MaxTurns: 5, WindowWidth: 24 * time.Hour}
	loose := DefaultThrottle()
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    run,
		Poster:    poster,
		Guard:     guard,
		Throttle:  loose,
		CostCap:   DefaultCostCap(),
		Throttles: map[QuotaMode]Throttle{
			QuotaModeIssueOps: tight,
		},
	}).WithNow(fixedNow(now))

	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	assert.Empty(t, run.inputs, "issue_ops cap=5 must fire on the 6th attempt")
	require.Len(t, poster.posts, 1, "turn cap warning posts once")
	assert.Contains(t, poster.posts[0], "上限")
}

// TestDispatcher_TurnCap_RecordsThrottleSkippedSkipReason asserts #517: when
// the turn cap is hit (ThrottleSkipTurnCap), the dispatcher calls
// RecordSkipReason with reason="throttle_skipped". This covers both the first
// breach (warning posted) and subsequent mentions (WarningAlreadyPosted=true).
func TestDispatcher_TurnCap_RecordsThrottleSkippedSkipReason(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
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

	ev := sampleEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := capture.snapshot()
	require.Len(t, calls, 1, "RecordSkipReason must fire once on turn cap")
	assert.Equal(t, "issue_comment", calls[0].kind)
	assert.Equal(t, "100", calls[0].externalID, "externalID derives from CommentID=100")
	assert.Equal(t, detectionevent.SkipReasonThrottleSkipped, calls[0].reason)

	// Second call (WarningAlreadyPosted=true) must also record the reason.
	require.NoError(t, d.Handle(context.Background(), ev))
	calls2 := capture.snapshot()
	assert.Len(t, calls2, 2, "RecordSkipReason must fire on every throttle-skipped mention")
	assert.Equal(t, detectionevent.SkipReasonThrottleSkipped, calls2[1].reason)
}

// TestDispatcher_TurnCap_RecordsThrottleSkipped_WithDetectionKind asserts that
// when MentionEvent carries DetectionKind and DetectionExternalID (e.g. synthetic),
// RecordSkipReason uses those values instead of the defaults (#517).
func TestDispatcher_TurnCap_RecordsThrottleSkipped_WithDetectionKind(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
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

	ev := sampleEvent()
	ev.DetectionKind = "synthetic"
	ev.DetectionExternalID = "synthetic-owner_repo_7-99999"
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := capture.snapshot()
	require.Len(t, calls, 1)
	assert.Equal(t, "synthetic", calls[0].kind)
	assert.Equal(t, "synthetic-owner_repo_7-99999", calls[0].externalID)
	assert.Equal(t, detectionevent.SkipReasonThrottleSkipped, calls[0].reason)
}

// TestDispatcher_TurnCap_NilDetection_DoesNotPanic asserts that a nil
// detection recorder (legacy callers that don't set Detection) is safe (#517).
func TestDispatcher_TurnCap_NilDetection_DoesNotPanic(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
	})
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakePoster{}

	// Detection not set → nil Recorder → must be a no-op, not a panic.
	d := newGuardedDispatcher(guard, run, poster, DefaultThrottle(), DefaultCostCap(), now)

	assert.NotPanics(t, func() {
		_ = d.Handle(context.Background(), sampleEvent())
	})
}
