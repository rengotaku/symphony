package bot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/worktree"
)

// fakeWorktreeStore reuses the SessionStore fake's surface; the
// WorktreeManager only needs Get / UpsertSession.
func newFakeWorktreeStore() *fakeSessionStore { return newFakeSessionStore() }

// TestWorktreeManager_BacklogCreatesNewWorktreeOnce verifies the #89
// "1 issue = 1 worktree" contract: the first Backlog resolution invokes
// the WorktreeAdder (which, after #102, is internal/worktree.AddIssueWorktree
// in production — not the wt binary), and subsequent calls return the
// cached path without re-invoking the adder. AddIssueWorktree is not
// idempotent, so a second call would otherwise produce a duplicate
// `feat/issue-N-<another-hash>` directory.
func TestWorktreeManager_BacklogCreatesNewWorktreeOnce(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	addCalls := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, opts worktree.AddOptions) (string, string, error) {
			addCalls++
			assert.Equal(t, "https://github.com/owner/myrepo/issues/1", opts.IssueURL)
			assert.Equal(t, workspaceDir, opts.WorkspaceDir)
			assert.Equal(t, "install-token-xyz", opts.Token, "manager must forward the dispatcher's installation token")
			branch := "feat/issue-1-deadbeef"
			path := filepath.Join(workspaceDir, "myrepo", "myrepo--"+sanitize(branch))
			require.NoError(t, os.MkdirAll(path, 0o700))
			return path, branch, nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 1}
	got1, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "install-token-xyz")
	require.NoError(t, err)

	got2, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "install-token-xyz")
	require.NoError(t, err)

	assert.Equal(t, got1, got2, "second call must return cached path")
	assert.Equal(t, 1, addCalls, "adder must be invoked exactly once")
	assert.Contains(t, got1, "myrepo--feat-issue-1-", "naming convention violated: %q", got1)

	saved := store.state[key.String()]
	assert.Equal(t, got1, saved.WorktreePath)
	assert.Equal(t, config.StatusBacklog, saved.Status)
}

// TestWorktreeManager_BacklogReusesExistingWorktree verifies the glob-first
// behavior under #89: if symphony's flow runner (or an earlier bot mention)
// already created `<repo>--feat-issue-<N>-*`, a fresh Backlog mention must
// reuse it instead of asking the adder to create yet another worktree.
func TestWorktreeManager_BacklogReusesExistingWorktree(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	repoDir := filepath.Join(workspaceDir, "myrepo")
	existing := filepath.Join(repoDir, "myrepo--feat-issue-3-cafebabe")
	require.NoError(t, os.MkdirAll(existing, 0o700))

	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithWorktreeAdder(func(context.Context, worktree.AddOptions) (string, string, error) {
			t.Fatalf("must NOT call the adder when a feat/issue-<N>-* worktree already exists")
			return "", "", nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 3}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "")
	require.NoError(t, err)
	assert.Equal(t, existing, got)
}

func TestWorktreeManager_InReviewReusesSymphonyWorktree(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	// Pre-create a symphony-style worktree so the manager finds it.
	repoDir := filepath.Join(workspaceDir, "myrepo")
	wt := filepath.Join(repoDir, "myrepo--feat-issue-2-deadbeef")
	require.NoError(t, os.MkdirAll(wt, 0o700))

	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithWorktreeAdder(func(context.Context, worktree.AddOptions) (string, string, error) {
			t.Fatalf("In Review must NOT call the adder; would have created a duplicate worktree")
			return "", "", nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 2}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 99, "")
	require.NoError(t, err)
	assert.Equal(t, wt, got)

	saved := store.state[key.String()]
	assert.Equal(t, 99, saved.PRNumber)
	assert.Equal(t, config.StatusInReview, saved.Status)
}

func TestWorktreeManager_InReviewPicksMostRecentMatch(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	repoDir := filepath.Join(workspaceDir, "r")
	older := filepath.Join(repoDir, "r--feat-issue-5-aaaa1111")
	newer := filepath.Join(repoDir, "r--feat-issue-5-bbbb2222")
	require.NoError(t, os.MkdirAll(older, 0o700))
	require.NoError(t, os.MkdirAll(newer, 0o700))
	// Force distinct mtimes so the newer wins regardless of FS resolution.
	past := time.Now().Add(-1 * time.Hour)
	require.NoError(t, os.Chtimes(older, past, past))

	mgr := NewWorktreeManager(store, workspaceDir).WithWorktreeValidator(dirExists)
	got, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 5}, config.StatusInReview, 0, "")
	require.NoError(t, err)
	assert.Equal(t, newer, got, "newer worktree must win on mtime tie-break")
}

// TestWorktreeManager_InReviewMissingWorktreeTriggersRecreation verifies that
// when findExistingWorktree finds nothing, GetOrCreate delegates to the
// WorktreeRecreator and returns the recreated path on success.
func TestWorktreeManager_InReviewMissingWorktreeTriggersRecreation(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	repoDir := filepath.Join(workspaceDir, "r")
	recreated := filepath.Join(repoDir, "r--feat-issue-7-abcd1234")

	recreateCalled := false
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeRecreator(func(_ context.Context, repo string, issueNumber int, opts worktree.AddOptions) (string, string, error) {
			recreateCalled = true
			assert.Equal(t, "r", repo)
			assert.Equal(t, 7, issueNumber)
			assert.Equal(t, workspaceDir, opts.WorkspaceDir)
			require.NoError(t, os.MkdirAll(recreated, 0o700))
			return recreated, "feat/issue-7-abcd1234", nil
		})

	key := ThreadKey{NameWithOwner: "o/r", Number: 7}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 22, "token-abc")
	require.NoError(t, err)
	assert.Equal(t, recreated, got)
	assert.True(t, recreateCalled, "recreator must be called when worktree not found")

	saved := store.state[key.String()]
	assert.Equal(t, recreated, saved.WorktreePath)
	assert.Equal(t, config.StatusInReview, saved.Status)
	assert.Equal(t, 22, saved.PRNumber)
}

