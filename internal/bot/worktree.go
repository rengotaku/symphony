package bot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"symphony/internal/config"
)

// WorktreeStore is the subset of *ThreadStore the WorktreeManager depends on.
// Same rationale as SessionStore: lets unit tests skip the real DB without
// shadowing the schema.
type WorktreeStore interface {
	Get(ctx context.Context, key ThreadKey) (ThreadState, bool, error)
	UpsertSession(ctx context.Context, st ThreadState) error
}

// WtAdder creates a new worktree and returns its absolute path. The bot
// always passes a custom branch name (`bot/issue-<N>-<hash>`) so the
// resulting worktree lands at `<workspace>/<repo>/<repo>--bot-issue-<N>-<hash>`,
// distinguishable from symphony runner's `feat/issue-<N>-*` worktrees.
//
// The default implementation shells out to `~/.config/wt/wt tree add`. Tests
// inject a fake to avoid filesystem and `git` side-effects.
type WtAdder func(ctx context.Context, repo, branch, home string) (worktreePath string, err error)

// WorktreeManager owns the lifecycle of bot-side worktrees:
//   - Backlog threads get a brand-new worktree on main HEAD, named with a
//     `bot-issue-<N>-<hash>` suffix so it does not collide with symphony's
//     feature worktrees.
//   - In Review threads piggy-back on the worktree symphony already created
//     for the PR (`<repo>--feat-issue-<N>-*`), so the bot can answer
//     questions in the PR's own context without re-cloning.
//
// First successful resolution caches the path in bot_threads; subsequent
// calls return the cached value (idempotent) without re-shelling to wt or
// the filesystem.
type WorktreeManager struct {
	store        WorktreeStore
	home         string
	workspaceDir string // typically <home>/Workspace
	addWorktree  WtAdder
}

// NewWorktreeManager builds a manager rooted at <home>/Workspace. Callers
// pass the host's $HOME so tests can substitute a t.TempDir() and avoid
// touching the real workspace.
func NewWorktreeManager(store WorktreeStore, home string) *WorktreeManager {
	return &WorktreeManager{
		store:        store,
		home:         home,
		workspaceDir: filepath.Join(home, "Workspace"),
		addWorktree:  defaultWtAdd,
	}
}

// WithWtAdder overrides the worktree creator. Used in tests to avoid
// invoking the real `wt` binary.
func (m *WorktreeManager) WithWtAdder(fn WtAdder) *WorktreeManager {
	m.addWorktree = fn
	return m
}

// WithWorkspaceDir overrides the search root for In Review worktree
// discovery. Used in tests pointing at a t.TempDir().
func (m *WorktreeManager) WithWorkspaceDir(dir string) *WorktreeManager {
	m.workspaceDir = dir
	return m
}

// GetOrCreate resolves (and caches) the worktree path for a thread.
//
// For Backlog threads the manager creates a worktree on first call via the
// configured WtAdder; the resulting path is persisted so a Claude run can
// resume the same worktree across restarts. For In Review threads the
// manager searches `<workspace>/<repo>/<repo>--feat-issue-<N>-*` for the
// worktree symphony already created for the PR — the bot must NEVER spawn
// a parallel worktree for an in-flight PR (#19 やってはいけないこと #1).
//
// status must be one of config.StatusBacklog / config.StatusInReview;
// other values are rejected so the bot poller cannot accidentally create
// worktrees for items it should not be acting on. prNumber is recorded in
// the row but is otherwise informational at this layer.
func (m *WorktreeManager) GetOrCreate(ctx context.Context, key ThreadKey, status string, prNumber int) (string, error) {
	st, _, err := m.store.Get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("worktree get: %w", err)
	}

	// Cached path still on disk AND mode (status) matches → fast path.
	//
	// The status equality check is load-bearing for #30 mode dispatch:
	// without it a thread that transitioned Backlog → In Review (or vice
	// versa) would keep returning the cached `bot/issue-N-<hash>` worktree
	// even though the new mode requires the symphony PR worktree. That
	// mismatch silently routes Issue Ops writes onto a stale branch (or
	// PR Ops writes onto a main-HEAD throwaway branch) and the bot's
	// `git push` ends up on the wrong tree. By treating a status change
	// as cache miss we force re-resolution against the new mode's policy:
	// `findInReviewWorktree` for In Review, fresh `wt tree add` for Backlog.
	if st.WorktreePath != "" && dirExists(st.WorktreePath) && st.Status == status {
		// Backfill PR number lazily when only it has shifted.
		if st.PRNumber != prNumber {
			st.PRNumber = prNumber
			if upErr := m.store.UpsertSession(ctx, st); upErr != nil {
				return "", fmt.Errorf("worktree upsert: %w", upErr)
			}
		}
		return st.WorktreePath, nil
	}

	repo := repoFromNameWithOwner(key.NameWithOwner)
	if repo == "" {
		return "", fmt.Errorf("worktree: invalid NameWithOwner %q", key.NameWithOwner)
	}

	var path string
	switch status {
	case config.StatusBacklog:
		branch := backlogBranchName(key)
		p, addErr := m.addWorktree(ctx, repo, branch, m.home)
		if addErr != nil {
			return "", fmt.Errorf("worktree create: %w", addErr)
		}
		path = p
	case config.StatusInReview:
		p, findErr := m.findInReviewWorktree(repo, key.Number)
		if findErr != nil {
			return "", fmt.Errorf("worktree find: %w", findErr)
		}
		path = p
	default:
		return "", fmt.Errorf("worktree: unsupported status %q (want Backlog / In Review)", status)
	}

	// When the worktree path is shifting (Backlog throwaway ↔ symphony PR
	// worktree, see #40 re-open), invalidate the persisted session_id. The
	// SessionManager keys its cache on WorktreePath, so leaving the old
	// session_id alongside a new path would make the next session lookup
	// return a UUID bound to the previous cwd → `claude --resume` fails
	// with "No conversation found with session ID" because the JSONL lives
	// at the old cwd's projects dir, not the new one.
	st.ThreadKey = key
	if st.WorktreePath != path {
		st.SessionID = ""
	}
	st.WorktreePath = path
	st.Status = status
	st.PRNumber = prNumber
	if err := m.store.UpsertSession(ctx, st); err != nil {
		return "", fmt.Errorf("worktree upsert: %w", err)
	}
	return path, nil
}

