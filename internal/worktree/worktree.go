// Package worktree owns the on-disk worktree lifecycle for symphony's bot
// and flow paths (#98 Phase 1). It replaces the wt-binary call by an
// in-process implementation that drives `git` directly and injects the
// GitHub App installation token via `http.extraHeader` written to a tmp
// gitconfig file — the token is never embedded in the origin URL or
// passed on the command line (Decision #1).
//
// Public API (used by internal/bot and internal/runner):
//
//   - EnsureMain — clone main worktree at `<workspaceDir>/<repo>/main`
//     when absent; no-op when present.
//   - AddIssueWorktree — given an issue URL, ensure main exists, fetch
//     the base branch, run `git worktree add` for a new feat branch, and
//     symlink `.claude/` from main (Decision #3).
//   - List / Remove — porcelain-wrapped helpers for the future CLI /
//     web surfaces (#99 / #100).
//
// Token hygiene: extraHeader files are 0600 and removed via the returned
// cleanup func. Token strings never appear in argv, log output, or error
// messages — see writeTempGitConfig.
package worktree

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"symphony/internal/sysevent"
)

// AddOptions configures a single AddIssueWorktree call.
//
// IssueURL must look like https://github.com/<owner>/<repo>/issues/<N>.
// WorkspaceDir is the on-disk root that holds `<repo>/main` and
// `<repo>/<repo>--feat-issue-<N>-<hash>`. Token, when non-empty, is the
// GitHub App installation token used for clone / fetch; an empty Token
// means "trust the user's ambient git auth" (SSH origin, ~/.netrc, …).
//
// ForceFreshToken, when non-nil, is called once if fetchOrigin fails with a
// 401 authentication error (cached-but-revoked token scenario). The returned
// token is used for a single retry of the fetch. Callers that want the retry
// resilience should wire this to bot.InstallationTokenSource.ForceFreshInstallationToken.
type AddOptions struct {
	IssueURL        string
	WorkspaceDir    string
	Token           string
	ForceFreshToken func(ctx context.Context) (string, error)
}

// Info describes a single worktree as reported by
// `git worktree list --porcelain`.
type Info struct {
	Path   string
	Branch string
	Head   string
}

// Default repo locks — module-level so two AddIssueWorktree calls in the
// same process serialize per `<owner>/<repo>` (Decision #9).
var defaultLocks = newRepoLockMap()

// AddIssueWorktree creates a new worktree for the given issue under
// `<WorkspaceDir>/<repo>/<repo>--feat-issue-<N>-<hash>` and returns the
// absolute path and branch name. The implementation:
//
//  1. parses owner/repo/issue from IssueURL,
//  2. acquires a repo-scoped lock so concurrent calls for the same repo
//     do not race a clone or duplicate-worktree-add,
//  3. EnsureMain — clones `<WorkspaceDir>/<repo>/main` when absent,
//  4. generates an 8-hex random suffix (`crypto/rand` 4 bytes) for the
//     branch / worktree name,
//  5. fetches the base branch with the token injected via extraHeader,
//  6. `git worktree add -b feat/issue-<N>-<hash> <path> origin/<base>`,
//  7. symlinks `.claude → ../main/.claude` so the new worktree inherits
//     Claude Code project metadata without bind-mount hacks.
//
// Token-bearing operations write a 0600 gitconfig with the extraHeader
// and run git under `GIT_CONFIG_GLOBAL=<tmp>`; the file is removed before
// the function returns. `git remote set-url` is never called, so the
// `origin` URL stays as the plain HTTPS the clone was made with.
func AddIssueWorktree(ctx context.Context, opts AddOptions) (worktreePath, branch string, err error) {
	owner, repo, issueNum, err := parseIssueURL(opts.IssueURL)
	if err != nil {
		return "", "", fmt.Errorf("parse issue url: %w", err)
	}
	if opts.WorkspaceDir == "" {
		return "", "", errors.New("worktree: WorkspaceDir is required")
	}

	unlock := defaultLocks.lock(owner + "/" + repo)
	defer unlock()

	if err := ensureMainLocked(ctx, owner, repo, opts.WorkspaceDir, opts.Token); err != nil {
		return "", "", err
	}

	mainDir := filepath.Join(opts.WorkspaceDir, repo, "main")
	base, err := defaultBranch(ctx, mainDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve default branch: %w", err)
	}

	fetchErr := fetchOrigin(ctx, mainDir, base, opts.Token)
	if fetchErr != nil && isAuth401(fetchErr) && opts.ForceFreshToken != nil {
		slog.WarnContext(ctx, "worktree fetch 401, refreshing token",
			"event", "worktree.fetch_retry")
		if fresh, mErr := opts.ForceFreshToken(ctx); mErr == nil {
			fetchErr = fetchOrigin(ctx, mainDir, base, fresh)
		}
	}
	if fetchErr != nil {
		return "", "", fmt.Errorf("fetch origin: %w", fetchErr)
	}

	hash, err := randomHash()
	if err != nil {
		return "", "", fmt.Errorf("hash: %w", err)
	}
	branch = fmt.Sprintf("feat/issue-%d-%s", issueNum, hash)
	worktreePath = filepath.Join(opts.WorkspaceDir, repo,
		fmt.Sprintf("%s--feat-issue-%d-%s", repo, issueNum, hash))

	if err := runGit(ctx, mainDir, nil, "worktree", "add", "-b", branch, worktreePath, "origin/"+base); err != nil {
		return "", "", fmt.Errorf("worktree add: %w", err)
	}

	if err := symlinkClaude(worktreePath); err != nil {
		return "", "", fmt.Errorf("symlink .claude: %w", err)
	}

	return worktreePath, branch, nil
}

