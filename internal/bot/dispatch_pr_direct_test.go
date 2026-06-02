package bot

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// fakeReviewPoster is a fakePoster that also implements ReviewReplyPoster
// so the dispatcher routes SourceKindPRReviewLine through PostReviewReply.
type fakeReviewPoster struct {
	mu             sync.Mutex
	posts          []postCall
	reviewReplies  []reviewReplyCall
	postErr        error
	reviewReplyErr error
}

type postCall struct {
	Thread ThreadKey
	Body   string
}

type reviewReplyCall struct {
	PR          ThreadKey
	InReplyToID int64
	Body        string
}

func (f *fakeReviewPoster) Post(_ context.Context, thread ThreadKey, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, postCall{Thread: thread, Body: body})
	return f.postErr
}

func (f *fakeReviewPoster) PostReviewReply(_ context.Context, pr ThreadKey, inReplyToID int64, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reviewReplies = append(f.reviewReplies, reviewReplyCall{PR: pr, InReplyToID: inReplyToID, Body: body})
	return f.reviewReplyErr
}

// TestDispatcher_PRDirectMention_PostsOnPRThread covers a PR conversation
// mention: state stays on the parent Issue (sessions, worktree, throttle),
// but Post() lands on the PR thread.
func TestDispatcher_PRDirectMention_PostsOnPRThread(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "answer"}}
	poster := &fakeReviewPoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	ev := MentionEvent{
		Thread:             parent,
		Source:             pr,
		SourceKind:         SourceKindPRConversation,
		CommentID:          900,
		AuthorLogin:        "alice",
		Body:               "@symphony\nrebase pls",
		CreatedAt:          time.Now(),
		IssueTitle:         "parent Issue",
		ItemStatusOptionID: config.StatusInReview,
		ProjectItemID:      "PVTI_parent",
	}
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, poster.posts, 1, "PR-conversation mention posts a regular comment")
	assert.Equal(t, pr, poster.posts[0].Thread, "reply must land on the PR thread, not the parent Issue")
	assert.Empty(t, poster.reviewReplies, "conversation mention must NOT use the review-reply endpoint")
}

// TestDispatcher_PRReviewLine_UsesReviewReplyEndpoint verifies that
// SourceKindPRReviewLine + InReplyToID routes through PostReviewReply so
// the answer lands inside the same diff thread.
func TestDispatcher_PRReviewLine_UsesReviewReplyEndpoint(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "the answer"}}
	poster := &fakeReviewPoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	ev := MentionEvent{
		Thread:             parent,
		Source:             pr,
		SourceKind:         SourceKindPRReviewLine,
		ReviewContext:      ReviewLineContext{Path: "foo.go", Line: 12, InReplyToID: 555},
		CommentID:          900,
		AuthorLogin:        "alice",
		Body:               "@symphony\nwhat about this branch?",
		CreatedAt:          time.Now(),
		IssueTitle:         "parent Issue",
		ItemStatusOptionID: config.StatusInReview,
		ProjectItemID:      "PVTI_parent",
	}
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, poster.reviewReplies, 1)
	assert.Equal(t, pr, poster.reviewReplies[0].PR)
	assert.Equal(t, int64(555), poster.reviewReplies[0].InReplyToID, "must reply into the original review thread")
	assert.Contains(t, poster.reviewReplies[0].Body, "the answer", "review reply must contain the claude response")
	assert.Empty(t, poster.posts, "review-line mention must NOT fall back to /issues/comments")
}

// fakeReactor records every AddMentionReaction / AddCooldownReaction call
// and optionally fails. mentionErr / cooldownErr default to err for
// back-compat with existing tests that set the single `err` field.
type fakeReactor struct {
	mu            sync.Mutex
	calls         []MentionEvent
	cooldownCalls []MentionEvent
	err           error
	cooldownErr   error
}

func (f *fakeReactor) AddMentionReaction(_ context.Context, ev MentionEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ev)
	return f.err
}

func (f *fakeReactor) AddCooldownReaction(_ context.Context, ev MentionEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cooldownCalls = append(f.cooldownCalls, ev)
	if f.cooldownErr != nil {
		return f.cooldownErr
	}
	return nil
}

func (f *fakeReactor) snapshot() []MentionEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]MentionEvent, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeReactor) cooldownSnapshot() []MentionEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]MentionEvent, len(f.cooldownCalls))
	copy(out, f.cooldownCalls)
	return out
}

// TestDispatcher_PRConversation_AddsEyesReaction asserts #46: after the
// Processing transition succeeds, the dispatcher invokes the reactor so
// the user sees 👀 on the PR mention before the Q&A reply arrives.
func TestDispatcher_PRConversation_AddsEyesReaction(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "answer"}}
	poster := &fakeReviewPoster{}
	reactor := &fakeReactor{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run,
		Poster: poster, Reactor: reactor,
	})
	ev := MentionEvent{
		Thread:             parent,
		Source:             pr,
		SourceKind:         SourceKindPRConversation,
		CommentID:          900,
		ItemStatusOptionID: config.StatusInReview,
		ProjectItemID:      "PVTI_parent",
	}
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := reactor.snapshot()
	require.Len(t, calls, 1, "reactor must fire once per PR mention")
	assert.Equal(t, int64(900), calls[0].CommentID)
	assert.Equal(t, SourceKindPRConversation, calls[0].SourceKind)
}

