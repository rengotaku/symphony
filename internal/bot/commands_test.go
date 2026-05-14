package bot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// gitCall records one invocation of gitExec so handler tests can assert
// the exact args passed for each git step.
type gitCall struct {
	Workdir string
	Args    []string
}

// fakeGitExec is a sequencing fake: each Run() call advances to the next
// entry in `results`. If the expected number of calls is exceeded, t.Fatal
// fires so a buggy handler that double-calls a step does not silently pass.
type fakeGitExec struct {
	mu      sync.Mutex
	t       *testing.T
	calls   []gitCall
	results []gitResult
	idx     int
}

type gitResult struct {
	out string
	err error
}

func newFakeGit(t *testing.T, results ...gitResult) *fakeGitExec {
	t.Helper()
	return &fakeGitExec{t: t, results: results}
}

func (f *fakeGitExec) Run(_ context.Context, workdir string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, gitCall{Workdir: workdir, Args: append([]string(nil), args...)})
	if f.idx >= len(f.results) {
		f.t.Fatalf("fakeGitExec: unexpected git call #%d args=%v", f.idx+1, args)
	}
	r := f.results[f.idx]
	f.idx++
	return r.out, r.err
}

// withFakeGit swaps the package-level gitExec for the duration of the test
// and restores it via t.Cleanup. Tests that exercise codereset must use this
// — calling defaultGitExec in CI would shell out to a real git that does
// not know about the test's tmp worktree.
func withFakeGit(t *testing.T, f *fakeGitExec) {
	t.Helper()
	orig := gitExec
	gitExec = f.Run
	t.Cleanup(func() { gitExec = orig })
}

func coderesetEvent() MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind:         SourceKindIssueConversation,
		CommentID:          200,
		AuthorLogin:        "alice",
		Body:               "@symphony /codereset",
		IssueTitle:         "Test issue",
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_test_item",
		Command:            "codereset",
	}
}

// TestDispatcher_Codereset_HappyPath verifies the host-side reset
// sequence: symbolic-ref → fetch → reset --hard → clean. The handler
// must use the resolved worktree path as workdir for every call and
// must post a success comment naming the resolved base.
func TestDispatcher_Codereset_HappyPath(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"}, // symbolic-ref
		gitResult{out: ""},              // fetch
		gitResult{out: ""},              // reset --hard
		gitResult{out: ""},              // clean
	)
	withFakeGit(t, fg)

	wt := &fakeWorktreeResolver{path: "/tmp/wt-codereset"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{},
		Worktrees: wt,
		Runner:    &fakeRunner{},
		Poster:    poster,
	})

	require.NoError(t, d.Handle(context.Background(), coderesetEvent()))

	require.Len(t, fg.calls, 4, "expected exactly 4 git calls")
	assert.Equal(t, []string{"symbolic-ref", "refs/remotes/origin/HEAD", "--short"}, fg.calls[0].Args)
	assert.Equal(t, "/tmp/wt-codereset", fg.calls[0].Workdir)
	assert.Equal(t, []string{"fetch", "origin", "main"}, fg.calls[1].Args)
	assert.Equal(t, "/tmp/wt-codereset", fg.calls[1].Workdir)
	assert.Equal(t, []string{"reset", "--hard", "origin/main"}, fg.calls[2].Args)
	assert.Equal(t, []string{"clean", "-fdx"}, fg.calls[3].Args)

	require.Len(t, poster.posts, 1, "expected one success post")
	body := poster.posts[0]
	assert.Contains(t, body, "@alice", "success post must @-mention the author")
	assert.Contains(t, body, "/codereset", "success post must reference the command")
	assert.Contains(t, body, "完了", "success post must say 完了")
	assert.Contains(t, body, "/tmp/wt-codereset", "success post must name the worktree path")
	assert.Contains(t, body, "origin/main", "success post must name the resolved base")
}

// TestDispatcher_Codereset_MasterDefault verifies the dynamic base
// branch resolution (#78 やってはいけないこと #5). A `master`-default
// repo must drive the reset / fetch onto `origin/master`, not the
// hardcoded `main`.
func TestDispatcher_Codereset_MasterDefault(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/master\n"}, // symbolic-ref → master
		gitResult{},
		gitResult{},
		gitResult{},
	)
	withFakeGit(t, fg)

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: &fakeRunner{}, Poster: poster,
	})

	require.NoError(t, d.Handle(context.Background(), coderesetEvent()))

	require.Len(t, fg.calls, 4)
	assert.Equal(t, []string{"fetch", "origin", "master"}, fg.calls[1].Args)
	assert.Equal(t, []string{"reset", "--hard", "origin/master"}, fg.calls[2].Args)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "origin/master")
}

