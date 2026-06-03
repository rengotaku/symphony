// Package runner implements the bubblewrap sandbox + claude -p execution pipeline.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/projects"
	"symphony/internal/proxy"
	"symphony/internal/ratelimit"
	"symphony/internal/runner/ghclient"
	"symphony/internal/runner/sandboxauth"
	"symphony/internal/workflow"
	"symphony/internal/worktree"
)

// ErrRolledBackToBacklog is returned by Run when ErrNoTasksLinkMarker was
// detected and the rollback handler successfully rolled the item back to Backlog.
// The symphony poller checks for this error to flip to Backlog (not Failed).
var ErrRolledBackToBacklog = errors.New("item rolled back to Backlog: no skip-tasks marker found")

// RunFailedError is returned by Run when the runner fails with a known cause.
// It carries the failure cause string so the poller can decide whether to call
// FailedResetHandler.ResetOnFailed. The poller uses errors.As to extract it; a
// missing RunFailedError means an unknown cause — treat as non-auto (infra).
type RunFailedError struct {
	Cause string
	Err   error
}

func (e *RunFailedError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "runner failed (cause=" + e.Cause + ")"
}

func (e *RunFailedError) Unwrap() error { return e.Err }

// ReadyRollbackHandler handles the case where a Ready item has no skip-tasks
// or tasks-link marker. It posts a guide comment and records a rollback event.
type ReadyRollbackHandler interface {
	// Rollback performs the rollback. Returns (true, nil) when rollback was
	// performed for the first time, (false, nil) when the idempotency guard
	// prevents a repeat, or (false, err) on failure.
	//
	// The runner treats both performed=true and performed=false (no error) as
	// "return ErrRolledBackToBacklog". The guard-fired case (performed=false)
	// means the item was previously rolled back but was re-raised to Ready
	// without a marker again; the correct response is still to flip to Backlog.
	// postPreClaudeFailureComment is intentionally skipped in both cases to
	// avoid duplicate comments (the guide was already posted on the first run).
	Rollback(ctx context.Context, nameWithOwner string, issueNumber int) (performed bool, err error)
}

// codingInstallTokenMinTTL is the freshness floor for GH_TOKEN injected into
// the coding sandbox: a token minted just before launch must still be valid
// for at least this long, otherwise we force-mint a fresh one. The value
// must match the bot path (botInstallTokenMinTTL in internal/bot/runner.go);
// keeping them in sync is part of the #76 spec.
const codingInstallTokenMinTTL = 10 * time.Minute

// NoPRCreatedPrepend is prepended to the prompt when the previous run failed
// with cause "no_pr_created" and this is a retry (attempt >= 2). Exported so
// tests can assert against the exact string without duplicating it.
const NoPRCreatedPrepend = "前回の run では commit 忘れまたは PR 未作成で失敗しています。必ず `git commit` の後に `gh pr create` を実行してください。\n\n"

// Phase identifies which pipeline is driving the run.
type Phase uint8

const (
	// PhaseImpl is the symphony poller's implementation path (Ready → In progress).
	// resolveClaudeRunOptions always issues a fresh --session-id UUID; the Q&A
	// session is never resumed. Existing QA worktrees are archived before the
	// impl worktree is created. Context is limited to issue body + Tasks comment.
	PhaseImpl Phase = iota
	// PhaseQA is the bot Q&A path. resolveClaudeRunOptions may --resume an
	// existing session. This is kept for completeness; runner.Run is only ever
	// called by the symphony poller (PhaseImpl).
	PhaseQA
)

// RunOptions configures optional per-run behaviour on top of the fixed
// stream-json / sandbox pipeline.
type RunOptions struct {
	// Attempt is the 1-based attempt number. Zero is treated as 1 (first run).
	Attempt int
	// PrevCause is the cause of the immediately preceding run (empty if first run).
	// Used to decide whether to prepend the no_pr_created reminder.
	PrevCause string
	// Phase identifies whether this is an impl run (PhaseImpl, the default) or a
	// Q&A run (PhaseQA). The symphony poller always uses PhaseImpl.
	Phase Phase
	// MentionURL is the HTML URL of the GitHub comment that triggered this run
	// (e.g. the @-mention that caused the issue to enter Ready status). When
	// non-empty it is prepended as a reply-to blockquote header on comment
	// bodies posted during the run. Empty means no header is added.
	MentionURL string
}

// installTokenSource is the slice of bot.InstallationTokenSource the coding
// flow actually consumes. Defining a local interface (rather than importing
// the bot package) avoids the import cycle that would form if internal/bot
// — which already imports internal/runner — were a dependency here.
type installTokenSource interface {
	InstallationTokenWithMinTTL(ctx context.Context, minRemaining time.Duration) (string, error)
	// ForceFreshInstallationToken bypasses the token cache and mints a fresh
	// token directly from the JWT. Used by the worktree fetch 401 retry path
	// (#288) when a cached-but-revoked token must be replaced.
	ForceFreshInstallationToken(ctx context.Context) (string, error)
}

// PoolDestroyer is the runner-package-local view of the per-issue pool
// destroy API. Defining it here (rather than importing internal/runner/pool)
// keeps internal/runner pool-agnostic and avoids the import cycle
// runner → pool → runner (pool consumes BuildWorkSandboxConfig).
//
// Wired via WithPoolDestroyer from cmd/daemon.go using a thin adapter onto
// *pool.Manager. Best-effort by contract: errors are logged at the call
// site but never abort the surrounding phase transition.
type PoolDestroyer interface {
	DestroyQAPool(ctx context.Context, owner, repo string, issueNumber int, reason string) error
}

// IssueLinkRecorder persists issue↔worktree links so the Issues detail page
// can render an accurate per-issue worktree list (#531). Defined locally
// (rather than importing internal/bot) to avoid an import cycle: internal/bot
// already imports internal/runner. Structurally satisfied by *metrics.Store.
// Wired via WithIssueLinkRecorder; nil disables persistence (no-op).
type IssueLinkRecorder interface {
	RecordIssueWorktree(ctx context.Context, threadKey, path, branch, head string) error
}

