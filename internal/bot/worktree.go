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
	"sync"
	"time"

	"symphony/internal/config"
	"symphony/internal/sysevent"
	"symphony/internal/worktree"
)

// defaultOrphanCommentCooldown caps orphan-detected issue comments at one
// per thread per 24h so repeated mentions on a broken thread do not bury
// the issue conversation in identical warnings. The cooldown is held in
// process memory; a daemon restart resets it (acceptable because restarts
// are rare and the first post-restart comment is still informative).
const defaultOrphanCommentCooldown = 24 * time.Hour

// WorktreeValidator returns true when path is a working dir whose
// `.git` file/dir still resolves to a real gitdir (i.e. the
// `main/.git/worktrees/<name>/` metadata is intact). Replaced in tests so
// orphan detection logic can be exercised without shelling out to git.
//
// Issue #154 root cause: cache hit was guarded only by dirExists, so a
// working dir whose metadata had been removed externally produced a path
// that bwrap could not bind-mount, leaving the user with a "stage: claude
// run" fallback. isValidWorktree fixes the guard.
type WorktreeValidator func(path string) bool

// WorktreeStore is the subset of *ThreadStore the WorktreeManager depends on.
// Same rationale as SessionStore: lets unit tests skip the real DB without
// shadowing the schema.
type WorktreeStore interface {
	Get(ctx context.Context, key ThreadKey) (ThreadState, bool, error)
	UpsertSession(ctx context.Context, st ThreadState) error
}

// IssueLinkRecorder persists issue↔worktree links so the Issues detail
// page can render an accurate per-issue worktree list without filename
// scanning (#274). Wired via WithIssueLinkRecorder; nil disables
// persistence and the manager keeps its previous slog-only behaviour.
type IssueLinkRecorder interface {
	RecordIssueWorktree(ctx context.Context, threadKey, path, branch, head string) error
	MarkIssueWorktreeRemoved(ctx context.Context, threadKey, path string) error
}

// WorktreeRecreator recreates an In Review worktree from the remote when the
// local directory has been externally deleted. Invoked by GetOrCreate only
// when findExistingWorktree returns zero matches for StatusInReview. The
// implementation fetches the remote branch and runs `git worktree add`.
// Returning an error causes GetOrCreate to surface a combined message so
// operators can distinguish a missing-branch failure from other errors.
//
// The branch name is returned alongside the path so the manager can persist
// the issue↔worktree link with branch metadata (#274) without re-running
// `git rev-parse` on the freshly created tree.
type WorktreeRecreator func(ctx context.Context, repo string, issueNumber int, opts worktree.AddOptions) (worktreePath, branch string, err error)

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

// CommandsResetter performs the automatic pre-dispatch reset for a Commands-board
// worktree. It is called by GetOrCreate immediately before returning the path
// when status == StatusCommands, ensuring every mention starts from an
// origin/main-latest, uncommitted-change-free state.
//
// The default implementation delegates to defaultCommandsReset (symbolic-ref →
// fetch → reset --hard → clean). Tests inject a fake via WithCommandsResetter
// to avoid shelling out to git.
type CommandsResetter func(ctx context.Context, worktreePath, token string) error

