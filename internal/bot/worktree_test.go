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
		WithWorktreeRecreator(func(_ context.Context, repo string, issueNumber int, opts worktree.AddOptions) (string, error) {
			recreateCalled = true
			assert.Equal(t, "r", repo)
			assert.Equal(t, 7, issueNumber)
			assert.Equal(t, workspaceDir, opts.WorkspaceDir)
			require.NoError(t, os.MkdirAll(recreated, 0o700))
			return recreated, nil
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
		WithWorktreeRecreator(func(_ context.Context, _ string, _ int, _ worktree.AddOptions) (string, error) {
			return "", fmt.Errorf("no remote branch found")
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
		WithWorktreeRecreator(func(_ context.Context, _ string, _ int, opts worktree.AddOptions) (string, error) {
			capturedToken = opts.Token
			require.NoError(t, os.MkdirAll(recreated, 0o700))
			return recreated, nil
		})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 5}
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 0, "install-token-xyz")
	require.NoError(t, err)
	assert.Equal(t, "install-token-xyz", capturedToken)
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

	mgr := NewWorktreeManager(store, workspaceDir)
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

// TestGetOrCreate_OrphanCacheBypassed verifies that a cached worktree_path
// whose directory exists on disk but whose git metadata is gone (orphan) does
// NOT trigger the fast-path cache hit. Instead the manager must:
//  1. Detect the orphan (validator returns false, dirExists returns true).
//  2. Invalidate the DB row (clear both worktree_path and session_id).
//  3. Fall through to the Backlog create path and return a fresh worktree.
func TestGetOrCreate_OrphanCacheBypassed(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "o/myrepo", Number: 42}

	repoDir := filepath.Join(workspaceDir, "myrepo")
	orphanDir := filepath.Join(repoDir, "myrepo--feat-issue-42-deadbeef")
	freshDir := filepath.Join(repoDir, "myrepo--feat-issue-42-cafebabe")
	require.NoError(t, os.MkdirAll(orphanDir, 0o700))

	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: orphanDir,
		SessionID:    "stale-session",
		Status:       config.StatusBacklog,
	}

	addCalls := 0
	mgr := NewWorktreeManager(store, workspaceDir).
		// orphanDir fails validation; freshDir (not yet on disk) passes once created.
		WithWorktreeValidator(func(p string) bool { return p == freshDir }).
		WithEnsureMain(func(_ context.Context, _, _ string, _ worktree.AddOptions) error { return nil }).
		WithWorktreeAdder(func(_ context.Context, _ worktree.AddOptions) (string, string, error) {
			addCalls++
			require.NoError(t, os.MkdirAll(freshDir, 0o700))
			return freshDir, "feat/issue-42-cafebabe", nil
		})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0, "")
	require.NoError(t, err)
	assert.Equal(t, freshDir, got, "must return fresh path, not the orphan")
	assert.Equal(t, 1, addCalls, "adder must be called exactly once to replace orphan")

	saved := store.state[key.String()]
	assert.Equal(t, freshDir, saved.WorktreePath)
	assert.Equal(t, "", saved.SessionID,
		"session_id must be cleared when orphan is detected so claude --resume does not fail at new cwd")
}

// TestFindExistingWorktree_OrphanSkipped verifies that when the glob returns
// multiple candidates but some are orphans, only valid worktrees are
// considered. The most-recently-modified *valid* worktree wins; an orphan
// that is newer on disk must not be chosen over an older valid one.
func TestFindExistingWorktree_OrphanSkipped(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "Workspace")
	repoDir := filepath.Join(workspaceDir, "r")

	orphanDir := filepath.Join(repoDir, "r--feat-issue-10-aaaa0000")
	validDir := filepath.Join(repoDir, "r--feat-issue-10-bbbb1111")
	require.NoError(t, os.MkdirAll(orphanDir, 0o700))
	require.NoError(t, os.MkdirAll(validDir, 0o700))
	// Make orphan appear newer so it would win on mtime if orphan filtering
	// were absent.
	past := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(validDir, past, past))

	mgr := NewWorktreeManager(newFakeWorktreeStore(), workspaceDir).
		WithWorktreeValidator(func(p string) bool { return p != orphanDir })

	got, err := mgr.findExistingWorktree("r", 10)
	require.NoError(t, err)
	assert.Equal(t, validDir, got, "must skip orphan and return the valid worktree")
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