// TestWorktreeManager_InReviewMissingWorktreeIsError verifies that when both
// findExistingWorktree and the WorktreeRecreator fail, GetOrCreate returns
// an error that surfaces both failure reasons.
func TestWorktreeManager_InReviewMissingWorktreeIsError(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeRecreator(func(_ context.Context, _ string, _ int, _ worktree.AddOptions) (string, string, error) {
			return "", "", fmt.Errorf("no remote branch found")
		})
	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 999}, config.StatusInReview, 0, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "worktree")
}

// TestWorktreeManager_InReviewRecreationForwardsToken verifies that the
// installation token is passed through to the WorktreeRecreator so it can
// inject credentials into its git fetch / ls-remote calls.
func TestWorktreeManager_InReviewRecreationForwardsToken(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	repoDir := filepath.Join(workspaceDir, "myrepo")
	recreated := filepath.Join(repoDir, "myrepo--feat-issue-5-ffff1234")

	var capturedToken string
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeRecreator(func(_ context.Context, _ string, _ int, opts worktree.AddOptions) (string, string, error) {
			capturedToken = opts.Token
			require.NoError(t, os.MkdirAll(recreated, 0o700))
			return recreated, "feat/issue-5-ffff1234", nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 5}
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 0, "install-token-xyz")
	require.NoError(t, err)
	assert.Equal(t, "install-token-xyz", capturedToken)
}

// TestWorktreeManager_CommandsCreatesNewWorktree is a regression test for
// issue #390: StatusCommands ("e205d492") must be handled by the create-on-demand
// path, not fall through to the default "unsupported status" error.
func TestWorktreeManager_CommandsCreatesNewWorktree(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	addCalls := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, opts worktree.AddOptions) (string, string, error) {
			addCalls++
			branch := "feat/issue-327-e205d492"
			path := filepath.Join(workspaceDir, "myrepo", "myrepo--"+sanitize(branch))
			require.NoError(t, os.MkdirAll(path, 0o700))
			return path, branch, nil
		}).
		WithCommandsResetter(func(_ context.Context, _, _ string) error { return nil })

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 327}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusCommands, 0, "install-token-xyz")
	require.NoError(t, err, "StatusCommands must not return 'unsupported status' error")
	assert.Equal(t, 1, addCalls, "adder must be invoked once for a new Commands worktree")
	assert.Contains(t, got, "myrepo--feat-issue-327-", "naming convention violated: %q", got)
}

func TestWorktreeManager_RejectsOtherStatuses(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	mgr := NewWorktreeManager(newFakeWorktreeStore(), workspaceDir)
	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 1}, "Done", 0, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported status")
}

func TestWorktreeManager_StaleCacheTriggersRecreate(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 3}
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: "/non/existent",
		Status:       config.StatusBacklog,
	}

	addCalls := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			addCalls++
			path := filepath.Join(tmp, "fresh-worktree")
			require.NoError(t, os.MkdirAll(path, 0o700))
			return path, "feat/issue-3-fa11ed00", nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "")
	require.NoError(t, err)
	assert.Equal(t, 1, addCalls, "missing dir must trigger re-creation")
	assert.NotEqual(t, "/non/existent", got)
}

// TestWorktreeManager_StatusTransitionReusesSameWorktree is #89's core
// guarantee: Backlog mention and In Review mention point at the same
// physical worktree. A status transition must NOT spawn a parallel tree;
// the cache-hit fast path simply updates the row's Status / PRNumber.
func TestWorktreeManager_StatusTransitionReusesSameWorktree(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 7}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	shared := filepath.Join(repoDir, "myrepo--feat-issue-7-cafebabe")
	require.NoError(t, os.MkdirAll(shared, 0o700))

	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: shared,
		Status:       config.StatusBacklog,
	}

	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithWorktreeAdder(func(context.Context, worktree.AddOptions) (string, string, error) {
			t.Fatalf("status transition must NOT call the adder (unified worktree)")
			return "", "", nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 42, "")
	require.NoError(t, err)
	assert.Equal(t, shared, got, "status transition must keep the same worktree")
	saved := store.state[key.String()]
	assert.Equal(t, config.StatusInReview, saved.Status, "saved status must match new mode")
	assert.Equal(t, 42, saved.PRNumber)
}

// TestWorktreeManager_StatusTransitionPreservesSessionID is the symmetric
// guard for #89's session-sharing benefit: because Backlog and In Review
// share a worktree, they should also share a Claude session_id (same cwd
// → same `~/.claude/projects/<hash>/<sid>.jsonl`). A status change must
// NOT clear the session_id.
func TestWorktreeManager_StatusTransitionPreservesSessionID(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 8}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	shared := filepath.Join(repoDir, "myrepo--feat-issue-8-cafebabe")
	require.NoError(t, os.MkdirAll(shared, 0o700))

	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: shared,
		Status:       config.StatusBacklog,
		SessionID:    "shared-uuid",
	}

	mgr := NewWorktreeManager(store, workspaceDir).WithWorktreeValidator(dirExists)
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 42, "")
	require.NoError(t, err)
	assert.Equal(t, shared, got)

	saved := store.state[key.String()]
	assert.Equal(t, "shared-uuid", saved.SessionID,
		"session_id must survive a status transition under unified naming (#89)")
}

// TestWorktreeManager_SamePathPreservesSessionID is the cache-hit fast-path
// guard: a no-op resolve (status unchanged, path still on disk) MUST NOT
// touch session_id. Without this, claude's conversation memory would reset
// on every mention.
func TestWorktreeManager_SamePathPreservesSessionID(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 9}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	wt := filepath.Join(repoDir, "myrepo--feat-issue-9-cafebabe")
	require.NoError(t, os.MkdirAll(wt, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: wt,
		Status:       config.StatusBacklog,
		SessionID:    "stable-uuid",
	}

	mgr := NewWorktreeManager(store, workspaceDir).WithWorktreeValidator(dirExists)
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "")
	require.NoError(t, err)

	saved := store.state[key.String()]
	assert.Equal(t, "stable-uuid", saved.SessionID, "session_id must survive a cache-hit resolve")
}

