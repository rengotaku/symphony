package runner

import (
	"context"
	"fmt"
	"log/slog"

	"symphony/internal/projects"
	"symphony/internal/worktree"
)

// implHandler implements phaseHandler for PhaseImpl (the symphony poller's
// implementation pipeline). It encapsulates all impl-specific branching that
// would otherwise live as if-on-phase blocks inside Runner.Run().
type implHandler struct {
	r          *Runner
	mentionURL string
}

// OnStart registers the async backfill hook trigger as a deferred cleanup
// so it fires on every return path of Run (success or failure).
func (h *implHandler) OnStart(_ context.Context) func() {
	return h.r.triggerBackfillAsync
}

// PrepareWorktree runs the impl-phase pre-worktree sequence:
//  1. Destroy the QA pool (best-effort, so a running pool process releases
//     file handles before the worktree rename).
//  2. Try to reuse an existing PR's worktree to avoid duplicate PRs on retry.
//  3. Archive any leftover QA worktrees (warn-only for dirty paths).
//
// Returns (path, branch, nil) when step 2 finds a reusable worktree,
// bypassing AddIssueWorktree. Returns ("", "", nil) to signal the caller
// should proceed with the normal AddIssueWorktree path.
func (h *implHandler) PrepareWorktree(ctx context.Context, owner, repo string, item projects.Item, worktreeToken string) (path, branch string, err error) {
	threadTag := fmt.Sprintf("%s#%d", item.NameWithOwner, item.Number)
	h.r.destroyQAPoolBestEffort(ctx, owner, repo, item.Number)

	if path, branch := h.r.reuseExistingImplWorktree(ctx, threadTag, repo, item, worktreeToken); path != "" {
		slog.InfoContext(ctx, "worktree reused from existing PR branch",
			"thread", threadTag, "event", "runner.worktree_reused",
			"path", path, "branch", branch, "owner", owner, "repo", repo)
		h.r.recordIssueWorktreeLink(ctx, threadTag, path, branch)
		return path, branch, nil
	}

	dirtyPaths, archiveErr := worktree.ArchiveQAWorktrees(ctx, h.r.cfg.ResolveWorkspaceDir(h.r.home), repo, item.Number)
	if archiveErr != nil {
		return "", "", &preClaudeErr{
			stage: "worktree_qa_archive",
			err:   fmt.Errorf("archive QA worktrees: %w", archiveErr),
		}
	}
	if len(dirtyPaths) > 0 {
		slog.WarnContext(ctx, "QA worktrees were dirty; skipping archive and continuing impl",
			"dirty_paths", dirtyPaths)
		h.r.postDirtyQAWorktreeComment(ctx, item, dirtyPaths, h.mentionURL)
	}
	return "", "", nil
}

// WriteContext wires the impl self-declarer and delegates to
// contextFetcher.WriteImplContext which writes only the issue body and
// Tasks comment (no discussion history).
func (h *implHandler) WriteContext(ctx context.Context, owner, repo string, issueNumber int, issueBody, worktreePath string) (string, error) {
	fetcher := newContextFetcher(h.r.cfg.GetString("gh_classic_token"), h.r.rateLimitSink)
	sd := newBotSelfDeclarer(h.r.cfg, h.r.home, h.r.logDir, worktreePath, h.r.tokenSrc, h.r.headroom)
	fetcher = fetcher.withSelfDeclarer(sd)
	return fetcher.WriteImplContext(ctx, owner, repo, issueNumber, issueBody, h.r.cfg.Runner())
}

// ClaudeOptions returns a fresh --session-id UUID (never --resume) and
// resolves the impl-phase model. The UUID is also persisted to
// bot_threads.impl_session_id via implSessions so the 401 retry path has a
// durable reference across daemon restarts.
func (h *implHandler) ClaudeOptions(ctx context.Context, nameWithOwner string, issueNumber int, worktreePath string) (claudeRunOptions, error) {
	opts := h.r.resolveClaudeRunOptions(ctx, nameWithOwner, issueNumber, worktreePath, PhaseImpl)
	if h.r.cfg == nil {
		return opts, nil
	}
	model, err := ResolvePoolPhaseModel(h.r.cfg, "impl")
	if err != nil {
		return claudeRunOptions{}, fmt.Errorf("resolve model for impl phase: %w", err)
	}
	opts.Model = model
	return opts, nil
}

// PreRun is a no-op for PhaseImpl: the impl path always starts a fresh
// session and never needs /compact preflight.
func (h *implHandler) PreRun(_ context.Context, _ string, _ claudeRunOptions, _ WorkSandboxConfig) {}