// Runner executes the work for a single GitHub Project item.
// It satisfies symphony.Runner via Run(ctx, item) error.
type Runner struct {
	cfg      *config.Config
	home     string
	logDir   string
	recorder *metrics.Recorder // nil は許容（記録しない）
	tokenSrc installTokenSource
	// sessions resolves a thread's existing Claude session_id so the flow
	// can `--resume` instead of starting fresh when a bot mention has
	// already opened a conversation in the same worktree (#89). nil is
	// allowed: the flow then runs with a fresh session, as it did
	// pre-#89.
	sessions SessionLookup
	// implSessions persists the impl-phase session UUID to bot_threads so the
	// 401 retry path can reference it. nil is allowed (observability only;
	// the retry still works via claudeOpts.SessionID held in memory).
	implSessions ImplSessionStore
	// rateLimitState is the shared rate-limit posture state. When set, the
	// runner notifies it on every rate_limit_event so the poller can suppress
	// new dispatch during warning/exceeded periods. nil disables notification.
	rateLimitState *ratelimit.State
	// poolDestroyer drops the qa pool for an issue when the impl phase
	// starts (#232 Discussion→Ready hook). nil disables the call — that's
	// the SYMPHONY_POOL_ENABLED=false default path, where no pool exists
	// to destroy.
	poolDestroyer PoolDestroyer
	// rateLimitSink receives GitHub API rate limit observations captured from
	// X-RateLimit-* response headers. nil disables recording (observability
	// only; core dispatch is unaffected).
	rateLimitSink projects.RateLimitSink
	// ghClient wraps gh CLI calls so each invocation is recorded in the
	// github_api_calls table. nil disables recording (gh still works via
	// plain exec).
	ghClient *ghclient.Client
	// rollbackHandler handles Ready items that have no skip-tasks or tasks-link
	// marker. When non-nil it is called before the standard pre-claude failure
	// path so the item can be rolled back to Backlog instead of failing.
	rollbackHandler ReadyRollbackHandler
	// issueLinks persists issue↔worktree links to bot_issue_worktrees so the
	// Issues detail page lists runner-created worktrees (#531). nil is allowed:
	// the runner still works without the recorder; recording is a no-op.
	issueLinks IssueLinkRecorder
	// backfillHook is called asynchronously in a new goroutine immediately after
	// a PhaseImpl run completes (success or failure). It is used to trigger a
	// best-effort bot_issue_worktrees backfill sweep (#563). nil disables the
	// call. The hook receives an independent context with a 5-minute timeout so
	// it is not affected by the runner ctx being cancelled on return.
	backfillHook func(context.Context)
	// headroom gates ANTHROPIC_BASE_URL injection (#629). nil (the disabled
	// default) or unhealthy → no injection, so claude reaches api.anthropic.com
	// directly exactly as before. Healthy → the flow run routes model calls
	// through the headroom proxy.
	headroom HeadroomProvider
}

// NewRunner creates a Runner.
// recorder が nil の場合は metrics の記録を行わない。
// tokenSrc must be a working bot.InstallationTokenSource — the coding flow's
// sandbox GH_TOKEN is now exclusively the GitHub App installation token (#76),
// so a nil source is a hard configuration error.
func NewRunner(cfg *config.Config, recorder *metrics.Recorder, tokenSrc installTokenSource) (*Runner, error) {
	if tokenSrc == nil {
		return nil, fmt.Errorf("runner: installation token source is required (sandbox GH_TOKEN is now the GitHub App installation token; wire bot.NewInstallationTokenSource)")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("get home dir: %w", err)
	}
	return &Runner{
		cfg:      cfg,
		home:     home,
		logDir:   filepath.Join(home, ".config", "symphony"),
		recorder: recorder,
		tokenSrc: tokenSrc,
	}, nil
}

// WithSessionLookup enables the #89 session-sharing path: when set, Run
// will look up the thread's existing session_id and pass `--resume` to
// claude instead of starting a fresh session, after a /compact preflight
// keeps the inherited context within budget. Callers pass nil (or omit
// the call entirely) to keep the pre-#89 behaviour of always running
// claude with a fresh, anonymous session.
func (r *Runner) WithSessionLookup(s SessionLookup) *Runner {
	r.sessions = s
	return r
}

// WithImplSessionStore wires the impl-phase session persistence. When set,
// Run writes the newly issued impl UUID to bot_threads.impl_session_id before
// calling claude, so the 401 retry path has a durable reference even across
// daemon restarts. Nil (the default) skips the DB write; the retry still
// works via the in-memory claudeOpts.SessionID.
func (r *Runner) WithImplSessionStore(s ImplSessionStore) *Runner {
	r.implSessions = s
	return r
}

// WithRateLimitState wires the shared rate-limit posture state. When set,
// every rate_limit_event observed in the claude stream is forwarded to s so
// the poller can suppress new dispatch during warning/exceeded periods.
func (r *Runner) WithRateLimitState(s *ratelimit.State) *Runner {
	r.rateLimitState = s
	return r
}

// WithPoolDestroyer wires the #232 Discussion→Ready hook. When set, the
// PhaseImpl branch of Run calls destroyer.DestroyQAPool *before* archiving
// the QA worktree so the long-running pool process releases its file
// handles before the rename. nil keeps the legacy SYMPHONY_POOL_ENABLED=false
// behavior (no pool, no destroy).
func (r *Runner) WithPoolDestroyer(d PoolDestroyer) *Runner {
	r.poolDestroyer = d
	return r
}

// WithRateLimitSink wires the GitHub API rate limit recording sink. When set,
// every REST and GraphQL call made by this runner captures X-RateLimit-*
// response headers and forwards them to sink. nil disables recording.
func (r *Runner) WithRateLimitSink(sink projects.RateLimitSink) *Runner {
	r.rateLimitSink = sink
	return r
}

// WithGhClient wires the gh CLI wrapper that records each gh invocation to
// github_api_calls. When nil (the default), gh is called via plain exec and
// no recording occurs.
func (r *Runner) WithGhClient(c *ghclient.Client) *Runner {
	r.ghClient = c
	return r
}

// WithReadyRollbackHandler wires the handler that rolls a Ready item back to
// Backlog when no skip-tasks or tasks-link marker is found. When nil (the
// default), the standard pre-claude failure comment is posted instead.
func (r *Runner) WithReadyRollbackHandler(h ReadyRollbackHandler) *Runner {
	r.rollbackHandler = h
	return r
}

// WithIssueLinkRecorder wires the bot_issue_worktrees recorder (#531). When
// set, Run calls RecordIssueWorktree immediately after AddIssueWorktree or
// RecreateIssueWorktree succeeds so the Issues detail page lists the worktree
// without waiting for the startup backfill. nil disables recording.
func (r *Runner) WithIssueLinkRecorder(rec IssueLinkRecorder) *Runner {
	r.issueLinks = rec
	return r
}

// WithBackfillHook wires a hook that is called asynchronously (in a goroutine)
// immediately after every PhaseImpl run completes, regardless of success or
// failure. The hook receives a fresh context with a 5-minute timeout so the
// runner's own ctx cancellation does not abort the backfill mid-scan.
// nil (the default) disables the hook.
func (r *Runner) WithBackfillHook(fn func(context.Context)) *Runner {
	r.backfillHook = fn
	return r
}

// WithHeadroom wires the opt-in headroom proxy provider (#629). Callers pass a
// nil provider (or never call this) when headroom is disabled, leaving model
// calls on the direct path. Must receive a nil interface — not a typed-nil
// *Manager — when disabled (see HeadroomBaseURL).
func (r *Runner) WithHeadroom(h HeadroomProvider) *Runner {
	r.headroom = h
	return r
}