// TestWorktreeManager_BacklogCallsEnsureMain verifies that GetOrCreate
// invokes the EnsureMainFunc before calling the WorktreeAdder in the
// Backlog path (#106). This ensures the main worktree is clone-on-demand
// even for repos that have never been manually cloned.
func TestWorktreeManager_BacklogCallsEnsureMain(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	ensureMainCalled := false
	addCalled := false

	mgr := NewWorktreeManager(store, workspaceDir).
		WithEnsureMain(func(_ context.Context, owner, repo string, opts worktree.AddOptions) error {
			ensureMainCalled = true
			assert.Equal(t, "owner", owner)
			assert.Equal(t, "myrepo", repo)
			assert.Equal(t, workspaceDir, opts.WorkspaceDir)
			assert.Equal(t, "token-xyz", opts.Token)
			return nil
		}).
		WithWorktreeAdder(func(_ context.Context, opts worktree.AddOptions) (string, string, error) {
			addCalled = true
			path := filepath.Join(workspaceDir, "myrepo", "myrepo--feat-issue-10-deadbeef")
			require.NoError(t, os.MkdirAll(path, 0o700))
			return path, "feat/issue-10-deadbeef", nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 10}
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "token-xyz")
	require.NoError(t, err)
	assert.True(t, ensureMainCalled, "EnsureMain must be called in Backlog path")
	assert.True(t, addCalled, "WorktreeAdder must be called after EnsureMain succeeds")
}

// TestWorktreeManager_BacklogEnsureMainFailurePreventsAdd verifies that
// when EnsureMain fails the WorktreeAdder is NOT called and the returned
// error contains the "worktree ensure clone" stage name so operators can
// triage clone failures separately from worktree-add failures.
func TestWorktreeManager_BacklogEnsureMainFailurePreventsAdd(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	addCalled := false

	mgr := NewWorktreeManager(store, workspaceDir).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error {
			return fmt.Errorf("simulated clone failure")
		}).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			addCalled = true
			t.Error("WorktreeAdder must NOT be called when EnsureMain fails")
			return "", "", nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 11}
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "worktree ensure clone",
		"error must contain stage name for operator triage")
	assert.False(t, addCalled, "WorktreeAdder must not be called after EnsureMain failure")
}

// TestWorktreeManager_GetOrCreate_StoreGetError verifies that a store read
// failure surfaces as a "worktree get" error so operators can distinguish
// a DB failure from a git failure.
func TestWorktreeManager_GetOrCreate_StoreGetError(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()
	store.getError = fmt.Errorf("db unavailable")
	mgr := NewWorktreeManager(store, filepath.Join(tmp, "ws"))
	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 1}, config.StatusBacklog, 0, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "worktree get")
}

// TestWorktreeManager_GetOrCreate_InvalidNameWithOwner verifies that a
// NameWithOwner without a slash is rejected early so the manager never
// tries to glob a meaningless path.
func TestWorktreeManager_GetOrCreate_InvalidNameWithOwner(t *testing.T) {
	tmp := t.TempDir()
	mgr := NewWorktreeManager(newFakeWorktreeStore(), tmp)
	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "noslash", Number: 1}, config.StatusBacklog, 0, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid NameWithOwner")
}

// TestWorktreeManager_WithWorkspaceDir verifies the override setter used by
// tests to redirect worktree discovery to a t.TempDir().
func TestWorktreeManager_WithWorkspaceDir(t *testing.T) {
	mgr := NewWorktreeManager(newFakeWorktreeStore(), "/original").WithWorkspaceDir("/overridden")
	assert.Equal(t, "/overridden", mgr.workspaceDir)
}

// TestWorktreeManager_CacheHitUpsertError covers the rare case where the
// status transition update to the store fails. The dispatcher must see the
// error so it can post a fallback comment instead of silently continuing
// with a stale row.
func TestWorktreeManager_CacheHitUpsertError(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	repoDir := filepath.Join(workspaceDir, "myrepo")
	wtPath := filepath.Join(repoDir, "myrepo--feat-issue-1-abcd1234")
	require.NoError(t, os.MkdirAll(wtPath, 0o700))

	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "o/myrepo", Number: 1}
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: wtPath,
		Status:       config.StatusBacklog, // will differ from InReview → needsUpdate=true
	}
	store.upsErr = fmt.Errorf("db write failed")

	mgr := NewWorktreeManager(store, workspaceDir).WithWorktreeValidator(dirExists)
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 42, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "worktree upsert")
}

func TestBuildIssueURL(t *testing.T) {
	got := buildIssueURL(ThreadKey{NameWithOwner: "rengotaku/symphony", Number: 89})
	assert.Equal(t, "https://github.com/rengotaku/symphony/issues/89", got)
}

func TestClaudeProjectsDir_FollowsClaudeConvention(t *testing.T) {
	got := ClaudeProjectsDir("/home/u", "/home/u/Workspace/repo/repo--feat-issue-1-abc")
	want := "/home/u/.claude/projects/-home-u-Workspace-repo-repo--feat-issue-1-abc"
	assert.Equal(t, want, got)
}

// Regression for issue #114: worktree base containing '.' (e.g. ~/.symphony/...)
// must encode '.' → '-' the same way claude itself does, otherwise the dir
// the bot pre-creates and the dir claude actually writes to diverge and
// JSONL writes are swallowed by sandbox tmpfs.
func TestClaudeProjectsDir_ReplacesDots(t *testing.T) {
	got := ClaudeProjectsDir("/home/u", "/home/u/.symphony/repo/repo--feat-issue-1-abc")
	want := "/home/u/.claude/projects/-home-u--symphony-repo-repo--feat-issue-1-abc"
	assert.Equal(t, want, got)
}

func TestEnsureClaudeProjectsDir_CreatesWith0700(t *testing.T) {
	tmp := t.TempDir()
	dir, err := EnsureClaudeProjectsDir(tmp, "/somewhere/wt-x")
	require.NoError(t, err)
	fi, err := os.Stat(dir)
	require.NoError(t, err)
	assert.True(t, fi.IsDir())
	if mode := fi.Mode().Perm(); mode != 0o700 {
		// File systems / umask may relax this slightly; assert "no group/other" not strict 0o700.
		assert.Zerof(t, mode&0o077, "directory must not be group/other-readable, got perm %o", mode)
	}
}

