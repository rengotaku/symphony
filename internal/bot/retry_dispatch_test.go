package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// --- fakes ------------------------------------------------------------------

type fakeRetryStore struct {
	cause   string
	attempt int
	err     error
}

func (f *fakeRetryStore) LastRunForItem(_ context.Context, _ string) (cause string, attempt int, rateLimitResetAt int64, finishedAt time.Time, err error) {
	return f.cause, f.attempt, 0, time.Time{}, f.err
}

type fakeRetryScheduler struct {
	allowed    bool
	denyReason string
}

func (f *fakeRetryScheduler) RetryQuotaOK(_ context.Context, _ string, _ int, _ time.Time) (allowed bool, denyReason string) {
	return f.allowed, f.denyReason
}

type fakeStatusFlipper struct {
	calls []string // optionIDs passed to FlipStatus
	err   error
}

func (f *fakeStatusFlipper) FlipStatus(_ context.Context, _, optionID string) error {
	f.calls = append(f.calls, optionID)
	return f.err
}

// --- parser tests (#119 grammar) -------------------------------------------

// TestParseMention_RetryVariants covers the @<alias>:<model> retry /
// retry:force suffix grammar added by #119. The existing Q&A and slash-command
// forms must keep working unchanged.
func TestParseMention_RetryVariants(t *testing.T) {
	aliases := []string{"s"}
	models := []string{"opus", "sonnet"}

	cases := []struct {
		name         string
		body         string
		wantMatch    bool
		wantModel    string
		wantSlashCmd string
		wantCmd      CommandKind
	}{
		{"bare alias → query", "@s", true, "", "", CommandQuery},
		{"model alias only → query", "@s:opus", true, "opus", "", CommandQuery},
		{"retry → CommandRetry", "@s:opus retry", true, "opus", "", CommandRetry},
		{"retry with extra text → CommandRetry", "@s:opus retry please", true, "opus", "", CommandRetry},
		{"retry:force → CommandRetryForce", "@s:opus retry:force", true, "opus", "", CommandRetryForce},
		{"retry:force with extra text → CommandRetryForce", "@s:opus retry:force extra", true, "opus", "", CommandRetryForce},
		{"retry on other model → CommandRetry", "@s:sonnet retry", true, "sonnet", "", CommandRetry},
		{"retry:force on other model → CommandRetryForce", "@s:sonnet retry:force", true, "sonnet", "", CommandRetryForce},
		{"invalid suffix → not matched", "@s:opus retryyy", false, "", "", CommandQuery},
		{"invalid model → not matched", "@s:haiku retry", false, "", "", CommandQuery},
		{"retry without model → not matched", "@s retry", false, "", "", CommandQuery},
		{"retry:force without model → not matched", "@s retry:force", false, "", "", CommandQuery},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			matched, model, slashCmd, cmd := ParseMention(tc.body, aliases, models)
			assert.Equal(t, tc.wantMatch, matched, "matched")
			assert.Equal(t, tc.wantModel, model, "modelAlias")
			assert.Equal(t, tc.wantSlashCmd, slashCmd, "slashCmd")
			assert.Equal(t, tc.wantCmd, cmd, "CommandKind")
		})
	}
}

// --- dispatch tests ---------------------------------------------------------

func retryBaseEvent() MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind:         SourceKindIssueConversation,
		CommentID:          500,
		AuthorLogin:        "alice",
		Body:               "@s:opus retry",
		IssueTitle:         "Fix the thing",
		ItemStatusOptionID: config.StatusFailed,
		ProjectItemID:      "PVTI_abc",
		Command:            CommandRetry,
	}
}

func newRetryDispatcher(store *fakeRetryStore, sched *fakeRetryScheduler, flipper *fakeStatusFlipper, guard *fakeGuard, reactor *fakeReactor) *Dispatcher {
	d := NewDispatcher(DispatcherDeps{
		// Required stubs so Handle doesn't bail on nil-check.
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    &fakePoster{},
		Reactor:   reactor,
		Guard:     guard,
		// Set the default throttle so cooldown tests see a non-zero Cooldown.
		Throttle:       DefaultThrottle(),
		RetryStore:     store,
		RetryScheduler: sched,
		StatusFlipper:  flipper,
	})
	return d
}

