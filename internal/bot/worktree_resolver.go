package bot

import (
	"context"
	"fmt"
	"strings"

	"symphony/internal/sysevent"
	"symphony/internal/worktree"
)

// worktreeStatusResolver resolves a worktree path for a specific thread
// status. Each status (Backlog, Discussion, Commands, In Review, In Progress)
// has its own implementation. The resolved path is then cached and
// post-processed by the caller (GetOrCreate).
//
// This is distinct from the dispatcher-facing WorktreeResolver in dispatch.go,
// which includes status in its signature. Here status is implicit — each
// resolver is registered for one status in WorktreeManager.resolvers.
type worktreeStatusResolver interface {
	Resolve(ctx context.Context, key ThreadKey, token string) (string, error)
}

// backlogDiscussionCommandsResolver handles Backlog, Discussion, and Commands
// statuses. All three share the same create-on-demand path: reuse an existing
// worktree when found, otherwise EnsureMain then AddWorktree.
type backlogDiscussionCommandsResolver struct{ m *WorktreeManager }

func (r *backlogDiscussionCommandsResolver) Resolve(ctx context.Context, key ThreadKey, token string) (string, error) {
	repo := repoFromNameWithOwner(key.NameWithOwner)
	owner, _, _ := strings.Cut(key.NameWithOwner, "/")
	if p, err := r.m.findExistingWorktree(repo, key.Number); err == nil {
		// #651: update shared main to origin/<base> on resume path so
		// Claude always sees current code when re-entering a Q&A session.
		_ = worktree.UpdateMain(ctx, owner, repo, r.m.workspaceDir, token)
		return p, nil
	}
	// Ensure the main worktree exists before creating the issue worktree.
	// This is reported as a separate "worktree ensure clone" stage so an
	// operator can distinguish a clone failure (network/credentials) from
	// a worktree-add failure (branch conflict, disk space).
	if err := r.m.ensureMain(ctx, owner, repo, worktree.AddOptions{
		WorkspaceDir: r.m.workspaceDir,
		Token:        token,
	}); err != nil {
		return "", fmt.Errorf("worktree ensure clone: %w", err)
	}
	// #651: update shared main after EnsureMain confirms it exists.
	_ = worktree.UpdateMain(ctx, owner, repo, r.m.workspaceDir, token)
	addTarget := int64(key.Number)
	sysevAddEnd := r.m.sysev.Start(ctx, "worktree.AddIssueWorktree", sysevent.ScopeIssue,
		key.NameWithOwner, &addTarget, nil)
	p, branch, err := r.m.addWorktree(ctx, worktree.AddOptions{
		IssueURL:     buildIssueURL(key),
		WorkspaceDir: r.m.workspaceDir,
		Token:        token,
	})
	sysevAddEnd(err)
	if err != nil {
		return "", fmt.Errorf("worktree create: %w", err)
	}
	r.m.recordIssueWorktreeLink(ctx, key, p, branch)
	_ = worktree.WriteWorktreeMeta(p, "daemon") // best-effort: informational only
	return p, nil
}

// inReviewResolver handles the In Review status. It finds an existing worktree
// or recreates it from the remote branch when absent (the flow runner should
// have created it, but external deletion is handled via WorktreeRecreator).
type inReviewResolver struct{ m *WorktreeManager }

func (r *inReviewResolver) Resolve(ctx context.Context, key ThreadKey, token string) (string, error) {
	repo := repoFromNameWithOwner(key.NameWithOwner)
	p, findErr := r.m.findExistingWorktree(repo, key.Number)
	if findErr == nil {
		return p, nil
	}
	// Worktree was deleted externally; attempt to recreate it from the remote
	// branch. If recreation also fails, report both errors so operators can
	// distinguish "no remote branch" from other failures.
	recreated, branch, recreateErr := r.m.recreateWorktree(ctx, repo, key.Number, worktree.AddOptions{
		WorkspaceDir: r.m.workspaceDir,
		Token:        token,
	})
	if recreateErr != nil {
		return "", fmt.Errorf("worktree find: %w; worktree recreate: %v", findErr, recreateErr)
	}
	r.m.recordIssueWorktreeLink(ctx, key, recreated, branch)
	_ = worktree.WriteWorktreeMeta(recreated, "daemon") // best-effort: informational only
	return recreated, nil
}

// inProgressResolver handles the In Progress status. The symphony poller
// (internal/runner) owns the worktree lifecycle here; the bot must not create
// a new worktree as that would race with the poller and leave duplicate trees.
type inProgressResolver struct{ m *WorktreeManager }

func (r *inProgressResolver) Resolve(ctx context.Context, key ThreadKey, _ string) (string, error) {
	repo := repoFromNameWithOwner(key.NameWithOwner)
	p, findErr := r.m.findExistingWorktree(repo, key.Number)
	if findErr != nil {
		return "", fmt.Errorf("worktree: StatusInProgress requires an existing worktree owned by symphony poller (internal/runner); no symphony worktree found for issue #%d: %w", key.Number, findErr)
	}
	return p, nil
}