// TestWorktreeManager_OrphanCacheBypassed verifies issue #154's fix: when
// the cached working dir is on disk but its `main/.git/worktrees/<name>/`
// metadata is gone (i.e. the validator says invalid), the manager must
// clear both worktree_path and session_id and fall through to the create
// path — not return the orphan to the caller. Without this guard bwrap
// fails to bind-mount and the user only sees a fallback comment.
func TestWorktreeManager_OrphanCacheBypassed(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 154}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	orphan := filepath.Join(repoDir, "myrepo--feat-issue-154-orphandead")
	require.NoError(t, os.MkdirAll(orphan, 0o700))

	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: orphan,
		SessionID:    "must-not-survive",
		Status:       config.StatusBacklog,
	}

	addCalls := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(func(path string) bool {
			// Cached orphan is invalid; whatever the adder produces will
			// be reported on a fresh disk path that does pass validation.
			return path != orphan
		}).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			addCalls++
			fresh := filepath.Join(repoDir, "myrepo--feat-issue-154-cafebabe")
			require.NoError(t, os.MkdirAll(fresh, 0o700))
			return fresh, "feat/issue-154-cafebabe", nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "tok")
	require.NoError(t, err)
	assert.NotEqual(t, orphan, got, "manager must NOT return the orphan path to the caller")
	assert.Equal(t, 1, addCalls, "fall-through must invoke the adder once")

	saved := store.state[key.String()]
	assert.Equal(t, got, saved.WorktreePath, "store must be updated to fresh path")
	assert.Empty(t, saved.SessionID, "session_id must be cleared so claude --resume does not bind a stale UUID at a new cwd")
}

// TestWorktreeManager_OrphanCacheInReviewRecreates verifies the same
// invalidation flow on the In Review path: when the cache is orphan, the
// manager invalidates and delegates to the recreator. The recreator must
// see an empty path on the way in (so it computes the fresh worktree from
// the remote branch, not the orphan dir).
func TestWorktreeManager_OrphanCacheInReviewRecreates(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 200}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	orphan := filepath.Join(repoDir, "myrepo--feat-issue-200-orphan00")
	require.NoError(t, os.MkdirAll(orphan, 0o700))

	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: orphan,
		SessionID:    "stale",
		Status:       config.StatusInReview,
	}

	recreated := filepath.Join(repoDir, "myrepo--feat-issue-200-fresh111")
	recreateCalls := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(func(path string) bool { return path != orphan }).
		WithWorktreeRecreator(func(_ context.Context, _ string, _ int, _ worktree.AddOptions) (string, string, error) {
			recreateCalls++
			require.NoError(t, os.MkdirAll(recreated, 0o700))
			return recreated, "feat/issue-200-fresh111", nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 42, "tok")
	require.NoError(t, err)
	assert.Equal(t, recreated, got)
	assert.Equal(t, 1, recreateCalls)

	saved := store.state[key.String()]
	assert.Empty(t, saved.SessionID, "session_id must remain cleared after recreate")
}

// TestWorktreeManager_FindExistingWorktreeOrphanSkipped verifies that when
// the glob returns multiple matches and one is an orphan, the orphan is
// filtered out and the valid match is returned regardless of mtime
// ordering. This protects callers from picking up a path whose
// metadata has been removed under them.
func TestWorktreeManager_FindExistingWorktreeOrphanSkipped(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	repoDir := filepath.Join(workspaceDir, "r")
	orphan := filepath.Join(repoDir, "r--feat-issue-5-orphan00")
	valid := filepath.Join(repoDir, "r--feat-issue-5-valid001")
	require.NoError(t, os.MkdirAll(orphan, 0o700))
	require.NoError(t, os.MkdirAll(valid, 0o700))
	// Make the orphan newer so a naive mtime sort would prefer it.
	future := time.Now().Add(1 * time.Hour)
	require.NoError(t, os.Chtimes(orphan, future, future))

	mgr := NewWorktreeManager(newFakeWorktreeStore(), workspaceDir).
		WithWorktreeValidator(func(path string) bool { return path == valid })
	got, err := mgr.findExistingWorktree("r", 5)
	require.NoError(t, err)
	assert.Equal(t, valid, got, "orphan must be filtered even when its mtime would otherwise win")
}

// TestWorktreeManager_FindExistingWorktreeSkipsArchive verifies #317:
// `_archive_*` siblings must be filtered before the mtime sort, even
// when the archive is newer than the live worktree (the typical state
// right after `/retry force`). Without the filter, the bot would
// bind-mount the archive as if it were live and re-trigger the same
// dirty failure.
func TestWorktreeManager_FindExistingWorktreeSkipsArchive(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	repoDir := filepath.Join(workspaceDir, "r")
	live := filepath.Join(repoDir, "r--feat-issue-317-livehash")
	archive := filepath.Join(repoDir, "r--feat-issue-317-oldhash_archive_dirty_qa_1700000000")
	require.NoError(t, os.MkdirAll(live, 0o700))
	require.NoError(t, os.MkdirAll(archive, 0o700))
	// Archive is newer so a naive mtime sort would prefer it.
	future := time.Now().Add(1 * time.Hour)
	require.NoError(t, os.Chtimes(archive, future, future))

	mgr := NewWorktreeManager(newFakeWorktreeStore(), workspaceDir).
		WithWorktreeValidator(func(string) bool { return true })
	got, err := mgr.findExistingWorktree("r", 317)
	require.NoError(t, err)
	assert.Equal(t, live, got, "archive sibling must be filtered even when newer than the live worktree")
}

// TestWorktreeManager_FindExistingWorktreeAllOrphan verifies the
// "every match is orphan" tail case: caller sees the "no symphony
// worktree" error so the upstream paths fall through to recreate (In
// Review) or add (Backlog) rather than handing back a broken path.
func TestWorktreeManager_FindExistingWorktreeAllOrphan(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	repoDir := filepath.Join(workspaceDir, "r")
	o1 := filepath.Join(repoDir, "r--feat-issue-9-orphan1")
	o2 := filepath.Join(repoDir, "r--feat-issue-9-orphan2")
	require.NoError(t, os.MkdirAll(o1, 0o700))
	require.NoError(t, os.MkdirAll(o2, 0o700))

	mgr := NewWorktreeManager(newFakeWorktreeStore(), workspaceDir).
		WithWorktreeValidator(func(string) bool { return false })
	_, err := mgr.findExistingWorktree("r", 9)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "orphan")
}