// TestDispatcher_Codereset_FetchFails verifies the failure path posts a
// fenced error block, names the failed stage, and does NOT proceed to
// reset / clean.
func TestDispatcher_Codereset_FetchFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{out: "fatal: unable to access remote", err: errors.New("exit status 128")},
	)
	withFakeGit(t, fg)

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: &fakeRunner{}, Poster: poster,
	})

	err := d.Handle(context.Background(), coderesetEvent())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "codereset fetch")

	require.Len(t, fg.calls, 2, "must stop after fetch failure (no reset / clean)")
	require.Len(t, poster.posts, 1)
	body := poster.posts[0]
	assert.Contains(t, body, "失敗", "failure post must say 失敗")
	assert.Contains(t, body, "fetch", "failure post must name the failed stage")
	assert.Contains(t, body, "fatal: unable to access remote", "failure post must include git output")
}

// TestDispatcher_Codereset_ResetFails verifies reset-stage failures are
// posted and clean is skipped.
func TestDispatcher_Codereset_ResetFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{}, // fetch ok
		gitResult{out: "fatal: ambiguous ref", err: errors.New("exit status 128")},
	)
	withFakeGit(t, fg)

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: &fakeRunner{}, Poster: poster,
	})

	err := d.Handle(context.Background(), coderesetEvent())
	require.Error(t, err)
	require.Len(t, fg.calls, 3, "must stop after reset failure (no clean)")
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "reset --hard")
}

// TestDispatcher_Codereset_SymbolicRefFails verifies a failed base-branch
// lookup posts a failure notice and never invokes fetch / reset / clean.
func TestDispatcher_Codereset_SymbolicRefFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "fatal: ref refs/remotes/origin/HEAD is not a symbolic ref", err: errors.New("exit status 128")},
	)
	withFakeGit(t, fg)

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: &fakeRunner{}, Poster: poster,
	})

	err := d.Handle(context.Background(), coderesetEvent())
	require.Error(t, err)
	require.Len(t, fg.calls, 1, "must not fetch/reset/clean when base lookup fails")
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "base branch resolve")
}

// TestDispatcher_Codereset_WorktreeResolveFails verifies a worktree
// resolve failure posts a failure notice and does NOT invoke any git
// call.
func TestDispatcher_Codereset_WorktreeResolveFails(t *testing.T) {
	fg := newFakeGit(t)
	withFakeGit(t, fg)

	wt := &fakeWorktreeResolver{err: errors.New("worktree gone")}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: &fakeRunner{}, Poster: poster,
	})

	err := d.Handle(context.Background(), coderesetEvent())
	require.Error(t, err)
	assert.Empty(t, fg.calls, "no git call when worktree resolve fails")
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "worktree resolve")
}

// TestDispatcher_Codereset_DoesNotRunClaude verifies #78 やってはいけ
// ないこと #1: a `/codereset` mention must NOT invoke the claude
// runner under any circumstance — even on success, even on failure.
func TestDispatcher_Codereset_DoesNotRunClaude(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{},
		gitResult{},
		gitResult{},
	)
	withFakeGit(t, fg)

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: run, Poster: &fakePoster{},
	})

	require.NoError(t, d.Handle(context.Background(), coderesetEvent()))
	assert.Empty(t, run.inputs, "claude runner must not be invoked for /codereset")
}

// TestDispatcher_Codereset_ProcessingSkip verifies the Processing-lock
// skip still applies to `/codereset` — a concurrent Q&A run on the same
// thread must not be raced by a codereset wiping the worktree mid-flight.
func TestDispatcher_Codereset_ProcessingSkip(t *testing.T) {
	fg := newFakeGit(t)
	withFakeGit(t, fg)

	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:                &fakeSessionResolver{},
		Worktrees:               &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:                  &fakeRunner{},
		Poster:                  poster,
		ProjectStatus:           &fakeProjectStatusUpdater{},
		ProjectID:               "PVT_proj",
		StatusFieldID:           "PVTSSF_status",
		ProjectStatusProcessing: "OPT_processing",
	})

	ev := coderesetEvent()
	ev.ItemStatusOptionID = "OPT_processing"

	require.NoError(t, d.Handle(context.Background(), ev))
	assert.Empty(t, fg.calls, "Processing-locked thread must skip git operations")
	assert.Empty(t, poster.posts, "Processing-locked thread must not post anything")
}

// TestFormatCoderesetFailure_Truncation verifies the failure formatter
// truncates oversized git output so a runaway `git clean` cannot
// generate a GitHub comment that breaks the API's body-length cap.
func TestFormatCoderesetFailure_Truncation(t *testing.T) {
	huge := strings.Repeat("x", 5000)
	body := formatCoderesetFailure("alice", "/tmp/wt", "git clean -fdx", errors.New("exit status 1"), huge)
	assert.Contains(t, body, "(truncated)")
	assert.Less(t, len(body), 5000, "failure body must be smaller than the original 5000-byte output")
}
