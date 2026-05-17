package bot

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"symphony/internal/config"
	"symphony/internal/worktree"
)

// WorktreeStore is the subset of *ThreadStore the WorktreeManager depends on.
// Same rationale as SessionStore: lets unit tests skip the real DB without
// shadowing the schema.
type WorktreeStore interface {
	Get(ctx context.Context, key ThreadKey) (ThreadState, bool, error)
	UpsertSession(ctx context.Context, st ThreadState) error
}

// WorktreeRecreator recreates an In Review worktree from the remote when the
// local directory has been externally deleted. Invoked by GetOrCreate only
// when findExistingWorktree returns zero matches for StatusInReview. The
// implementation fetches the remote branch and runs `git worktree add`.
// Returning an error causes GetOrCreate to surface a combined message so
// operators can distinguish a missing-branch failure from other errors.
type WorktreeRecreator func(ctx context.Context, repo string, issueNumber int, opts worktree.AddOptions) (worktreePath string, err error)

// WorktreeAdder creates a new worktree for the given issue and returns the
// worktree's absolute path and the branch name allocated by the worktree
// subsystem.
//
// Under #89 the bot and flow paths share one naming convention
// (`feat/issue-<N>-<hash>`). After #102 the worktree subsystem is the
// in-process internal/worktree package — the wt binary is no longer a
// dependency, and the installation token is injected via
// `http.extraHeader` written to a 0600 tmp gitconfig (NEVER stamped into
// the origin URL, NEVER passed on argv).
//
// Tests inject a fake to avoid filesystem and `git` side-effects. The
// `opts` carry the token, workspace dir, and issue URL together so the
// underlying worktree.AddIssueWorktree can be called without further
// translation.
type WorktreeAdder func(ctx context.Context, opts worktree.AddOptions) (worktreePath, branchName string, err error)

// EnsureMainFunc ensures that `<WorkspaceDir>/<repo>/main` exists,
// cloning from GitHub when absent. Called in the Backlog path before
// the WorktreeAdder so a clone failure is reported as a distinct
// "worktree ensure clone" stage rather than being conflated with the
// worktree-add step. Tests inject a fake to avoid filesystem/git effects.
type EnsureMainFunc func(ctx context.Context, owner, repo string, opts worktree.AddOptions) error

// WorktreeManager owns the lifecycle of bot-side worktrees under the
// unified #89 convention (1 issue = 1 worktree):
//   - Backlog mention: glob `<workspace>/<repo>/<repo>--feat-issue-<N>-*`;
//     if absent, the WorktreeAdder creates one via internal/worktree.
//   - In Review mention: glob the same pattern; if absent (the flow runner
//     hasn't created one yet — or it was externally deleted), the
//     WorktreeRecreator fetches the remote branch and recreates it.
//
// First successful resolution caches the path in bot_threads; subsequent
// calls return the cached value (idempotent) without re-shelling to git
// or the filesystem.
type WorktreeManager struct {
	store             WorktreeStore
	workspaceDir      string // <home>/Workspace by default, overridable via cfg.WorkspaceDir
	addWorktree       WorktreeAdder
	ensureMain        EnsureMainFunc
	recreateWorktree  WorktreeRecreator
	worktreeValidator func(string) bool
}

// NewWorktreeManager builds a manager rooted at workspaceDir. Callers pass
// the resolved workspace path (cfg.ResolveWorkspaceDir(home)) so a
// non-default `[workspace] dir = ...` config flows through to the bot.
func NewWorktreeManager(store WorktreeStore, workspaceDir string) *WorktreeManager {
	return &WorktreeManager{
		store:             store,
		workspaceDir:      workspaceDir,
		addWorktree:       defaultWorktreeAdd,
		ensureMain:        defaultEnsureMain,
		recreateWorktree:  defaultWorktreeRecreate,
		worktreeValidator: isValidWorktree,
	}
}

// WithWorktreeAdder overrides the worktree creator. Used in tests to avoid
// invoking the real `git` binary.
func (m *WorktreeManager) WithWorktreeAdder(fn WorktreeAdder) *WorktreeManager {
	m.addWorktree = fn
	return m
}

// WithEnsureMain overrides the main-worktree ensurer. Used in tests to
// inject a fake that avoids filesystem and git side-effects.
func (m *WorktreeManager) WithEnsureMain(fn EnsureMainFunc) *WorktreeManager {
	m.ensureMain = fn
	return m
}

// WithWorktreeRecreator overrides the worktree recreator. Used in tests to
// inject a fake that avoids filesystem and git side-effects.
func (m *WorktreeManager) WithWorktreeRecreator(fn WorktreeRecreator) *WorktreeManager {
	m.recreateWorktree = fn
	return m
}

// WithWorktreeValidator overrides the validity check used to detect orphan
// worktrees. The production default is isValidWorktree (git rev-parse based);
// tests inject dirExists to avoid shelling out to git for plain temp dirs.
func (m *WorktreeManager) WithWorktreeValidator(fn func(string) bool) *WorktreeManager {
	m.worktreeValidator = fn
	return m
}