// fakeCommentPoster captures Post calls so orphan-comment tests can
// assert that GetOrCreate fired (or did not fire) a notification.
type fakeCommentPoster struct {
	calls []fakeCommentCall
	err   error
}

type fakeCommentCall struct {
	thread ThreadKey
	body   string
}

func (f *fakeCommentPoster) Post(_ context.Context, thread ThreadKey, body string) error {
	f.calls = append(f.calls, fakeCommentCall{thread: thread, body: body})
	return f.err
}

// TestWorktreeManager_OrphanPostsComment verifies that GetOrCreate posts
// a one-line warning to the issue thread when an orphan worktree is
// detected, so the user sees the regeneration in their GitHub
// notifications (not just in the Live UI).
func TestWorktreeManager_OrphanPostsComment(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 154}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	orphan := filepath.Join(repoDir, "myrepo--feat-issue-154-orphandead")
	require.NoError(t, os.MkdirAll(orphan, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: orphan,
		SessionID:    "stale",
		Status:       config.StatusBacklog,
	}

	poster := &fakeCommentPoster{}
	mgr := NewWorktreeManager(store, workspaceDir).
		WithOrphanCommentPoster(poster).
		WithWorktreeValidator(func(path string) bool { return path != orphan }).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			fresh := filepath.Join(repoDir, "myrepo--feat-issue-154-cafebabe")
			require.NoError(t, os.MkdirAll(fresh, 0o700))
			return fresh, "feat/issue-154-cafebabe", nil
		})

	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "tok")
	require.NoError(t, err)

	require.Len(t, poster.calls, 1, "orphan detection must trigger exactly one Post call")
	assert.Equal(t, key, poster.calls[0].thread)
	assert.Contains(t, poster.calls[0].body, orphan, "comment must mention the orphan path so the user can correlate")
	assert.Contains(t, poster.calls[0].body, "再生成", "comment must explain the regeneration in JA per project language")
}

// TestWorktreeManager_OrphanCommentCooldown verifies that repeated
// orphan events on the same thread post at most one comment per
// cooldown window. Without this guard a thread that loses its worktree
// would receive a comment on every subsequent mention.
func TestWorktreeManager_OrphanCommentCooldown(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 154}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	orphan := filepath.Join(repoDir, "myrepo--feat-issue-154-orphandead")
	require.NoError(t, os.MkdirAll(orphan, 0o700))
	resetState := func() {
		store.state[key.String()] = ThreadState{
			ThreadKey:    key,
			WorktreePath: orphan,
			SessionID:    "stale",
			Status:       config.StatusBacklog,
		}
	}

	poster := &fakeCommentPoster{}
	frozen := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	clock := frozen
	mgr := NewWorktreeManager(store, workspaceDir).
		WithOrphanCommentPoster(poster).
		WithOrphanClock(func() time.Time { return clock }).
		WithWorktreeValidator(func(path string) bool { return path != orphan }).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			fresh := filepath.Join(repoDir, fmt.Sprintf("myrepo--feat-issue-154-%d", clock.UnixNano()))
			require.NoError(t, os.MkdirAll(fresh, 0o700))
			return fresh, "feat/issue-154-x", nil
		})

	resetState()
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "tok")
	require.NoError(t, err)

	// Second orphan event 1 hour later — still inside the 24h cooldown.
	resetState()
	clock = frozen.Add(1 * time.Hour)
	_, err = mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "tok")
	require.NoError(t, err)
	assert.Len(t, poster.calls, 1, "second orphan inside cooldown must NOT post")

	// Past the cooldown — a third event should produce a second comment.
	resetState()
	clock = frozen.Add(25 * time.Hour)
	_, err = mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "tok")
	require.NoError(t, err)
	assert.Len(t, poster.calls, 2, "orphan past cooldown must post again")
}

// TestWorktreeManager_OrphanCommentSkippedWhenNoPoster verifies that
// callers (e.g. unit tests of unrelated paths) that never wire a poster
// continue to work — the orphan code path is best-effort, not required.
func TestWorktreeManager_OrphanCommentSkippedWhenNoPoster(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 154}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	orphan := filepath.Join(repoDir, "myrepo--feat-issue-154-orphandead")
	require.NoError(t, os.MkdirAll(orphan, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: orphan,
		SessionID:    "stale",
		Status:       config.StatusBacklog,
	}

	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(func(path string) bool { return path != orphan }).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			fresh := filepath.Join(repoDir, "myrepo--feat-issue-154-cafebabe")
			require.NoError(t, os.MkdirAll(fresh, 0o700))
			return fresh, "feat/issue-154-cafebabe", nil
		})

	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "tok")
	require.NoError(t, err)
}

// TestWorktreeManager_Commands_AutoResets_CacheHit verifies that GetOrCreate
// calls the CommandsResetter when the worktree path is served from the DB
// cache — the common code path for a reused Commands-board worktree.
func TestWorktreeManager_Commands_AutoResets_CacheHit(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 327}

	existing := filepath.Join(workspaceDir, "myrepo", "myrepo--feat-issue-327-e205d492")
	require.NoError(t, os.MkdirAll(existing, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: existing,
		Status:       config.StatusCommands,
	}

	type resetCall struct{ path, token string }
	var resetCalls []resetCall
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithCommandsResetter(func(_ context.Context, path, token string) error {
			resetCalls = append(resetCalls, resetCall{path, token})
			return nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusCommands, 0, "install-token-xyz")
	require.NoError(t, err)
	assert.Equal(t, existing, got)
	require.Len(t, resetCalls, 1, "resetter must be called once for Commands cache hit")
	assert.Equal(t, existing, resetCalls[0].path)
	assert.Equal(t, "install-token-xyz", resetCalls[0].token)
}

// TestWorktreeManager_Commands_AutoResets_OnEachCall verifies that the
// CommandsResetter fires on every GetOrCreate call, not only on the first.
// Each command-board mention must start from a clean origin/main state.
func TestWorktreeManager_Commands_AutoResets_OnEachCall(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 327}

	existing := filepath.Join(workspaceDir, "myrepo", "myrepo--feat-issue-327-e205d492")
	require.NoError(t, os.MkdirAll(existing, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: existing,
		Status:       config.StatusCommands,
	}

	resetCount := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithCommandsResetter(func(_ context.Context, _, _ string) error {
			resetCount++
			return nil
		})

	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusCommands, 0, "tok")
	require.NoError(t, err)
	_, err = mgr.GetOrCreate(context.Background(), key, config.StatusCommands, 0, "tok")
	require.NoError(t, err)
	assert.Equal(t, 2, resetCount, "resetter must fire on every call, not only the first")
}