// TestHandleRetry_MentionCause_Accepted verifies that CommandRetry on a
// mention-class cause (no_pr_created) succeeds: 👀 reaction is added and
// the status is flipped to Ready.
func TestHandleRetry_MentionCause_Accepted(t *testing.T) {
	store := &fakeRetryStore{cause: "no_pr_created", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Len(t, reactor.snapshot(), 1, "exactly one 👀 reaction expected")
	assert.Empty(t, reactor.cooldownSnapshot(), "no 😕 reaction on success")
	require.Len(t, flipper.calls, 1)
	assert.Equal(t, config.StatusReady, flipper.calls[0], "status must flip to Ready")
}

// TestHandleRetry_InfraCause_CommandRetry_Rejected verifies that CommandRetry
// (not force) on an infra-class cause (runtime_error) is rejected with 😕.
func TestHandleRetry_InfraCause_CommandRetry_Rejected(t *testing.T) {
	store := &fakeRetryStore{cause: "runtime_error", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Empty(t, reactor.snapshot(), "no 👀 on rejection")
	assert.Len(t, reactor.cooldownSnapshot(), 1, "one 😕 on infra-cause rejection")
	assert.Empty(t, flipper.calls, "status must not flip")
}

// TestHandleRetry_InfraCause_RetryForce_Accepted verifies that retry:force on
// an infra-class cause is accepted.
func TestHandleRetry_InfraCause_RetryForce_Accepted(t *testing.T) {
	store := &fakeRetryStore{cause: "runtime_error", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	ev.Command = CommandRetryForce

	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Len(t, reactor.snapshot(), 1, "one 👀 on retry:force success")
	assert.Empty(t, reactor.cooldownSnapshot(), "no 😕 on success")
	require.Len(t, flipper.calls, 1)
	assert.Equal(t, config.StatusReady, flipper.calls[0])
}

// TestHandleRetry_QuotaExceeded verifies that a rejected quota check results
// in a 😕 reaction and no status flip.
func TestHandleRetry_QuotaExceeded(t *testing.T) {
	store := &fakeRetryStore{cause: "no_pr_created", attempt: 5}
	sched := &fakeRetryScheduler{allowed: false, denyReason: "attempt 6 exceeds max_attempts=2"}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Empty(t, reactor.snapshot(), "no 👀 when quota exceeded")
	assert.Len(t, reactor.cooldownSnapshot(), 1, "😕 on quota exceeded")
	assert.Empty(t, flipper.calls, "status must not flip")
}

// TestHandleRetry_Cooldown_SecondMention verifies that a second retry mention
// within the cooldown window is rejected with 😕.
func TestHandleRetry_Cooldown_SecondMention(t *testing.T) {
	store := &fakeRetryStore{cause: "no_pr_created", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	// Pre-seed the QA quota state with a recent LastResponseAt so the
	// second mention falls within the cooldown window.
	recentTime := time.Now().Add(-10 * time.Second) // 10s ago < 60s cooldown
	qk := QuotaKey{Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 7}, Mode: QuotaModeQA}
	guard.state[guard.keyOf(qk)] = QuotaState{
		Key:            qk,
		LastResponseAt: recentTime,
	}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Empty(t, reactor.snapshot(), "no 👀 during cooldown")
	assert.Len(t, reactor.cooldownSnapshot(), 1, "😕 on cooldown rejection")
	assert.Empty(t, flipper.calls, "status must not flip during cooldown")
}

// TestHandleRetry_AutoCause_Accepted verifies CommandRetry on an auto-class
// cause (heartbeat_killed) is accepted.
func TestHandleRetry_AutoCause_Accepted(t *testing.T) {
	store := &fakeRetryStore{cause: "heartbeat_killed", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Len(t, reactor.snapshot(), 1)
	assert.Empty(t, reactor.cooldownSnapshot())
	require.Len(t, flipper.calls, 1)
	assert.Equal(t, config.StatusReady, flipper.calls[0])
}

// TestHandleRetry_RecordsTurnForCooldown verifies that a successful retry
// records a turn in the QuotaModeQA bucket so the next retry is subject to
// cooldown.
func TestHandleRetry_RecordsTurnForCooldown(t *testing.T) {
	store := &fakeRetryStore{cause: "no_pr_created", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Equal(t, 1, guard.recordedTurns, "must record exactly one turn after success")
	assert.Equal(t, QuotaModeQA, guard.recordedMode, "turn must be recorded in QA bucket")
}

// TestHandleRetry_NoDependencies verifies graceful handling when retry
// dependencies are absent: 😕 reaction is added, no panic.
func TestHandleRetry_NoDependencies(t *testing.T) {
	reactor := &fakeReactor{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    &fakePoster{},
		Reactor:   reactor,
		// No retry deps — should fail-soft.
	})
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Len(t, reactor.cooldownSnapshot(), 1, "😕 when retry deps missing")
}