// EnsureMain ensures `<WorkspaceDir>/<repo>/main` exists. It is exported
// for tests and future CLI surfaces (#99); callers that already hold the
// repo lock should call ensureMainLocked instead. owner/repo are derived
// from IssueURL — the dummy issue number `0` is fine because EnsureMain
// does not allocate a worktree.
func EnsureMain(ctx context.Context, owner, repo string, opts AddOptions) error {
	if owner == "" || repo == "" {
		return errors.New("worktree: owner / repo required")
	}
	if opts.WorkspaceDir == "" {
		return errors.New("worktree: WorkspaceDir is required")
	}
	unlock := defaultLocks.lock(owner + "/" + repo)
	defer unlock()
	return ensureMainLocked(ctx, owner, repo, opts.WorkspaceDir, opts.Token)
}

// ensureMainLocked is the lock-already-held inner version of EnsureMain.
// On clone failure it removes the partially-populated main dir so a retry
// does not see an unusable `<workspaceDir>/<repo>/main` (Decision #8).
func ensureMainLocked(ctx context.Context, owner, repo, workspaceDir, token string) error {
	mainDir := filepath.Join(workspaceDir, repo, "main")
	if isGitDir(mainDir) {
		return nil
	}
	parent := filepath.Dir(mainDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", parent, err)
	}

	cloneURL := fmt.Sprintf("https://github.com/%s/%s.git", owner, repo)
	if err := runGitWithToken(ctx, "", token, "clone", cloneURL, mainDir); err != nil {
		sanitized := sanitizeErr(err, token)
		end := globalRec.Start(ctx, "worktree.main_removed", sysevent.ScopeDaemon,
			owner+"/"+repo, nil, map[string]any{"main_dir": mainDir})
		_ = os.RemoveAll(mainDir)
		end(sanitized)
		return fmt.Errorf("clone %s/%s: %w", owner, repo, sanitized)
	}
	return nil
}

// List wraps `git worktree list --porcelain` for repoDir.
func List(ctx context.Context, repoDir string) ([]Info, error) {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "worktree", "list", "--porcelain")
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("worktree list: %w\n%s", err, buf.String())
	}
	return parseWorktreeList(buf.String()), nil
}

// Remove invokes `git worktree remove --force <path>` from within the
// worktree. The --force flag is required because callers may want to
// drop a worktree with uncommitted local edits (#100 scope).
func Remove(ctx context.Context, path string) error {
	if path == "" {
		return errors.New("worktree: Remove requires path")
	}
	tn := sysevent.ParseTargetNumber(path)
	end := globalRec.Start(ctx, "worktree.remove", sysevent.ScopeDaemon, "", tn,
		map[string]any{"path": path})
	err := runGit(ctx, path, nil, "worktree", "remove", "--force", path)
	end(err)
	return err
}

// Prune runs `git worktree prune` on repoDir and records a worktree.prune
// event. Before and after the prune, List is called to compute the set of
// removed worktree entries (best-effort: if listing fails, removed_paths is
// nil and the event still fires). trigger describes why the prune was initiated
// (e.g. "add_failed").
func Prune(ctx context.Context, repoDir, trigger string) error {
	before, _ := List(ctx, repoDir)
	err := runGit(ctx, repoDir, nil, "worktree", "prune")

	var removedPaths []string
	if after, afterErr := List(ctx, repoDir); afterErr == nil {
		afterSet := make(map[string]struct{}, len(after))
		for _, w := range after {
			afterSet[w.Path] = struct{}{}
		}
		for _, w := range before {
			if _, found := afterSet[w.Path]; !found {
				removedPaths = append(removedPaths, w.Path)
			}
		}
	}

	end := globalRec.Start(ctx, "worktree.prune", sysevent.ScopeDaemon, "",
		nil, map[string]any{"trigger": trigger, "removed_paths": removedPaths})
	end(err)
	return err
}