// TestWorktreeManager_Commands_AutoResets_ExistingWorktree verifies that the
// resetter fires when the path comes from the glob-on-disk path (no DB cache,
// but an existing worktree directory is found on disk).
func TestWorktreeManager_Commands_AutoResets_ExistingWorktree(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	repoDir := filepath.Join(workspaceDir, "myrepo")
	existing := filepath.Join(repoDir, "myrepo--feat-issue-327-e205d492")
	require.NoError(t, os.MkdirAll(existing, 0o700))

	type resetCall struct{ path, token string }
	var resetCalls []resetCall
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithCommandsResetter(func(_ context.Context, path, token string) error {
			resetCalls = append(resetCalls, resetCall{path, token})
			return nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 327}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusCommands, 0, "install-token-abc")
	require.NoError(t, err)
	assert.Equal(t, existing, got)
	require.Len(t, resetCalls, 1)
	assert.Equal(t, existing, resetCalls[0].path)
	assert.Equal(t, "install-token-abc", resetCalls[0].token)
}

// TestWorktreeManager_Commands_AutoResets_NewWorktree verifies that the
// resetter fires even when the worktree was just freshly created by the adder.
func TestWorktreeManager_Commands_AutoResets_NewWorktree(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	type resetCall struct{ path, token string }
	var resetCalls []resetCall
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, opts worktree.AddOptions) (string, string, error) {
			branch := "feat/issue-327-e205d492"
			path := filepath.Join(workspaceDir, "myrepo", "myrepo--"+sanitize(branch))
			require.NoError(t, os.MkdirAll(path, 0o700))
			return path, branch, nil
		}).
		WithCommandsResetter(func(_ context.Context, path, token string) error {
			resetCalls = append(resetCalls, resetCall{path, token})
			return nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 327}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusCommands, 0, "tok-new")
	require.NoError(t, err)
	assert.Contains(t, got, "myrepo--feat-issue-327-")
	require.Len(t, resetCalls, 1, "resetter must fire even for a freshly created Commands worktree")
	assert.Equal(t, got, resetCalls[0].path)
	assert.Equal(t, "tok-new", resetCalls[0].token)
}

// TestWorktreeManager_Commands_AutoResetFailure_ReturnsError verifies that
// a CommandsResetter failure is surfaced as an error from GetOrCreate so the
// dispatcher can post a fallback comment to the user.
func TestWorktreeManager_Commands_AutoResetFailure_ReturnsError(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 327}

	existing := filepath.Join(workspaceDir, "myrepo", "myrepo--feat-issue-327-e205d492")
	require.NoError(t, os.MkdirAll(existing, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: existing,
		Status:       config.StatusCommands,
	}

	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithCommandsResetter(func(_ context.Context, _, _ string) error {
			return fmt.Errorf("git fetch origin main: remote unreachable")
		})

	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusCommands, 0, "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "commands auto-reset")
}

// TestWorktreeManager_Backlog_NoAutoReset verifies that the CommandsResetter
// is NOT called when status is StatusBacklog — auto-reset is scoped to
// StatusCommands only.
func TestWorktreeManager_Backlog_NoAutoReset(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 1}

	existing := filepath.Join(workspaceDir, "myrepo", "myrepo--feat-issue-1-deadbeef")
	require.NoError(t, os.MkdirAll(existing, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: existing,
		Status:       config.StatusBacklog,
	}

	resetCalled := false
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithCommandsResetter(func(_ context.Context, _, _ string) error {
			resetCalled = true
			return nil
		})

	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "tok")
	require.NoError(t, err)
	assert.False(t, resetCalled, "CommandsResetter must NOT be called for StatusBacklog")
}

// TestWorktreeManager_InProgressReusesSymphonyWorktree verifies that
// StatusInProgress finds and returns an existing symphony worktree without
// calling the adder or recreator. The symphony poller (internal/runner) owns
// the worktree lifecycle; bot dispatch must not create a new worktree.
func TestWorktreeManager_InProgressReusesSymphonyWorktree(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	repoDir := filepath.Join(workspaceDir, "myrepo")
	wt := filepath.Join(repoDir, "myrepo--feat-issue-4-deadbeef")
	require.NoError(t, os.MkdirAll(wt, 0o700))

	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithWorktreeAdder(func(context.Context, worktree.AddOptions) (string, string, error) {
			t.Fatalf("In Progress must NOT call the adder; worktree lifecycle is owned by symphony poller")
			return "", "", nil
		}).
		WithWorktreeRecreator(func(_ context.Context, _ string, _ int, _ worktree.AddOptions) (string, string, error) {
			t.Fatalf("In Progress must NOT call the recreator; worktree lifecycle is owned by symphony poller")
			return "", "", nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 4}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInProgress, 0, "")
	require.NoError(t, err)
	assert.Equal(t, wt, got)

	saved := store.state[key.String()]
	assert.Equal(t, config.StatusInProgress, saved.Status)
}

// TestWorktreeManager_InProgressMissingWorktreeIsError verifies that when
// no existing worktree is found for StatusInProgress (i.e. symphony poller
// has not yet run), GetOrCreate returns an error whose message contains
// "StatusInProgress" context so operators can identify the root cause.
func TestWorktreeManager_InProgressMissingWorktreeIsError(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()

	mgr := NewWorktreeManager(store, workspaceDir).WithWorktreeValidator(dirExists)

	key := ThreadKey{NameWithOwner: "o/r", Number: 42}
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusInProgress, 0, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "StatusInProgress",
		"error must surface StatusInProgress context so the operator knows to check the symphony poller")
	assert.Contains(t, err.Error(), "symphony poller",
		"error must name the responsible component (symphony poller / internal/runner)")
}

