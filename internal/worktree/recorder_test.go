package worktree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
	"symphony/internal/sysevent"
)

// setTestRecorder wires a fresh sysevent.Recorder backed by an in-memory
// metrics store and restores the package default (nil) on test cleanup.
func setTestRecorder(t *testing.T) *metrics.Store {
	t.Helper()
	store, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	SetEventRecorder(sysevent.NewRecorder(store))
	t.Cleanup(func() { SetEventRecorder(nil) })
	return store
}

func listOps(t *testing.T, store *metrics.Store) []string {
	t.Helper()
	rows, err := store.ListSysEvents(context.Background(), metrics.SysEventsFilter{Limit: 100})
	require.NoError(t, err)
	ops := make([]string, 0, len(rows))
	for i := range rows {
		ops = append(ops, rows[i].Op)
	}
	return ops
}

// TestSetEventRecorder_NilIsNoOp verifies the nil-recorder contract: Remove
// and archive operations must not panic when SetEventRecorder has not been
// called (or was reset to nil).
func TestSetEventRecorder_NilIsNoOp(t *testing.T) {
	SetEventRecorder(nil)
	t.Cleanup(func() { SetEventRecorder(nil) })

	// Remove on an empty path returns an error before touching the recorder.
	// Use a non-empty path so we hit the recording path, but git will fail.
	assert.NotPanics(t, func() {
		_ = Remove(context.Background(), t.TempDir())
	})
}

// TestRemove_RecordsWorktreeRemoveEvent verifies that Remove records a
// worktree.remove event regardless of whether the git command succeeds.
// The test uses a temp dir (no git repo) so git will fail, but the event
// must still be written.
func TestRemove_RecordsWorktreeRemoveEvent(t *testing.T) {
	store := setTestRecorder(t)
	ctx := context.Background()

	_ = Remove(ctx, t.TempDir()) // git will fail; we only care about event recording

	ops := listOps(t, store)
	assert.Contains(t, ops, "worktree.remove",
		"Remove must record worktree.remove event even on failure")
}

// TestRemove_RecordsTarget verifies that the target_number attr is populated
// for a worktree path that embeds an issue number.
func TestRemove_RecordsTarget(t *testing.T) {
	store := setTestRecorder(t)
	ctx := context.Background()

	// Construct a path that encodes issue 42 — git will fail but the event is still recorded.
	fakeWtPath := filepath.Join(t.TempDir(), "myrepo--feat-issue-42-deadbeef")
	require.NoError(t, os.MkdirAll(fakeWtPath, 0o755))

	_ = Remove(ctx, fakeWtPath)

	rows, err := store.ListSysEvents(ctx, metrics.SysEventsFilter{Limit: 10})
	require.NoError(t, err)
	var found bool
	for _, r := range rows {
		if r.Op == "worktree.remove" && r.TargetNumber != nil && *r.TargetNumber == 42 {
			found = true
		}
	}
	assert.True(t, found, "worktree.remove event must carry target_number=42 for issue-42 path")
}

// TestArchiveIssueWorktrees_RecordsArchiveEvent verifies that each rename in
// archiveIssueWorktrees produces a worktree.archive event.
func TestArchiveIssueWorktrees_RecordsArchiveEvent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	store := setTestRecorder(t)
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 559

	// Set up two clean worktrees to archive.
	for _, hash := range []string{"aabbccdd", "11223344"} {
		wtPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-%s", repo, issueNumber, hash))
		require.NoError(t, os.MkdirAll(wtPath, 0o755))
		mustRun(t, wtPath, "git", "init", "-b", "main")
		mustRun(t, wtPath, "git", "commit", "--allow-empty", "-m", "init")
	}

	_, err := ArchiveQAWorktrees(ctx, workspaceDir, repo, issueNumber)
	require.NoError(t, err)

	ops := listOps(t, store)
	count := 0
	for _, op := range ops {
		if op == "worktree.archive" {
			count++
		}
	}
	assert.GreaterOrEqual(t, count, 2,
		"archiveIssueWorktrees must record worktree.archive for each renamed worktree")
}

// TestEnsureMain_CloneFailure_RecordsMainRemovedEvent verifies that when
// ensureMainLocked removes a partial clone directory, a worktree.main_removed
// event is recorded.
func TestEnsureMain_CloneFailure_RecordsMainRemovedEvent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	store := setTestRecorder(t)
	workspaceDir := t.TempDir()

	// Route GitHub URL to a non-existent path so clone fails.
	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := "[url \"file:///nonexistent-repo-for-559-test.git\"]\n\tinsteadOf = https://github.com/owner/failing559.git\n"
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	ctx := context.Background()
	err := EnsureMain(ctx, "owner", "failing559", AddOptions{WorkspaceDir: workspaceDir})
	require.Error(t, err, "clone of nonexistent repo must fail")

	ops := listOps(t, store)
	assert.Contains(t, ops, "worktree.main_removed",
		"failed clone cleanup must record worktree.main_removed event")
}

// TestPrune_RecordsWorktreePruneEvent verifies that Prune records a
// worktree.prune event. We run Prune on a real git main dir so the command
// can succeed, and verify the event is present.
func TestPrune_RecordsWorktreePruneEvent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	store := setTestRecorder(t)
	workspaceDir := t.TempDir()
	bare := setupBareOrigin(t)

	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	ctx := context.Background()
	err := EnsureMain(ctx, "owner", "repo", AddOptions{WorkspaceDir: workspaceDir})
	require.NoError(t, err)

	mainDir := filepath.Join(workspaceDir, "repo", "main")
	err = Prune(ctx, mainDir, "add_failed")
	require.NoError(t, err)

	ops := listOps(t, store)
	assert.Contains(t, ops, "worktree.prune",
		"Prune must record worktree.prune event")
}
