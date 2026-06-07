package bot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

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

// fetchCall records one invocation of the worktreeFetch seam — the
// codereset path uses internal/worktree (extraHeader-injected token) for
// the auth-bearing `git fetch origin <base>` instead of gitExec (#102).
type fetchCall struct {
	RepoDir string
	Branch  string
	Token   string
}

// withFakeFetch swaps the package-level worktreeFetch with a closure that
// records each call and returns the supplied error (or nil). Tests assert
// against the returned *fetchCall slice — by-pointer so the slice grows
// as fetches happen during d.Handle.
func withFakeFetch(t *testing.T, err error) *[]fetchCall {
	t.Helper()
	calls := &[]fetchCall{}
	orig := worktreeFetch
	worktreeFetch = func(_ context.Context, repoDir, branch, token string) error {
		*calls = append(*calls, fetchCall{RepoDir: repoDir, Branch: branch, Token: token})
		return err
	}
	t.Cleanup(func() { worktreeFetch = orig })
	return calls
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

// Calls returns a snapshot of recorded git calls under the lock. Use this in
// goroutines (e.g. require.Never closures) to avoid data races with Run().
func (f *fakeGitExec) Calls() []gitCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]gitCall, len(f.calls))
	copy(out, f.calls)
	return out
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
		SlashCmd:           "codereset",
	}
}

// TestDispatcher_Codereset_HappyPath verifies the host-side reset
// sequence: symbolic-ref → fetch → reset --hard → clean. The handler
// must use the resolved worktree path as workdir for every call and
// must post a success comment naming the resolved base.
func TestDispatcher_Codereset_HappyPath(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"}, // symbolic-ref
		gitResult{out: ""},              // reset --hard
		gitResult{out: ""},              // clean
	)
	withFakeGit(t, fg)
	fetches := withFakeFetch(t, nil)

	wt := &fakeWorktreeResolver{path: "/tmp/wt-codereset"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{},
		Worktrees: wt,
		Runner:    &fakeRunner{},
		Poster:    poster,
	})

	require.NoError(t, d.Handle(context.Background(), coderesetEvent()))

	require.Len(t, fg.calls, 3, "expected exactly 3 git calls (fetch is routed through worktreeFetch)")
	assert.Equal(t, []string{"symbolic-ref", "refs/remotes/origin/HEAD", "--short"}, fg.calls[0].Args)
	assert.Equal(t, "/tmp/wt-codereset", fg.calls[0].Workdir)
	assert.Equal(t, []string{"reset", "--hard", "origin/main"}, fg.calls[1].Args)
	assert.Equal(t, []string{"clean", "-fdx"}, fg.calls[2].Args)

	require.Len(t, *fetches, 1, "expected exactly one worktreeFetch call")
	assert.Equal(t, "/tmp/wt-codereset", (*fetches)[0].RepoDir)
	assert.Equal(t, "main", (*fetches)[0].Branch)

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
		gitResult{},                       // reset
		gitResult{},                       // clean
	)
	withFakeGit(t, fg)
	fetches := withFakeFetch(t, nil)

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: &fakeRunner{}, Poster: poster,
	})

	require.NoError(t, d.Handle(context.Background(), coderesetEvent()))

	require.Len(t, fg.calls, 3)
	require.Len(t, *fetches, 1)
	assert.Equal(t, "master", (*fetches)[0].Branch)
	assert.Equal(t, []string{"reset", "--hard", "origin/master"}, fg.calls[1].Args)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "origin/master")
}

// TestDispatcher_Codereset_FetchFails verifies the failure path posts a
// fenced error block, names the failed stage, and does NOT proceed to
// reset / clean.
func TestDispatcher_Codereset_FetchFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
	)
	withFakeGit(t, fg)
	fetches := withFakeFetch(t, errors.New("fatal: unable to access remote"))

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: &fakeRunner{}, Poster: poster,
	})

	err := d.Handle(context.Background(), coderesetEvent())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "codereset fetch")

	require.Len(t, fg.calls, 1, "only symbolic-ref runs through gitExec before fetch")
	require.Len(t, *fetches, 1, "worktreeFetch must have been attempted")
	require.Len(t, poster.posts, 1)
	body := poster.posts[0]
	assert.Contains(t, body, "失敗", "failure post must say 失敗")
	assert.Contains(t, body, "fetch", "failure post must name the failed stage")
	assert.Contains(t, body, "fatal: unable to access remote", "failure post must include the fetch error text")
}

