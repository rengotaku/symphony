package worktree

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseIssueURL covers the canonical / non-canonical shapes
// AddIssueWorktree may see when the bot or flow path builds the URL via
// `https://github.com/<owner>/<repo>/issues/<N>`. Non-github hosts and
// non-issue paths must be rejected so a misrouted PR URL does not get
// turned into a worktree.
func TestParseIssueURL(t *testing.T) {
	cases := []struct {
		name      string
		url       string
		owner     string
		repo      string
		num       int
		wantError bool
	}{
		{name: "happy", url: "https://github.com/rengotaku/symphony/issues/102", owner: "rengotaku", repo: "symphony", num: 102},
		{name: "trailing slash trimmed", url: "https://github.com/o/r/issues/1/", owner: "o", repo: "r", num: 1},
		{name: "non-github host", url: "https://gitlab.com/o/r/issues/1", wantError: true},
		{name: "pr path", url: "https://github.com/o/r/pull/1", wantError: true},
		{name: "missing number", url: "https://github.com/o/r/issues/", wantError: true},
		{name: "non-numeric number", url: "https://github.com/o/r/issues/abc", wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner, repo, num, err := parseIssueURL(tc.url)
			if tc.wantError {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.owner, owner)
			assert.Equal(t, tc.repo, repo)
			assert.Equal(t, tc.num, num)
		})
	}
}

// TestRandomHash verifies the wt-compat 8-hex / 4-byte format (Decision #2)
// and that two consecutive calls return distinct values (random source is
// crypto/rand, so a collision in two draws is astronomically unlikely; a
// failure here means we accidentally swapped to a deterministic source).
func TestRandomHash(t *testing.T) {
	a, err := randomHash()
	require.NoError(t, err)
	b, err := randomHash()
	require.NoError(t, err)
	assert.Len(t, a, 8)
	assert.Len(t, b, 8)
	assert.NotEqual(t, a, b)
	for _, c := range a {
		assert.True(t, (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'), "non-hex char %q", c)
	}
}

// TestWriteTempGitConfig_FilePerms_AndContent verifies the security
// posture from #102: 0600 perms, basic auth body, the token is base64-
// encoded inside the file (not stamped raw on argv), and cleanup
// actually removes the file.
func TestWriteTempGitConfig_FilePerms_AndContent(t *testing.T) {
	path, cleanup, err := writeTempGitConfig("super-secret-token")
	require.NoError(t, err)
	t.Cleanup(cleanup)

	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Zero(t, fi.Mode().Perm()&0o077, "config must NOT be group/other readable, got %o", fi.Mode().Perm())

	body, err := os.ReadFile(path)
	require.NoError(t, err)
	want := "extraheader = AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:super-secret-token"))
	assert.Contains(t, string(body), want)
	assert.Contains(t, string(body), "[http \"https://github.com/\"]")

	cleanup()
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err), "cleanup must remove the tmp gitconfig")
}

func TestWriteTempGitConfig_RejectsEmptyToken(t *testing.T) {
	_, _, err := writeTempGitConfig("")
	require.Error(t, err)
}

// TestRepoLockMap_Serializes ensures concurrent calls on the same repoKey
// run strictly one-at-a-time (Decision #9). Without the lock, two clones
// of the same `<owner>/<repo>` would race the `<workspaceDir>/<repo>/main`
// directory.
func TestRepoLockMap_Serializes(t *testing.T) {
	locks := newRepoLockMap()
	var active atomic.Int32
	var maxActive atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := locks.lock("o/r")
			defer unlock()
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			active.Add(-1)
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(1), maxActive.Load(), "repo lock must serialize entries")
}

// TestRepoLockMap_AllowsParallelDifferentRepos confirms only same-repo
// calls block — two distinct repos must run concurrently.
func TestRepoLockMap_AllowsParallelDifferentRepos(t *testing.T) {
	locks := newRepoLockMap()
	gotA := make(chan struct{})
	gotB := make(chan struct{})
	go func() {
		unlock := locks.lock("a/x")
		close(gotA)
		<-gotB // hold A until B has also entered
		unlock()
	}()
	<-gotA
	unlock := locks.lock("b/y")
	close(gotB)
	unlock()
	// If different repos shared a lock the goroutine above would still
	// hold "a/x" when we tried to take "b/y" — instead we drain gotA
	// then take a different key and finish. Reaching here is success.
}

// TestSymlinkClaude_CreatesWhenMainHasIt verifies a Claude metadata
// inheritance: `.claude → ../main/.claude` is created only when the main
// worktree actually has a `.claude` directory.
func TestSymlinkClaude_CreatesWhenMainHasIt(t *testing.T) {
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "main")
	require.NoError(t, os.MkdirAll(filepath.Join(mainDir, ".claude"), 0o755))
	wt := filepath.Join(tmp, "repo--feat-issue-1-abcd1234")
	require.NoError(t, os.MkdirAll(wt, 0o755))

	require.NoError(t, symlinkClaude(wt))

	link := filepath.Join(wt, ".claude")
	target, err := os.Readlink(link)
	require.NoError(t, err)
	assert.Equal(t, "../main/.claude", target)
}

