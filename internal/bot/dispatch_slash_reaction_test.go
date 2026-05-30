package bot

// dispatch_slash_reaction_test.go verifies #262: all slash commands (except /retry which
// manages its own conditional reactions) receive an immediate 👀 ACK reaction from the
// dispatcher before the command handler runs.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDispatcher_Codereset_AddsEyesReaction verifies that #262: the dispatcher
// fires a 👀 reaction before routing a /codereset event to handleCodereset.
func TestDispatcher_Codereset_AddsEyesReaction(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"}, // symbolic-ref
		gitResult{out: ""},              // reset --hard
		gitResult{out: ""},              // clean
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	reactor := &fakeReactor{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt-react"},
		Runner:    &fakeRunner{},
		Poster:    &fakePoster{},
		Reactor:   reactor,
	})

	ev := coderesetEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := reactor.snapshot()
	require.Len(t, calls, 1, "👀 reaction must fire exactly once for /codereset")
	assert.Equal(t, ev.CommentID, calls[0].CommentID)
	assert.Empty(t, reactor.cooldownSnapshot(), "no 😕 on a successful /codereset")
}

// TestDispatcher_SlashReaction_ReactorError verifies that a reaction-API failure
// does not abort the command — the handler runs and the user still gets the result.
func TestDispatcher_SlashReaction_ReactorError(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{out: ""},
		gitResult{out: ""},
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	reactor := &fakeReactor{err: assertReactionErr}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt-react-err"},
		Runner:    &fakeRunner{},
		Poster:    poster,
		Reactor:   reactor,
	})

	require.NoError(t, d.Handle(context.Background(), coderesetEvent()),
		"reaction failure must not abort the command handler")
	require.Len(t, poster.posts, 1, "success post must still land despite reaction failure")
}
