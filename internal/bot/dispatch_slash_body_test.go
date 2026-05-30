package bot

// dispatch_slash_body_test.go verifies #463: the slash body pre-run logic
// (body-先行/fail-fast) in the dispatcher.
//
// When a slash command mention includes body text on lines 2+:
//   - The body is run as a standalone Q&A turn first.
//   - On success, the slash command handler runs normally.
//   - On failure, bot.slash_body.failed fires and the slash command is
//     skipped (fail-fast).

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// slashBodyEvent returns a MentionEvent for /codereset with slash body text.
func slashBodyEvent(slashCmd, body string) MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind:         SourceKindIssueConversation,
		CommentID:          300,
		AuthorLogin:        "alice",
		Body:               "@symphony /" + slashCmd + "\n" + body,
		SlashCmd:           slashCmd,
		SlashArgs:          "",
		SlashBody:          body,
		ItemStatusOptionID: config.StatusBacklog,
	}
}

// TestDispatcher_SlashBody_RunsQABeforeSlashCommand verifies that when
// SlashBody is non-empty, the dispatcher calls d.runner.Run for the body
// Q&A before the slash command handler runs.
func TestDispatcher_SlashBody_RunsQABeforeSlashCommand(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"}, // symbolic-ref for codereset
		gitResult{out: ""},              // reset --hard
		gitResult{out: ""},              // clean
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	poster := &fakePoster{}
	run := &fakeRunner{out: BotRunOutput{Reply: "body Q&A answer"}}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "sess-1"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt-body"},
		Runner:    run,
		Poster:    poster,
	})

	ev := slashBodyEvent("codereset", "What does this repo do?")
	require.NoError(t, d.Handle(context.Background(), ev))

	// runner.Run was called once for the body Q&A
	run.mu.Lock()
	inputs := run.inputs
	run.mu.Unlock()
	require.Len(t, inputs, 1, "runner.Run must be called exactly once for body Q&A")

	// The prompt fed to runner contains the body text, not the slash command line
	assert.Contains(t, inputs[0].Prompt, "What does this repo do?", "body text must appear in Q&A prompt")
	assert.NotContains(t, inputs[0].Prompt, "/codereset", "slash command must not appear in body Q&A prompt")

	// The reply from body Q&A was posted
	poster.mu.Lock()
	posts := poster.posts
	poster.mu.Unlock()
	require.Len(t, posts, 2, "body Q&A reply + codereset success comment must be posted")
	assert.Contains(t, posts[0], "body Q&A answer", "first post must be body Q&A reply")

	// git calls confirm codereset ran (symbolic-ref + reset + clean = 3 calls)
	assert.Equal(t, 3, len(fg.calls), "codereset git calls must execute after body Q&A succeeds")
}

// TestDispatcher_SlashBody_FailFast_SkipsSlashCommand verifies that when the
// body Q&A run fails, bot.slash_body.failed is fired and the slash command
// handler is NOT executed.
func TestDispatcher_SlashBody_FailFast_SkipsSlashCommand(t *testing.T) {
	// newFakeGit with zero expected calls: if codereset runs, t.Fatal fires
	fg := newFakeGit(t)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	ms, err := openTestMetricsStore(t)
	require.NoError(t, err)
	rec := NewEventRecorder(ms)

	bodyErr := errors.New("Q&A backend unavailable")
	run := &fakeRunner{err: bodyErr}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "sess-2"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt-fail"},
		Runner:    run,
		Poster:    &fakePoster{},
		Events:    rec,
	})

	ev := slashBodyEvent("codereset", "Please explain the architecture")
	require.NoError(t, d.Handle(context.Background(), ev))

	// runner.Run was called once (body Q&A attempt) and failed
	run.mu.Lock()
	nCalls := len(run.inputs)
	run.mu.Unlock()
	assert.Equal(t, 1, nCalls, "runner.Run must be called once (body Q&A) and then stop")

	// git was never called — codereset did not run
	assert.Equal(t, 0, len(fg.calls), "codereset must not run after body Q&A failure")

	// bot.slash_body.failed event was fired
	events, listErr := ms.ListBotEvents(context.Background(), ev.Thread.String(), 20)
	require.NoError(t, listErr)
	var names []string
	for _, e := range events {
		names = append(names, e.Event)
	}
	assert.Contains(t, names, "bot.slash_body.failed", "bot.slash_body.failed must be recorded")
}

// TestDispatcher_SlashBody_Empty_NoQARun verifies that when SlashBody is
// empty, the dispatcher routes directly to the slash command handler without
// calling runner.Run for a body Q&A.
func TestDispatcher_SlashBody_Empty_NoQARun(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{out: ""},
		gitResult{out: ""},
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	run := &fakeRunner{}

	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt-noqa"},
		Runner:    run,
		Poster:    &fakePoster{},
	})

	ev := coderesetEvent() // SlashBody is "" by default
	require.NoError(t, d.Handle(context.Background(), ev))

	// runner.Run was never called (no body Q&A, codereset is host-side only)
	run.mu.Lock()
	nCalls := len(run.inputs)
	run.mu.Unlock()
	assert.Equal(t, 0, nCalls, "runner.Run must not be called when SlashBody is empty")

	// codereset ran (3 git calls)
	assert.Equal(t, 3, len(fg.calls))
}