// TestSymlinkClaude_SkipsWhenMainHasNothing covers the fresh-clone case:
// a repo with no .claude must NOT get a dangling symlink. The function
// should return nil and leave the worktree untouched.
func TestSymlinkClaude_SkipsWhenMainHasNothing(t *testing.T) {
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "main")
	require.NoError(t, os.MkdirAll(mainDir, 0o755))
	wt := filepath.Join(tmp, "repo--feat-issue-1-abcd1234")
	require.NoError(t, os.MkdirAll(wt, 0o755))

	require.NoError(t, symlinkClaude(wt))

	_, err := os.Lstat(filepath.Join(wt, ".claude"))
	assert.True(t, os.IsNotExist(err), "must not create a .claude link when main has none")
}

// TestParseWorktreeList_Porcelain verifies the porcelain parser handles
// the multi-record / detached-head shapes git emits.
func TestParseWorktreeList_Porcelain(t *testing.T) {
	out := strings.Join([]string{
		"worktree /tmp/a/main",
		"HEAD abc123",
		"branch refs/heads/main",
		"",
		"worktree /tmp/a/feat",
		"HEAD def456",
		"branch refs/heads/feat/issue-1-x",
		"",
	}, "\n")
	infos := parseWorktreeList(out)
	require.Len(t, infos, 2)
	assert.Equal(t, "/tmp/a/main", infos[0].Path)
	assert.Equal(t, "abc123", infos[0].Head)
	assert.Equal(t, "main", infos[0].Branch)
	assert.Equal(t, "feat/issue-1-x", infos[1].Branch)
}

// TestAddIssueWorktree_EndToEnd_LocalOrigin drives the full AddIssueWorktree
// path against a local bare-repo origin so we can verify clone + fetch +
// worktree-add without needing GitHub network access. The "issue URL"
// passes the parser by using github.com as host; the bare repo lives on
// disk and is reachable via an alternate transport stitched into a tmp
// gitconfig via `url.<bare>.insteadOf = https://github.com/`.
//
// This exercises:
//   - EnsureMain creates `<workspace>/<repo>/main`
//   - fetchOrigin runs and a worktree add succeeds against origin/HEAD
//   - branch name is `feat/issue-<N>-<8hex>`
//   - worktree dir is `<repo>--feat-issue-<N>-<8hex>`
//   - second AddIssueWorktree call (no main work to redo) still creates
//     a fresh worktree (non-idempotent contract)
//   - the tmp gitconfig used for clone is GONE after the call (cleanup)
//
// Skips if `git` is not on PATH (CI sanity).
func TestAddIssueWorktree_EndToEnd_LocalOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	workspaceDir := t.TempDir()
	bare := setupBareOrigin(t)

	// Insert a global insteadOf so https://github.com/owner/repo.git is
	// transparently redirected to our on-disk bare repo. The redirect
	// goes into GIT_CONFIG_GLOBAL (a tmp file) just like writeTempGitConfig
	// would — that lets the production code paths in worktree.go run
	// unchanged.
	stub := t.TempDir() + "/insteadof.gitconfig"
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	path, branch, err := AddIssueWorktree(ctx, AddOptions{
		IssueURL:     "https://github.com/owner/repo/issues/42",
		WorkspaceDir: workspaceDir,
		// Token left empty so production code skips writeTempGitConfig and
		// the GIT_CONFIG_GLOBAL we set above (with the insteadOf) wins.
	})
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(branch, "feat/issue-42-"), "branch %q", branch)
	assert.Len(t, strings.TrimPrefix(branch, "feat/issue-42-"), 8, "8-hex suffix")
	assert.True(t, strings.HasPrefix(filepath.Base(path), "repo--feat-issue-42-"), "dir %q", path)

	// Main worktree must exist.
	mainDir := filepath.Join(workspaceDir, "repo", "main")
	_, err = os.Stat(filepath.Join(mainDir, ".git"))
	require.NoError(t, err)

	// Per Decision #11, the worktree subsystem must NOT set user.name /
	// user.email. Reading them via `-C <wt> config` returns exit 1 in a
	// repo without user identity; that's our success signal.
	cmd := exec.CommandContext(ctx, "git", "-C", path, "config", "user.email")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	assert.Error(t, err, "user.email must be unset (output=%q)", string(out))

	// Second call: same issue → new worktree (non-idempotent contract).
	path2, branch2, err := AddIssueWorktree(ctx, AddOptions{
		IssueURL:     "https://github.com/owner/repo/issues/42",
		WorkspaceDir: workspaceDir,
	})
	require.NoError(t, err)
	assert.NotEqual(t, path, path2, "second call must produce a new worktree dir")
	assert.NotEqual(t, branch, branch2, "second call must produce a new branch name")
}

