package bot

// dispatch_entry_reaction_test.go verifies #514: 👀 is added at Handle() entry
// for all mention types (fail-stop per Decision Log #2), and that cooldown drops
// result in both 👀 and 😕 reactions (candidate B per Decision Log #4).

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDispatcher_EntryReaction_NormalMention verifies that a non-slash normal
// mention gets the entry 👀 exactly once before the Q&A pipeline starts.
func TestDispatcher_EntryReaction_NormalMention(t *testing.T) {
	reactor := &fakeReactor{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{out: BotRunOutput{Reply: "ok"}},
		Poster:    &fakePoster{},
		Reactor:   reactor,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	calls := reactor.snapshot()
	require.Len(t, calls, 1, "exactly one entry 👀 must fire for a normal mention")
	assert.Equal(t, sampleEvent().CommentID, calls[0].CommentID)
	assert.Empty(t, reactor.cooldownSnapshot(), "no 😕 on a successful normal mention")
}

// TestDispatcher_EntryReaction_FailStop verifies Decision Log #2: when
// AddMentionReaction returns an error at Handle() entry, Handle must return an
// error (fail-stop) and must not invoke the claude runner.
func TestDispatcher_EntryReaction_FailStop(t *testing.T) {
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	reactor := &fakeReactor{err: assertReactionErr}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    run,
		Poster:    &fakePoster{},
		Reactor:   reactor,
	})

	err := d.Handle(context.Background(), sampleEvent())
	require.Error(t, err, "entry reaction failure must return an error (fail-stop)")
	assert.Empty(t, run.inputs, "runner must not be invoked when entry reaction fails")
}

// TestDispatcher_CandidateB_CooldownBothReactions verifies Decision Log #4
// (candidate B): an auto-triggered mention that is cooldown-dropped must receive
// both the entry 👀 (fail-stop, fired first) and the cooldown 😕.
func TestDispatcher_CandidateB_CooldownBothReactions(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	guard := newFakeGuard()
	guard.seedQuota(thread7, sampleEventQuotaMode(), QuotaState{
		LastResponseAt: now.Add(-30 * time.Second), // inside the 60s cooldown
	})
	reactor := &fakeReactor{}
	d := newGuardedDispatcherWithReactor(guard, &fakeRunner{}, &fakePoster{}, reactor, DefaultThrottle(), DefaultCostCap(), now)

	require.NoError(t, d.Handle(context.Background(), sampleAutoTriggeredEvent()))

	// candidate B: both reactions must fire
	require.Len(t, reactor.snapshot(), 1, "entry 👀 must fire before cooldown check")
	require.Len(t, reactor.cooldownSnapshot(), 1, "cooldown 😕 must fire on cooldown drop")
}