// UpdateMain brings the shared main worktree up to date with origin/<base>.
// It runs `git fetch origin <base>` followed by `git reset --hard
// origin/<base>`. On any failure it logs a warning and returns nil
// (warn-and-continue policy, #651 DL#3). Token hygiene matches EnsureMain:
// the token is injected via a 0600 tmp gitconfig and never embedded in the
// origin URL or argv. If main does not exist yet the function is a no-op.
func UpdateMain(ctx context.Context, owner, repo, workspaceDir, token string) error {
	mainDir := filepath.Join(workspaceDir, repo, "main")
	if !isGitDir(mainDir) {
		slog.WarnContext(ctx, "worktree: UpdateMain: main not found, skipping",
			"event", "worktree.main_update_skipped",
			"repo", repo, "dir", mainDir)
		return nil
	}

	unlock := defaultLocks.lock(owner + "/" + repo)
	defer unlock()

	base, err := defaultBranch(ctx, mainDir)
	if err != nil {
		slog.WarnContext(ctx, "worktree: UpdateMain: resolve default branch failed",
			"event", "worktree.main_update_warn",
			"repo", repo, "error", err)
		return nil
	}

	if fetchErr := fetchOrigin(ctx, mainDir, base, token); fetchErr != nil {
		slog.WarnContext(ctx, "worktree: UpdateMain: fetch failed",
			"event", "worktree.main_update_warn",
			"repo", repo, "base", base, "error", fetchErr)
		return nil
	}

	if resetErr := runGit(ctx, mainDir, nil, "reset", "--hard", "origin/"+base); resetErr != nil {
		slog.WarnContext(ctx, "worktree: UpdateMain: reset failed",
			"event", "worktree.main_update_warn",
			"repo", repo, "base", base, "error", resetErr)
		return nil
	}

	sha, _ := headSHA(ctx, mainDir)
	slog.InfoContext(ctx, "main updated to "+sha,
		"event", "worktree.main_updated",
		"repo", repo, "sha", sha)
	return nil
}

// headSHA returns the current HEAD commit hash of the git repo at dir.
func headSHA(ctx context.Context, dir string) (string, error) {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD")
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(buf.String()), nil
}

// RemoteOwner returns the GitHub owner (first path segment after the host)
// by reading the `origin` remote URL from mainDir. Returns an error if the
// remote cannot be resolved or does not look like a GitHub HTTPS/SSH URL.
// Used by the daemon's main-worktree updater to derive the owner for the
// repo-level lock without an additional database lookup.
func RemoteOwner(ctx context.Context, mainDir string) (string, error) {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", mainDir, "remote", "get-url", "origin")
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("get remote origin url: %w", err)
	}
	raw := strings.TrimSpace(buf.String())
	// https://github.com/<owner>/<repo>.git
	if after, ok := strings.CutPrefix(raw, "https://github.com/"); ok {
		owner, _, _ := strings.Cut(after, "/")
		if owner != "" {
			return owner, nil
		}
	}
	// git@github.com:<owner>/<repo>.git
	if after, ok := strings.CutPrefix(raw, "git@github.com:"); ok {
		owner, _, _ := strings.Cut(after, "/")
		if owner != "" {
			return owner, nil
		}
	}
	return "", fmt.Errorf("worktree: cannot parse GitHub owner from remote URL: %s", raw)
}

// Fetch runs `git fetch origin <branch>` from repoDir with the
// installation token injected via extraHeader so callers (bot
// /codereset, ad-hoc tooling) do not have to know about the tmp
// gitconfig dance. An empty token degrades to ambient git auth (SSH
// origin / ~/.netrc).
func Fetch(ctx context.Context, repoDir, branch, token string) error {
	if repoDir == "" || branch == "" {
		return fmt.Errorf("worktree.Fetch: repoDir and branch are required")
	}
	return runGitWithToken(ctx, repoDir, token, "fetch", "origin", branch)
}

// fetchOrigin runs `git fetch origin <branch>` from mainDir with the
// installation token injected via extraHeader.
func fetchOrigin(ctx context.Context, mainDir, branch, token string) error {
	return runGitWithToken(ctx, mainDir, token, "fetch", "origin", branch)
}