// TestDispatcher_Codereset_ResetFails verifies reset-stage failures are
// posted and clean is skipped.
func TestDispatcher_Codereset_ResetFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{out: "fatal: ambiguous ref", err: errors.New("exit status 128")},
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: &fakeRunner{}, Poster: poster,
	})

	err := d.Handle(context.Background(), coderesetEvent())
	require.Error(t, err)
	require.Len(t, fg.calls, 2, "must stop after reset failure (symbolic-ref + reset)")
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
		gitResult{}, // reset
		gitResult{}, // clean
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	wt := &fakeWorktreeResolver{path: "/tmp/wt"}
	run := &fakeRunner{}
	d := NewDispatcher(DispatcherDeps{
		Sessions: &fakeSessionResolver{}, Worktrees: wt, Runner: run, Poster: &fakePoster{},
	})

	require.NoError(t, d.Handle(context.Background(), coderesetEvent()))
	assert.Empty(t, run.inputs, "claude runner must not be invoked for /codereset")
}

// TestDispatcher_Codereset_QueuedBehindHeldLock verifies the #339 per-thread
// FIFO queue: when another goroutine already holds the lock for the thread,
// `/codereset` waits and then executes after the lock is released — instead
// of being silent-dropped as it was under the #93 TryLock behaviour. This
// keeps the codereset safe (no worktree wipe mid-flight) while honouring
// the user's intent (the reset still runs).
func TestDispatcher_Codereset_QueuedBehindHeldLock(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"}, // symbolic-ref
		gitResult{out: ""},              // reset --hard
		gitResult{out: ""},              // clean
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    poster,
	})

	ev := coderesetEvent()

	// Simulate another goroutine holding the lock for this thread.
	mu := d.threadMutex(ev.Thread)
	mu.Lock()

	handleDone := make(chan error, 1)
	go func() {
		handleDone <- d.Handle(context.Background(), ev)
	}()

	// While the lock is held, codereset must NOT have run yet.
	require.Never(t, func() bool {
		return len(fg.Calls()) > 0
	}, 100*time.Millisecond, 10*time.Millisecond,
		"codereset must wait for the lock holder; git ops must not have started")
	assert.Empty(t, fg.Calls(), "locked thread holds the queue; no git ops yet")

	// Release the lock — codereset now drains the queue and runs.
	mu.Unlock()
	require.NoError(t, <-handleDone)
	assert.NotEmpty(t, fg.Calls(), "codereset must run once the lock is released")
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

// fakeSessionClearer records ClearSession calls and returns a canned error.
type fakeSessionClearer struct {
	cleared []ThreadKey
	err     error
}

func (f *fakeSessionClearer) ClearSession(_ context.Context, key ThreadKey) error {
	f.cleared = append(f.cleared, key)
	return f.err
}

func clearEvent() MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind:         SourceKindIssueConversation,
		CommentID:          300,
		AuthorLogin:        "alice",
		Body:               "@s /clear",
		IssueTitle:         "Test issue",
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_test_item",
		SlashCmd:           "clear",
	}
}

// TestDispatcher_Clear_HappyPath verifies that /clear calls ClearSession on
// the right thread and posts a success comment.
func TestDispatcher_Clear_HappyPath(t *testing.T) {
	clearer := &fakeSessionClearer{}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:       &fakeSessionResolver{},
		Worktrees:      &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:         &fakeRunner{},
		Poster:         poster,
		SessionClearer: clearer,
	})

	require.NoError(t, d.Handle(context.Background(), clearEvent()))

	require.Len(t, clearer.cleared, 1, "ClearSession must be called once")
	assert.Equal(t, ThreadKey{NameWithOwner: "owner/repo", Number: 7}, clearer.cleared[0])

	require.Len(t, poster.posts, 1, "expected one success post")
	body := poster.posts[0]
	assert.Contains(t, body, "@alice", "success post must @-mention the author")
	assert.Contains(t, body, "/clear", "success post must reference the command")
	assert.Contains(t, body, "完了", "success post must say 完了")
}