// triggerBackfillAsync fires r.backfillHook in a new goroutine so the runner's
// return path is never blocked. The goroutine uses an independent timeout
// context so a cancelled runner ctx does not abort the in-flight backfill.
func (r *Runner) triggerBackfillAsync() {
	if r.backfillHook == nil {
		return
	}
	hook := r.backfillHook
	go func() {
		hookCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		hook(hookCtx)
	}()
}

// recordIssueWorktreeLink persists a freshly created or recreated worktree to
// bot_issue_worktrees best-effort. A nil issueLinks or empty path is treated
// as "persistence disabled" — the run continues normally. Failures are logged
// at WARN so a broken write path is observable without aborting the run.
func (r *Runner) recordIssueWorktreeLink(ctx context.Context, threadTag, path, branch string) {
	if r.issueLinks == nil || path == "" {
		return
	}
	if err := r.issueLinks.RecordIssueWorktree(ctx, threadTag, path, branch, ""); err != nil {
		slog.WarnContext(ctx, "runner: record issue-worktree link failed",
			"thread", threadTag,
			"event", "runner.issue_worktree_record_failed",
			"path", path,
			"err", err,
		)
	}
}

// destroyQAPoolBestEffort is the runner-side adapter that issues the
// "phase-transition" destroy reason and swallows errors with a warn log
// so a transient pool failure cannot block the impl phase.
//
// Per #232 "やってはいけないこと": "DestroyAllForIssue / ArchiveReviewWorktrees
// の戻り値 error で issue close 処理を abort する". The same posture applies
// here — an orphaned pool process is recoverable; refusing to start impl is not.
func (r *Runner) destroyQAPoolBestEffort(ctx context.Context, owner, repo string, issueNumber int) {
	if r.poolDestroyer == nil {
		return
	}
	if err := r.poolDestroyer.DestroyQAPool(ctx, owner, repo, issueNumber, "phase-transition"); err != nil {
		slog.WarnContext(ctx, "pool destroy on phase transition failed",
			"owner", owner, "repo", repo, "issue", issueNumber,
			"event", "runner.pool_destroy_failed",
			"error", err,
		)
	}
}

// reuseExistingImplWorktree checks if a prior failed impl run already opened a
// PR for this issue. If so, it tries to find or recreate the associated
// worktree so the retry continues on the same branch and avoids a duplicate PR
// (#493). Returns ("", "") when no existing PR is found (normal first-run case)
// or when reuse fails — the caller should then proceed with ArchiveQAWorktrees
// + AddIssueWorktree as usual.
func (r *Runner) reuseExistingImplWorktree(ctx context.Context, threadTag, repo string, item projects.Item, worktreeToken string) (path, branch string) {
	prURL, prBranch := findOpenIssuePRs(ctx, r.ghClient, item.NameWithOwner, item.Number)
	if prURL == "" {
		return "", ""
	}
	slog.InfoContext(ctx, "runner: existing open PR found for issue; attempting worktree reuse",
		"thread", threadTag,
		"event", "runner.existing_pr_found",
		"pr", prURL,
		"branch", prBranch,
	)

	// First check whether the worktree is still on disk from the previous run.
	workspaceDir := r.cfg.ResolveWorkspaceDir(r.home)
	pattern := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-*", repo, item.Number))
	matches, _ := filepath.Glob(pattern)
	for _, p := range matches {
		if worktree.IsArchivedWorktreePath(p) {
			continue
		}
		if _, statErr := os.Stat(filepath.Join(p, ".git")); statErr == nil {
			slog.InfoContext(ctx, "runner: found existing impl worktree on disk",
				"thread", threadTag,
				"event", "runner.worktree_found_on_disk",
				"path", p,
			)
			return p, prBranch
		}
	}

	// Worktree not on disk (was archived or never created locally); recreate
	// it from the remote branch so the retry pushes to the same PR.
	recreated, recreatedBranch, recreateErr := worktree.RecreateIssueWorktree(ctx, repo, item.Number, worktree.AddOptions{
		WorkspaceDir:    workspaceDir,
		Token:           worktreeToken,
		ForceFreshToken: r.tokenSrc.ForceFreshInstallationToken,
	})
	if recreateErr != nil {
		slog.WarnContext(ctx, "runner: worktree recreate from existing PR branch failed; will create fresh worktree",
			"thread", threadTag,
			"branch", prBranch,
			"error", recreateErr,
		)
		return "", ""
	}
	return recreated, recreatedBranch
}