// isAuth401 reports whether err is a git authentication failure caused by an
// invalid or revoked token. It matches the two patterns GitHub surfaces in
// the stderr of a failed `git fetch`:
//
//   - "Authentication failed" — git's credential helper output when HTTPS
//     Basic auth is rejected.
//   - "Invalid username or token" — GitHub's remote-side message for an
//     unrecognised or server-side-revoked access token.
func isAuth401(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Authentication failed") ||
		strings.Contains(msg, "Invalid username or token")
}

// defaultBranch returns the short name of `refs/remotes/origin/HEAD`,
// falling back to `main` if `git symbolic-ref` fails (fresh clones can
// have HEAD unset for a moment after worktree add).
func defaultBranch(ctx context.Context, mainDir string) (string, error) {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", mainDir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		// Either the ref does not exist yet (fresh init) or origin has no
		// HEAD pointer. Default to `main` — the issue URL convention
		// targets GitHub which uses `main` for all current symphony repos.
		return "main", nil
	}
	out := strings.TrimSpace(buf.String())
	// `symbolic-ref` returns `origin/main` — strip the remote prefix.
	if idx := strings.IndexByte(out, '/'); idx > 0 {
		return out[idx+1:], nil
	}
	return out, nil
}

// runGit invokes `git` with the given args and optional env additions.
// When dir is non-empty it is passed via `-C <dir>` so the caller does
// not have to set cmd.Dir explicitly.
func runGit(ctx context.Context, dir string, extraEnv []string, args ...string) error {
	full := args
	if dir != "" {
		full = append([]string{"-C", dir}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", full...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, buf.String())
	}
	return nil
}

// runGitWithToken wraps runGit so the tmp gitconfig carrying the
// extraHeader is removed immediately after the git command returns.
// Empty token degrades to runGit (ambient credentials).
func runGitWithToken(ctx context.Context, dir, token string, args ...string) error {
	if token == "" {
		return runGit(ctx, dir, nil, args...)
	}
	cfgPath, cleanup, err := writeTempGitConfig(token)
	if err != nil {
		return fmt.Errorf("prepare credentials: %w", err)
	}
	defer cleanup()
	env := []string{
		"GIT_CONFIG_GLOBAL=" + cfgPath,
		// Disable /etc/gitconfig so a host-level extraheader can not
		// override ours with a different token.
		"GIT_CONFIG_SYSTEM=/dev/null",
	}
	return runGit(ctx, dir, env, args...)
}

// symlinkClaude creates `<worktreePath>/.claude → ../main/.claude` so
// memory_paths under .claude/ resolve to the canonical main copy. The
// link is created only when the target exists in main; otherwise the
// new worktree omits .claude entirely (consistent with a fresh clone
// that has not yet had .claude populated).
func symlinkClaude(worktreePath string) error {
	link := filepath.Join(worktreePath, ".claude")
	if _, err := os.Lstat(link); err == nil {
		// Already exists — leave it alone (the user may have replaced
		// the link manually).
		return nil
	}
	target := "../main/.claude"
	// Verify the target actually exists in main before creating a
	// dangling symlink. `os.Symlink` does not check the destination.
	absTarget := filepath.Join(filepath.Dir(worktreePath), "main", ".claude")
	if _, err := os.Stat(absTarget); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat main .claude: %w", err)
	}
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("symlink: %w", err)
	}
	return nil
}

// parseIssueURL extracts owner / repo / issue number from a canonical
// GitHub issue URL: https://github.com/<owner>/<repo>/issues/<N>.
// PR URLs and ssh/git URLs are rejected — the bot wiring only ever
// produces issue URLs.
func parseIssueURL(raw string) (owner, repo string, issueNumber int, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", 0, err
	}
	if u.Host != "github.com" {
		return "", "", 0, fmt.Errorf("not a github.com URL: %s", raw)
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "issues" {
		return "", "", 0, fmt.Errorf("expected /<owner>/<repo>/issues/<N>, got %s", u.Path)
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil {
		return "", "", 0, fmt.Errorf("issue number not numeric: %s", parts[3])
	}
	return parts[0], parts[1], n, nil
}

// randomHash returns 4 bytes hex-encoded (8 chars), matching the wt
// `feat/issue-N-<hash>` convention (Decision #2).
func randomHash() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// isGitDir returns true when path points at a working tree controlled by
// git. We check the `.git` entry (file or directory — worktrees use a
// pointer file) so a half-cleaned `mkdir -p` does not look like a valid
// main.
func isGitDir(path string) bool {
	dotGit := filepath.Join(path, ".git")
	_, err := os.Lstat(dotGit)
	return err == nil
}

// parseWorktreeList turns `git worktree list --porcelain` output into a
// slice of Info. The format is record-per-blank-line with leading
// `worktree`, `HEAD`, `branch` lines (see git-worktree(1)).
func parseWorktreeList(out string) []Info {
	var infos []Info
	cur := Info{}
	flush := func() {
		if cur.Path != "" {
			infos = append(infos, cur)
		}
		cur = Info{}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			cur.Path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		}
	}
	flush()
	return infos
}