// TestDispatcher_Clear_NoClearer verifies that /clear without a SessionClearer
// still posts a success comment (the session reset is skipped gracefully).
func TestDispatcher_Clear_NoClearer(t *testing.T) {
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    poster,
		// SessionClearer intentionally nil
	})

	require.NoError(t, d.Handle(context.Background(), clearEvent()))

	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0], "完了")
}

// TestDispatcher_Clear_ClearerError verifies that a ClearSession error is
// surfaced as a failure comment and returned as an error.
func TestDispatcher_Clear_ClearerError(t *testing.T) {
	clearer := &fakeSessionClearer{err: errors.New("db locked")}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:       &fakeSessionResolver{},
		Worktrees:      &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:         &fakeRunner{},
		Poster:         poster,
		SessionClearer: clearer,
	})

	err := d.Handle(context.Background(), clearEvent())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "clear session")

	require.Len(t, poster.posts, 1, "failure comment must be posted")
	assert.Contains(t, poster.posts[0], "/clear", "failure post must reference the command")
	assert.Contains(t, poster.posts[0], "失敗")
}

// TestDispatcher_Clear_NoClaudeRun verifies that /clear does NOT invoke the
// claude runner (host-side only, same rule as /codereset).
func TestDispatcher_Clear_NoClaudeRun(t *testing.T) {
	run := &fakeRunner{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:       &fakeSessionResolver{},
		Worktrees:      &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:         run,
		Poster:         &fakePoster{},
		SessionClearer: &fakeSessionClearer{},
	})

	require.NoError(t, d.Handle(context.Background(), clearEvent()))
	assert.Empty(t, run.inputs, "claude runner must not be invoked for /clear")
}

// TestDefaultCommandsReset_HappyPath verifies the git sequence used by the
// automatic Commands-board pre-dispatch reset:
// symbolic-ref → fetch (via worktreeFetch) → reset --hard origin/<base> → clean -fdx.
func TestDefaultCommandsReset_HappyPath(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"}, // symbolic-ref
		gitResult{out: ""},              // reset --hard
		gitResult{out: ""},              // clean
	)
	withFakeGit(t, fg)
	fetches := withFakeFetch(t, nil)

	err := defaultCommandsReset(context.Background(), "/tmp/wt-commands", "install-tok")
	require.NoError(t, err)

	require.Len(t, fg.calls, 3, "expected symbolic-ref, reset, clean via gitExec")
	assert.Equal(t, []string{"symbolic-ref", "refs/remotes/origin/HEAD", "--short"}, fg.calls[0].Args)
	assert.Equal(t, "/tmp/wt-commands", fg.calls[0].Workdir)
	assert.Equal(t, []string{"reset", "--hard", "origin/main"}, fg.calls[1].Args)
	assert.Equal(t, "/tmp/wt-commands", fg.calls[1].Workdir)
	assert.Equal(t, []string{"clean", "-fdx"}, fg.calls[2].Args)

	require.Len(t, *fetches, 1)
	assert.Equal(t, "/tmp/wt-commands", (*fetches)[0].RepoDir)
	assert.Equal(t, "main", (*fetches)[0].Branch)
	assert.Equal(t, "install-tok", (*fetches)[0].Token)
}

// TestDefaultCommandsReset_MasterDefault verifies that the dynamic base
// branch lookup works for master-default repos — same invariant as codereset.
func TestDefaultCommandsReset_MasterDefault(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/master\n"}, // symbolic-ref → master
		gitResult{},                       // reset
		gitResult{},                       // clean
	)
	withFakeGit(t, fg)
	fetches := withFakeFetch(t, nil)

	require.NoError(t, defaultCommandsReset(context.Background(), "/tmp/wt", "tok"))

	assert.Equal(t, "master", (*fetches)[0].Branch)
	assert.Equal(t, []string{"reset", "--hard", "origin/master"}, fg.calls[1].Args)
}