// TestDispatcher_PRReviewLine_AddsEyesReaction asserts the review-line
// path also goes through the reactor so the 👀 lands on the diff thread.
func TestDispatcher_PRReviewLine_AddsEyesReaction(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "answer"}}
	poster := &fakeReviewPoster{}
	reactor := &fakeReactor{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run,
		Poster: poster, Reactor: reactor,
	})
	ev := MentionEvent{
		Thread:             parent,
		Source:             pr,
		SourceKind:         SourceKindPRReviewLine,
		ReviewContext:      ReviewLineContext{Path: "foo.go", Line: 5, InReplyToID: 222},
		CommentID:          800,
		ItemStatusOptionID: config.StatusInReview,
		ProjectItemID:      "PVTI_parent",
	}
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := reactor.snapshot()
	require.Len(t, calls, 1)
	assert.Equal(t, SourceKindPRReviewLine, calls[0].SourceKind)
	assert.Equal(t, int64(800), calls[0].CommentID)
}

// TestDispatcher_ReactionFailure_FailStops covers #514 Decision Log #2:
// when the entry 👀 reaction fails, the dispatcher must fail-stop — return
// an error and NOT proceed to the Q&A run.
func TestDispatcher_ReactionFailure_FailStops(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "should not run"}}
	poster := &fakeReviewPoster{}
	reactor := &fakeReactor{err: assertReactionErr}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run,
		Poster: poster, Reactor: reactor,
	})
	ev := MentionEvent{
		Thread:             parent,
		Source:             pr,
		SourceKind:         SourceKindPRConversation,
		CommentID:          900,
		ItemStatusOptionID: config.StatusInReview,
		ProjectItemID:      "PVTI_parent",
	}
	err := d.Handle(context.Background(), ev)
	require.Error(t, err, "entry reaction failure must be returned as an error (fail-stop)")

	assert.Empty(t, poster.posts, "Q&A reply must NOT post when entry reaction fails")
	assert.Empty(t, run.inputs, "claude must NOT run when entry reaction fails")
}

// assertReactionErr is a sentinel used by the reaction failure test so
// the err returned by the fake is visibly distinct from production codes.
var assertReactionErr = errReact{}

type errReact struct{}

func (errReact) Error() string { return "react boom" }

// TestDispatcher_PRConversation_NoReactor_NoOp ensures Reactor=nil (legacy
// wiring / unit tests that don't care) stays a no-op instead of panicking.
func TestDispatcher_PRConversation_NoReactor_NoOp(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "answer"}}
	poster := &fakeReviewPoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	ev := MentionEvent{
		Thread:             parent,
		Source:             pr,
		SourceKind:         SourceKindPRConversation,
		CommentID:          900,
		ItemStatusOptionID: config.StatusInReview,
		ProjectItemID:      "PVTI_parent",
	}
	require.NoError(t, d.Handle(context.Background(), ev))
	require.Len(t, poster.posts, 1)
}

// TestDispatcher_IssueConversation_AddsEyesReaction asserts #109 (#46
// policy change): Issue-conversation mentions now trigger the reactor so
// the user sees 👀 on the Issue comment before the Q&A reply arrives.
func TestDispatcher_IssueConversation_AddsEyesReaction(t *testing.T) {
	issue := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "answer"}}
	poster := &fakeReviewPoster{}
	reactor := &fakeReactor{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run,
		Poster: poster, Reactor: reactor,
	})
	ev := MentionEvent{
		Thread:             issue,
		Source:             issue,
		SourceKind:         SourceKindIssueConversation,
		CommentID:          400,
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_issue",
	}
	require.NoError(t, d.Handle(context.Background(), ev))

	calls := reactor.snapshot()
	require.Len(t, calls, 1, "reactor must fire once per Issue mention")
	assert.Equal(t, int64(400), calls[0].CommentID)
	assert.Equal(t, SourceKindIssueConversation, calls[0].SourceKind)
}

// TestDispatcher_PRReviewLine_TopLevelMention_UsesCommentIDAsAnchor covers
// the case where the user starts a brand-new review thread (no InReplyToID):
// the dispatcher anchors on the mention's own CommentID so the reply still
// lands in the same diff thread instead of leaking to the conversation tab.
func TestDispatcher_PRReviewLine_TopLevelMention_UsesCommentIDAsAnchor(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	sess := &fakeSessionResolver{id: "uuid"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: "top-level answer"}}
	poster := &fakeReviewPoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions: sess, Worktrees: wt, Runner: run, Poster: poster,
	})
	ev := MentionEvent{
		Thread:             parent,
		Source:             pr,
		SourceKind:         SourceKindPRReviewLine,
		ReviewContext:      ReviewLineContext{Path: "bar.go", Line: 9, InReplyToID: 0}, // top-level
		CommentID:          777,
		ItemStatusOptionID: config.StatusInReview,
		ProjectItemID:      "PVTI_parent",
	}
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, poster.reviewReplies, 1)
	assert.Equal(t, int64(777), poster.reviewReplies[0].InReplyToID, "top-level review-line mention must anchor on its own CommentID")
}