// TestWorktreeManager_InReview_NoAutoReset verifies that the CommandsResetter
// is NOT called when status is StatusInReview.
func TestWorktreeManager_InReview_NoAutoReset(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 2}

	existing := filepath.Join(workspaceDir, "myrepo", "myrepo--feat-issue-2-cafebabe")
	require.NoError(t, os.MkdirAll(existing, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: existing,
		Status:       config.StatusInReview,
	}

	resetCalled := false
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithCommandsResetter(func(_ context.Context, _, _ string) error {
			resetCalled = true
			return nil
		})

	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 10, "tok")
	require.NoError(t, err)
	assert.False(t, resetCalled, "CommandsResetter must NOT be called for StatusInReview")
}

// sanitize is the test-side approximation of the worktree → suffix
// transformation. internal/worktree replaces '/' with '-' so
// `feat/issue-1-X` becomes `feat-issue-1-X`.
func sanitize(branch string) string {
	out := []byte(branch)
	for i, b := range out {
		if b == '/' {
			out[i] = '-'
		}
	}
	return string(out)
}

// setupGitdirLinks creates a valid bidirectional gitdir link structure so
// cache-hit tests that use dirExists as the validator also satisfy the new
// gitdir link check without touching git itself.
//
//	<worktreePath>/.git  →  "gitdir: <mainGitDir>"
//	<mainGitDir>/gitdir  →  "<worktreePath>/.git"
func setupGitdirLinks(t *testing.T, worktreePath, mainGitDir string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(mainGitDir, 0o700))
	gitFile := filepath.Join(worktreePath, ".git")
	require.NoError(t, os.WriteFile(gitFile, []byte("gitdir: "+mainGitDir+"\n"), 0o600))
	require.NoError(t, os.WriteFile(
		filepath.Join(mainGitDir, "gitdir"),
		[]byte(gitFile+"\n"),
		0o600,
	))
}

// --- checkGitdirLinks unit tests ---

// TestCheckGitdirLinks_NoDotGit verifies that a missing .git file is treated
// as "not our concern" (returns nil) so the WorktreeValidator handles it and
// orphan_detected fires rather than gitdir_link_broken.
func TestCheckGitdirLinks_NoDotGit(t *testing.T) {
	tmp := t.TempDir()
	worktreePath := filepath.Join(tmp, "worktree")
	require.NoError(t, os.MkdirAll(worktreePath, 0o700))
	// No .git file — let the real validator report the orphan.
	result := checkGitdirLinks(worktreePath)
	assert.Nil(t, result, "missing .git should return nil — handled by validator, not gitdir check")
}

// TestCheckGitdirLinks_DotGitIsDirectory verifies that a .git directory
// (main worktree) is skipped — the check only applies to linked worktrees
// where .git is a gitfile (regular file containing "gitdir: ...").
func TestCheckGitdirLinks_DotGitIsDirectory(t *testing.T) {
	tmp := t.TempDir()
	worktreePath := filepath.Join(tmp, "worktree")
	require.NoError(t, os.MkdirAll(filepath.Join(worktreePath, ".git"), 0o700))
	result := checkGitdirLinks(worktreePath)
	assert.Nil(t, result, ".git directory (main worktree) must not trigger gitdir_link_broken")
}

// TestCheckGitdirLinks_MalformedDotGit verifies that a .git file without a
// "gitdir:" line (e.g. empty or corrupt) is reported as a link break.
func TestCheckGitdirLinks_MalformedDotGit(t *testing.T) {
	tmp := t.TempDir()
	worktreePath := filepath.Join(tmp, "worktree")
	require.NoError(t, os.MkdirAll(worktreePath, 0o700))
	gitFile := filepath.Join(worktreePath, ".git")
	require.NoError(t, os.WriteFile(gitFile, []byte("not a gitdir line\n"), 0o600))

	result := checkGitdirLinks(worktreePath)
	require.NotNil(t, result, "malformed .git must return a gitdirLinkBreak")
	assert.Equal(t, gitFile, result.path)
	assert.Contains(t, result.expected, "gitdir:")
}

// TestCheckGitdirLinks_ForwardLinkMissing verifies that when .git points to a
// gitdir directory that does not exist (or has no "gitdir" file), the forward
// link is reported broken.
func TestCheckGitdirLinks_ForwardLinkMissing(t *testing.T) {
	tmp := t.TempDir()
	worktreePath := filepath.Join(tmp, "worktree")
	require.NoError(t, os.MkdirAll(worktreePath, 0o700))

	nonExistentGitDir := filepath.Join(tmp, "main", ".git", "worktrees", "nonexistent")
	gitFile := filepath.Join(worktreePath, ".git")
	require.NoError(t, os.WriteFile(gitFile, []byte("gitdir: "+nonExistentGitDir+"\n"), 0o600))
	// nonExistentGitDir does not exist → reading gitdir inside it must fail

	result := checkGitdirLinks(worktreePath)
	require.NotNil(t, result, "missing forward-link target must return a gitdirLinkBreak")
	assert.Contains(t, result.actual, "read error")
}

// TestCheckGitdirLinks_BackRefMismatch verifies the core detection scenario:
// .git → worktrees/<NAME> is intact, but worktrees/<NAME>/gitdir points to
// a different path. git rev-parse succeeds (so validate passes), but the
// back-reference is stale — the worktree is at risk of being pruned.
func TestCheckGitdirLinks_BackRefMismatch(t *testing.T) {
	tmp := t.TempDir()
	worktreePath := filepath.Join(tmp, "worktree")
	require.NoError(t, os.MkdirAll(worktreePath, 0o700))

	mainGitDir := filepath.Join(tmp, "main", ".git", "worktrees", "worktree")
	require.NoError(t, os.MkdirAll(mainGitDir, 0o700))

	gitFile := filepath.Join(worktreePath, ".git")
	require.NoError(t, os.WriteFile(gitFile, []byte("gitdir: "+mainGitDir+"\n"), 0o600))
	// Write a back-reference that points somewhere else
	require.NoError(t, os.WriteFile(
		filepath.Join(mainGitDir, "gitdir"),
		[]byte("/stale/old/path/.git\n"),
		0o600,
	))

	result := checkGitdirLinks(worktreePath)
	require.NotNil(t, result, "back-ref mismatch must return a gitdirLinkBreak")
	assert.Contains(t, result.actual, "/stale/old/path/.git", "actual must carry the wrong back-ref path")
	assert.Equal(t, filepath.Clean(gitFile), result.expected)
}