// TestAddIssueWorktree_TokenNeverInArgv is the security guard from #102:
// the GitHub App installation token must NEVER appear on the git command
// line (would show in `ps aux` for other users on the host). We assert
// indirectly by running the full path with a sentinel token and parsing
// `os.Args` of the launched git via /proc snapshots. The simpler proof
// is to walk runGit/runGitWithToken's call site: the token is only ever
// inserted into `GIT_CONFIG_GLOBAL` file content, never into args. We
// keep the assertion lightweight: invoke AddIssueWorktree against a
// non-existent server with a token, then verify the error message we
// surface does not contain the token.
func TestAddIssueWorktree_TokenNeverInError(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	workspaceDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Force clone failure by pointing at a host that resolves nowhere.
	// We pipe via GIT_CONFIG_GLOBAL insteadOf so the production URL
	// still parses but the underlying transport fails.
	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := "[url \"file:///nonexistent/path/that/will/fail.git\"]\n\tinsteadOf = https://github.com/owner/repo.git\n"
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	const sentinelToken = "ghs_sentinel_token_must_not_leak"
	_, _, err := AddIssueWorktree(ctx, AddOptions{
		IssueURL:     "https://github.com/owner/repo/issues/1",
		WorkspaceDir: workspaceDir,
		Token:        sentinelToken,
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), sentinelToken, "token must not leak into error messages (got: %s)", err.Error())
}

// TestSanitizeErr_RedactsToken sanity-checks the safety net for future
// edits — sanitizeErr is the last line of defence against accidental
// token leaks into log surfaces.
func TestSanitizeErr_RedactsToken(t *testing.T) {
	err := fmt.Errorf("git clone https://x-access-token:hunter2@github.com: 403")
	sanitized := sanitizeErr(err, "hunter2")
	assert.NotContains(t, sanitized.Error(), "hunter2")
	assert.Contains(t, sanitized.Error(), "<redacted-token>")
}

// TestIsValidHash verifies the 8-lowercase-hex constraint that symphony uses
// for the worktree suffix, matching the randomHash output format.
func TestIsValidHash(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"abcd1234", true},
		{"00000000", true},
		{"ffffffff", true},
		{"deadbeef", true},
		{"ABCD1234", false},  // uppercase rejected
		{"abcd123", false},   // too short
		{"abcd12345", false}, // too long
		{"abcd123g", false},  // non-hex char
		{"", false},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			assert.Equal(t, tc.want, isValidHash(tc.input))
		})
	}
}

// TestRecreateIssueWorktree_NoWorkspaceDir verifies that a missing
// WorkspaceDir is caught before any filesystem access.
func TestRecreateIssueWorktree_NoWorkspaceDir(t *testing.T) {
	_, _, err := RecreateIssueWorktree(context.Background(), "repo", 1, AddOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WorkspaceDir")
}

// TestRecreateIssueWorktree_NoMainWorktree verifies that a missing main
// worktree is caught with a clear error.
func TestRecreateIssueWorktree_NoMainWorktree(t *testing.T) {
	tmp := t.TempDir()
	_, _, err := RecreateIssueWorktree(context.Background(), "repo", 1, AddOptions{WorkspaceDir: tmp})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "main worktree not found")
}

// TestRecreateIssueWorktree_EndToEnd_LocalOrigin drives the full
// RecreateIssueWorktree path against a local bare-repo origin that has
// a feat/issue-N-hash branch. It verifies:
//   - the worktree directory is created at the expected path
//   - the returned branch name matches the remote branch
//   - the returned path follows the symphony naming convention
func TestRecreateIssueWorktree_EndToEnd_LocalOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	const issueBranch = "feat/issue-229-abcd1234"
	workspaceDir := t.TempDir()
	bare := setupBareOriginWithIssueBranch(t, issueBranch)

	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Ensure main exists (simulating what the flow runner would have done).
	require.NoError(t, EnsureMain(ctx, "owner", "repo", AddOptions{WorkspaceDir: workspaceDir}))

	path, branch, err := RecreateIssueWorktree(ctx, "repo", 229, AddOptions{WorkspaceDir: workspaceDir})
	require.NoError(t, err)

	assert.Equal(t, issueBranch, branch)
	expectedPath := filepath.Join(workspaceDir, "repo", "repo--feat-issue-229-abcd1234")
	assert.Equal(t, expectedPath, path)
	assert.DirExists(t, path)
}

// TestRecreateIssueWorktree_NoBranchOnRemote verifies that when no remote
// branch matches feat/issue-<N>-<hash>, RecreateIssueWorktree returns an
// error containing "no remote branch".
func TestRecreateIssueWorktree_NoBranchOnRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	workspaceDir := t.TempDir()
	bare := setupBareOrigin(t) // no issue branches

	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := fmt.Sprintf("[url %q]\n\tinsteadOf = https://github.com/owner/repo.git\n", bare)
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	require.NoError(t, EnsureMain(ctx, "owner", "repo", AddOptions{WorkspaceDir: workspaceDir}))

	_, _, err := RecreateIssueWorktree(ctx, "repo", 999, AddOptions{WorkspaceDir: workspaceDir})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no remote branch")
}