// findInReviewWorktree locates the worktree symphony created for the PR by
// globbing `<workspace>/<repo>/<repo>--feat-issue-<N>-*`. When multiple
// matches exist (e.g. a stale worktree from a closed earlier PR) we return
// the most-recently-modified one — symphony's latest run is the one whose
// PR is currently In Review.
func (m *WorktreeManager) findInReviewWorktree(repo string, issueNumber int) (string, error) {
	dir := filepath.Join(m.workspaceDir, repo)
	pattern := filepath.Join(dir, fmt.Sprintf("%s--feat-issue-%d-*", repo, issueNumber))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return "", fmt.Errorf("glob %q: %w", pattern, err)
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no symphony worktree at %s (issue #%d not started yet?)", dir, issueNumber)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	// Tie-break on mtime so the most recent symphony run wins.
	type entry struct {
		path string
		mod  int64
	}
	entries := make([]entry, 0, len(matches))
	for _, p := range matches {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		entries = append(entries, entry{path: p, mod: fi.ModTime().UnixNano()})
	}
	if len(entries) == 0 {
		return "", fmt.Errorf("matches gone after stat: %v", matches)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mod > entries[j].mod })
	return entries[0].path, nil
}

// backlogBranchName returns a deterministic branch name for a thread.
// `bot/issue-<N>-<hash>` matches the existing wt convention (`feat/issue-N-*`)
// while differentiating bot-created branches from symphony's. The hash is
// derived from the thread_key so re-running the bot for the same thread
// after a DB wipe still finds the original worktree on disk.
func backlogBranchName(key ThreadKey) string {
	sum := sha256.Sum256([]byte(key.String()))
	return fmt.Sprintf("bot/issue-%d-%s", key.Number, hex.EncodeToString(sum[:4]))
}

// repoFromNameWithOwner returns the repo name slice of "owner/repo".
func repoFromNameWithOwner(nwo string) string {
	_, repo, ok := strings.Cut(nwo, "/")
	if !ok {
		return ""
	}
	return repo
}

// defaultWtAdd shells out to `~/.config/wt/wt tree add --repo <repo>
// --branch <branch> --symlink`, parsing the `CD:` line for the worktree
// path. Mirrors internal/runner/wt.go's behavior, but with explicit repo
// and branch flags so the bot can produce the `bot-issue-N-*` naming.
func defaultWtAdd(ctx context.Context, repo, branch, home string) (string, error) {
	wtBin := filepath.Join(home, ".config", "wt", "wt")
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, wtBin, "tree", "add",
		"--repo", repo,
		"--branch", branch,
		"--symlink",
	)
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("wt tree add: %w\n%s", err, buf.String())
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.HasPrefix(line, "CD:") {
			return strings.TrimPrefix(line, "CD:"), nil
		}
	}
	return "", fmt.Errorf("wt tree add: worktree path not found in output:\n%s", buf.String())
}

// dirExists is a small helper so the manager does not depend on runner's
// internals (and so tests can use t.TempDir()).
func dirExists(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// ClaudeProjectsDir returns the absolute host path of Claude's per-cwd
// session directory for the given worktree, following Claude Code's
// convention of replacing each '/' in the cwd with '-' under
// ~/.claude/projects/. Used by the runner to ro/rw-bind only the
// thread-specific directory into the sandbox (DL13: no bulk-bind).
func ClaudeProjectsDir(home, worktreePath string) string {
	encoded := strings.ReplaceAll(worktreePath, "/", "-")
	return filepath.Join(home, ".claude", "projects", encoded)
}

// EnsureClaudeProjectsDir creates the host-side directory the sandbox will
// rw-bind, with chmod 700 so other users on the host cannot read another
// user's Claude transcripts. Returns the path it ensured.
func EnsureClaudeProjectsDir(home, worktreePath string) (string, error) {
	dir := ClaudeProjectsDir(home, worktreePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("mkdir claude projects dir: %w", err)
	}
	return dir, nil
}
