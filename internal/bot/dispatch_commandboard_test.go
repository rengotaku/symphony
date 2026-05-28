package bot

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// fakeProjectAttacher records calls to AttachIssueToProject.
type fakeProjectAttacher struct {
	calls []attachCall
	err   error
}

type attachCall struct {
	Owner  string
	Repo   string
	Number int
}

func (f *fakeProjectAttacher) AttachIssueToProject(_ context.Context, owner, repo string, number int) error {
	f.calls = append(f.calls, attachCall{Owner: owner, Repo: repo, Number: number})
	return f.err
}

// commandBoardEvent builds a MentionEvent where Thread.Number is in the
// command-board list, with the given reply body from Claude.
func commandBoardEvent(issueNumber int) MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: issueNumber},
		CommentID:          500,
		AuthorLogin:        "alice",
		Body:               "@symphony\nnew feature please",
		ItemStatusOptionID: config.StatusCommands,
		ProjectItemID:      "PVTI_cmds",
	}
}

// TestDispatch_CommandBoard_AttachesNewIssue verifies that when the runner
// returns a reply containing a new issue URL, the dispatcher calls
// ProjectAttacher.AttachIssueToProject for that issue.
func TestDispatch_CommandBoard_AttachesNewIssue(t *testing.T) {
	const cmdBoardNumber = 350
	reply := "Issue #99 を起票しました: https://github.com/owner/repo/issues/99"

	sess := &fakeSessionResolver{id: "uuid-1"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: reply}}
	poster := &fakePoster{}
	attacher := &fakeProjectAttacher{}

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		CommandBoardIssueNumbers: []int{cmdBoardNumber},
		ProjectAttacher:          attacher,
	})
	require.NoError(t, d.Handle(context.Background(), commandBoardEvent(cmdBoardNumber)))

	require.Len(t, attacher.calls, 1, "should have attached exactly one issue")
	assert.Equal(t, "owner", attacher.calls[0].Owner)
	assert.Equal(t, "repo", attacher.calls[0].Repo)
	assert.Equal(t, 99, attacher.calls[0].Number)
}

// TestDispatch_CommandBoard_MultipleNewIssues verifies all issue URLs in the
// reply are attached.
func TestDispatch_CommandBoard_MultipleNewIssues(t *testing.T) {
	const cmdBoardNumber = 350
	reply := `起票しました:
- https://github.com/owner/repo/issues/10
- https://github.com/owner/repo/issues/11`

	sess := &fakeSessionResolver{id: "uuid-2"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: reply}}
	poster := &fakePoster{}
	attacher := &fakeProjectAttacher{}

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		CommandBoardIssueNumbers: []int{cmdBoardNumber},
		ProjectAttacher:          attacher,
	})
	require.NoError(t, d.Handle(context.Background(), commandBoardEvent(cmdBoardNumber)))

	require.Len(t, attacher.calls, 2)
	numbers := []int{attacher.calls[0].Number, attacher.calls[1].Number}
	assert.ElementsMatch(t, []int{10, 11}, numbers)
}

// TestDispatch_NonCommandBoard_NoAttach verifies that non-command-board
// threads do not trigger issue attachment even if the reply contains URLs.
func TestDispatch_NonCommandBoard_NoAttach(t *testing.T) {
	reply := "https://github.com/owner/repo/issues/42"

	sess := &fakeSessionResolver{id: "uuid-3"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: reply}}
	poster := &fakePoster{}
	attacher := &fakeProjectAttacher{}

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		CommandBoardIssueNumbers: []int{350}, // issue number 7 is NOT in the list
		ProjectAttacher:          attacher,
	})
	ev := commandBoardEvent(7) // regular thread, not a command-board issue
	ev.ItemStatusOptionID = config.StatusBacklog
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Empty(t, attacher.calls, "non-command-board reply must not trigger attachment")
}

// TestDispatch_CommandBoard_NoAttacher_NoError verifies that a nil
// ProjectAttacher does not cause a panic or error.
func TestDispatch_CommandBoard_NoAttacher_NoError(t *testing.T) {
	const cmdBoardNumber = 350
	reply := "https://github.com/owner/repo/issues/5"

	sess := &fakeSessionResolver{id: "uuid-4"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: reply}}
	poster := &fakePoster{}

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		CommandBoardIssueNumbers: []int{cmdBoardNumber},
		ProjectAttacher:          nil, // no attacher wired
	})
	require.NoError(t, d.Handle(context.Background(), commandBoardEvent(cmdBoardNumber)))
}

// TestDispatch_CommandBoard_AttachError_DoesNotAbort verifies that a failure
// in AttachIssueToProject is logged but does not cause Handle to return an
// error or skip posting the reply.
func TestDispatch_CommandBoard_AttachError_DoesNotAbort(t *testing.T) {
	const cmdBoardNumber = 350
	reply := "https://github.com/owner/repo/issues/7"

	sess := &fakeSessionResolver{id: "uuid-5"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: reply}}
	poster := &fakePoster{}
	attacher := &fakeProjectAttacher{err: errors.New("project API error")}

	d := NewDispatcher(DispatcherDeps{
		Sessions:                 sess,
		Worktrees:                wt,
		Runner:                   run,
		Poster:                   poster,
		CommandBoardIssueNumbers: []int{cmdBoardNumber},
		ProjectAttacher:          attacher,
	})
	err := d.Handle(context.Background(), commandBoardEvent(cmdBoardNumber))

	require.NoError(t, err, "attach error must not abort the dispatch")
	require.Len(t, poster.posts, 1, "reply should still be posted even when attach fails")
	assert.Len(t, attacher.calls, 1, "attach was attempted")
}

// TestDispatch_CommandBoard_LabelChecker_AttachesNewIssue verifies that
// the dynamic label-based checker also triggers project attachment.
func TestDispatch_CommandBoard_LabelChecker_AttachesNewIssue(t *testing.T) {
	reply := "https://github.com/owner/repo/issues/55"

	sess := &fakeSessionResolver{id: "uuid-6"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{out: BotRunOutput{Reply: reply}}
	poster := &fakePoster{}
	attacher := &fakeProjectAttacher{}

	alwaysBoard := &fakeCommandBoardChecker{matches: map[ThreadKey]bool{{NameWithOwner: "owner/repo", Number: 7}: true}}

	d := NewDispatcher(DispatcherDeps{
		Sessions:            sess,
		Worktrees:           wt,
		Runner:              run,
		Poster:              poster,
		CommandBoardChecker: alwaysBoard,
		ProjectAttacher:     attacher,
	})
	// Thread.Number 7 is NOT in commandBoardIssueNumbers, but the label checker returns true.
	require.NoError(t, d.Handle(context.Background(), commandBoardEvent(7)))

	require.Len(t, attacher.calls, 1)
	assert.Equal(t, 55, attacher.calls[0].Number)
}