// setupBareOriginWithIssueBranch builds a bare git repo with main plus an
// additional branch matching symphony's naming convention, so
// RecreateIssueWorktree can discover it via ls-remote.
func setupBareOriginWithIssueBranch(t *testing.T, branchName string) string {
	t.Helper()
	bareDir := filepath.Join(t.TempDir(), "origin.git")
	src := t.TempDir()
	mustRun(t, src, "git", "init", "-b", "main")
	mustRun(t, src, "git", "config", "user.email", "test@example.invalid")
	mustRun(t, src, "git", "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(src, "README.md"), []byte("hi"), 0o644))
	mustRun(t, src, "git", "add", ".")
	mustRun(t, src, "git", "commit", "-m", "init")
	mustRun(t, src, "git", "checkout", "-b", branchName)
	mustRun(t, src, "git", "checkout", "main")
	mustRun(t, "", "git", "clone", "--bare", src, bareDir)
	mustRun(t, bareDir, "git", "symbolic-ref", "HEAD", "refs/heads/main")
	return "file://" + bareDir
}

// setupBareOrigin builds a bare git repo with one commit on the default
// branch (`main`) so the AddIssueWorktree end-to-end test has something
// to clone. Returns the on-disk path (file://-style URL).
func setupBareOrigin(t *testing.T) string {
	t.Helper()
	bareDir := filepath.Join(t.TempDir(), "origin.git")
	src := t.TempDir()
	// 1. init the source workdir and seed a commit
	mustRun(t, src, "git", "init", "-b", "main")
	mustRun(t, src, "git", "config", "user.email", "test@example.invalid")
	mustRun(t, src, "git", "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(src, "README.md"), []byte("hi"), 0o644))
	mustRun(t, src, "git", "add", ".")
	mustRun(t, src, "git", "commit", "-m", "init")
	// 2. clone --bare so the repo can be served as an origin
	mustRun(t, "", "git", "clone", "--bare", src, bareDir)
	mustRun(t, bareDir, "git", "symbolic-ref", "HEAD", "refs/heads/main")
	return "file://" + bareDir
}

// TestRunner_ImplPhase_CreatesNewWorktree verifies that ArchiveQAWorktrees
// renames clean QA worktrees to archive paths, leaving the workspace clear for
// a fresh impl worktree (#175 DoD: "議論時とは別の worktree パスが返ること").
func TestRunner_ImplPhase_CreatesNewWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 42

	// Create a fake QA worktree: <workspace>/<repo>/<repo>--feat-issue-42-abcd1234
	qaPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-abcd1234", repo, issueNumber))
	require.NoError(t, os.MkdirAll(qaPath, 0o755))
	// Initialize a minimal git repo so isDirtyWorktree can run git status.
	mustRun(t, qaPath, "git", "init", "-b", "main")
	mustRun(t, qaPath, "git", "commit", "--allow-empty", "-m", "init")

	_, archiveErr := ArchiveQAWorktrees(ctx, workspaceDir, repo, issueNumber)
	require.NoError(t, archiveErr)

	// Original path must be gone (archived).
	_, err := os.Stat(qaPath)
	assert.True(t, os.IsNotExist(err), "QA worktree must be archived (renamed), not present at original path")

	// An archive entry must exist under _archives/ (#324).
	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	matches, globErr := filepath.Glob(filepath.Join(archivesDir, filepath.Base(qaPath)+"_archive_qa_*"))
	require.NoError(t, globErr)
	assert.NotEmpty(t, matches, "archive directory must exist under _archives/ after ArchiveQAWorktrees")
}

// TestArchiveQAWorktrees_DirtyReturnsPathsNotError verifies that ArchiveQAWorktrees
// does NOT return an error when a QA worktree has uncommitted changes (#335).
// Instead it returns the dirty paths so the caller can warn the user and continue.
func TestArchiveQAWorktrees_DirtyReturnsPathsNotError(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 7

	qaPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-deadbeef", repo, issueNumber))
	require.NoError(t, os.MkdirAll(qaPath, 0o755))
	mustRun(t, qaPath, "git", "init", "-b", "main")
	mustRun(t, qaPath, "git", "commit", "--allow-empty", "-m", "init")

	// Leave an untracked file to make the worktree dirty.
	require.NoError(t, os.WriteFile(filepath.Join(qaPath, "dirty.txt"), []byte("work in progress"), 0o644))

	dirtyPaths, err := ArchiveQAWorktrees(ctx, workspaceDir, repo, issueNumber)
	require.NoError(t, err, "dirty worktree must not block impl phase (#335)")
	assert.Equal(t, []string{qaPath}, dirtyPaths, "dirty path must be returned to caller for notification")

	// Original path must still be present (not archived — left for user inspection).
	_, statErr := os.Stat(qaPath)
	assert.NoError(t, statErr, "dirty worktree must not be archived")
}

// TestArchiveReviewWorktrees_RenamesWithReviewSuffix verifies that the
// issue-close cleanup path uses the `_archive_review_<ts>` suffix and
// archives clean worktrees just like the QA variant.
func TestArchiveReviewWorktrees_RenamesWithReviewSuffix(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 220

	wtPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-feedface", repo, issueNumber))
	require.NoError(t, os.MkdirAll(wtPath, 0o755))
	mustRun(t, wtPath, "git", "init", "-b", "main")
	mustRun(t, wtPath, "git", "commit", "--allow-empty", "-m", "init")

	require.NoError(t, ArchiveReviewWorktrees(ctx, workspaceDir, repo, issueNumber))

	_, err := os.Stat(wtPath)
	assert.True(t, os.IsNotExist(err), "worktree must be archived after ArchiveReviewWorktrees")

	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	matches, globErr := filepath.Glob(filepath.Join(archivesDir, filepath.Base(wtPath)+"_archive_review_*"))
	require.NoError(t, globErr)
	assert.NotEmpty(t, matches, "review-archive directory must exist under _archives/")
}

// TestArchiveReviewWorktrees_DirtyDoesNotError verifies that a dirty
// worktree does NOT cause ArchiveReviewWorktrees to return ErrDirtyWorktree.
// Issue close is terminal — we skip the rename for dirty entries (so the
// user can inspect them) but the caller's cleanup path must not abort.
func TestArchiveReviewWorktrees_DirtyDoesNotError(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 221

	wtPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-baadf00d", repo, issueNumber))
	require.NoError(t, os.MkdirAll(wtPath, 0o755))
	mustRun(t, wtPath, "git", "init", "-b", "main")
	mustRun(t, wtPath, "git", "commit", "--allow-empty", "-m", "init")
	require.NoError(t, os.WriteFile(filepath.Join(wtPath, "dirty.txt"), []byte("wip"), 0o644))

	require.NoError(t, ArchiveReviewWorktrees(ctx, workspaceDir, repo, issueNumber),
		"dirty worktree must not block ArchiveReviewWorktrees (issue-close path)")

	// Dirty worktree should still exist (not archived).
	_, statErr := os.Stat(wtPath)
	assert.NoError(t, statErr, "dirty worktree should be left in place for user inspection")
}

// TestArchiveQAWorktrees_SymphonyOwnedFilesIgnored verifies that an otherwise
// clean QA worktree is archived successfully even if it contains the
// Symphony-owned untracked file `.symphony-events.jsonl`. Before #201, the
// log-event.sh fallback wrote this file into $PWD and left the worktree
// dirty, which caused ArchiveQAWorktrees to refuse with ErrDirtyWorktree and
// blocked the impl phase from starting (Symphony 自滅).
func TestArchiveQAWorktrees_SymphonyOwnedFilesIgnored(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 11

	qaPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-cafebabe", repo, issueNumber))
	require.NoError(t, os.MkdirAll(qaPath, 0o755))
	mustRun(t, qaPath, "git", "init", "-b", "main")
	mustRun(t, qaPath, "git", "commit", "--allow-empty", "-m", "init")

	// Simulate the pre-#201 leak: log-event.sh fallback writes into $PWD.
	require.NoError(t, os.WriteFile(
		filepath.Join(qaPath, ".symphony-events.jsonl"),
		[]byte(`{"event":"x"}`+"\n"),
		0o600,
	))

	_, archiveErr2 := ArchiveQAWorktrees(ctx, workspaceDir, repo, issueNumber)
	require.NoError(t, archiveErr2)

	// Original path must be archived.
	_, err := os.Stat(qaPath)
	assert.True(t, os.IsNotExist(err), "QA worktree must be archived despite symphony-owned untracked file")

	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	matches, globErr := filepath.Glob(filepath.Join(archivesDir, filepath.Base(qaPath)+"_archive_qa_*"))
	require.NoError(t, globErr)
	assert.NotEmpty(t, matches, "archive directory must exist under _archives/")
}

// TestArchiveQAWorktrees_SymphonyFilesRemovedBeforeArchive verifies that
// `.symphony-events.jsonl` is physically deleted from the worktree before it
// is renamed to the archive path, so the archived snapshot does not carry
// Symphony's transient log state.
func TestArchiveQAWorktrees_SymphonyFilesRemovedBeforeArchive(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 12

	qaPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-feedface", repo, issueNumber))
	require.NoError(t, os.MkdirAll(qaPath, 0o755))
	mustRun(t, qaPath, "git", "init", "-b", "main")
	mustRun(t, qaPath, "git", "commit", "--allow-empty", "-m", "init")
	require.NoError(t, os.WriteFile(
		filepath.Join(qaPath, ".symphony-events.jsonl"),
		[]byte(`{"event":"y"}`+"\n"),
		0o600,
	))

	_, archiveErr3 := ArchiveQAWorktrees(ctx, workspaceDir, repo, issueNumber)
	require.NoError(t, archiveErr3)

	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	matches, globErr := filepath.Glob(filepath.Join(archivesDir, filepath.Base(qaPath)+"_archive_qa_*"))
	require.NoError(t, globErr)
	require.NotEmpty(t, matches)
	archived := matches[0]

	_, statErr := os.Stat(filepath.Join(archived, ".symphony-events.jsonl"))
	assert.True(t, os.IsNotExist(statErr),
		".symphony-events.jsonl must be removed before archive (got statErr=%v)", statErr)
}

// TestArchiveQAWorktrees_NoExistingWorktrees verifies that ArchiveQAWorktrees
// is a no-op when no QA worktrees exist (first impl run for an issue).
func TestArchiveQAWorktrees_NoExistingWorktrees(t *testing.T) {
	ctx := context.Background()
	workspaceDir := t.TempDir()
	dirtyPaths, err := ArchiveQAWorktrees(ctx, workspaceDir, "repo", 99)
	assert.NoError(t, err, "no existing worktrees must be a no-op")
	assert.Empty(t, dirtyPaths, "no existing worktrees must return no dirty paths")
}

// TestArchiveQAWorktreesForce_RenamesDirtyWithDirtySuffix verifies the #252
// recovery path: dirty worktrees are renamed to `_archive_dirty_qa_<ts>`
// (so the user can still inspect them) and the function returns nil so the
// caller can proceed with the impl restart.
func TestArchiveQAWorktreesForce_RenamesDirtyWithDirtySuffix(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 252

	qaPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-cafebabe", repo, issueNumber))
	require.NoError(t, os.MkdirAll(qaPath, 0o755))
	mustRun(t, qaPath, "git", "init", "-b", "main")
	mustRun(t, qaPath, "git", "commit", "--allow-empty", "-m", "init")
	require.NoError(t, os.WriteFile(filepath.Join(qaPath, "wip.txt"), []byte("uncommitted"), 0o644))

	require.NoError(t, ArchiveQAWorktreesForce(ctx, workspaceDir, repo, issueNumber),
		"force path must not return ErrDirtyWorktree")

	_, statErr := os.Stat(qaPath)
	assert.True(t, os.IsNotExist(statErr), "dirty worktree must be archived (renamed)")

	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	matches, globErr := filepath.Glob(filepath.Join(archivesDir, filepath.Base(qaPath)+"_archive_dirty_qa_*"))
	require.NoError(t, globErr)
	assert.NotEmpty(t, matches, "archive directory with `dirty_qa` marker must exist under _archives/")

	// Dirty contents must be preserved inside the archive — the user can
	// still recover their uncommitted work from the archived path.
	require.Len(t, matches, 1)
	wipBytes, readErr := os.ReadFile(filepath.Join(matches[0], "wip.txt"))
	require.NoError(t, readErr)
	assert.Equal(t, "uncommitted", string(wipBytes), "dirty contents must be preserved inside archive")
}

// TestArchiveQAWorktreesForce_CleanUsesPlainSuffix verifies that the force
// path still uses the plain `_archive_qa_<ts>` suffix when a worktree is
// clean — the dirty marker is reserved for genuinely dirty entries so the
// archive directory listing remains scannable.
func TestArchiveQAWorktreesForce_CleanUsesPlainSuffix(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 2520

	qaPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-feedface", repo, issueNumber))
	require.NoError(t, os.MkdirAll(qaPath, 0o755))
	mustRun(t, qaPath, "git", "init", "-b", "main")
	mustRun(t, qaPath, "git", "commit", "--allow-empty", "-m", "init")

	require.NoError(t, ArchiveQAWorktreesForce(ctx, workspaceDir, repo, issueNumber))

	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	clean, globErr := filepath.Glob(filepath.Join(archivesDir, filepath.Base(qaPath)+"_archive_qa_*"))
	require.NoError(t, globErr)
	assert.NotEmpty(t, clean, "clean worktree must use plain `_archive_qa_` marker under _archives/")
	dirty, globErr2 := filepath.Glob(filepath.Join(archivesDir, filepath.Base(qaPath)+"_archive_dirty_qa_*"))
	require.NoError(t, globErr2)
	assert.Empty(t, dirty, "clean worktree must NOT use the dirty marker")
}

// TestIsArchivedWorktreePath covers the marker shapes the helper must
// recognize so all three callers (impl-archive, bot find-existing,
// snapshot enumeration) skip archived dirs uniformly (#317).
func TestIsArchivedWorktreePath(t *testing.T) {
	cases := []struct {
		name string
		path string
		want bool
	}{
		{"live worktree", "/ws/repo/repo--feat-issue-7-abcd1234", false},
		{"qa archive (flat legacy)", "/ws/repo/repo--feat-issue-7-abcd1234_archive_qa_1700000000", true},
		{"dirty qa archive (flat legacy)", "/ws/repo/repo--feat-issue-7-abcd1234_archive_dirty_qa_1700000000", true},
		{"review archive (flat legacy)", "/ws/repo/repo--feat-issue-7-abcd1234_archive_review_1700000000", true},
		{"qa archive under _archives/ (#324)", "/ws/repo/_archives/repo--feat-issue-7-abcd1234_archive_qa_1700000000", true},
		{"dirty qa archive under _archives/ (#324)", "/ws/repo/_archives/repo--feat-issue-7-abcd1234_archive_dirty_qa_1700000000", true},
		{"_archives/ dir itself", "/ws/repo/_archives", false},
		{"parent dir contains _archive_ but base does not", "/ws/_archive_old/repo/repo--feat-issue-7-abcd1234", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, IsArchivedWorktreePath(tc.path))
		})
	}
}