// Run executes one item end-to-end:
//  1. Classify issue type (skip / feat / fix / docs)
//  2. Create worktree via `wt tree add`
//  3. Fetch issue context (comments + related issues/PRs) into a temp file
//  4. Render prompt from WORKFLOW.md (with no_pr_created prepend when applicable)
//  5. Start a per-item tinyproxy on an ephemeral port (isolated deny log)
//  6. Run `claude -p` inside a bubblewrap sandbox with 30 min timeout
//  7. Find and validate PR base (must be main, DL18)
//  8. Post failure comment if run failed (DL10), including any proxy-denied FQDNs
//
// On failure the worktree is intentionally preserved (DL10).
func (r *Runner) Run(ctx context.Context, item projects.Item, opts RunOptions) error {
	attempt := opts.Attempt
	if attempt <= 0 {
		attempt = 1
	}
	threadTag := fmt.Sprintf("%s#%d", item.NameWithOwner, item.Number)
	slog.InfoContext(ctx, "runner start",
		"id", item.ID,
		"thread", threadTag,
		"event", "runner.start",
		"title", item.Title,
		"attempt", attempt,
	)

	owner, repo := splitNameWithOwner(item.NameWithOwner)

	// Trigger a best-effort backfill asynchronously whenever a PhaseImpl run
	// completes (success or failure). The goroutine uses an independent timeout
	// context so a cancelled runner ctx does not abort the in-flight scan. The
	// defer fires on all return paths including pre-claude failures, ensuring no
	// worktree created or recreated during this run is missed (#563).
	if opts.Phase == PhaseImpl {
		defer r.triggerBackfillAsync()
	}

	// 1. Classify
	taskType, err := workflow.Classify(item.Title)
	if err != nil {
		return fmt.Errorf("classify %q: %w", item.Title, err)
	}
	if taskType == workflow.TaskTypeSkip {
		slog.InfoContext(ctx, "skipping discussion item", "id", item.ID)
		return nil
	}

	// 2. Create worktree via internal/worktree (#102). Mint the
	// installation token first so it can be injected into the resolver's
	// `git clone` / `git fetch` calls as an `http.extraHeader` written to
	// a 0600 tmp gitconfig. The token never lands in argv (`ps aux`) nor
	// in the on-disk `origin` URL, and the tmp file is removed by the
	// time AddIssueWorktree returns.
	//
	// Three stages are surfaced as separate fallback stages so an operator
	// triaging a failure can tell a stale private key (install_token) from
	// a missing/bad clone (worktree_ensure_clone) from a branch conflict or
	// disk-space issue (worktree).
	worktreeToken, mintErr := r.tokenSrc.InstallationTokenWithMinTTL(ctx, codingInstallTokenMinTTL)
	if mintErr != nil {
		r.postPreClaudeFailureComment(ctx, item, "install_token", mintErr, attempt)
		return fmt.Errorf("mint installation token for worktree resolve: %w", mintErr)
	}
	ensureOpts := worktree.AddOptions{
		WorkspaceDir: r.cfg.ResolveWorkspaceDir(r.home),
		Token:        worktreeToken,
	}
	if ensureErr := worktree.EnsureMain(ctx, owner, repo, ensureOpts); ensureErr != nil {
		r.postPreClaudeFailureComment(ctx, item, "worktree_ensure_clone", ensureErr, attempt)
		return fmt.Errorf("ensure main worktree: %w", ensureErr)
	}
	// For the impl phase, drop the qa pool (#232) and then archive any
	// existing QA worktrees. The destroy must happen first so the long-
	// running pool process releases file handles before the worktree
	// rename — see #220 design comment about ordering. Dirty worktrees are
	// a hard fail (user must clean up before proceeding); clean ones are
	// renamed to _archives/<basename>_archive_qa_<ts> (#324).
	//
	// #493: Before archiving, check whether a prior failed impl run already
	// opened a PR for this issue. If so, reuse that branch's worktree to
	// prevent a second PR from being created on retry.
	var worktreePath, branchName string
	if opts.Phase == PhaseImpl {
		r.destroyQAPoolBestEffort(ctx, owner, repo, item.Number)

		worktreePath, branchName = r.reuseExistingImplWorktree(ctx, threadTag, repo, item, worktreeToken)
		if worktreePath != "" {
			slog.InfoContext(ctx, "worktree reused from existing PR branch",
				"thread", threadTag,
				"event", "runner.worktree_reused",
				"path", worktreePath,
				"branch", branchName,
				"owner", owner,
				"repo", repo,
			)
			r.recordIssueWorktreeLink(ctx, threadTag, worktreePath, branchName)
		} else {
			dirtyPaths, archiveErr := worktree.ArchiveQAWorktrees(ctx, r.cfg.ResolveWorkspaceDir(r.home), repo, item.Number)
			if archiveErr != nil {
				r.postPreClaudeFailureComment(ctx, item, "worktree_qa_archive", archiveErr, attempt)
				return fmt.Errorf("archive QA worktrees: %w", archiveErr)
			}
			if len(dirtyPaths) > 0 {
				slog.WarnContext(ctx, "QA worktrees were dirty; skipping archive and continuing impl",
					"dirty_paths", dirtyPaths)
				r.postDirtyQAWorktreeComment(ctx, item, dirtyPaths, opts.MentionURL)
			}
		}
	}

	if worktreePath == "" {
		var wtErr error
		worktreePath, branchName, wtErr = worktree.AddIssueWorktree(ctx, worktree.AddOptions{
			IssueURL:        item.URL,
			WorkspaceDir:    r.cfg.ResolveWorkspaceDir(r.home),
			Token:           worktreeToken,
			ForceFreshToken: r.tokenSrc.ForceFreshInstallationToken,
		})
		if wtErr != nil {
			r.postPreClaudeFailureComment(ctx, item, "worktree", wtErr, attempt)
			return wtErr
		}
		r.recordIssueWorktreeLink(ctx, threadTag, worktreePath, branchName)
	}
	slog.InfoContext(ctx, "worktree ready",
		"thread", threadTag,
		"event", "runner.worktree_created",
		"path", worktreePath,
		"branch", branchName,
		"owner", owner,
		"repo", repo,
	)

	// Post startup comment so branch is traceable from the issue even on retry.
	// Uses GHBotToken when configured so the comment is authored by the bot
	// account (symphony-bot-rengotaku) rather than the repo owner (#471).
	if branchName != "" {
		if postErr := newIssueCommenter(r.cfg.StartCommentToken(), r.rateLimitSink, "").postComment(
			ctx, owner, repo, item.Number,
			formatStartComment(branchName),
		); postErr != nil {
			slog.WarnContext(ctx, "post start comment failed", "error", postErr)
		}
	}

	// 3. Fetch issue context into a temp file.
	// For impl phase: only issue body + Tasks comment (no discussion history).
	// For QA phase: full comments + related issues/PRs.
	// Context file is required; failure aborts the run so Claude always has full context.
	fetcher := newContextFetcher(r.cfg.GetString("gh_classic_token"), r.rateLimitSink)
	if opts.Phase == PhaseImpl {
		// Wire the self-declare runner so WriteImplContext can generate the
		// self-declared task list for the skip-tasks fast path (#485).
		sd := newBotSelfDeclarer(r.cfg, r.home, r.logDir, worktreePath, r.tokenSrc, r.headroom)
		fetcher = fetcher.withSelfDeclarer(sd)
	}
	var contextFile string
	var fetchErr error
	preClaudeStartedAt := time.Now()
	if opts.Phase == PhaseImpl {
		contextFile, fetchErr = fetcher.WriteImplContext(ctx, owner, repo, item.Number, item.Body, r.cfg.Runner())
	} else {
		contextFile, fetchErr = fetcher.WriteContext(ctx, owner, repo, item.Number, item.Body, r.cfg.Runner())
	}
	if fetchErr != nil {
		stage := "context_fetch"
		switch {
		case errors.Is(fetchErr, ErrNoTasksLinkMarker):
			if r.handleNoMarkerRollback(ctx, item) {
				return ErrRolledBackToBacklog
			}
			stage = "tasks_marker_missing"
		case errors.Is(fetchErr, ErrEmptyIssueBody):
			stage = "empty_issue_body"
		case errors.Is(fetchErr, ErrSelfDeclareFailed):
			stage = "self_declare_failed"
		}
		r.postPreClaudeFailureComment(ctx, item, stage, fetchErr, attempt)
		r.recordPreClaudeFailure(ctx, item, taskType, stage, attempt, preClaudeStartedAt, time.Now(), worktreePath)
		return &RunFailedError{Cause: stage, Err: fmt.Errorf("fetch issue context: %w", fetchErr)}
	}
	slog.InfoContext(ctx, "issue context written",
		"thread", threadTag,
		"event", "runner.context_written",
		"path", contextFile,
	)
	defer func() { _ = os.Remove(contextFile) }()

	// 4. Render prompt
	prompt, err := workflow.Render(workflow.Load(), taskType, workflow.Data{
		IssueTitle:   item.Title,
		IssueBody:    item.Body,
		IssueURL:     item.URL,
		IssueNumber:  item.Number,
		RepoName:     item.NameWithOwner,
		WorktreePath: worktreePath,
		BaseBranch:   "main",
		ContextFile:  contextFile,
	})
	if err != nil {
		r.postPreClaudeFailureComment(ctx, item, "prompt_render", err, attempt)
		return fmt.Errorf("render prompt: %w", err)
	}

	// Prepend commit reminder when retrying after a no_pr_created failure.
	if opts.PrevCause == string(killCauseNoPR) && attempt >= 2 {
		prompt = NoPRCreatedPrepend + prompt
	}

	// 5. Start per-item tinyproxy. Ephemeral port + isolated log file so each
	// run's allow-list denials can be attributed unambiguously to this item,
	// even if multiple items run concurrently in the future.
	startedAt := time.Now()
	// attempt >= 2 appends "_attempt-N" to the item ID so retried runs get
	// distinct log file stems. attempt=1 uses the plain item ID for backward
	// compatibility with existing log parsers and history scans.
	runIDBase := item.ID
	if attempt >= 2 {
		runIDBase = item.ID + "_attempt-" + strconv.Itoa(attempt)
	}
	logBase := filepath.Join(r.logDir, "logs",
		runIDBase+"-"+strconv.FormatInt(startedAt.Unix(), 10))
	logPath := logBase + ".log"
	debugPath := logBase + "-debug.txt"
	proxyLogPath := logBase + "-proxy.log"
	eventsLogPath := logBase + "-events.jsonl"

	// 空ファイルを作成して bwrap が --bind できる状態にする。
	// hook script は run 中にここへ直接追記するため、run 後のコピーは不要。
	if err := os.MkdirAll(filepath.Dir(eventsLogPath), 0o700); err != nil {
		r.postPreClaudeFailureComment(ctx, item, "setup_log_dir", err, attempt)
		return fmt.Errorf("mkdir log dir: %w", err)
	}
	if err := os.WriteFile(eventsLogPath, nil, 0o600); err != nil {
		r.postPreClaudeFailureComment(ctx, item, "setup_log_dir", err, attempt)
		return fmt.Errorf("create events log: %w", err)
	}

	// stop-ci-check hook が CI リトライカウントを読み書きするファイル。
	// run 開始時に 0 で初期化することで前回 run の状態が持ち越されない。
	stopAttemptsPath := logBase + "-stop-attempts.txt"
	if err := os.WriteFile(stopAttemptsPath, []byte("0"), 0o600); err != nil {
		r.postPreClaudeFailureComment(ctx, item, "setup_log_dir", err, attempt)
		return fmt.Errorf("create stop attempts file: %w", err)
	}

	hosts, err := proxy.LoadAllowList()
	if err != nil {
		r.postPreClaudeFailureComment(ctx, item, "proxy", err, attempt)
		return fmt.Errorf("load allow list: %w", err)
	}
	pm, err := proxy.New(proxy.Options{LogPath: proxyLogPath, Kind: "flow", RunLogPath: logPath})
	if err != nil {
		r.postPreClaudeFailureComment(ctx, item, "proxy", err, attempt)
		return fmt.Errorf("create proxy: %w", err)
	}
	if err := pm.Start(ctx, hosts); err != nil {
		r.postPreClaudeFailureComment(ctx, item, "proxy", err, attempt)
		return fmt.Errorf("start proxy: %w", err)
	}
	defer pm.Stop()
	slog.InfoContext(ctx, "proxy started", "port", pm.Port(), "log", pm.LogPath())

	// #76: mint the sandbox GH_TOKEN from the GitHub App installation token
	// just before launch, with a 10-minute freshness floor so a long claude
	// run (`make ci`, big `git push`) does not race the token's 1-hour TTL.
	// #264: when SYMPHONY_SANDBOX_BOT_PAT is configured, use the
	// long-lived Fine-grained PAT for the sandbox's GH_TOKEN instead so
	// even a 30-minute claude run does not race the installation token's
	// ~1h TTL on its `git push` / `gh api` tail. The daemon still mints
	// installation tokens for worktree clone/fetch via http.extraHeader.
	installationToken, err := r.tokenSrc.InstallationTokenWithMinTTL(ctx, codingInstallTokenMinTTL)
	if err != nil {
		r.postPreClaudeFailureComment(ctx, item, "install_token", err, attempt)
		return fmt.Errorf("mint sandbox installation token: %w", err)
	}
	sandboxGHToken := SelectSandboxGHToken(r.cfg, installationToken)

	// #278: pre-flight — verify PAT push scope before starting a long claude run.
	// Only active when SYMPHONY_SANDBOX_BOT_PAT is set; no-op otherwise.
	if err := sandboxauth.VerifyPushScope(ctx, r.cfg.GetString("bot.sandbox_pat"), owner, repo); err != nil {
		slog.ErrorContext(ctx, "sandbox PAT scope insufficient",
			"owner", owner, "repo", repo, "required_scope", "contents:write", "error", err)
		r.postPreClaudeFailureComment(ctx, item, "sandbox_pat_scope_insufficient", err, attempt)
		return fmt.Errorf("sandbox PAT push scope pre-flight: %w", err)
	}

	// #77: coding and bot flows both call BuildWorkSandboxConfig so they
	// can never drift on bind layout. ClaudeProjectsDir is bound for
	// coding too — claude resume across runs is harmless in the coding
	// path and keeps the layout symmetric with the bot flow.
	claudeProjectsDir := claudeProjectsDirFor(r.home, worktreePath)
	if err := os.MkdirAll(claudeProjectsDir, 0o700); err != nil {
		r.postPreClaudeFailureComment(ctx, item, "setup_log_dir", err, attempt)
		return fmt.Errorf("mkdir claude projects dir: %w", err)
	}
	sbCfg := BuildWorkSandboxConfig(WorkSandboxInputs{
		Cfg:               r.cfg,
		Home:              r.home,
		WorktreePath:      worktreePath,
		SandboxGHToken:    sandboxGHToken,
		ProxyEnvVars:      pm.EnvVars(),
		HeadroomBaseURL:   HeadroomBaseURL(r.headroom),
		ContextFile:       contextFile,
		ClaudeProjectsDir: claudeProjectsDir,
		EventsLogPath:     eventsLogPath,
		StopAttemptsPath:  stopAttemptsPath,
	})

	// 5b. Refresh Claude Code OAuth token on the host so the credentials
	// mounted read-only into the sandbox will outlive the run. Without this,
	// an expired access token cannot be refreshed inside the sandbox (the
	// credentials file is RO-mounted) and the run dies with HTTP 401 before
	// any tool_use. See issue #14.
	if err := r.ensureFreshOAuth(ctx); err != nil {
		r.postPreClaudeFailureComment(ctx, item, "oauth_refresh", err, attempt)
		return fmt.Errorf("refresh oauth credentials: %w", err)
	}

	// 6. Run claude in sandbox.
	//
	// Impl phase (#175): always issues a fresh --session-id UUID; never
	// --resumes the Q&A session, so compactPreflight is skipped.
	//
	// QA phase (#89): if a bot mention has already opened a session in this
	// worktree, the flow runs `--resume <sid>` with a /compact preflight when
	// the inherited context exceeds CompactThresholdTokens.
	claudeOpts := r.resolveClaudeRunOptions(ctx, item.NameWithOwner, item.Number, worktreePath, opts.Phase)
	if opts.Phase == PhaseImpl && r.cfg != nil {
		implModel, merr := ResolvePoolPhaseModel(r.cfg, "impl")
		if merr != nil {
			return fmt.Errorf("resolve model for impl phase: %w", merr)
		}
		claudeOpts.Model = implModel
	}
	if claudeOpts.SessionID != "" && claudeOpts.Resume {
		if err := compactPreflight(ctx, r.cfg.Runner(), r.home, worktreePath, claudeOpts.SessionID, sbCfg); err != nil {
			slog.WarnContext(ctx, "compact preflight failed; proceeding without compaction", "error", err)
		}
	}
	if n := countClaudeProcesses(ctx); n > 0 {
		slog.WarnContext(ctx, "other claude processes detected, may compete for rate limit quota", "count", n)
	}

	// Build the rate-limit notify callback once per Run so both the initial
	// call and any 401 retry share the same function closure.
	rlNotify := r.buildRateLimitNotify()

	res, runErr := runClaude(ctx, r.cfg.Runner(), worktreePath, prompt, logPath, debugPath, sbCfg, claudeOpts, rlNotify)
	finishedAt := time.Now()

	// 401 retry loop: token refresh race recovery (#158).
	// max 2 retries; each retry sleeps 5 s then resumes the same session.
	// Skip retry when a PR was already created to avoid re-running after
	// a successful push that raced the token refresh.
	const auth401RetryMax = 2
	for auth401Retry := 0; auth401Retry < auth401RetryMax && runErr != nil && res.cause == killCauseClaudeAuth401; auth401Retry++ {
		resumeSessionID := res.sessionID
		if resumeSessionID == "" {
			resumeSessionID = claudeOpts.SessionID
		}
		if resumeSessionID == "" {
			slog.WarnContext(ctx, "runner: 401 detected but no session_id available for --resume, skipping retry",
				"id", item.ID, "retry_attempt", auth401Retry+1)
			break
		}
		existingPR, _ := findPRURL(ctx, r.ghClient, item.NameWithOwner, worktreePath)
		if existingPR != "" {
			slog.InfoContext(ctx, "runner: 401 detected but PR already created, skipping resume retry",
				"id", item.ID, "pr", existingPR, "retry_attempt", auth401Retry+1)
			break
		}
		slog.WarnContext(ctx, "runner: 401 auth error, sleeping before --resume retry",
			"id", item.ID, "session", resumeSessionID, "retry_attempt", auth401Retry+1)
		time.Sleep(5 * time.Second)
		retryLogBase := logBase + fmt.Sprintf("_auth401retry%d", auth401Retry+1)
		retryOpts := claudeRunOptions{SessionID: resumeSessionID, Resume: true}
		res, runErr = runClaude(ctx, r.cfg.Runner(), worktreePath, prompt,
			retryLogBase+".log", retryLogBase+"-debug.txt", sbCfg, retryOpts, rlNotify)
		finishedAt = time.Now()
	}

	if runErr != nil {
		slog.ErrorContext(ctx, "claude failed", "id", item.ID, "exit", res.exitCode, "cause", res.cause, "log", logPath)
		r.postFailureComment(ctx, item, res.exitCode, res.cause, res.rateLimitWaits, res.modifiedFiles, attempt, claudeOpts.SessionID)
		// Backfill: claude may have pushed a branch and created a PR before failing.
		// Record it so bot_issue_prs is populated even on failed runs (#498).
		if failedPRURL, _ := findPRURL(ctx, r.ghClient, item.NameWithOwner, worktreePath); failedPRURL != "" {
			r.recordIssuePR(ctx, item, failedPRURL)
		}
		r.recordRun(ctx, item, taskType, res, attempt, startedAt, finishedAt, "", worktreePath, runErr)
		return &RunFailedError{Cause: string(res.cause), Err: runErr}
	}

	// 7. Find PR and validate base (DL18)
	prURL, _ := findPRURL(ctx, r.ghClient, item.NameWithOwner, worktreePath)
	if prURL == "" {
		// No PR was created despite a successful claude run — treat as failure.
		// This prevents issues from silently transitioning to "In review" without a PR.
		noPRErr := fmt.Errorf("no PR created after run")
		slog.ErrorContext(ctx, "no PR found after run", "id", item.ID)
		r.postFailureComment(ctx, item, 1, killCauseNoPR, res.rateLimitWaits, res.modifiedFiles, attempt, claudeOpts.SessionID)
		noPRRes := res
		noPRRes.cause = killCauseNoPR
		r.recordRun(ctx, item, taskType, noPRRes, attempt, startedAt, finishedAt, "", worktreePath, noPRErr)
		return &RunFailedError{Cause: string(killCauseNoPR), Err: noPRErr}
	}

	if validateErr := validatePRBase(ctx, r.ghClient, prURL); validateErr != nil {
		closePR(ctx, r.ghClient, prURL)
		slog.ErrorContext(ctx, "invalid PR base, closed PR", "url", prURL, "error", validateErr)
		r.postFailureComment(ctx, item, 1, killCauseRuntime, res.rateLimitWaits, res.modifiedFiles, attempt, claudeOpts.SessionID)
		rtRes := res
		rtRes.cause = killCauseRuntime
		r.recordRun(ctx, item, taskType, rtRes, attempt, startedAt, finishedAt, prURL, worktreePath, validateErr)
		return &RunFailedError{Cause: string(killCauseRuntime), Err: validateErr}
	}
	slog.InfoContext(ctx, "PR created", "url", prURL)
	r.postSuccessComment(ctx, item, prURL, attempt, claudeOpts.SessionID)
	r.recordIssuePR(ctx, item, prURL)

	// 8. Check that the PR has a closing issue reference (Closes #N).
	// If missing, append `Closes #<item.Number>` to the PR body so GitHub auto-closes
	// the issue on merge, then post a report comment. If the auto-link fails
	// (e.g. permission denied), fall back to the legacy manual-hint warning.
	// This step is non-fatal: the run still succeeds either way.
	if !prClosesIssue(ctx, r.ghClient, prURL) {
		if linkedN, linkErr := linkPRToIssue(ctx, r.ghClient, prURL, item.Number); linkErr == nil {
			r.postLinkReportComment(ctx, item, prURL, linkedN, opts.MentionURL, claudeOpts.SessionID)
		} else {
			slog.WarnContext(ctx, "runner: auto-link failed, posting manual hint",
				"pr", prURL, "issue", item.Number, "error", linkErr)
			r.postWarningComment(ctx, item, prURL,
				"PR の closingIssuesReferences が空です。手動で `Closes #N` を追記してください。", opts.MentionURL, claudeOpts.SessionID)
		}
	}

	r.recordRun(ctx, item, taskType, res, attempt, startedAt, finishedAt, prURL, worktreePath, nil)
	slog.InfoContext(ctx, "runner finished", "id", item.ID, "pr", prURL)
	return nil
}

