package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// SessionResolver assigns a stable session_id to a thread and reports
// whether the caller should pass `--session-id` (first turn) or `--resume`
// (subsequent turns) to claude. Production wires (*SessionManager).Acquire.
type SessionResolver interface {
	Acquire(ctx context.Context, key ThreadKey) (sessionID string, isResume bool, err error)
}

// WorktreeResolver returns the on-disk path the dispatcher should chdir
// into. Production wires (*WorktreeManager).GetOrCreate via DispatcherDeps.
type WorktreeResolver interface {
	Resolve(ctx context.Context, key ThreadKey, status string) (string, error)
}

// IssueContextSource provides the issue body and recent comment history
// the prompt builder consumes.
type IssueContextSource interface {
	FetchIssueBody(ctx context.Context, thread ThreadKey) (string, error)
	FetchRecentComments(ctx context.Context, thread ThreadKey, count int) ([]Comment, error)
}

// CommentPoster abstracts (*IssueResponseClient).Post for testing.
type CommentPoster interface {
	Post(ctx context.Context, thread ThreadKey, body string) error
}

// Dispatcher wires the Q&A pipeline. It implements MentionSink so the
// existing comment poller can plug it in unchanged.
//
// On every mention it:
//  1. Resolves the per-thread session_id (new on first call, resume after).
//  2. Resolves the per-thread worktree path (new for Backlog, the symphony
//     PR worktree for In Review).
//  3. Loads the issue body + recent comments.
//  4. Renders the prompt and runs claude in the sandbox.
//  5. Posts the assistant reply to the thread; on any failure posts a
//     fallback warning so the user is not left waiting silently.
type Dispatcher struct {
	sessions  SessionResolver
	worktrees WorktreeResolver
	issues    IssueContextSource
	runner    ClaudeRunner
	poster    CommentPoster

	historyCount int
}

// DispatcherDeps groups the dispatcher's external dependencies. Each is
// required; pass nil only in tests that exercise validation directly.
type DispatcherDeps struct {
	Sessions  SessionResolver
	Worktrees WorktreeResolver
	Issues    IssueContextSource
	Runner    ClaudeRunner
	Poster    CommentPoster
}

// NewDispatcher returns a Dispatcher with the given dependencies. The
// history window defaults to PromptMaxHistory; tests can override via
// WithHistoryCount.
func NewDispatcher(deps DispatcherDeps) *Dispatcher {
	return &Dispatcher{
		sessions:     deps.Sessions,
		worktrees:    deps.Worktrees,
		issues:       deps.Issues,
		runner:       deps.Runner,
		poster:       deps.Poster,
		historyCount: PromptMaxHistory,
	}
}

// WithHistoryCount overrides the number of historical comments included in
// the prompt. Lower values are useful for tests; production keeps the
// PromptMaxHistory default.
func (d *Dispatcher) WithHistoryCount(n int) *Dispatcher {
	d.historyCount = n
	return d
}

