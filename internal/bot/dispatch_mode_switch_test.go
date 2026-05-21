package bot

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/runner/pool"
)

// TestDispatcher_PoolPath_InjectsModePreamble asserts that every pool
// turn is prefixed with the always-on #222 preamble. This is the
// observation that keeps a sticky session from leaking prior mode
// reasoning into the next turn even when the restart flag is off.
func TestDispatcher_PoolPath_InjectsModePreamble(t *testing.T) {
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "s"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    &fakePoster{},
		Pool:      fpd,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))

	require.Len(t, fpd.calls, 1)
	assert.True(t,
		strings.HasPrefix(fpd.calls[0].Prompt, ModeSwitchPreamble),
		"pool prompt must start with the mode-switch preamble; got: %q",
		shorten(fpd.calls[0].Prompt, 120),
	)
}

// TestDispatcher_PoolPath_PreambleIdempotentAcrossTurns asserts the
// preamble is added exactly once even on repeated mentions — we do not
// want the per-turn injection to compound (each token shows up in
// cache_creation and burns budget if duplicated).
func TestDispatcher_PoolPath_PreambleIdempotentAcrossTurns(t *testing.T) {
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "s"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    &fakePoster{},
		Pool:      fpd,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	require.Len(t, fpd.calls, 2)
	for i, c := range fpd.calls {
		assert.Equal(t, 1, strings.Count(c.Prompt, ModeSwitchPreamble),
			"turn %d: preamble must appear exactly once, got prompt: %q", i, shorten(c.Prompt, 200))
	}
}

// TestDispatcher_PoolPath_NoRestartWhenFlagOff asserts the default
// posture: even when the dispatcher observes a sub-mode switch on the
// same (issue, phase) pool, Destroy is NOT called when the flag is off.
// The preamble alone is expected to keep context bleed in check.
func TestDispatcher_PoolPath_NoRestartWhenFlagOff(t *testing.T) {
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}
	d := NewDispatcher(DispatcherDeps{
		Sessions:                &fakeSessionResolver{id: "s"},
		Worktrees:               &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:                  &fakeRunner{},
		Poster:                  &fakePoster{},
		Pool:                    fpd,
		PoolRestartOnModeSwitch: false,
	})

	// First mention: Backlog → QuotaModeIssueOps.
	ev1 := sampleEvent()
	ev1.ItemStatusOptionID = config.StatusBacklog
	require.NoError(t, d.Handle(context.Background(), ev1))

	// Second mention on the same (issue, phase) pool — empty status so
	// quotaModeFromStatus returns QuotaModeQA. Different mode, same pool.
	ev2 := sampleEvent()
	ev2.CommentID = 101
	ev2.ItemStatusOptionID = ""
	require.NoError(t, d.Handle(context.Background(), ev2))

	require.Len(t, fpd.calls, 2, "both mentions must reach DispatchWithFallback")
	assert.Empty(t, fpd.destroys, "Destroy must not fire when restart flag is off")
}

// TestDispatcher_PoolPath_RestartsOnModeSwitchWhenFlagOn asserts the
// opt-in path: with PoolRestartOnModeSwitch=true, a sub-mode change on
// the same (issue, phase) pool triggers Destroy("mode-switch") *before*
// the second DispatchWithFallback. The next turn lazy-warms a fresh
// claude so its session starts cleanly.
func TestDispatcher_PoolPath_RestartsOnModeSwitchWhenFlagOn(t *testing.T) {
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}
	d := NewDispatcher(DispatcherDeps{
		Sessions:                &fakeSessionResolver{id: "s"},
		Worktrees:               &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:                  &fakeRunner{},
		Poster:                  &fakePoster{},
		Pool:                    fpd,
		PoolRestartOnModeSwitch: true,
	})

	ev1 := sampleEvent()
	ev1.ItemStatusOptionID = config.StatusBacklog // IssueOps
	require.NoError(t, d.Handle(context.Background(), ev1))

	ev2 := sampleEvent()
	ev2.CommentID = 101
	ev2.ItemStatusOptionID = "" // QA fallback bucket
	require.NoError(t, d.Handle(context.Background(), ev2))

	require.Len(t, fpd.destroys, 1, "mode switch with flag on must destroy exactly once")
	assert.Equal(t, "mode-switch", fpd.destroys[0].Reason)
	assert.Equal(t, pool.PhaseQA, fpd.destroys[0].Key.Phase, "Backlog and empty-status both land on PhaseQA")
	assert.Equal(t, 7, fpd.destroys[0].Key.IssueNumber)
}