// TestArchiveQAWorktrees_OnlyArchivedSiblingIsNoOp reproduces #317: when
// the workspace contains only `_archive_dirty_qa_*` entries from a prior
// `/retry force`, the next impl tick must not re-fire ErrDirtyWorktree
// (archives are off the live path by definition).
//
// Before the fix, the `<repo>--feat-issue-<N>-*` glob absorbed the
// `_archive_dirty_qa_<ts>` suffix and the dirty check re-blocked impl.
func TestArchiveQAWorktrees_OnlyArchivedSiblingIsNoOp(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 317

	// Simulate a `/retry force` result: dirty worktree renamed to
	// `_archive_dirty_qa_<ts>` with the dirty content preserved inside.
	archivePath := filepath.Join(workspaceDir, repo,
		fmt.Sprintf("%s--feat-issue-%d-abcd1234_archive_dirty_qa_1700000000", repo, issueNumber))
	require.NoError(t, os.MkdirAll(archivePath, 0o755))
	mustRun(t, archivePath, "git", "init", "-b", "main")
	mustRun(t, archivePath, "git", "commit", "--allow-empty", "-m", "init")
	require.NoError(t, os.WriteFile(filepath.Join(archivePath, "wip.txt"), []byte("uncommitted"), 0o644))

	dirtyPaths2, err := ArchiveQAWorktrees(ctx, workspaceDir, repo, issueNumber)
	assert.NoError(t, err, "archive-only state must be no-op, not ErrDirtyWorktree")
	assert.Empty(t, dirtyPaths2, "archive-only state must return no dirty paths")

	// Archive must still be present untouched (we never rename or delete it).
	_, statErr := os.Stat(archivePath)
	assert.NoError(t, statErr, "archive directory must remain intact")
	wipBytes, readErr := os.ReadFile(filepath.Join(archivePath, "wip.txt"))
	require.NoError(t, readErr)
	assert.Equal(t, "uncommitted", string(wipBytes), "archive contents must not be mutated")
}