// TestCheckGitdirLinks_Consistent verifies that a properly set-up bidirectional
// link returns nil (no break detected).
func TestCheckGitdirLinks_Consistent(t *testing.T) {
	tmp := t.TempDir()
	worktreePath := filepath.Join(tmp, "worktree")
	require.NoError(t, os.MkdirAll(worktreePath, 0o700))

	mainGitDir := filepath.Join(tmp, "main", ".git", "worktrees", "worktree")
	setupGitdirLinks(t, worktreePath, mainGitDir)

	result := checkGitdirLinks(worktreePath)
	assert.Nil(t, result, "consistent bidirectional links must return nil")
}

// --- GetOrCreate integration tests for gitdir_link_broken ---

// TestWorktreeManager_GitdirLinkBroken_BackRefWrong verifies that GetOrCreate
// detects a broken back-reference (worktrees/<NAME>/gitdir → wrong path) when
// the primary validator passes and falls through to the orphan recovery flow:
// path cleared, session cleared, adder called for a fresh worktree.
//
// This is the primary production scenario: git rev-parse still resolves the
// forward link, but prune could later consider the worktree orphaned because
// the back-reference is stale.
func TestWorktreeManager_GitdirLinkBroken_BackRefWrong(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/r", Number: 1}

	repoDir := filepath.Join(workspaceDir, "r")
	wtPath := filepath.Join(repoDir, "r--feat-issue-1-abc")
	require.NoError(t, os.MkdirAll(wtPath, 0o700))

	// Set up .git → forward link OK, but back-ref points to wrong path.
	mainGitDir := filepath.Join(workspaceDir, "r", "main", ".git", "worktrees", "r--feat-issue-1-abc")
	require.NoError(t, os.MkdirAll(mainGitDir, 0o700))
	gitFile := filepath.Join(wtPath, ".git")
	require.NoError(t, os.WriteFile(gitFile, []byte("gitdir: "+mainGitDir+"\n"), 0o600))
	require.NoError(t, os.WriteFile(
		filepath.Join(mainGitDir, "gitdir"),
		[]byte("/stale/old/path/.git\n"),
		0o600,
	))

	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: wtPath,
		SessionID:    "stale-uuid",
		Status:       config.StatusBacklog,
	}

	fresh := filepath.Join(repoDir, "r--feat-issue-1-def")
	addCalls := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists). // passes because directory exists
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			addCalls++
			require.NoError(t, os.MkdirAll(fresh, 0o700))
			return fresh, "feat/issue-1-def", nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "")
	require.NoError(t, err)
	assert.Equal(t, fresh, got, "gitdir_link_broken must trigger recreation and return the fresh path")
	assert.Equal(t, 1, addCalls, "adder must be called once after gitdir_link_broken invalidation")

	saved := store.state[key.String()]
	assert.Empty(t, saved.SessionID, "session_id must be cleared after gitdir_link_broken")
	assert.Equal(t, fresh, saved.WorktreePath)
}

// TestWorktreeManager_GitdirLinkBroken_ForwardLinkGone verifies that GetOrCreate
// treats a missing forward-link target (worktrees/<NAME>/ directory removed)
// as gitdir_link_broken when the primary validator still passes. This catches
// a case where the directory check alone does not reveal the broken state.
func TestWorktreeManager_GitdirLinkBroken_ForwardLinkGone(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/r", Number: 2}

	repoDir := filepath.Join(workspaceDir, "r")
	wtPath := filepath.Join(repoDir, "r--feat-issue-2-abc")
	require.NoError(t, os.MkdirAll(wtPath, 0o700))

	// .git file exists but points to a non-existent gitdir directory.
	nonExistentGitDir := filepath.Join(workspaceDir, "r", "main", ".git", "worktrees", "gone")
	gitFile := filepath.Join(wtPath, ".git")
	require.NoError(t, os.WriteFile(gitFile, []byte("gitdir: "+nonExistentGitDir+"\n"), 0o600))

	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: wtPath,
		SessionID:    "stale-uuid",
		Status:       config.StatusBacklog,
	}

	fresh := filepath.Join(repoDir, "r--feat-issue-2-def")
	addCalls := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(dirExists).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			addCalls++
			require.NoError(t, os.MkdirAll(fresh, 0o700))
			return fresh, "feat/issue-2-def", nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "")
	require.NoError(t, err)
	assert.Equal(t, fresh, got)
	assert.Equal(t, 1, addCalls)

	saved := store.state[key.String()]
	assert.Empty(t, saved.SessionID, "session_id must be cleared after gitdir_link_broken")
}

// TestWorktreeManager_GitdirLinkBroken_DoesNotFireWhenOrphan verifies that
// gitdir_link_broken does NOT fire when the primary validator already returns
// false (orphan_detected takes priority). The two events must be mutually
// exclusive per the design in issue #571.
func TestWorktreeManager_GitdirLinkBroken_DoesNotFireWhenOrphan(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/r", Number: 3}

	repoDir := filepath.Join(workspaceDir, "r")
	// Path in store points to a non-existent directory — pure orphan.
	wtPath := filepath.Join(repoDir, "r--feat-issue-3-gone")

	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: wtPath,
		SessionID:    "stale",
		Status:       config.StatusBacklog,
	}

	fresh := filepath.Join(repoDir, "r--feat-issue-3-new")
	// Validator that returns false for the missing path (simulates real behavior)
	mgr := NewWorktreeManager(store, workspaceDir).
		WithWorktreeValidator(func(path string) bool { return path != wtPath }).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			require.NoError(t, os.MkdirAll(fresh, 0o700))
			return fresh, "feat/issue-3-new", nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "")
	require.NoError(t, err)
	assert.Equal(t, fresh, got, "orphan path must trigger fresh worktree creation")

	saved := store.state[key.String()]
	assert.Empty(t, saved.SessionID, "session_id must be cleared on orphan")
}
