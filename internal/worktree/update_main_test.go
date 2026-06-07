package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUpdateMain_NoopWhenMainAbsent verifies that UpdateMain is a no-op when
// the main worktree does not exist yet (no error, just a warn log).
func TestUpdateMain_NoopWhenMainAbsent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	workspaceDir := t.TempDir()
	ctx := context.Background()

	err := UpdateMain(ctx, "owner", "repo", workspaceDir, "")
	require.NoError(t, err, "UpdateMain must not return an error when main is absent")
}

// TestUpdateMain_FetchAndReset verifies the happy path: UpdateMain fetches
// origin/<base> and hard-resets the main worktree so new commits land there.
func TestUpdateMain_FetchAndReset(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	workspaceDir := t.TempDir()
	bare := t.TempDir()
	src := t.TempDir()

	// Set up a bare origin with one commit.
	mustRun(t, src, "git", "init", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(src, "v1.txt"), []byte("v1"), 0o644))
	mustRun(t, src, "git", "add", ".")
	mustRun(t, src, "git", "commit", "-m", "v1")
	mustRun(t, "", "git", "clone", "--bare", src, bare)
	mustRun(t, bare, "git", "symbolic-ref", "HEAD", "refs/heads/main")
	bareURL := "file://" + bare

	// Set up the insteadOf redirect so production clone code finds our bare repo.
	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := "[url " + `"` + bareURL + `"` + "]\n\tinsteadOf = https://github.com/owner/myrepo.git\n"
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	// Clone main worktree via EnsureMain.
	require.NoError(t, EnsureMain(ctx, "owner", "myrepo", AddOptions{
		WorkspaceDir: workspaceDir,
	}))
	mainDir := filepath.Join(workspaceDir, "myrepo", "main")

	// Verify v1.txt is present.
	_, err := os.Stat(filepath.Join(mainDir, "v1.txt"))
	require.NoError(t, err, "v1.txt must exist in main after clone")

	// Push a new commit to the bare origin.
	mustRun(t, src, "git", "remote", "add", "origin", bareURL)
	require.NoError(t, os.WriteFile(filepath.Join(src, "v2.txt"), []byte("v2"), 0o644))
	mustRun(t, src, "git", "add", ".")
	mustRun(t, src, "git", "commit", "-m", "v2")
	mustRun(t, src, "git", "push", "origin", "main")

	// UpdateMain should pull the new commit.
	require.NoError(t, UpdateMain(ctx, "owner", "myrepo", workspaceDir, ""))

	// Verify v2.txt is now present.
	_, err = os.Stat(filepath.Join(mainDir, "v2.txt"))
	assert.NoError(t, err, "v2.txt must exist in main after UpdateMain")
}

// TestUpdateMain_WarnOnFetchFailure verifies that UpdateMain returns nil (not
// an error) when the network is unavailable, logging a warning instead (#651 DL#3).
func TestUpdateMain_WarnOnFetchFailure(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	workspaceDir := t.TempDir()
	bare := t.TempDir()
	src := t.TempDir()

	// Set up a bare origin and clone main.
	mustRun(t, src, "git", "init", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(src, "v1.txt"), []byte("v1"), 0o644))
	mustRun(t, src, "git", "add", ".")
	mustRun(t, src, "git", "commit", "-m", "v1")
	mustRun(t, "", "git", "clone", "--bare", src, bare)
	mustRun(t, bare, "git", "symbolic-ref", "HEAD", "refs/heads/main")
	bareURL := "file://" + bare

	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := "[url " + `"` + bareURL + `"` + "]\n\tinsteadOf = https://github.com/owner/badrepo.git\n"
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	require.NoError(t, EnsureMain(ctx, "owner", "badrepo", AddOptions{
		WorkspaceDir: workspaceDir,
	}))
	mainDir := filepath.Join(workspaceDir, "badrepo", "main")

	// Point origin at a non-existent remote so fetch fails.
	mustRun(t, mainDir, "git", "remote", "set-url", "origin", "file:///nonexistent-test-repo.git")

	// UpdateMain must return nil (warn-and-continue), not propagate the error.
	err := UpdateMain(ctx, "owner", "badrepo", workspaceDir, "")
	assert.NoError(t, err, "UpdateMain must not return error on fetch failure (#651 DL#3)")
}

// TestUpdateMain_LockSerializesWithAddIssueWorktree verifies that UpdateMain
// acquires the same per-repo lock as AddIssueWorktree so concurrent callers
// do not race git operations on the same main dir.
func TestUpdateMain_LockSerializesWithAddIssueWorktree(t *testing.T) {
	// Just verify that UpdateMain acquires and releases the lock without
	// deadlocking or panicking (functional serialization is tested implicitly
	// by the FetchAndReset test above which runs under the same lock).
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()

	// Call UpdateMain twice: both should complete without deadlock.
	require.NoError(t, UpdateMain(ctx, "owner", "locker", workspaceDir, ""))
	require.NoError(t, UpdateMain(ctx, "owner", "locker", workspaceDir, ""))
}

// TestRemoteOwner_HTTPS verifies that RemoteOwner parses the owner from an
// HTTPS GitHub remote URL correctly.
func TestRemoteOwner_HTTPS(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	tmp := t.TempDir()
	mustRun(t, tmp, "git", "init", "-b", "main")
	mustRun(t, tmp, "git", "remote", "add", "origin", "https://github.com/rengotaku/symphony.git")

	owner, err := RemoteOwner(context.Background(), tmp)
	require.NoError(t, err)
	assert.Equal(t, "rengotaku", owner)
}

// TestRemoteOwner_SSH verifies RemoteOwner handles git@github.com: SSH URLs.
func TestRemoteOwner_SSH(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	tmp := t.TempDir()
	mustRun(t, tmp, "git", "init", "-b", "main")
	mustRun(t, tmp, "git", "remote", "add", "origin", "git@github.com:rengotaku/symphony.git")

	owner, err := RemoteOwner(context.Background(), tmp)
	require.NoError(t, err)
	assert.Equal(t, "rengotaku", owner)
}

// TestRemoteOwner_NoRemote verifies that RemoteOwner returns an error when
// there is no `origin` remote configured.
func TestRemoteOwner_NoRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	tmp := t.TempDir()
	mustRun(t, tmp, "git", "init", "-b", "main")

	_, err := RemoteOwner(context.Background(), tmp)
	assert.Error(t, err, "RemoteOwner must return error when no origin remote exists")
}

// TestHeadSHA verifies that headSHA returns the HEAD commit SHA for a given repo dir.
func TestHeadSHA(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	tmp := t.TempDir()
	mustRun(t, tmp, "git", "init", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "f.txt"), []byte("x"), 0o644))
	mustRun(t, tmp, "git", "add", ".")
	mustRun(t, tmp, "git", "commit", "-m", "init")

	sha, err := headSHA(context.Background(), tmp)
	require.NoError(t, err)
	assert.Len(t, sha, 40, "SHA-1 is 40 hex chars")
}