// TestDispatcher_PoolPath_NoRestartOnSameMode asserts the dispatcher does
// not destroy when consecutive mentions land in the same QuotaMode — even
// with the flag on. Without this guard, every mention would needlessly
// re-warm the pool and burn ~$0.13 per turn.
func TestDispatcher_PoolPath_NoRestartOnSameMode(t *testing.T) {
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}
	d := NewDispatcher(DispatcherDeps{
		Sessions:                &fakeSessionResolver{id: "s"},
		Worktrees:               &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:                  &fakeRunner{},
		Poster:                  &fakePoster{},
		Pool:                    fpd,
		PoolRestartOnModeSwitch: true,
	})

	ev := sampleEvent()
	ev.ItemStatusOptionID = config.StatusBacklog
	require.NoError(t, d.Handle(context.Background(), ev))
	ev2 := sampleEvent()
	ev2.CommentID = 101
	ev2.ItemStatusOptionID = config.StatusBacklog
	require.NoError(t, d.Handle(context.Background(), ev2))

	require.Len(t, fpd.calls, 2)
	assert.Empty(t, fpd.destroys, "same mode on the same pool must not trigger a restart")
}

// TestDispatcher_PoolPath_NoRestartOnFirstMention asserts the dispatcher
// does NOT destroy on the very first turn (no prior mode recorded).
// Destroying an Absent pool is a wasted call; more importantly, the
// "first dispatch" must not be slowed by a needless Destroy → lazy warm
// sequence.
func TestDispatcher_PoolPath_NoRestartOnFirstMention(t *testing.T) {
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}
	d := NewDispatcher(DispatcherDeps{
		Sessions:                &fakeSessionResolver{id: "s"},
		Worktrees:               &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:                  &fakeRunner{},
		Poster:                  &fakePoster{},
		Pool:                    fpd,
		PoolRestartOnModeSwitch: true,
	})
	require.NoError(t, d.Handle(context.Background(), sampleEvent()))
	assert.Empty(t, fpd.destroys, "first mention with no prior mode must not destroy")
}

// TestDispatcher_PoolPath_RestartIsolatedPerPoolKey asserts a mode switch
// observed on one (issue, phase) pool does NOT trigger a Destroy on a
// different one. The lastModeByPool map must be keyed by pool.Key, not
// shared across issues.
func TestDispatcher_PoolPath_RestartIsolatedPerPoolKey(t *testing.T) {
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}
	d := NewDispatcher(DispatcherDeps{
		Sessions:                &fakeSessionResolver{id: "s"},
		Worktrees:               &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:                  &fakeRunner{},
		Poster:                  &fakePoster{},
		Pool:                    fpd,
		PoolRestartOnModeSwitch: true,
	})

	// Issue 7: IssueOps, then QA — switch on issue 7.
	ev := sampleEvent()
	ev.Thread.Number = 7
	ev.ItemStatusOptionID = config.StatusBacklog
	require.NoError(t, d.Handle(context.Background(), ev))
	ev = sampleEvent()
	ev.Thread.Number = 7
	ev.CommentID = 101
	ev.ItemStatusOptionID = ""
	require.NoError(t, d.Handle(context.Background(), ev))

	// Issue 9: first mention only — must not see a Destroy from issue-7's
	// switch.
	ev = sampleEvent()
	ev.Thread.Number = 9
	ev.CommentID = 102
	ev.ItemStatusOptionID = config.StatusBacklog
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, fpd.destroys, 1, "only the issue-7 switch should produce a Destroy")
	assert.Equal(t, 7, fpd.destroys[0].Key.IssueNumber)
}

func shorten(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}
