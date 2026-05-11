package bot

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// fakeWorktreeStore reuses the SessionStore fake's surface; the
// WorktreeManager only needs Get / UpsertSession.
func newFakeWorktreeStore() *fakeSessionStore { return newFakeSessionStore() }

func TestWorktreeManager_BacklogCreatesNewWorktreeOnce(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()
	addCalls := 0
	mgr := NewWorktreeManager(store, tmp).WithWtAdder(func(_ context.Context, repo, branch, home string) (string, error) {
		addCalls++
		assert.Equal(t, "myrepo", repo)
		assert.True(t, len(branch) > len("bot/issue-1-"), "branch %q should include hash suffix", branch)
		assert.Equal(t, tmp, home)
		// Simulate wt's output by creating the worktree dir.
		path := filepath.Join(tmp, "Workspace", repo, repo+"--"+sanitize(branch))
		require.NoError(t, os.MkdirAll(path, 0o700))
		return path, nil
	})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 1}
	got1, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0)
	require.NoError(t, err)

	got2, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0)
	require.NoError(t, err)

	assert.Equal(t, got1, got2, "second call must return cached path")
	assert.Equal(t, 1, addCalls, "wt must be invoked exactly once")
	assert.Contains(t, got1, "myrepo--bot-issue-1-", "naming convention violated: %q", got1)

	saved := store.state[key.String()]
	assert.Equal(t, got1, saved.WorktreePath)
	assert.Equal(t, config.StatusBacklog, saved.Status)
}

func TestWorktreeManager_BacklogBranchHashIsDeterministic(t *testing.T) {
	key := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	a := backlogBranchName(key)
	b := backlogBranchName(key)
	assert.Equal(t, a, b, "branch name must be deterministic per thread_key")
	assert.Contains(t, a, "bot/issue-42-")
}

func TestWorktreeManager_InReviewReusesSymphonyWorktree(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()

	// Pre-create a symphony-style worktree so the manager finds it.
	repoDir := filepath.Join(tmp, "Workspace", "myrepo")
	wt := filepath.Join(repoDir, "myrepo--feat-issue-2-deadbeef")
	require.NoError(t, os.MkdirAll(wt, 0o700))

	mgr := NewWorktreeManager(store, tmp).WithWtAdder(func(context.Context, string, string, string) (string, error) {
		t.Fatalf("In Review must NOT shell out to wt; would have created a duplicate worktree")
		return "", nil
	})

	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 2}
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 99)
	require.NoError(t, err)
	assert.Equal(t, wt, got)

	saved := store.state[key.String()]
	assert.Equal(t, 99, saved.PRNumber)
	assert.Equal(t, config.StatusInReview, saved.Status)
}

func TestWorktreeManager_InReviewPicksMostRecentMatch(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()
	repoDir := filepath.Join(tmp, "Workspace", "r")
	older := filepath.Join(repoDir, "r--feat-issue-5-aaaa1111")
	newer := filepath.Join(repoDir, "r--feat-issue-5-bbbb2222")
	require.NoError(t, os.MkdirAll(older, 0o700))
	require.NoError(t, os.MkdirAll(newer, 0o700))
	// Force distinct mtimes so the newer wins regardless of FS resolution.
	past := time.Now().Add(-1 * time.Hour)
	require.NoError(t, os.Chtimes(older, past, past))

	mgr := NewWorktreeManager(store, tmp)
	got, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 5}, config.StatusInReview, 0)
	require.NoError(t, err)
	assert.Equal(t, newer, got, "newer worktree must win on mtime tie-break")
}

func TestWorktreeManager_InReviewMissingWorktreeIsError(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()
	mgr := NewWorktreeManager(store, tmp)
	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 999}, config.StatusInReview, 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no symphony worktree")
}

func TestWorktreeManager_RejectsOtherStatuses(t *testing.T) {
	tmp := t.TempDir()
	mgr := NewWorktreeManager(newFakeWorktreeStore(), tmp)
	_, err := mgr.GetOrCreate(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 1}, "Done", 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported status")
}

func TestWorktreeManager_StaleCacheTriggersRecreate(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "o/r", Number: 3}
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: "/non/existent",
		Status:       config.StatusBacklog,
	}

	addCalls := 0
	mgr := NewWorktreeManager(store, tmp).WithWtAdder(func(_ context.Context, repo, _, _ string) (string, error) {
		addCalls++
		path := filepath.Join(tmp, "fresh-worktree")
		require.NoError(t, os.MkdirAll(path, 0o700))
		return path, nil
	})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, addCalls, "missing dir must trigger re-creation")
	assert.NotEqual(t, "/non/existent", got)
}

