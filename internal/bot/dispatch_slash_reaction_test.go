package bot

// dispatch_slash_reaction_test.go verifies #514: all mentions receive an immediate 👀 ACK
// at Handle() entry (fail-stop per Decision Log #2). Also covers #262 slash-command
// reaction ACK behaviour now unified under the entry-point path.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDispatcher_Codereset_AddsEyesReaction verifies that #514: the dispatcher
// fires a 👀 reaction at Handle() entry before routing a /codereset event to handleCodereset.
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

// TestDispatcher_SlashReaction_ReactorError verifies #514 Decision Log #2:
// an entry reaction failure is fail-stop — Handle returns an error and the
// command handler does not run.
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

	err := d.Handle(context.Background(), coderesetEvent())
	require.Error(t, err, "entry reaction failure must be returned as an error (fail-stop)")
	assert.Empty(t, poster.posts, "command handler must not run when entry reaction fails")
}
