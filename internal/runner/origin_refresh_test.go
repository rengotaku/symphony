package runner

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initBareRepo creates a bare repo at dir to act as a fake remote target
// the test can `git clone` from. Returns the bare repo path.
func initBareRepo(t *testing.T, dir string) string {
	t.Helper()
	if out, err := exec.Command("git", "init", "--bare", dir).CombinedOutput(); err != nil {
		t.Fatalf("init bare repo at %s: %v\n%s", dir, err, out)
	}
	return dir
}

// initMainWorktree creates a working repo at <root>/<repo>/main with the
// given origin URL pre-configured. Mirrors the host layout symphony expects.
func initMainWorktree(t *testing.T, root, repo, originURL string) string {
	t.Helper()
	mainDir := filepath.Join(root, repo, "main")
	if out, err := exec.Command("git", "init", mainDir).CombinedOutput(); err != nil {
		t.Fatalf("init repo at %s: %v\n%s", mainDir, err, out)
	}
	if out, err := exec.Command("git", "-C", mainDir, "remote", "add", "origin", originURL).CombinedOutput(); err != nil {
		t.Fatalf("add origin to %s: %v\n%s", mainDir, err, out)
	}
	return mainDir
}

func getOriginURL(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").CombinedOutput()
	if err != nil {
		t.Fatalf("get origin url: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRefreshMainOriginToken_HTTPSx_access_token(t *testing.T) {
	workspaceDir := t.TempDir()
	mainDir := initMainWorktree(t, workspaceDir, "myrepo",
		"https://x-access-token:OLD_TOKEN@github.com/owner/myrepo.git")

	if err := RefreshMainOriginToken(context.Background(), workspaceDir, "owner", "myrepo", "FRESH_TOKEN"); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	got := getOriginURL(t, mainDir)
	want := "https://x-access-token:FRESH_TOKEN@github.com/owner/myrepo.git"
	if got != want {
		t.Fatalf("origin url = %q, want %q", got, want)
	}
}

func TestRefreshMainOriginToken_HTTPSPlain(t *testing.T) {
	workspaceDir := t.TempDir()
	mainDir := initMainWorktree(t, workspaceDir, "myrepo",
		"https://github.com/owner/myrepo.git")

	if err := RefreshMainOriginToken(context.Background(), workspaceDir, "owner", "myrepo", "FRESH_TOKEN"); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	got := getOriginURL(t, mainDir)
	want := "https://x-access-token:FRESH_TOKEN@github.com/owner/myrepo.git"
	if got != want {
		t.Fatalf("origin url = %q, want %q (plain HTTPS should be stamped with token)", got, want)
	}
}

func TestRefreshMainOriginToken_SSHSkipped(t *testing.T) {
	workspaceDir := t.TempDir()
	originalURL := "git@github.com:owner/myrepo.git"
	mainDir := initMainWorktree(t, workspaceDir, "myrepo", originalURL)

	if err := RefreshMainOriginToken(context.Background(), workspaceDir, "owner", "myrepo", "FRESH_TOKEN"); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	got := getOriginURL(t, mainDir)
	if got != originalURL {
		t.Fatalf("SSH URL should be untouched, got %q, want %q", got, originalURL)
	}
}

func TestRefreshMainOriginToken_EmptyTokenNoOp(t *testing.T) {
	workspaceDir := t.TempDir()
	originalURL := "https://x-access-token:OLD_TOKEN@github.com/owner/myrepo.git"
	mainDir := initMainWorktree(t, workspaceDir, "myrepo", originalURL)

	if err := RefreshMainOriginToken(context.Background(), workspaceDir, "owner", "myrepo", ""); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	got := getOriginURL(t, mainDir)
	if got != originalURL {
		t.Fatalf("empty token should be no-op, got %q, want %q", got, originalURL)
	}
}

func TestRefreshMainOriginToken_MissingMainDir(t *testing.T) {
	workspaceDir := t.TempDir()
	// No <workspaceDir>/<repo>/main exists.

	err := RefreshMainOriginToken(context.Background(), workspaceDir, "owner", "nonexistent", "FRESH_TOKEN")
	if err == nil {
		t.Fatalf("expected error when main worktree is missing, got nil")
	}
	if !strings.Contains(err.Error(), "get origin url") {
		t.Fatalf("error should mention 'get origin url', got %v", err)
	}
}

func TestRefreshMainOriginToken_EmptyArgs(t *testing.T) {
	err := RefreshMainOriginToken(context.Background(), "", "owner", "repo", "TOKEN")
	if err == nil || !strings.Contains(err.Error(), "empty arg") {
		t.Fatalf("expected 'empty arg' error, got %v", err)
	}
}

// Use of the bare repo fixture is currently exercised only via the build to
// ensure `git init --bare` is available in the test env (avoids hard-failing
// later test additions in unfamiliar CI envs).
var _ = initBareRepo