// Handle implements MentionSink. Errors from any step are funnelled into
// postFallback so the user always receives a reply; the error is also
// returned (so the poller's error log captures the cause) but does NOT
// abort the per-thread cursor advance — the comment is still "consumed".
func (d *Dispatcher) Handle(ctx context.Context, ev MentionEvent) error {
	if d.runner == nil || d.poster == nil || d.sessions == nil || d.worktrees == nil || d.issues == nil {
		return errors.New("dispatcher: missing dependencies (sessions/worktrees/issues/runner/poster)")
	}

	sessionID, isResume, err := d.sessions.Acquire(ctx, ev.Thread)
	if err != nil {
		d.postFallback(ctx, ev, "session acquire", err)
		return fmt.Errorf("session acquire %s: %w", ev.Thread.String(), err)
	}

	worktreePath, err := d.worktrees.Resolve(ctx, ev.Thread, ev.ItemStatusOptionID)
	if err != nil {
		d.postFallback(ctx, ev, "worktree resolve", err)
		return fmt.Errorf("worktree resolve %s: %w", ev.Thread.String(), err)
	}

	body, err := d.issues.FetchIssueBody(ctx, ev.Thread)
	if err != nil {
		// Issue body is best-effort: the prompt template degrades to title +
		// comments + trigger when body is empty, so we log and continue
		// rather than blanking the user out on a transient 5xx.
		slog.WarnContext(ctx, "bot dispatch: fetch issue body failed",
			"thread", ev.Thread.String(), "error", err)
		body = ""
	}

	history, err := d.issues.FetchRecentComments(ctx, ev.Thread, d.historyCount)
	if err != nil {
		// Same rationale as body: degrade to no history rather than fail
		// the whole turn.
		slog.WarnContext(ctx, "bot dispatch: fetch comments failed",
			"thread", ev.Thread.String(), "error", err)
		history = nil
	}

	prompt := BuildPrompt(IssueContext{
		Thread:     ev.Thread,
		IssueTitle: ev.IssueTitle,
		IssueBody:  body,
		History:    history,
		Trigger:    ev,
	})

	out, err := d.runner.Run(ctx, BotRunInput{
		Thread:       ev.Thread,
		WorktreePath: worktreePath,
		SessionID:    sessionID,
		IsResume:     isResume,
		Prompt:       prompt,
	})
	if err != nil {
		d.postFallback(ctx, ev, "claude run", err)
		return fmt.Errorf("claude run %s: %w", ev.Thread.String(), err)
	}

	if err := d.poster.Post(ctx, ev.Thread, out.Reply); err != nil {
		// We still managed to compute a reply but couldn't post it. Try
		// the fallback so the user knows something went wrong.
		d.postFallback(ctx, ev, "comment post", err)
		return fmt.Errorf("post reply %s: %w", ev.Thread.String(), err)
	}

	slog.InfoContext(ctx, "bot dispatch: replied",
		"thread", ev.Thread.String(),
		"comment_id", ev.CommentID,
		"session", sessionID,
		"resume", isResume,
		"exit_code", out.ExitCode,
	)
	return nil
}

// postFallback attempts to post the user-facing warning. Errors here are
// only logged; we cannot retry indefinitely and there is no further
// channel to surface the failure to the user.
func (d *Dispatcher) postFallback(ctx context.Context, ev MentionEvent, stage string, cause error) {
	slog.WarnContext(ctx, "bot dispatch: stage failed, posting fallback",
		"thread", ev.Thread.String(), "stage", stage, "error", cause)
	if d.poster == nil {
		return
	}
	if err := d.poster.Post(ctx, ev.Thread, FormatFallback()); err != nil {
		slog.WarnContext(ctx, "bot dispatch: fallback post failed",
			"thread", ev.Thread.String(), "error", err)
	}
}

// AcquireSession is the production SessionResolver. It wraps
// SessionManager.GetOrCreate so the dispatcher can tell first-call (no
// row) from resume (row exists).
type acquireSession struct {
	mgr   *SessionManager
	store SessionStore
}

// NewSessionResolver returns a SessionResolver backed by SessionManager.
// Knowing whether a session already existed requires reading the store
// before GetOrCreate creates the row, so the resolver holds both pieces.
func NewSessionResolver(mgr *SessionManager, store SessionStore) SessionResolver {
	return &acquireSession{mgr: mgr, store: store}
}

func (a *acquireSession) Acquire(ctx context.Context, key ThreadKey) (sessionID string, isResume bool, err error) {
	st, _, err := a.store.Get(ctx, key)
	if err != nil {
		return "", false, fmt.Errorf("session lookup: %w", err)
	}
	hadSession := st.SessionID != ""
	id, err := a.mgr.GetOrCreate(ctx, key)
	if err != nil {
		return "", false, err
	}
	return id, hadSession, nil
}

// NewWorktreeResolver adapts (*WorktreeManager).GetOrCreate to the
// dispatcher's narrower WorktreeResolver interface. The dispatcher does
// not know the PR number (it would require a separate query), so we pass
// 0 — WorktreeManager treats prNumber as informational.
func NewWorktreeResolver(mgr *WorktreeManager) WorktreeResolver {
	return &worktreeResolver{mgr: mgr}
}

type worktreeResolver struct {
	mgr *WorktreeManager
}

func (w *worktreeResolver) Resolve(ctx context.Context, key ThreadKey, status string) (string, error) {
	return w.mgr.GetOrCreate(ctx, key, status, 0)
}
