package bot

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"symphony/internal/config"
	"symphony/internal/runner"
)

// WorktreeStore is the subset of *ThreadStore the WorktreeManager depends on.
// Same rationale as SessionStore: lets unit tests skip the real DB without
// shadowing the schema.
type WorktreeStore interface {
	Get(ctx context.Context, key ThreadKey) (ThreadState, bool, error)
	UpsertSession(ctx context.Context, st ThreadState) error
}

// WtAdder creates a new worktree for the given GitHub issue URL and returns
// the worktree's absolute path and the branch name wt assigned.
//
// Unified after #89: bot and flow share a single naming convention
// (`feat/issue-<N>-<hash>`) by invoking `wt tree add --issue <url>` — the
// same entry point used by symphony's coding flow (internal/runner/wt.go).
// The bot no longer creates `bot/issue-*` throwaway branches; instead, a
// mention against a Backlog issue produces the very worktree symphony will
// later reuse when the issue moves to In Progress.
//
// `wt tree add` is NOT idempotent — it creates a new worktree on every call.
// WorktreeManager glob-checks the workspace BEFORE invoking this adder, so
// the production wiring only fires for issues that have no worktree yet.
//
// Tests inject a fake to avoid filesystem and `git` side-effects.
type WtAdder func(ctx context.Context, issueURL, home string) (worktreePath, branchName string, err error)

// WorktreeManager owns the lifecycle of bot-side worktrees under the
// unified #89 convention (1 issue = 1 worktree):
//   - Backlog mention: glob `<workspace>/<repo>/<repo>--feat-issue-<N>-*`;
//     if absent, `wt tree add --issue <url>` creates one.
//   - In Review mention: glob the same pattern; if absent (the flow runner
//     hasn't created one yet — unusual), return an error rather than spawn
//     a parallel tree.
//
// First successful resolution caches the path in bot_threads; subsequent
// calls return the cached value (idempotent) without re-shelling to wt or
// the filesystem.
type WorktreeManager struct {
	store        WorktreeStore
	home         string
	workspaceDir string // typically <home>/Workspace
	addWorktree  WtAdder
	// tokenMinter is an interim wiring (#98) for refreshing the main
	// worktree's origin URL with a fresh installation token right before
	// `wt tree add` shells out to `git -C <main> fetch origin`. nil means
	// "skip refresh" — tests omit it; production wires it from the same
	// InstallationTokenSource the bot run uses. Removed in Phase 1 (#98).
	tokenMinter TokenMinter
}

// TokenMinter is the interim (#98) hook for minting a fresh GitHub App
// installation token to stamp into the main worktree's origin URL before
// `wt tree add` fetches. Phase 1 removes this in favor of extraHeader.
type TokenMinter func(ctx context.Context) (string, error)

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

// WithTokenMinter wires the interim (#98) hook that refreshes the main
// worktree's origin URL with a fresh installation token before each
// `wt tree add`. Nil/omitted minter disables the refresh (test path).
func (m *WorktreeManager) WithTokenMinter(fn TokenMinter) *WorktreeManager {
	m.tokenMinter = fn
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
// Under #89's unification, Backlog and In Review threads share the same
// `<repo>--feat-issue-<N>-<hash>` worktree. The manager always globs first
// and only calls `wt tree add --issue <url>` on a Backlog miss — In Review
// without an existing worktree is an error (the flow runner should have
// created it by the time the issue is on the review lane).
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

	// Cached path still on disk → fast path. Status equality is no longer
	// part of the cache key because Backlog and In Review now resolve to
	// the same physical worktree (#89). PRNumber may shift on transitions;
	// we backfill it lazily without invalidating the cache.
	if st.WorktreePath != "" && dirExists(st.WorktreePath) {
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

	repo := repoFromNameWithOwner(key.NameWithOwner)
	if repo == "" {
		return "", fmt.Errorf("worktree: invalid NameWithOwner %q", key.NameWithOwner)
	}

	var path string
	switch status {
	case config.StatusBacklog:
		// Try to reuse an existing worktree before shelling out to wt;
		// `wt tree add` is non-idempotent and would otherwise create a
		// duplicate `feat/issue-<N>-<another-hash>` directory.
		if p, findErr := m.findExistingWorktree(repo, key.Number); findErr == nil {
			path = p
			break
		}
		// #98 interim: refresh main worktree's origin URL with a fresh
		// installation token so wt's internal `git fetch origin` does not
		// fail with an expired token. SSH-origin setups are skipped inside
		// the helper. Best-effort: refresh errors are logged but do not
		// abort — let wt's own error surface if the URL is truly broken.
		if m.tokenMinter != nil {
			owner, _, _ := strings.Cut(key.NameWithOwner, "/")
			if owner != "" && repo != "" {
				if token, mintErr := m.tokenMinter(ctx); mintErr != nil {
					return "", fmt.Errorf("worktree: mint installation token: %w", mintErr)
				} else if refreshErr := runner.RefreshMainOriginToken(ctx, m.workspaceDir, owner, repo, token); refreshErr != nil {
					slog.WarnContext(ctx, "refresh main origin token failed (interim #98)",
						"owner", owner, "repo", repo, "error", refreshErr)
				}
			}
		}
		issueURL := buildIssueURL(key)
		p, _, addErr := m.addWorktree(ctx, issueURL, m.home)
		if addErr != nil {
			return "", fmt.Errorf("worktree create: %w", addErr)
		}
		path = p
	case config.StatusInReview:
		p, findErr := m.findExistingWorktree(repo, key.Number)
		if findErr != nil {
			return "", fmt.Errorf("worktree find: %w", findErr)
		}
		path = p
	default:
		return "", fmt.Errorf("worktree: unsupported status %q (want Backlog / In Review)", status)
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
	if len(matches) == 1 {
		return matches[0], nil
	}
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

// buildIssueURL reconstructs the canonical issue URL for a thread so the
// bot can pass it to `wt tree add --issue`. The format mirrors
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

// defaultWtAdd delegates to runner.AddWorktree so bot and flow paths share
// a single worktree-creation entry point (#89). Keeping a thin indirection
// here lets WithWtAdder swap in a fake during unit tests without touching
// the runner package.
func defaultWtAdd(ctx context.Context, issueURL, home string) (worktreePath, branchName string, err error) {
	return runner.AddWorktree(ctx, issueURL, home)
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