// isValidHash returns true when s is exactly 8 lowercase hexadecimal chars,
// matching the crypto/rand 4-byte output of randomHash.
func isValidHash(s string) bool {
	if len(s) != 8 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// findRemoteBranchByPrefix queries `git ls-remote origin` for the first
// remote branch whose short name begins with prefix. Returns the short
// branch name (e.g. "feat/issue-229-abcd1234") or an error if none is
// found. The token, when non-empty, is injected via writeTempGitConfig so
// it never appears on the command line.
func findRemoteBranchByPrefix(ctx context.Context, mainDir, prefix, token string) (string, error) {
	refPattern := "refs/heads/" + prefix + "*"

	var buf bytes.Buffer
	var cmd *exec.Cmd
	if token != "" {
		cfgPath, cleanup, cfgErr := writeTempGitConfig(token)
		if cfgErr != nil {
			return "", fmt.Errorf("prepare credentials: %w", cfgErr)
		}
		defer cleanup()
		cmd = exec.CommandContext(ctx, "git", "-C", mainDir, "ls-remote", "origin", refPattern)
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+cfgPath,
			"GIT_CONFIG_SYSTEM=/dev/null",
		)
	} else {
		cmd = exec.CommandContext(ctx, "git", "-C", mainDir, "ls-remote", "origin", refPattern)
	}
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ls-remote %s: %w\n%s", refPattern, err, buf.String())
	}

	// Output format: "<sha>\trefs/heads/<branch>\n"
	for _, line := range strings.Split(buf.String(), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			continue
		}
		ref := strings.TrimSpace(parts[1])
		branch := strings.TrimPrefix(ref, "refs/heads/")
		if branch != ref && strings.HasPrefix(branch, prefix) {
			return branch, nil
		}
	}
	return "", fmt.Errorf("no remote branch matching %q found", prefix+"*")
}

// RecreateIssueWorktree restores a missing worktree for issueNumber by
// locating the first remote branch matching `feat/issue-<N>-<hash>` via
// git ls-remote and running `git worktree add`. Called by the bot's In
// Review path when the local worktree directory was externally deleted.
//
// Requires that `<WorkspaceDir>/<repo>/main` already exists. Returns an
// error when main is absent, no remote branch with the symphony naming
// convention is found, the hash portion is not 8 lowercase hex chars, or
// the worktree add fails.
func RecreateIssueWorktree(ctx context.Context, repo string, issueNumber int, opts AddOptions) (worktreePath, branch string, err error) {
	if opts.WorkspaceDir == "" {
		return "", "", errors.New("worktree: WorkspaceDir is required")
	}
	mainDir := filepath.Join(opts.WorkspaceDir, repo, "main")
	if !isGitDir(mainDir) {
		return "", "", fmt.Errorf("main worktree not found at %s", mainDir)
	}

	prefix := fmt.Sprintf("feat/issue-%d-", issueNumber)
	branch, err = findRemoteBranchByPrefix(ctx, mainDir, prefix, opts.Token)
	if err != nil {
		return "", "", err
	}

	hash := strings.TrimPrefix(branch, prefix)
	if !isValidHash(hash) {
		return "", "", fmt.Errorf("remote branch %q has non-symphony hash %q (expected 8 lowercase hex chars)", branch, hash)
	}

	if err := fetchOrigin(ctx, mainDir, branch, opts.Token); err != nil {
		return "", "", fmt.Errorf("fetch %s: %w", branch, err)
	}

	worktreePath = filepath.Join(opts.WorkspaceDir, repo,
		fmt.Sprintf("%s--feat-issue-%d-%s", repo, issueNumber, hash))

	// `git worktree add <path> <branch>` with DWIM: if the local branch
	// already exists it is checked out; if only origin/<branch> exists git
	// auto-creates a local tracking branch.
	if err := runGit(ctx, mainDir, nil, "worktree", "add", worktreePath, branch); err != nil {
		return "", "", fmt.Errorf("worktree add: %w", err)
	}

	if err := symlinkClaude(worktreePath); err != nil {
		return "", "", fmt.Errorf("symlink .claude: %w", err)
	}

	return worktreePath, branch, nil
}