// WithWorkspaceDir overrides the search root for existing-worktree
// discovery. Used in tests pointing at a t.TempDir().
func (m *WorktreeManager) WithWorkspaceDir(dir string) *WorktreeManager {
	m.workspaceDir = dir
	return m
}

// GetOrCreate resolves (and caches) the worktree path for a thread.
//
// Under #89's unification, Backlog, First thing, Discussion, and In Review
// threads share the same `<repo>--feat-issue-<N>-<hash>` worktree. The
// manager always globs first and only delegates to the WorktreeAdder on a
// Backlog/First thing/Discussion miss — In Review without an existing
// worktree is an error (the flow runner should have created it by the time
// the issue is on the review lane).
//
// status must be one of config.StatusBacklog / config.StatusFirstThing /
// config.StatusDiscussion / config.StatusInReview; other values are rejected
// so the bot poller cannot accidentally create worktrees for items it should
// not be acting on. prNumber is recorded in the row but is otherwise
// informational at this layer.
//
// token is the GitHub App installation token; the dispatcher mints it with
// at least 10 minutes of remaining TTL before calling Resolve so a long
// clone / fetch does not race the token's 1-hour expiry. Empty token means
// "fall back to ambient git auth" (SSH origin, ~/.netrc) — the call still
// succeeds in setups that do not rely on HTTPS-with-installation-token.
func (m *WorktreeManager) GetOrCreate(ctx context.Context, key ThreadKey, status string, prNumber int, token string) (string, error) {
	st, _, err := m.store.Get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("worktree get: %w", err)
	}

	if st.WorktreePath != "" {
		if m.worktreeValidator(st.WorktreePath) {
			// Cached path still on disk and git metadata intact → fast path.
			// Status equality is no longer part of the cache key because
			// Backlog and In Review now resolve to the same physical worktree
			// (#89). PRNumber may shift on transitions; backfill lazily.
			needsUpdate := st.Status != status || st.PRNumber != prNumber
			if needsUpdate {
				st.Status = status
				st.PRNumber = prNumber
				if upErr := m.store.UpsertSession(ctx, st); upErr != nil {
					return "", fmt.Errorf("worktree upsert: %w", upErr)
				}
			}
			return st.WorktreePath, nil
		}
		// Orphan: working dir may still exist but git metadata is gone. Log a
		// warning so operators can clean up the directory manually (auto-delete
		// risks destroying in-progress work).
		if dirExists(st.WorktreePath) {
			slog.WarnContext(ctx, "bot worktree: orphan detected in cache, invalidating",
				"worktree_path", st.WorktreePath)
		}
		// Clear both worktree_path and session_id. A new worktree will be
		// created at a different path; keeping the old session_id would cause
		// `claude --resume` to fail with "No conversation found with session ID"
		// because the JSONL lives under the old cwd's ~/.claude/projects entry.
		st.WorktreePath = ""
		st.SessionID = ""
		if upErr := m.store.UpsertSession(ctx, st); upErr != nil {
			return "", fmt.Errorf("worktree upsert: %w", upErr)
		}
	}

	repo := repoFromNameWithOwner(key.NameWithOwner)
	if repo == "" {
		return "", fmt.Errorf("worktree: invalid NameWithOwner %q", key.NameWithOwner)
	}

	var path string
	switch status {
	case config.StatusBacklog, config.StatusFirstThing, config.StatusDiscussion:
		// First thing and Discussion use the same create-on-demand path as
		// Backlog: reuse an existing worktree when present, otherwise
		// EnsureMain + AddWorktree. All three statuses share one worktree so
		// the bot session persists across status transitions.
		if p, findErr := m.findExistingWorktree(repo, key.Number); findErr == nil {
			path = p
			break
		}
		// Ensure the main worktree exists before creating the issue worktree.
		// This is reported as a separate "worktree ensure clone" stage so an
		// operator can distinguish a clone failure (network/credentials) from
		// a worktree-add failure (branch conflict, disk space).
		owner, _, _ := strings.Cut(key.NameWithOwner, "/")
		if ensureErr := m.ensureMain(ctx, owner, repo, worktree.AddOptions{
			WorkspaceDir: m.workspaceDir,
			Token:        token,
		}); ensureErr != nil {
			return "", fmt.Errorf("worktree ensure clone: %w", ensureErr)
		}
		issueURL := buildIssueURL(key)
		p, _, addErr := m.addWorktree(ctx, worktree.AddOptions{
			IssueURL:     issueURL,
			WorkspaceDir: m.workspaceDir,
			Token:        token,
		})
		if addErr != nil {
			return "", fmt.Errorf("worktree create: %w", addErr)
		}
		path = p
	case config.StatusInReview:
		p, findErr := m.findExistingWorktree(repo, key.Number)
		if findErr != nil {
			// Worktree was deleted externally; attempt to recreate it from
			// the remote branch (feat/issue-N-hash naming convention). If
			// recreation also fails, report both errors so operators can
			// distinguish "no remote branch" from other failures.
			recreated, recreateErr := m.recreateWorktree(ctx, repo, key.Number, worktree.AddOptions{
				WorkspaceDir: m.workspaceDir,
				Token:        token,
			})
			if recreateErr != nil {
				return "", fmt.Errorf("worktree find: %w; worktree recreate: %v", findErr, recreateErr)
			}
			p = recreated
		}
		path = p
	default:
		return "", fmt.Errorf("worktree: unsupported status %q (want Backlog / First thing / Discussion / In Review)", status)
	}

	// Invalidate session_id only on actual path rotation. With unified
	// naming this almost never fires (the same worktree serves both
	// modes), but keep the guard so a manual worktree migration cannot
	// leak a stale UUID — `claude --resume <uuid>` at the new cwd would
	// fail with "No conversation found with session ID" because Claude's
	// JSONL lives at the old cwd's ~/.claude/projects entry.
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