// defaultCommandsReset is the production CommandsResetter. It mirrors the
// /codereset git sequence (symbolic-ref → worktreeFetch → reset --hard →
// clean -fdx) without posting a GitHub comment, since this is an automatic
// pre-dispatch step rather than a user-initiated command (#427).
func defaultCommandsReset(ctx context.Context, worktreePath, token string) error {
	base, _, err := resolveBaseBranch(ctx, worktreePath)
	if err != nil {
		return fmt.Errorf("resolve base branch: %w", err)
	}
	if err := worktreeFetch(ctx, worktreePath, base, token); err != nil {
		return fmt.Errorf("git fetch origin %s: %w", base, err)
	}
	if _, err := gitExec(ctx, worktreePath, "reset", "--hard", "origin/"+base); err != nil {
		return fmt.Errorf("git reset --hard origin/%s: %w", base, err)
	}
	if _, err := gitExec(ctx, worktreePath, "clean", "-fdx"); err != nil {
		return fmt.Errorf("git clean -fdx: %w", err)
	}
	return nil
}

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
	store            WorktreeStore
	workspaceDir     string // <home>/Workspace by default, overridable via cfg.GetString("workspace.dir")
	addWorktree      WorktreeAdder
	ensureMain       EnsureMainFunc
	recreateWorktree WorktreeRecreator
	validate         WorktreeValidator
	commandsResetter CommandsResetter

	// orphanPoster posts a one-line warning to the issue thread when an
	// orphan worktree is detected so the user sees the regeneration in
	// their GitHub notifications, not just in the Live UI. Optional —
	// when nil (e.g. unit tests) the manager silently skips posting.
	orphanPoster          CommentPoster
	orphanCommentMu       sync.Mutex
	lastOrphanComment     map[ThreadKey]time.Time
	orphanCommentCooldown time.Duration
	orphanClock           func() time.Time // overridable for tests

	// events persists worktree-related timeline events for the Issues UI.
	// Optional — nil disables persistence (slog still fires).
	events *EventRecorder

	// sysev records worktree lifecycle events to sys_events. nil is a no-op.
	sysev *sysevent.Recorder

	// issueLinks persists issue↔worktree links so the SPA can list per-issue
	// worktrees without filename scanning (#274). nil disables recording.
	issueLinks IssueLinkRecorder
}

// NewWorktreeManager builds a manager rooted at workspaceDir. Callers pass
// the resolved workspace path (cfg.ResolveWorkspaceDir(home)) so a
// non-default `[workspace] dir = ...` config flows through to the bot.
func NewWorktreeManager(store WorktreeStore, workspaceDir string) *WorktreeManager {
	return &WorktreeManager{
		store:                 store,
		workspaceDir:          workspaceDir,
		addWorktree:           defaultWorktreeAdd,
		ensureMain:            defaultEnsureMain,
		recreateWorktree:      defaultWorktreeRecreate,
		validate:              isValidWorktree,
		commandsResetter:      defaultCommandsReset,
		lastOrphanComment:     map[ThreadKey]time.Time{},
		orphanCommentCooldown: defaultOrphanCommentCooldown,
		orphanClock:           time.Now,
	}
}