// ErrDirtyWorktree is returned by ArchiveQAWorktrees when a QA worktree
// contains uncommitted changes or untracked files. The impl run is refused
// until the user cleans up the working tree.
var ErrDirtyWorktree = errors.New("worktree has uncommitted changes")

// symphonyOwnedUntracked is the set of relative-to-worktree paths that
// Symphony itself can leak into a worktree. ArchiveQAWorktrees treats them
// as if they were absent (whitelisted) and auto-removes them before
// renaming the worktree to its archive path so the next impl tick is not
// blocked by a Symphony-owned file (#201).
//
// Scope is intentionally narrow: only `.symphony-events.jsonl` is
// confirmed today (the fallback target of log-event.sh when
// SYMPHONY_EVENT_LOG is unset). Widen on a per-file basis as new leaks are
// observed — a broader pattern (e.g. `^\.symphony-`) risks silently
// ignoring a legitimate user-owned untracked file.
var symphonyOwnedUntracked = map[string]struct{}{
	".symphony-events.jsonl": {},
}

// ArchiveQAWorktrees locates all existing worktrees for the given issue
// (pattern <workspaceDir>/<repo>/<repo>--feat-issue-<N>-*), checks each for
// uncommitted changes, and renames clean ones to
// <workspaceDir>/<repo>/_archives/<basename>_archive_qa_<unix-ts> (#324).
//
// Called before AddIssueWorktree in the impl phase (#175) to ensure the impl
// worktree starts from a clean state without Q&A residue.
//
// Dirty worktrees are left in place and their paths are returned as the first
// return value so the caller can warn the user and continue (#335). The
// AddIssueWorktree call that follows always uses a fresh hash-based path, so
// the dirty QA worktree does not affect the impl run. Returns nil error when
// no existing worktrees are found (first impl run) or when all clean ones
// have been archived.
//
// #201: Symphony-owned untracked files (see symphonyOwnedUntracked) are
// auto-removed before the archive rename so a stale `.symphony-events.jsonl`
// left over from an earlier claude spawn path does not trip the dirty check.
// User-owned untracked files are still reported as dirty (returned in the
// first return value) but no longer block the impl phase.
func ArchiveQAWorktrees(ctx context.Context, workspaceDir, repo string, issueNumber int) ([]string, error) {
	return archiveIssueWorktrees(ctx, workspaceDir, repo, issueNumber, "qa", dirtyPolicyWarn)
}

// ArchiveReviewWorktrees mirrors ArchiveQAWorktrees but uses the
// `_archive_review_<unix-ts>` suffix and is intended for the issue-close
// cleanup path (#220): when an issue is closed every worktree matching
// `<repo>--feat-issue-<N>-*` is archived so the next mention starts from a
// clean slate.
//
// Unlike the QA variant, this does NOT return ErrDirtyWorktree on dirty
// worktrees. Issue close is a terminal event for that issue's flow, so
// leaving a dirty worktree behind for the user to inspect (rather than
// blocking close handling) is the right trade-off — dirty worktrees are
// simply skipped with a warn log. The caller can investigate the
// `_archive_dirty_review_<ts>` rename later if they want.
func ArchiveReviewWorktrees(ctx context.Context, workspaceDir, repo string, issueNumber int) error {
	_, err := archiveIssueWorktrees(ctx, workspaceDir, repo, issueNumber, "review", dirtyPolicySkip)
	return err
}

// ArchiveQAWorktreesForce is the recovery path for #252: when a previous
// impl run aborted with ErrDirtyWorktree, the user can ask the bot to
// archive every matching worktree (clean *and* dirty) and proceed with a
// fresh impl run. Clean worktrees follow the usual `_archive_qa_<ts>`
// naming; dirty ones are renamed to `_archive_dirty_qa_<ts>` so the user
// can still inspect what was left behind. Nothing is deleted.
func ArchiveQAWorktreesForce(ctx context.Context, workspaceDir, repo string, issueNumber int) error {
	_, err := archiveIssueWorktrees(ctx, workspaceDir, repo, issueNumber, "qa", dirtyPolicyArchive)
	return err
}

// dirtyPolicy describes how archiveIssueWorktrees should handle a dirty
// worktree (uncommitted changes + non-whitelisted untracked files).
type dirtyPolicy int