// resolveClaudeRunOptions returns the session-related claude flags for
// the current item.
//
// Impl phase (#175): always issues a fresh UUID via --session-id (never
// --resume). The UUID is written to bot_threads.impl_session_id via
// implSessions so the 401 retry path has a durable reference.
//
// QA phase (#89): without a SessionLookup wired the result is the zero
// value (pre-#89 anonymous-fresh-session). With a lookup, an existing
// session_id triggers --resume; otherwise the flow uses --session-id.
// Lookup failure is logged and treated as "no session" so a transient
// SQLite hiccup cannot break the main run.
func (r *Runner) resolveClaudeRunOptions(ctx context.Context, nameWithOwner string, issueNumber int, worktreePath string, phase Phase) claudeRunOptions {
	if phase == PhaseImpl {
		sid := uuid.NewString()
		if r.implSessions != nil {
			if err := r.implSessions.UpsertImplSession(ctx, nameWithOwner, issueNumber, sid); err != nil {
				slog.WarnContext(ctx, "impl session write failed; proceeding without persistence",
					"issue", issueNumber, "repo", nameWithOwner, "error", err)
			}
		}
		return claudeRunOptions{SessionID: sid, Resume: false}
	}
	// PhaseQA: existing --resume behaviour.
	if r.sessions == nil {
		return claudeRunOptions{}
	}
	sid, err := r.sessions.LookupSession(ctx, nameWithOwner, issueNumber)
	if err != nil {
		slog.WarnContext(ctx, "session lookup failed; falling back to fresh session", "issue", issueNumber, "repo", nameWithOwner, "error", err)
		return claudeRunOptions{}
	}
	if sid == "" {
		return claudeRunOptions{}
	}
	// If the JSONL transcript already exists, use --resume; otherwise
	// claude expects --session-id for the first turn binding.
	transcriptPath := transcriptFilePath(r.home, worktreePath, sid)
	if _, statErr := os.Stat(transcriptPath); statErr == nil {
		return claudeRunOptions{SessionID: sid, Resume: true}
	}
	return claudeRunOptions{SessionID: sid, Resume: false}
}