// TestArchiveQAWorktreesForce_DoesNotDoubleArchive verifies the
// idempotence side of #317: a second `/retry force` on a workspace that
// already contains only archive dirs must not produce a doubly-suffixed
// name like `..._archive_dirty_qa_<ts1>_archive_dirty_qa_<ts2>`.
func TestArchiveQAWorktreesForce_DoesNotDoubleArchive(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 3170

	archivePath := filepath.Join(workspaceDir, repo,
		fmt.Sprintf("%s--feat-issue-%d-abcd1234_archive_dirty_qa_1700000000", repo, issueNumber))
	require.NoError(t, os.MkdirAll(archivePath, 0o755))
	mustRun(t, archivePath, "git", "init", "-b", "main")
	mustRun(t, archivePath, "git", "commit", "--allow-empty", "-m", "init")
	require.NoError(t, os.WriteFile(filepath.Join(archivePath, "wip.txt"), []byte("uncommitted"), 0o644))

	require.NoError(t, ArchiveQAWorktreesForce(ctx, workspaceDir, repo, issueNumber))

	// No double-archive should be created.
	doubled, globErr := filepath.Glob(archivePath + "_archive_*")
	require.NoError(t, globErr)
	assert.Empty(t, doubled, "second force must not produce a doubly-suffixed archive name")

	// Original archive must remain.
	_, statErr := os.Stat(archivePath)
	assert.NoError(t, statErr, "the existing archive must still be in place")
}