const (
	// dirtyPolicyBlock returns ErrDirtyWorktree so the caller aborts.
	// Retained for defensive use (e.g. bot/retry_dispatch.go guard), but
	// no longer used by ArchiveQAWorktrees (#335).
	dirtyPolicyBlock dirtyPolicy = iota
	// dirtyPolicySkip leaves the dirty worktree in place and continues
	// archiving the clean siblings. Used by ArchiveReviewWorktrees so
	// issue-close cleanup never errors on a user-modified worktree.
	dirtyPolicySkip
	// dirtyPolicyArchive renames the dirty worktree to
	// `_archive_dirty_<suffix>_<ts>` and continues. Used by the
	// `/retry force` recovery path (#252) so the user can clear the
	// blockage from GitHub without losing the dirty contents.
	dirtyPolicyArchive
	// dirtyPolicyWarn leaves the dirty worktree in place (like
	// dirtyPolicySkip) but also collects the dirty paths and returns them
	// to the caller so it can notify the user. Used by ArchiveQAWorktrees
	// (#335): dirty QA worktrees no longer abort the impl phase; the
	// runner receives the list and posts an informational comment.
	dirtyPolicyWarn
)

// IsArchivedWorktreePath reports whether path's base name carries an
// archive marker (`_archive_qa_`, `_archive_dirty_qa_`, `_archive_review_`,
// etc.) and should therefore be excluded from live-worktree discovery.
//
// New archives (#324) land in <workspaceDir>/<repo>/_archives/ and are never
// matched by the <repo>--feat-issue-<N>-* glob, so no filtering is needed for
// them. This helper remains necessary for backward compatibility: old flat
// archives (written before #324) still reside in the repo root and are still
// caught by that glob — retaining this filter ensures they are not treated as
// live worktrees until the operator cleans them up.
//
// Matching is done on filepath.Base(path) so a workspace dir whose parent
// path happens to contain `_archive_` does not cause false positives.
func IsArchivedWorktreePath(path string) bool {
	return strings.Contains(filepath.Base(path), "_archive_")
}

// archiveIssueWorktrees is the shared implementation for ArchiveQAWorktrees,
// ArchiveReviewWorktrees, and ArchiveQAWorktreesForce. policy controls how a
// dirty worktree is handled (block / skip / archive-with-dirty-suffix / warn).
// The first return value is the list of dirty paths collected under
// dirtyPolicyWarn; it is nil for all other policies.
func archiveIssueWorktrees(ctx context.Context, workspaceDir, repo string, issueNumber int, suffix string, policy dirtyPolicy) ([]string, error) {
	pattern := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-*", repo, issueNumber))
	matches, globErr := filepath.Glob(pattern)
	if globErr != nil {
		return nil, fmt.Errorf("glob %q: %w", pattern, globErr)
	}
	// #317: drop already-archived entries so `/retry force` is idempotent
	// (the rename only stamps a marker into the name; the next glob still
	// matches the archive otherwise) and the impl restart does not re-fire
	// ErrDirtyWorktree on a dir that is, by definition, off the live path.
	filtered := matches[:0]
	for _, p := range matches {
		if IsArchivedWorktreePath(p) {
			continue
		}
		filtered = append(filtered, p)
	}
	matches = filtered
	if len(matches) == 0 {
		return nil, nil
	}

	// archiveTarget pairs a worktree path with the archive subdir name the
	// rename should use ("qa" vs "dirty_qa"). Buffered through the first
	// pass so we can share a single timestamp across the whole batch.
	type archiveTarget struct {
		path   string
		marker string
	}

	// First pass: classify each match. Symphony-owned residue is removed
	// regardless so the dirty check sees a truly-clean directory.
	var dirtyPaths []string
	targets := make([]archiveTarget, 0, len(matches))
	for _, p := range matches {
		if removeErr := removeSymphonyOwnedFiles(p); removeErr != nil {
			slog.WarnContext(ctx, "worktree symphony-owned cleanup failed; proceeding to dirty check",
				"path", p, "error", removeErr)
		}
		dirty, checkErr := isDirtyWorktree(ctx, p)
		if checkErr != nil {
			slog.WarnContext(ctx, "worktree dirty check failed; skipping archive for this path",
				"path", p, "error", checkErr)
			continue
		}
		if dirty {
			switch policy {
			case dirtyPolicyBlock:
				return nil, fmt.Errorf("%w: %s", ErrDirtyWorktree, p)
			case dirtyPolicySkip:
				slog.WarnContext(ctx, "worktree is dirty; skipping archive (issue-close path)",
					"path", p)
				continue
			case dirtyPolicyArchive:
				slog.WarnContext(ctx, "worktree is dirty; archiving with dirty marker (force path)",
					"path", p)
				targets = append(targets, archiveTarget{path: p, marker: "dirty_" + suffix})
				continue
			case dirtyPolicyWarn:
				slog.WarnContext(ctx, "worktree is dirty; skipping archive and notifying caller (impl phase)",
					"path", p)
				dirtyPaths = append(dirtyPaths, p)
				continue
			}
		}
		targets = append(targets, archiveTarget{path: p, marker: suffix})
	}

	// Second pass: rename worktrees into _archives/ (#324).
	// All archives for a repo share a single subdirectory so the live-worktree
	// glob (<repo>--feat-issue-<N>-*) never matches them, removing the need to
	// filter them in discovery callers going forward.
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	if len(targets) > 0 {
		archivesDir := filepath.Join(workspaceDir, repo, "_archives")
		if mkErr := os.MkdirAll(archivesDir, 0o700); mkErr != nil {
			return nil, fmt.Errorf("mkdir archives dir %s: %w", archivesDir, mkErr)
		}
		for _, t := range targets {
			archivePath := filepath.Join(archivesDir, filepath.Base(t.path)+"_archive_"+t.marker+"_"+ts)
			tn := sysevent.ParseTargetNumber(t.path)
			end := globalRec.Start(ctx, "worktree.archive", sysevent.ScopeDaemon, repo, tn,
				map[string]any{"old_path": t.path, "new_path": archivePath, "marker": t.marker})
			renameErr := os.Rename(t.path, archivePath)
			if renameErr != nil {
				slog.WarnContext(ctx, "worktree archive rename failed",
					"path", t.path, "archive", archivePath, "error", renameErr)
			}
			end(renameErr)
		}
	}
	return dirtyPaths, nil
}