// recordRun は recorder が非 nil の場合に metrics を記録する。エラーは warn で握りつぶす。
func (r *Runner) recordRun(
	ctx context.Context,
	item projects.Item,
	taskType workflow.TaskType,
	res claudeOutput,
	attempt int,
	startedAt, finishedAt time.Time,
	prURL string,
	worktreePath string,
	runErr error,
) {
	if r.recorder == nil {
		return
	}

	status := "In review"
	if runErr != nil {
		status = "Failed"
	}

	// Derive RateLimitResetAt from the last rejected rate-limit event.
	var rateLimitResetAt int64
	if res.cause == killCauseRateLimitExceeded {
		for _, w := range res.rateLimitWaits {
			if w.Status == "rejected" && w.ResetsAt.Unix() > rateLimitResetAt {
				rateLimitResetAt = w.ResetsAt.Unix()
			}
		}
	}

	if attempt <= 0 {
		attempt = 1
	}
	rec := metrics.RunRecord{
		ItemID:           item.ID,
		IssueURL:         item.URL,
		Repo:             item.NameWithOwner,
		IssueKind:        string(taskType),
		Model:            claudeModel,
		RawResponse:      res.rawResponse,
		ExitCode:         res.exitCode,
		Status:           status,
		StartedAt:        startedAt,
		FinishedAt:       finishedAt,
		WorktreePath:     worktreePath,
		Cause:            string(res.cause),
		Attempt:          attempt,
		IsRetry:          attempt > 1,
		RateLimitResetAt: rateLimitResetAt,
	}

	if err := r.recorder.Record(ctx, rec); err != nil {
		slog.WarnContext(ctx, "metrics record failed", "error", err)
	}
}