// TestWorktreeManager_StatusChangeBypassesCache verifies the #30 mode-aware
// cache fix: when a thread transitions from Backlog (cached `bot/issue-N-*`
// worktree) to In Review, GetOrCreate must re-resolve against the new mode
// rather than return the stale path. Otherwise PR Ops writes would land on
// the bot/issue-N-* throwaway branch instead of the symphony PR branch.
func TestWorktreeManager_StatusChangeBypassesCache(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 7}

	// Pre-seed cache: thread previously got a Backlog worktree.
	repoDir := filepath.Join(tmp, "Workspace", "myrepo")
	backlogWT := filepath.Join(repoDir, "myrepo--bot-issue-7-cafebabe")
	require.NoError(t, os.MkdirAll(backlogWT, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: backlogWT,
		Status:       config.StatusBacklog,
	}

	// Pre-create the symphony In Review worktree the manager should resolve to.
	prWT := filepath.Join(repoDir, "myrepo--feat-issue-7-deadbeef")
	require.NoError(t, os.MkdirAll(prWT, 0o700))

	mgr := NewWorktreeManager(store, tmp).WithWtAdder(func(context.Context, string, string, string) (string, error) {
		t.Fatalf("status-change resolution to In Review must NOT shell out to wt")
		return "", nil
	})

	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 42)
	require.NoError(t, err)
	assert.Equal(t, prWT, got, "status change must bypass cache and resolve to PR worktree")
	saved := store.state[key.String()]
	assert.Equal(t, config.StatusInReview, saved.Status, "saved status must match new mode")
	assert.Equal(t, 42, saved.PRNumber)
}

// TestWorktreeManager_StatusChangeClearsSessionID guards the #40 re-open
// fix: when WorktreeManager re-resolves to a different path (e.g. Backlog
// throwaway → symphony PR worktree), it must invalidate the persisted
// session_id so SessionManager mints a fresh UUID bound to the new cwd.
// Otherwise the previous session_id would survive alongside the new path
// and `claude --resume <old-uuid>` at the new cwd fails with
// "No conversation found with session ID".
func TestWorktreeManager_StatusChangeClearsSessionID(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 8}

	repoDir := filepath.Join(tmp, "Workspace", "myrepo")
	backlogWT := filepath.Join(repoDir, "myrepo--bot-issue-8-cafebabe")
	require.NoError(t, os.MkdirAll(backlogWT, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: backlogWT,
		Status:       config.StatusBacklog,
		SessionID:    "backlog-uuid",
	}

	prWT := filepath.Join(repoDir, "myrepo--feat-issue-8-deadbeef")
	require.NoError(t, os.MkdirAll(prWT, 0o700))

	mgr := NewWorktreeManager(store, tmp)
	got, err := mgr.GetOrCreate(context.Background(), key, config.StatusInReview, 42)
	require.NoError(t, err)
	assert.Equal(t, prWT, got)

	saved := store.state[key.String()]
	assert.Empty(t, saved.SessionID, "session_id must be cleared when worktree path rotates so the next mint is bound to the new cwd")
}

// TestWorktreeManager_SamePathPreservesSessionID is the symmetric guard:
// a no-op resolve (status unchanged, path still on disk) MUST NOT touch
// session_id. Cache-hit fast path never writes, but if the row drops
// session_id under some future code path, claude's conversation memory
// would reset on every mention.
func TestWorktreeManager_SamePathPreservesSessionID(t *testing.T) {
	tmp := t.TempDir()
	store := newFakeWorktreeStore()
	key := ThreadKey{NameWithOwner: "owner/myrepo", Number: 9}

	repoDir := filepath.Join(tmp, "Workspace", "myrepo")
	wt := filepath.Join(repoDir, "myrepo--bot-issue-9-cafebabe")
	require.NoError(t, os.MkdirAll(wt, 0o700))
	store.state[key.String()] = ThreadState{
		ThreadKey:    key,
		WorktreePath: wt,
		Status:       config.StatusBacklog,
		SessionID:    "stable-uuid",
	}

	mgr := NewWorktreeManager(store, tmp)
	_, err := mgr.GetOrCreate(context.Background(), key, config.StatusBacklog, 0)
	require.NoError(t, err)

	saved := store.state[key.String()]
	assert.Equal(t, "stable-uuid", saved.SessionID, "session_id must survive a cache-hit resolve")
}

func TestClaudeProjectsDir_FollowsClaudeConvention(t *testing.T) {
	got := ClaudeProjectsDir("/home/u", "/home/u/Workspace/repo/repo--bot-issue-1-abc")
	want := "/home/u/.claude/projects/-home-u-Workspace-repo-repo--bot-issue-1-abc"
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

// sanitize is the test-side approximation of wt's branch→worktree-suffix
// transformation. wt replaces '/' with '-' so `bot/issue-1-X` becomes
// `bot-issue-1-X`.
func sanitize(branch string) string {
	out := []byte(branch)
	for i, b := range out {
		if b == '/' {
			out[i] = '-'
		}
	}
	return string(out)
}