// removeSymphonyOwnedFiles deletes every entry under path that matches a
// Symphony-owned untracked name in symphonyOwnedUntracked. Missing files
// are not an error (os.Remove returns ENOENT, which we ignore). Any other
// I/O error is returned so the caller can log it; ArchiveQAWorktrees then
// continues to the dirty check rather than failing the whole archive run.
func removeSymphonyOwnedFiles(path string) error {
	if path == "" {
		return errors.New("worktree: path is empty")
	}
	for name := range symphonyOwnedUntracked {
		target := filepath.Join(path, name)
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", target, err)
		}
	}
	return nil
}

// isDirtyWorktree reports whether the git working tree at path has any
// uncommitted changes or untracked files (non-empty `git status --porcelain`
// output after filtering out Symphony-owned residue). Returns (false, error)
// when git cannot be run or the path is empty.
//
// #201: Lines that name a file in symphonyOwnedUntracked are skipped so a
// stale `.symphony-events.jsonl` left by a forgotten SYMPHONY_EVENT_LOG env
// does not cause the impl run's archive guard to fire. User-owned untracked
// files (any other entry) continue to mark the worktree dirty.
func isDirtyWorktree(ctx context.Context, path string) (bool, error) {
	if path == "" {
		return false, errors.New("worktree: path is empty")
	}
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", path, "status", "--porcelain")
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("git status: %w: %s", err, buf.String())
	}
	for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		if line == "" {
			continue
		}
		if isSymphonyOwnedPorcelainLine(line) {
			continue
		}
		return true, nil
	}
	return false, nil
}

// isSymphonyOwnedPorcelainLine returns true when a `git status --porcelain`
// line refers exclusively to a Symphony-owned untracked file. The porcelain
// format reserves the first two columns for the X/Y status and column 3 for
// a space; the path begins at index 3. Symphony-owned residue always shows
// up as "?? <name>" (untracked, no rename), so we restrict the match to that
// shape to keep the whitelist as narrow as possible.
func isSymphonyOwnedPorcelainLine(line string) bool {
	if len(line) < 4 || !strings.HasPrefix(line, "?? ") {
		return false
	}
	name := strings.TrimPrefix(line, "?? ")
	_, ok := symphonyOwnedUntracked[name]
	return ok
}

// sanitizeErr scrubs any accidental occurrence of token from err's
// message. Defensive: runGit currently only embeds the buffered stdout,
// stderr and argv into the error — none of which carry the token when
// extraHeader is used — but the function is the safety net for future
// edits.
func sanitizeErr(err error, token string) error {
	if err == nil || token == "" {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, token) {
		return err
	}
	return errors.New(strings.ReplaceAll(msg, token, "<redacted-token>"))
}