// recordPreClaudeFailure records a metrics row for a failure that occurred
// before Claude was invoked (e.g. missing tasks-link marker, empty issue body).
// It is intentionally separate from recordRun so the semantics of the
// claude-execution path are never affected by this pre-claude fix.
func (r *Runner) recordPreClaudeFailure(
	ctx context.Context,
	item projects.Item,
	taskType workflow.TaskType,
	cause string,
	attempt int,
	startedAt, finishedAt time.Time,
	worktreePath string,
) {
	if r.recorder == nil {
		return
	}
	if attempt <= 0 {
		attempt = 1
	}
	rec := metrics.RunRecord{
		ItemID:       item.ID,
		IssueURL:     item.URL,
		Repo:         item.NameWithOwner,
		IssueKind:    string(taskType),
		Model:        claudeModel,
		ExitCode:     0,
		Status:       "Failed",
		StartedAt:    startedAt,
		FinishedAt:   finishedAt,
		WorktreePath: worktreePath,
		Cause:        cause,
		Attempt:      attempt,
		IsRetry:      attempt > 1,
	}
	if err := r.recorder.Record(ctx, rec); err != nil {
		slog.WarnContext(ctx, "metrics record failed (pre-claude)", "error", err)
	}
}

// recordIssuePR persists the (issue, pr) link the Issues detail page
// reads from. Best-effort by contract: a DB error is warn-logged so a
// transient SQLite hiccup never fails the runner's success path. The
// thread_key matches bot.ThreadKey.String() — keep the format aligned
// with internal/bot/types.go so the API joins these rows correctly.
func (r *Runner) recordIssuePR(ctx context.Context, item projects.Item, prURL string) {
	if r.recorder == nil || prURL == "" {
		return
	}
	prNumber := parsePRNumberFromURL(prURL)
	if prNumber <= 0 {
		slog.WarnContext(ctx, "skip issue-pr record: cannot parse PR number from URL", "url", prURL)
		return
	}
	threadKey := fmt.Sprintf("%s#%d", item.NameWithOwner, item.Number)
	if err := r.recorder.RecordIssuePR(ctx, threadKey, prNumber, prURL); err != nil {
		slog.WarnContext(ctx, "record issue-pr link failed",
			"thread", threadKey, "pr", prNumber, "error", err)
	}
}

// ensureFreshOAuth refreshes ~/.claude/.credentials.json on the host if the
// access token would not survive a run of ClaudeTimeout. If the credentials
// file is absent (e.g., user has not logged in via claude-code), this is a
// no-op — the sandbox `--ro-bind-try` will likewise tolerate the absence and
// claude itself will surface the auth error. The path is fixed because
// claude-code only reads from this single location.
func (r *Runner) ensureFreshOAuth(ctx context.Context) error {
	path := filepath.Join(r.home, ".claude", ".credentials.json")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			slog.WarnContext(ctx, "claude credentials file absent, skipping oauth refresh", "path", path)
			return nil
		}
		return fmt.Errorf("stat credentials: %w", err)
	}
	return ensureFreshOAuthToken(ctx, path, defaultOAuthRefresher(nil), r.cfg.GetDuration("runner.claude_timeout"))
}