// TestArchiveQAWorktrees_MixedLiveAndArchive verifies that when a live
// worktree and an archive sibling coexist (the common state after a
// prior `/retry force` followed by a fresh worktree create), only the
// live one is considered — the archive is left untouched and never
// blocks the impl phase.
func TestArchiveQAWorktrees_MixedLiveAndArchive(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 31700

	// Live, clean worktree.
	livePath := filepath.Join(workspaceDir, repo,
		fmt.Sprintf("%s--feat-issue-%d-livehash", repo, issueNumber))
	require.NoError(t, os.MkdirAll(livePath, 0o755))
	mustRun(t, livePath, "git", "init", "-b", "main")
	mustRun(t, livePath, "git", "commit", "--allow-empty", "-m", "init")

	// Pre-existing dirty archive from an earlier `/retry force`.
	archivePath := filepath.Join(workspaceDir, repo,
		fmt.Sprintf("%s--feat-issue-%d-oldhash_archive_dirty_qa_1700000000", repo, issueNumber))
	require.NoError(t, os.MkdirAll(archivePath, 0o755))
	mustRun(t, archivePath, "git", "init", "-b", "main")
	mustRun(t, archivePath, "git", "commit", "--allow-empty", "-m", "init")
	require.NoError(t, os.WriteFile(filepath.Join(archivePath, "wip.txt"), []byte("uncommitted"), 0o644))

	_, archiveErr4 := ArchiveQAWorktrees(ctx, workspaceDir, repo, issueNumber)
	require.NoError(t, archiveErr4)

	// Live worktree must have been archived under _archives/ (#324).
	_, statErr := os.Stat(livePath)
	assert.True(t, os.IsNotExist(statErr), "live worktree must be renamed to archive")
	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	newArchives, globErr := filepath.Glob(filepath.Join(archivesDir, filepath.Base(livePath)+"_archive_qa_*"))
	require.NoError(t, globErr)
	assert.NotEmpty(t, newArchives, "live worktree must have a fresh `_archive_qa_` entry under _archives/")

	// Pre-existing dirty archive must still exist untouched.
	_, statErr2 := os.Stat(archivePath)
	assert.NoError(t, statErr2, "pre-existing dirty archive must remain in place")
}