// WithWorktreeValidator overrides the worktree validity check. Used in
// tests to simulate orphan working dirs without actually setting up a real
// .git/worktrees metadata structure.
func (m *WorktreeManager) WithWorktreeValidator(fn WorktreeValidator) *WorktreeManager {
	m.validate = fn
	return m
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

// WithWorkspaceDir overrides the search root for existing-worktree
// discovery. Used in tests pointing at a t.TempDir().
func (m *WorktreeManager) WithWorkspaceDir(dir string) *WorktreeManager {
	m.workspaceDir = dir
	return m
}

// WithOrphanCommentPoster wires a CommentPoster used to surface
// orphan-detected events to the issue thread. When unset the manager
// still invalidates the cache and emits slog events, but does not post.
func (m *WorktreeManager) WithOrphanCommentPoster(p CommentPoster) *WorktreeManager {
	m.orphanPoster = p
	return m
}

// WithOrphanCommentCooldown overrides the per-thread cooldown between
// orphan comments. Tests use this to shrink the window to zero so
// successive orphan events still produce comments.
func (m *WorktreeManager) WithOrphanCommentCooldown(d time.Duration) *WorktreeManager {
	m.orphanCommentCooldown = d
	return m
}

// WithOrphanClock overrides the time source used by the orphan-comment
// cooldown. Tests inject a deterministic clock so the cooldown can be
// exercised without sleeping.
func (m *WorktreeManager) WithOrphanClock(fn func() time.Time) *WorktreeManager {
	m.orphanClock = fn
	return m
}

// WithEventRecorder wires the bot_events persistence layer. When unset
// the manager only emits slog events; nothing is written to SQLite.
func (m *WorktreeManager) WithEventRecorder(r *EventRecorder) *WorktreeManager {
	m.events = r
	return m
}

// WithSysEventRecorder wires the sysevent recorder for worktree lifecycle
// events. When unset (or nil), sys_events recording is skipped.
func (m *WorktreeManager) WithSysEventRecorder(r *sysevent.Recorder) *WorktreeManager {
	m.sysev = r
	return m
}

// WithCommandsResetter overrides the automatic Commands-board worktree reset.
// Used in tests to inject a fake that avoids shelling out to git.
func (m *WorktreeManager) WithCommandsResetter(fn CommandsResetter) *WorktreeManager {
	m.commandsResetter = fn
	return m
}

// WithIssueLinkRecorder wires the per-issue worktree link recorder
// (#274). nil keeps the manager's slog-only behaviour.
func (m *WorktreeManager) WithIssueLinkRecorder(r IssueLinkRecorder) *WorktreeManager {
	m.issueLinks = r
	return m
}

// GetOrCreate resolves (and caches) the worktree path for a thread.
//
// Under #89's unification, Backlog, Discussion, Commands, and In Review
// threads share the same `<repo>--feat-issue-<N>-<hash>` worktree. The
// manager always globs first and only delegates to the WorktreeAdder on a
// Backlog/Discussion miss — In Review without an existing worktree is an
// error (the flow runner should have created it by the time the issue is on
// the review lane).
//
// status must be one of config.StatusBacklog / config.StatusDiscussion /
// config.StatusCommands / config.StatusInReview; other values are rejected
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

	threadTag := key.String()

	// Cached path still on disk AND has valid git metadata → fast path.
	// dirExists alone is not enough: working dirs can outlive their
	// `main/.git/worktrees/<name>/` metadata (issue #154), in which case
	// bwrap fails to bind-mount and the user sees only a fallback comment.
	// On orphan we clear worktree_path + session_id so the resolver falls
	// through to the glob / recreate path and a fresh `--resume` is not
	// issued against a UUID whose JSONL lives at the soon-to-be-rotated cwd.
	if st.WorktreePath != "" {
		validWorktree := m.validate(st.WorktreePath)

		// Gitdir bidirectional link check (#571): run only when the primary
		// validator passes so a plain orphan (directory or metadata missing)
		// goes through the existing orphan_detected path without also firing
		// gitdir_link_broken. The two events are mutually exclusive.
		var lb *gitdirLinkBreak
		if validWorktree {
			lb = checkGitdirLinks(st.WorktreePath)
		}

		if validWorktree && lb == nil {
			slog.DebugContext(ctx, "worktree state",
				"thread", threadTag,
				"event", "worktree.cache_hit",
				"path", st.WorktreePath,
			)
			needsUpdate := st.Status != status || st.PRNumber != prNumber
			if needsUpdate {
				st.Status = status
				st.PRNumber = prNumber
				if upErr := m.store.UpsertSession(ctx, st); upErr != nil {
					return "", fmt.Errorf("worktree upsert: %w", upErr)
				}
			}
			// Commands-board worktrees are continuously reused across unrelated
			// requests. Reset to origin/main before every dispatch so stale
			// uncommitted files and drift from merged PRs do not affect the run.
			if status == config.StatusCommands {
				if resetErr := m.commandsResetter(ctx, st.WorktreePath, token); resetErr != nil {
					return "", fmt.Errorf("commands auto-reset: %w", resetErr)
				}
				slog.InfoContext(ctx, "commands board worktree auto-reset completed",
					"thread", threadTag,
					"event", "worktree.commands_auto_reset",
					"path", st.WorktreePath,
				)
			}
			return st.WorktreePath, nil
		}

		// Invalidation path: record the appropriate event before clearing state.
		// gitdir_link_broken fires when validate passed but bidirectional links are
		// inconsistent. orphan_detected fires when validate itself failed.
		if lb != nil {
			body := fmt.Sprintf(`{"path":%q,"expected":%q,"actual":%q}`,
				lb.path, lb.expected, lb.actual)
			slog.WarnContext(ctx, "worktree gitdir link broken, invalidating cache",
				"thread", threadTag,
				"event", "worktree.gitdir_link_broken",
				"check_path", lb.path,
				"expected", lb.expected,
				"actual", lb.actual,
			)
			m.events.Record(ctx, key, "worktree.gitdir_link_broken",
				WithEventActor("system"),
				WithEventBody(body),
			)
		} else {
			slog.WarnContext(ctx, "worktree orphan detected, invalidating cache",
				"thread", threadTag,
				"event", "worktree.orphan_detected",
				"path", st.WorktreePath,
				"working_dir_exists", dirExists(st.WorktreePath),
			)
			m.events.Record(ctx, key, "worktree.orphan_detected",
				WithEventActor("system"),
				WithEventBody(st.WorktreePath),
			)
		}

		// Shared invalidation: clear cached path and session so the resolver
		// falls through to glob / recreate and a fresh --resume is issued.
		clearedPath := st.WorktreePath
		clearedSession := st.SessionID
		st.WorktreePath = ""
		st.SessionID = ""
		if upErr := m.store.UpsertSession(ctx, st); upErr != nil {
			return "", fmt.Errorf("worktree invalidate: %w", upErr)
		}
		slog.InfoContext(ctx, "worktree cache invalidated",
			"thread", threadTag,
			"event", "worktree.invalidated",
			"cleared_path", clearedPath,
			"cleared_session", clearedSession != "",
		)
		m.events.Record(ctx, key, "worktree.invalidated",
			WithEventActor("system"),
			WithEventBody(clearedPath),
		)
		m.markIssueWorktreeRemoved(ctx, key, clearedPath)
		m.maybePostOrphanComment(ctx, key, clearedPath)
	} else {
		slog.DebugContext(ctx, "worktree state",
			"thread", threadTag,
			"event", "worktree.cache_miss",
			"reason", "no_cached_path",
		)
	}

	repo := repoFromNameWithOwner(key.NameWithOwner)
	if repo == "" {
		return "", fmt.Errorf("worktree: invalid NameWithOwner %q", key.NameWithOwner)
	}

	var path string
	switch status {
	case config.StatusBacklog, config.StatusDiscussion, config.StatusCommands:
		// Discussion and Commands use the same create-on-demand path as
		// Backlog: reuse an existing worktree when present, otherwise
		// EnsureMain + AddWorktree. All three statuses share one worktree so
		// the bot session persists across status transitions.
		owner, _, _ := strings.Cut(key.NameWithOwner, "/")
		if p, findErr := m.findExistingWorktree(repo, key.Number); findErr == nil {
			// #651: update shared main to origin/<base> on resume path so
			// Claude always sees current code when re-entering a Q&A session.
			_ = worktree.UpdateMain(ctx, owner, repo, m.workspaceDir, token)
			path = p
			break
		}
		// Ensure the main worktree exists before creating the issue worktree.
		// This is reported as a separate "worktree ensure clone" stage so an
		// operator can distinguish a clone failure (network/credentials) from
		// a worktree-add failure (branch conflict, disk space).
		if ensureErr := m.ensureMain(ctx, owner, repo, worktree.AddOptions{
			WorkspaceDir: m.workspaceDir,
			Token:        token,
		}); ensureErr != nil {
			return "", fmt.Errorf("worktree ensure clone: %w", ensureErr)
		}
		// #651: update shared main after EnsureMain confirms it exists.
		_ = worktree.UpdateMain(ctx, owner, repo, m.workspaceDir, token)
		issueURL := buildIssueURL(key)
		addTarget := int64(key.Number)
		sysevAddEnd := m.sysev.Start(ctx, "worktree.AddIssueWorktree", sysevent.ScopeIssue,
			key.NameWithOwner, &addTarget, nil)
		p, addedBranch, addErr := m.addWorktree(ctx, worktree.AddOptions{
			IssueURL:     issueURL,
			WorkspaceDir: m.workspaceDir,
			Token:        token,
		})
		sysevAddEnd(addErr)
		if addErr != nil {
			return "", fmt.Errorf("worktree create: %w", addErr)
		}
		path = p
		m.recordIssueWorktreeLink(ctx, key, path, addedBranch)
		_ = worktree.WriteWorktreeMeta(path, "daemon") // best-effort: informational only
	case config.StatusInReview:
		p, findErr := m.findExistingWorktree(repo, key.Number)
		if findErr != nil {
			// Worktree was deleted externally; attempt to recreate it from
			// the remote branch (feat/issue-N-hash naming convention). If
			// recreation also fails, report both errors so operators can
			// distinguish "no remote branch" from other failures.
			recreated, recreatedBranch, recreateErr := m.recreateWorktree(ctx, repo, key.Number, worktree.AddOptions{
				WorkspaceDir: m.workspaceDir,
				Token:        token,
			})
			if recreateErr != nil {
				return "", fmt.Errorf("worktree find: %w; worktree recreate: %v", findErr, recreateErr)
			}
			p = recreated
			m.recordIssueWorktreeLink(ctx, key, p, recreatedBranch)
			_ = worktree.WriteWorktreeMeta(p, "daemon") // best-effort: informational only
		}
		path = p
	case config.StatusInProgress:
		// symphony poller (internal/runner) owns the worktree lifecycle for
		// StatusInProgress; bot dispatch must not create a new worktree here,
		// as that would race with the poller and leave duplicate trees.
		// Only return an already-existing worktree managed by the runner.
		p, findErr := m.findExistingWorktree(repo, key.Number)
		if findErr != nil {
			return "", fmt.Errorf("worktree: StatusInProgress requires an existing worktree owned by symphony poller (internal/runner); no symphony worktree found for issue #%d: %w", key.Number, findErr)
		}
		path = p
	default:
		return "", fmt.Errorf("worktree: unsupported status %q (want Backlog / Discussion / Commands / In Review / In Progress)", status)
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
	// Commands-board worktrees may have been found on disk or freshly created.
	// In either case, reset to origin/main so the dispatch starts clean.
	if status == config.StatusCommands {
		if resetErr := m.commandsResetter(ctx, path, token); resetErr != nil {
			return "", fmt.Errorf("commands auto-reset: %w", resetErr)
		}
		slog.InfoContext(ctx, "commands board worktree auto-reset completed",
			"thread", threadTag,
			"event", "worktree.commands_auto_reset",
			"path", path,
		)
	}
	return path, nil
}

// findExistingWorktree locates an existing `<repo>--feat-issue-<N>-*`
// directory under <workspace>/<repo>. When multiple matches exist (e.g. a
// stale worktree from a closed earlier PR), the most-recently-modified one
// wins — symphony's latest run is the one that should be reused.
//
// Orphan working dirs (those whose `main/.git/worktrees/<name>` metadata
// has been removed) are filtered out via the validator so the caller never
// receives a path that bwrap will fail to bind-mount (issue #154). When
// every match is an orphan the caller sees the same "no symphony worktree"
// error as when the glob hits zero, so Backlog falls through to
// EnsureMain + AddWorktree and In Review falls through to the recreator.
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
	entries := make([]entry, 0, len(matches))
	for _, p := range matches {
		// #317: skip archived worktrees so a recent `_archive_*` entry
		// does not win the mtime sort and get bind-mounted as if it
		// were live.
		if worktree.IsArchivedWorktreePath(p) {
			continue
		}
		if !m.validate(p) {
			continue
		}
		// #571: skip paths whose bidirectional gitdir links are broken so a
		// worktree that is about to become a prune candidate is not handed
		// back to the caller. Events are only recorded in GetOrCreate's
		// cache-hit path; here we silently filter to keep the glob pass-through
		// correct after a gitdir_link_broken invalidation.
		if checkGitdirLinks(p) != nil {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		entries = append(entries, entry{path: p, mod: fi.ModTime().UnixNano()})
	}
	if len(entries) == 0 {
		return "", fmt.Errorf("no symphony worktree at %s (issue #%d not started yet?): all %d match(es) were orphan", dir, issueNumber, len(matches))
	}
	if len(entries) == 1 {
		return entries[0].path, nil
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
func defaultWorktreeRecreate(ctx context.Context, repo string, issueNumber int, opts worktree.AddOptions) (worktreePath, branch string, err error) {
	return worktree.RecreateIssueWorktree(ctx, repo, issueNumber, opts)
}

// maybePostOrphanComment best-effort posts a one-line warning to the
// issue thread when an orphan worktree is detected. The post is gated by
// a per-thread cooldown so a noisy thread cannot bury the conversation
// in identical warnings; on cooldown hits the function still emits a
// slog event so operators see that the comment was suppressed.
//
// All failures are non-fatal: a nil poster, a marshalling failure, or a
// non-2xx response from GitHub all log WARN and return. The cache
// invalidation has already been committed by the caller, so suppressing
// the comment never blocks the worktree recreation.
func (m *WorktreeManager) maybePostOrphanComment(ctx context.Context, key ThreadKey, clearedPath string) {
	if m.orphanPoster == nil {
		return
	}
	now := m.orphanClock()
	m.orphanCommentMu.Lock()
	last, seen := m.lastOrphanComment[key]
	if seen && m.orphanCommentCooldown > 0 && now.Sub(last) < m.orphanCommentCooldown {
		m.orphanCommentMu.Unlock()
		slog.InfoContext(ctx, "orphan comment suppressed by cooldown",
			"thread", key.String(),
			"event", "worktree.orphan_comment_suppressed",
			"since", now.Sub(last).String(),
			"cooldown", m.orphanCommentCooldown.String(),
		)
		return
	}
	m.lastOrphanComment[key] = now
	m.orphanCommentMu.Unlock()

	body := fmt.Sprintf(
		"⚠️ Worktree が消えていたため再生成します。\n"+
			"- 旧パス: `%s`\n"+
			"- セッション ID も破棄したので、この会話は新しい Claude セッションになります (`--resume` の整合性確保)。\n"+
			"<sub>event: `worktree.orphan_detected` (#154)</sub>",
		clearedPath,
	)
	if err := m.orphanPoster.Post(ctx, key, body); err != nil {
		slog.WarnContext(ctx, "orphan comment post failed",
			"thread", key.String(),
			"event", "worktree.orphan_comment_failed",
			"err", err,
		)
		return
	}
	slog.InfoContext(ctx, "orphan comment posted",
		"thread", key.String(),
		"event", "worktree.orphan_comment_posted",
	)
	m.events.Record(ctx, key, "worktree.orphan_comment_posted",
		WithEventActor("bot"),
		WithEventBody(clearedPath),
	)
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

// gitdirLinkBreak describes a detected inconsistency in the bidirectional
// gitdir link for a linked worktree. Both paths point to each other when the
// link is healthy; this struct records what was found when they do not.
type gitdirLinkBreak struct {
	path     string // file path inspected when the inconsistency was detected
	expected string // what the file was expected to contain
	actual   string // what the file actually contains (or an error description)
}

// checkGitdirLinks verifies the bidirectional gitdir link integrity for a
// linked worktree. A linked worktree's <worktree>/.git is a regular file
// with "gitdir: <repo>/.git/worktrees/<NAME>" and that directory contains a
// "gitdir" file pointing back to <worktree>/.git.
//
// Returns nil when:
//   - <worktree>/.git does not exist — let the WorktreeValidator handle this
//   - <worktree>/.git is a directory — main / bare repo, nothing to check
//   - both links are mutually consistent
//
// Returns a *gitdirLinkBreak describing the first inconsistency found when:
//   - <worktree>/.git is readable but has no "gitdir:" line (malformed / empty)
//   - the forward link (<repo>/.git/worktrees/<NAME>/gitdir) is missing/unreadable
//   - the backward link does not match <worktree>/.git
//
// The function is intentionally pure (no side effects) and is called on the
// hot path of GetOrCreate only after validate() has already returned true.
func checkGitdirLinks(worktreePath string) *gitdirLinkBreak {
	gitFile := filepath.Join(worktreePath, ".git")
	fi, err := os.Lstat(gitFile)
	if err != nil {
		// .git doesn't exist or is inaccessible — let the validator handle it
		return nil
	}
	if !fi.Mode().IsRegular() {
		// .git is a directory → main worktree or bare repo, skip
		return nil
	}

	data, err := os.ReadFile(gitFile)
	if err != nil {
		return &gitdirLinkBreak{
			path:     gitFile,
			expected: `gitdir: <path>`,
			actual:   "read error: " + err.Error(),
		}
	}

	// Parse "gitdir: <target>" from the file content
	var fwdTarget string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "gitdir:") {
			fwdTarget = strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
			break
		}
	}
	if fwdTarget == "" {
		return &gitdirLinkBreak{
			path:     gitFile,
			expected: `gitdir: <path>`,
			actual:   strings.TrimSpace(string(data)),
		}
	}

	// Resolve relative forward target against the directory containing .git
	if !filepath.IsAbs(fwdTarget) {
		fwdTarget = filepath.Join(filepath.Dir(gitFile), fwdTarget)
	}
	fwdTarget = filepath.Clean(fwdTarget)

	// Read the back-reference: <fwdTarget>/gitdir
	backRefFile := filepath.Join(fwdTarget, "gitdir")
	backRefData, err := os.ReadFile(backRefFile)
	if err != nil {
		return &gitdirLinkBreak{
			path:     backRefFile,
			expected: filepath.Clean(gitFile),
			actual:   "read error: " + err.Error(),
		}
	}

	backRef := strings.TrimSpace(string(backRefData))
	if !filepath.IsAbs(backRef) {
		backRef = filepath.Join(fwdTarget, backRef)
	}
	backRef = filepath.Clean(backRef)

	expectedBackRef := filepath.Clean(gitFile)
	if backRef != expectedBackRef {
		return &gitdirLinkBreak{
			path:     backRefFile,
			expected: expectedBackRef,
			actual:   backRef,
		}
	}
	return nil
}

// isValidWorktree returns true when path is a directory whose git linkage
// is still intact (`.git` file resolves and `main/.git/worktrees/<name>/`
// metadata exists). Implemented via `git rev-parse --git-dir` so we trust
// git's own resolution rules rather than re-parsing `.git` headers.
//
// An empty path, a missing directory, or a non-zero `git rev-parse` exit
// all map to false. The function is intentionally side-effect-free so it
// can be called on the hot path of every dispatch without invalidating
// rows behind the caller's back — callers (GetOrCreate, findExistingWorktree)
// drive the invalidation themselves so the ordering of logs and writes is
// explicit.
func isValidWorktree(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	cmd := exec.Command("git", "-C", path, "rev-parse", "--git-dir")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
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

// recordIssueWorktreeLink best-effort persists a freshly created or
// recreated worktree to bot_issue_worktrees so the Issues detail page can
// list it (#274). A nil issueLinks is treated as "persistence disabled" —
// the manager still works without the recorder so unit tests don't need
// to wire one. Insertion failures are logged at WARN but do not block the
// caller because the worktree itself is already on disk and the row can
// be repaired by the startup backfill.
func (m *WorktreeManager) recordIssueWorktreeLink(ctx context.Context, key ThreadKey, path, branch string) {
	if m.issueLinks == nil || path == "" {
		return
	}
	if err := m.issueLinks.RecordIssueWorktree(ctx, key.String(), path, branch, ""); err != nil {
		slog.WarnContext(ctx, "record issue-worktree link failed",
			"thread", key.String(),
			"event", "issue_worktree.record_failed",
			"path", path,
			"err", err,
		)
	}
}

// markIssueWorktreeRemoved best-effort flips removed_at on the row matching
// (thread_key, path) when an orphan worktree is invalidated. A nil
// issueLinks or a missing row is a no-op (MarkIssueWorktreeRemoved itself
// is idempotent), so duplicate invalidations and pre-#274 worktrees do not
// surface errors.
func (m *WorktreeManager) markIssueWorktreeRemoved(ctx context.Context, key ThreadKey, path string) {
	if m.issueLinks == nil || path == "" {
		return
	}
	if err := m.issueLinks.MarkIssueWorktreeRemoved(ctx, key.String(), path); err != nil {
		slog.WarnContext(ctx, "mark issue-worktree removed failed",
			"thread", key.String(),
			"event", "issue_worktree.mark_removed_failed",
			"path", path,
			"err", err,
		)
	}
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