// handleNoMarkerRollback processes the ErrNoTasksLinkMarker case from the context
// fetcher. It returns true when the caller should return ErrRolledBackToBacklog
// (poller flips item to Backlog); false when the normal pre-claude failure path
// should proceed.
//
// Both a fresh rollback (performed=true) and an idempotency-guard fire
// (performed=false, err=nil) return true. The guard case means the item was
// previously rolled back but re-raised to Ready without a marker — the correct
// response is still to flip to Backlog (Bug 2 fix, #542). postPreClaudeFailureComment
// is not called in either case: the guide comment was already posted on the first run.
func (r *Runner) handleNoMarkerRollback(ctx context.Context, item projects.Item) bool {
	if r.rollbackHandler == nil {
		return false
	}
	performed, rbErr := r.rollbackHandler.Rollback(ctx, item.NameWithOwner, item.Number)
	if rbErr != nil {
		slog.WarnContext(ctx, "runner: ready rollback failed", "item", item.ID, "error", rbErr)
		return false
	}
	if !performed {
		slog.InfoContext(ctx, "runner: ready rollback guard already applied — flipping to Backlog without duplicate comment",
			"item", item.ID, "event", "runner.ready_rollback_guard_reapplied")
	}
	return true
}

// postPreClaudeFailureComment posts a comment to the issue when a pre-claude step fails.
// Failures to post are logged as warnings and do not abort the caller.
// Session ID is not yet available at this stage, so no session footer is appended.
func (r *Runner) postPreClaudeFailureComment(ctx context.Context, item projects.Item, stage string, err error, attempt int) {
	slog.WarnContext(ctx, "pre-claude failure", "stage", stage, "error", err)
	maxAttempts := r.cfg.GetInt("runner.retry.max_attempts")
	owner, repo := splitNameWithOwner(item.NameWithOwner)
	body := formatPreClaudeFailureCommentWithGuidance(stage, stageToSummary(stage), attempt, maxAttempts)
	if postErr := newIssueCommenter(r.cfg.GetString("gh_classic_token"), r.rateLimitSink, "").postComment(ctx, owner, repo, item.Number, body); postErr != nil {
		slog.WarnContext(ctx, "post pre-claude failure comment failed", "stage", stage, "error", postErr)
	}
}

func (r *Runner) postFailureComment(ctx context.Context, item projects.Item, exitCode int, cause killCause, rateLimitWaits []rateLimitWait, modifiedFiles, attempt int, sessionID string) {
	maxAttempts := r.cfg.GetInt("runner.retry.max_attempts")
	var rateLimitResetAt int64
	if cause == killCauseRateLimitExceeded {
		for _, w := range rateLimitWaits {
			if w.Status == "rejected" && w.ResetsAt.Unix() > rateLimitResetAt {
				rateLimitResetAt = w.ResetsAt.Unix()
			}
		}
	}
	owner, repo := splitNameWithOwner(item.NameWithOwner)
	body := formatFailureComment(exitCode, cause, rateLimitWaits, modifiedFiles, attempt, maxAttempts, rateLimitResetAt)
	if err := newIssueCommenter(r.cfg.GetString("gh_classic_token"), r.rateLimitSink, sessionID).postComment(ctx, owner, repo, item.Number, body); err != nil {
		slog.ErrorContext(ctx, "post failure comment failed", "error", err)
	}
}

// postSuccessComment posts a best-effort comment to the issue when a PR is created
// successfully. The attempt N/M suffix is shown only for retried runs (attempt >= 2).
// Posting failure is warn-only and does not affect the run's success status.
func (r *Runner) postSuccessComment(ctx context.Context, item projects.Item, prURL string, attempt int, sessionID string) {
	maxAttempts := r.cfg.GetInt("runner.retry.max_attempts")
	owner, repo := splitNameWithOwner(item.NameWithOwner)
	body := formatSuccessComment(prURL, attempt, maxAttempts)
	if err := newIssueCommenter(r.cfg.GetString("gh_classic_token"), r.rateLimitSink, sessionID).postComment(ctx, owner, repo, item.Number, body); err != nil {
		slog.WarnContext(ctx, "post success comment failed", "error", err)
	}
}

func splitNameWithOwner(nameWithOwner string) (owner, repo string) {
	owner, repo, _ = strings.Cut(nameWithOwner, "/")
	return
}

// buildRateLimitNotify returns a callback function that forwards rate-limit
// events to r.rateLimitState. Returns nil when rateLimitState is not wired.
func (r *Runner) buildRateLimitNotify() func(string, time.Time) {
	if r.rateLimitState == nil {
		return nil
	}
	s := r.rateLimitState
	return func(status string, resetAt time.Time) {
		switch status {
		case "allowed_warning":
			s.RecordWarning(time.Now())
		case "rejected":
			s.RecordExceeded(time.Now(), resetAt)
		}
	}
}

// postDirtyQAWorktreeComment posts an informational comment when dirty QA
// worktrees are detected at impl-phase start. The impl run is not aborted
// (#335), but the user is notified so they can commit or inspect the changes.
// Failures to post are logged as warnings and do not abort the caller.
// Session ID is not yet available at this stage, so no session footer is appended.
func (r *Runner) postDirtyQAWorktreeComment(ctx context.Context, item projects.Item, dirtyPaths []string, replyToURL string) {
	owner, repo := splitNameWithOwner(item.NameWithOwner)
	body := FormatReplyTo(formatDirtyQAWorktreeComment(dirtyPaths), replyToURL)
	if postErr := newIssueCommenter(r.cfg.GetString("gh_classic_token"), r.rateLimitSink, "").postComment(ctx, owner, repo, item.Number, body); postErr != nil {
		slog.WarnContext(ctx, "post dirty QA worktree comment failed", "error", postErr)
	}
}

// postWarningComment posts a non-fatal warning on the issue when the PR is missing
// a Closes #N reference.
func (r *Runner) postWarningComment(ctx context.Context, item projects.Item, prURL, message, replyToURL, sessionID string) {
	owner, repo := splitNameWithOwner(item.NameWithOwner)
	body := FormatReplyTo(formatWarningComment(prURL, message), replyToURL)
	if err := newIssueCommenter(r.cfg.GetString("gh_classic_token"), r.rateLimitSink, sessionID).postComment(ctx, owner, repo, item.Number, body); err != nil {
		slog.WarnContext(ctx, "post warning comment failed", "error", err)
	}
}

// postLinkReportComment posts a non-fatal report on the issue confirming that
// the runner auto-linked the PR back to this issue via `Closes #N`.
func (r *Runner) postLinkReportComment(ctx context.Context, item projects.Item, prURL string, issueNumber int, replyToURL, sessionID string) {
	owner, repo := splitNameWithOwner(item.NameWithOwner)
	body := FormatReplyTo(formatLinkReportComment(prURL, issueNumber), replyToURL)
	if err := newIssueCommenter(r.cfg.GetString("gh_classic_token"), r.rateLimitSink, sessionID).postComment(ctx, owner, repo, item.Number, body); err != nil {
		slog.WarnContext(ctx, "post auto-link report comment failed", "error", err)
	}
}