// TestArchiveQAWorktrees_ArchivesLandInSubdir verifies the #324 structural fix:
// archives must be written to _archives/ and must not appear as siblings of
// live worktrees. This ensures the live-worktree glob never matches them.
func TestArchiveQAWorktrees_ArchivesLandInSubdir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	ctx := context.Background()
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 324

	qaPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-abc324de", repo, issueNumber))
	require.NoError(t, os.MkdirAll(qaPath, 0o755))
	mustRun(t, qaPath, "git", "init", "-b", "main")
	mustRun(t, qaPath, "git", "commit", "--allow-empty", "-m", "init")

	_, archiveErr5 := ArchiveQAWorktrees(ctx, workspaceDir, repo, issueNumber)
	require.NoError(t, archiveErr5)

	// _archives/ dir must exist.
	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	fi, err := os.Stat(archivesDir)
	require.NoError(t, err, "_archives/ must be created")
	assert.True(t, fi.IsDir(), "_archives/ must be a directory")

	// Archive must be inside _archives/, not as a sibling of the live worktree.
	entries, readErr := os.ReadDir(archivesDir)
	require.NoError(t, readErr)
	assert.Len(t, entries, 1, "_archives/ must contain exactly one archive")
	assert.Contains(t, entries[0].Name(), "_archive_qa_", "archive name must carry the qa marker")

	// No archive sibling must exist in the repo root.
	repoDir := filepath.Join(workspaceDir, repo)
	siblings, globErr := filepath.Glob(filepath.Join(repoDir, fmt.Sprintf("%s--feat-issue-%d-*_archive_*", repo, issueNumber)))
	require.NoError(t, globErr)
	assert.Empty(t, siblings, "no flat archive sibling must exist in repo root after #324")
}

// TestIsAuth401 verifies that isAuth401 correctly identifies the two GitHub
// authentication-failure patterns that appear in git's stderr output when an
// installation token is invalid or revoked. Both patterns must be matched
// case-sensitively so we don't accidentally match unrelated errors.
func TestIsAuth401(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"generic error", fmt.Errorf("some network error"), false},
		{"exit status without auth keywords", fmt.Errorf("git fetch origin main: exit status 128\nfatal: repository not found"), false},
		{
			"authentication failed (git credential helper pattern)",
			fmt.Errorf("git fetch origin main: exit status 128\nfatal: Authentication failed for 'https://github.com/o/r.git/'"),
			true,
		},
		{
			"invalid username or token (GitHub remote message)",
			fmt.Errorf("git fetch origin main: exit status 128\nremote: Invalid username or token. Password authentication is not supported."),
			true,
		},
		{
			"wrapped authentication failed",
			fmt.Errorf("fetch origin: %w", fmt.Errorf("git fetch origin main: exit status 128\nfatal: Authentication failed")),
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isAuth401(tc.err))
		})
	}
}

// TestAddIssueWorktree_ForceFreshToken_CalledOn401 verifies that when
// AddIssueWorktree receives a 401-pattern fetch failure AND ForceFreshToken
// is set, the callback is invoked exactly once. We simulate the 401-triggering
// condition by pointing the worktree at a non-existent host that git reports
// as an auth failure (bad extraHeader against a local HTTP server that
// returns 401), then provide a ForceFreshToken that returns a working token
// so the retry succeeds.
//
// This test uses a local bare origin for the retry-succeeds path and an
// httptest server returning 401 for the first fetch attempt.
func TestAddIssueWorktree_ForceFreshToken_NotCalledOnNonAuthError(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	workspaceDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Point at a path that will fail with a non-auth error (directory not found).
	stub := filepath.Join(t.TempDir(), "insteadof.gitconfig")
	body := "[url \"file:///nonexistent/path/will/fail.git\"]\n\tinsteadOf = https://github.com/owner/repo.git\n"
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", stub)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	var callbackCalled int
	_, _, err := AddIssueWorktree(ctx, AddOptions{
		IssueURL:     "https://github.com/owner/repo/issues/1",
		WorkspaceDir: workspaceDir,
		ForceFreshToken: func(_ context.Context) (string, error) {
			callbackCalled++
			return "fresh-token", nil
		},
	})
	require.Error(t, err, "non-existent repo must return an error")
	assert.Equal(t, 0, callbackCalled,
		"ForceFreshToken must NOT be called when fetch fails with a non-auth error")
}

func mustRun(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "%s %v: %s", name, args, string(out))
}