// findExistingWorktree locates an existing `<repo>--feat-issue-<N>-*`
// directory under <workspace>/<repo>. When multiple matches exist (e.g. a
// stale worktree from a closed earlier PR), the most-recently-modified one
// wins — symphony's latest run is the one that should be reused.
func (m *WorktreeManager) findExistingWorktree(repo string, issueNumber int) (string, error) {
	dir := filepath.Join(m.workspaceDir, repo)
	pattern := filepath.Join(dir, fmt.Sprintf("%s--feat-issue-%d-*", repo, issueNumber))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return "", fmt.Errorf("glob %q: %w", pattern, err)
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no symphony worktree at %s (issue #%d not started yet?)", dir, issueNumber)
	}
	type entry struct {
		path string
		mod  int64
	}
	// Filter orphans before sorting: a working dir whose git metadata is gone
	// would pass a plain dirExists check but cause bwrap bind-mount failures.
	entries := make([]entry, 0, len(matches))
	for _, p := range matches {
		if !m.worktreeValidator(p) {
			if dirExists(p) {
				slog.Warn("bot worktree: orphan detected in glob, skipping",
					"worktree_path", p)
			}
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		entries = append(entries, entry{path: p, mod: fi.ModTime().UnixNano()})
	}
	if len(entries) == 0 {
		return "", fmt.Errorf("no valid symphony worktree at %s (issue #%d): all %d candidate(s) are orphaned or inaccessible", dir, issueNumber, len(matches))
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mod > entries[j].mod })
	return entries[0].path, nil
}

// buildIssueURL reconstructs the canonical issue URL for a thread so the
// bot can pass it to the worktree adder. The format mirrors
// projects.Item.URL produced by the GraphQL fetch path.
func buildIssueURL(key ThreadKey) string {
	return fmt.Sprintf("https://github.com/%s/issues/%d", key.NameWithOwner, key.Number)
}

// repoFromNameWithOwner returns the repo name slice of "owner/repo".
func repoFromNameWithOwner(nwo string) string {
	_, repo, ok := strings.Cut(nwo, "/")
	if !ok {
		return ""
	}
	return repo
}

// defaultWorktreeAdd delegates to internal/worktree so the bot does not
// re-implement clone/fetch/worktree-add. Keeping the thin indirection lets
// WithWorktreeAdder swap in a fake during unit tests without touching the
// worktree package.
func defaultWorktreeAdd(ctx context.Context, opts worktree.AddOptions) (worktreePath, branch string, err error) {
	return worktree.AddIssueWorktree(ctx, opts)
}

// defaultEnsureMain delegates to internal/worktree.EnsureMain.
func defaultEnsureMain(ctx context.Context, owner, repo string, opts worktree.AddOptions) error {
	return worktree.EnsureMain(ctx, owner, repo, opts)
}

// defaultWorktreeRecreate delegates to internal/worktree.RecreateIssueWorktree.
func defaultWorktreeRecreate(ctx context.Context, repo string, issueNumber int, opts worktree.AddOptions) (string, error) {
	path, _, err := worktree.RecreateIssueWorktree(ctx, repo, issueNumber, opts)
	return path, err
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

// isValidWorktree reports whether path is a live git worktree — i.e., the
// directory exists AND the metadata under <main>/.git/worktrees/<name>/ is
// intact. It shells out to `git -C <path> rev-parse --git-dir` so the check
// stays aligned with git's own resolution logic rather than re-implementing
// the gitdir file format (an internal detail subject to change).
func isValidWorktree(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", path, "rev-parse", "--git-dir")
	return cmd.Run() == nil
}

// ClaudeProjectsDir returns the absolute host path of Claude's per-cwd
// session directory for the given worktree, following Claude Code's
// convention of replacing each '/' AND each '.' in the cwd with '-' under
// ~/.claude/projects/. Used by the runner to ro/rw-bind only the
// thread-specific directory into the sandbox (DL13: no bulk-bind).
//
// Both '/' and '.' must be replaced: when workspace base contains a dot
// (e.g. ~/.symphony/...) and we replace only '/', the dir bot pre-creates
// differs from the path Claude actually writes to, so JSONL writes land
// in sandbox tmpfs and evaporate on sandbox exit (issue #114).
func ClaudeProjectsDir(home, worktreePath string) string {
	encoded := strings.ReplaceAll(strings.ReplaceAll(worktreePath, "/", "-"), ".", "-")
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
