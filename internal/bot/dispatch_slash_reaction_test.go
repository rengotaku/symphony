package bot

// dispatch_slash_reaction_test.go verifies #262: all slash commands (except /retry which
// manages its own conditional reactions) receive an immediate 👀 ACK reaction from the
// dispatcher before the command handler runs.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/runner"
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

// TestDispatcher_Sync_AddsEyesReaction verifies that #262: the dispatcher
// fires a 👀 reaction before routing a bare /sync event to syncRunner.Handle.
func TestDispatcher_Sync_AddsEyesReaction(t *testing.T) {
	srv := syncGHServer(t, "## 現状\n\nContent.", []ghIssueComment{
		{ID: 1, Body: "discussion point", User: syncHumanUser()},
	})
	defer srv.Close()

	poster := &fakeTasksPoster{getIDReply: 100}
	store := &fakeSyncStore{}
	syncRunner := syncRunnerForTest(t, srv, store, poster, func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
		return runner.BotRunResult{Reply: validSyncReply()}, nil
	})

	reactor := &fakeReactor{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:   &fakeSessionResolver{},
		Worktrees:  &fakeWorktreeResolver{},
		Runner:     &fakeRunner{},
		Poster:     poster,
		Reactor:    reactor,
		SyncRunner: syncRunner,
	})

	ev := MentionEvent{
		Thread:    syncTestThread(),
		Body:      "@symphony:opus /sync",
		SlashCmd:  "sync",
		CommentID: 201,
	}
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := reactor.snapshot()
	require.Len(t, calls, 1, "👀 reaction must fire exactly once for /sync")
	assert.Equal(t, int64(201), calls[0].CommentID)
	assert.Empty(t, reactor.cooldownSnapshot())
}

// TestDispatcher_SyncApproveAll_AddsEyesReaction verifies that #262: the dispatcher
// fires a 👀 reaction before routing /sync approve all to syncRunner.Handle.
// The absence of a pending proposal causes an informational text reply, but the 👀
// must land first regardless.
func TestDispatcher_SyncApproveAll_AddsEyesReaction(t *testing.T) {
	srv := syncGHServer(t, "## 現状\n\nContent.", nil)
	defer srv.Close()

	poster := &fakeTasksPoster{}
	store := &fakeSyncStore{} // no pending proposal — applyApproval returns a hint post
	syncRunner := syncRunnerForTest(t, srv, store, poster, nil)

	reactor := &fakeReactor{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:   &fakeSessionResolver{},
		Worktrees:  &fakeWorktreeResolver{},
		Runner:     &fakeRunner{},
		Poster:     poster,
		Reactor:    reactor,
		SyncRunner: syncRunner,
	})

	ev := MentionEvent{
		Thread:    syncTestThread(),
		Body:      "@symphony:opus /sync approve all",
		SlashCmd:  "sync",
		SlashArgs: "approve all",
		CommentID: 202,
	}
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := reactor.snapshot()
	require.Len(t, calls, 1, "👀 reaction must fire exactly once for /sync approve all")
	assert.Equal(t, int64(202), calls[0].CommentID)
	assert.Empty(t, reactor.cooldownSnapshot())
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