// TestDefaultCommandsReset_BaseBranchResolveFails verifies that a
// symbolic-ref failure stops execution before fetch/reset/clean.
func TestDefaultCommandsReset_BaseBranchResolveFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "fatal: not a symbolic ref", err: errors.New("exit status 128")},
	)
	withFakeGit(t, fg)
	fetches := withFakeFetch(t, nil)

	err := defaultCommandsReset(context.Background(), "/tmp/wt", "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resolve base branch")
	assert.Len(t, fg.calls, 1, "must stop after symbolic-ref failure")
	assert.Empty(t, *fetches, "must not fetch when base branch resolve fails")
}

// TestDefaultCommandsReset_FetchFails verifies that a fetch failure stops
// execution before reset/clean.
func TestDefaultCommandsReset_FetchFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"}, // symbolic-ref succeeds
	)
	withFakeGit(t, fg)
	withFakeFetch(t, errors.New("fatal: unable to access remote"))

	err := defaultCommandsReset(context.Background(), "/tmp/wt", "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git fetch origin main")
	assert.Len(t, fg.calls, 1, "must not call reset/clean after fetch failure")
}

// TestDefaultCommandsReset_ResetFails verifies that a reset --hard failure
// stops execution before clean.
func TestDefaultCommandsReset_ResetFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{out: "fatal: ambiguous ref", err: errors.New("exit status 128")},
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	err := defaultCommandsReset(context.Background(), "/tmp/wt", "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git reset --hard origin/main")
	assert.Len(t, fg.calls, 2, "must not call clean after reset failure")
}

// TestDefaultCommandsReset_CleanFails verifies that a clean failure is
// surfaced as an error.
func TestDefaultCommandsReset_CleanFails(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{out: ""},
		gitResult{out: "error: cannot remove .git", err: errors.New("exit status 1")},
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	err := defaultCommandsReset(context.Background(), "/tmp/wt", "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git clean -fdx")
}

// TestDispatcher_Codereset_ReplyToHeader verifies that when HTMLURL is set on
// the MentionEvent, the success comment is prepended with the reply-to header.
func TestDispatcher_Codereset_ReplyToHeader(t *testing.T) {
	fg := newFakeGit(t,
		gitResult{out: "origin/main\n"},
		gitResult{out: ""},
		gitResult{out: ""},
	)
	withFakeGit(t, fg)
	withFakeFetch(t, nil)

	wt := &fakeWorktreeResolver{path: "/tmp/wt-reply"}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{},
		Worktrees: wt,
		Runner:    &fakeRunner{},
		Poster:    poster,
	})

	ev := coderesetEvent()
	ev.HTMLURL = "https://github.com/owner/repo/issues/7#issuecomment-200"
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, poster.posts, 1)
	assert.True(t, strings.HasPrefix(poster.posts[0], "> 返信先:"),
		"codereset success post must have reply-to header when HTMLURL is set")
	assert.Contains(t, poster.posts[0], "issuecomment-200")
}

// TestDispatcher_Clear_ReplyToHeader verifies that when HTMLURL is set, the
// /clear success comment is prepended with the reply-to header.
func TestDispatcher_Clear_ReplyToHeader(t *testing.T) {
	clearer := &fakeSessionClearer{}
	poster := &fakePoster{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:       &fakeSessionResolver{},
		Worktrees:      &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:         &fakeRunner{},
		Poster:         poster,
		SessionClearer: clearer,
	})

	ev := clearEvent()
	ev.HTMLURL = "https://github.com/owner/repo/issues/7#issuecomment-300"
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, poster.posts, 1)
	assert.True(t, strings.HasPrefix(poster.posts[0], "> 返信先:"),
		"clear success post must have reply-to header when HTMLURL is set")
	assert.Contains(t, poster.posts[0], "issuecomment-300")
}
