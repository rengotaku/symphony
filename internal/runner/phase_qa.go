package runner

import (
	"context"
	"log/slog"

	"symphony/internal/projects"
)

// qaHandler implements phaseHandler for PhaseQA (the bot Q&A pipeline).
// It encapsulates all QA-specific branching that would otherwise live as
// if-on-phase blocks inside Runner.Run().
type qaHandler struct {
	r *Runner
}

// OnStart is a no-op for PhaseQA: QA runs do not trigger the backfill hook.
func (h *qaHandler) OnStart(_ context.Context) func() {
	return func() {}
}

// PrepareWorktree is a no-op for PhaseQA: the QA path has no pre-worktree
// pool destroy or archive steps. The caller proceeds directly to AddIssueWorktree.
func (h *qaHandler) PrepareWorktree(_ context.Context, _, _ string, _ projects.Item, _ string) (path, branch string, err error) {
	return "", "", nil
}

// WriteContext delegates to contextFetcher.WriteContext which writes the full
// comment history and related issues/PRs (the QA path needs discussion context).
func (h *qaHandler) WriteContext(ctx context.Context, owner, repo string, issueNumber int, issueBody, _ string) (string, error) {
	fetcher := newContextFetcher(h.r.cfg.GetString("gh_classic_token"), h.r.rateLimitSink)
	return fetcher.WriteContext(ctx, owner, repo, issueNumber, issueBody, h.r.cfg.Runner())
}

// ClaudeOptions returns the QA session flags. With a SessionLookup wired,
// an existing session triggers --resume; otherwise a fresh session is used.
func (h *qaHandler) ClaudeOptions(ctx context.Context, nameWithOwner string, issueNumber int, worktreePath string) (claudeRunOptions, error) {
	return h.r.resolveClaudeRunOptions(ctx, nameWithOwner, issueNumber, worktreePath, PhaseQA), nil
}

// PreRun runs the /compact preflight when an existing session is being
// resumed. A compact failure is warn-only so a transient error cannot
// block the main run.
func (h *qaHandler) PreRun(ctx context.Context, worktreePath string, opts claudeRunOptions, sbCfg WorkSandboxConfig) {
	if opts.SessionID == "" || !opts.Resume {
		return
	}
	if err := compactPreflight(ctx, h.r.cfg.Runner(), h.r.home, worktreePath, opts.SessionID, sbCfg, ""); err != nil {
		slog.WarnContext(ctx, "compact preflight failed; proceeding without compaction", "error", err)
	}
}
