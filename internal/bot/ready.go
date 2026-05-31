package bot

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/runner"
)

// ReadyFlipDispatcher dispatches a daemon run for items that have just entered
// Ready status.
type ReadyFlipDispatcher interface {
	Dispatch(ctx context.Context, item Item) error
}

// ReadyFlipStore is the DB interface ReadyFlipRunner needs for thread-level state.
type ReadyFlipStore interface {
	GetLastSeenStatus(ctx context.Context, key ThreadKey) (string, error)
	SetLastSeenStatus(ctx context.Context, key ThreadKey, status string) error
}

// ReadyFlipMetrics records one metrics row per Ready flip run.
type ReadyFlipMetrics interface {
	Insert(ctx context.Context, row metrics.Row) error
}

// ReadyFlipCommentPoster extends CommentPoster with PostGetID so the runner
// can post the result comment and retrieve its GitHub ID.
type ReadyFlipCommentPoster interface {
	CommentPoster
	PostGetID(ctx context.Context, thread ThreadKey, body string) (int64, error)
}

// ReadyFlipRunner implements ReadyFlipDispatcher. It:
//  1. Checks if the item was already in Ready (re-entry guard via SetLastSeenStatus).
//  2. Fetches the issue body to find the Tasks comment URL.
//  3. Runs Claude with the Tasks comment as context.
//  4. Posts the result.
type ReadyFlipRunner struct {
	cfg          *config.Config
	home         string
	logDir       string
	hc           *http.Client
	store        ReadyFlipStore
	metricsStore ReadyFlipMetrics
	poster       ReadyFlipCommentPoster
	tokenSource  InstallationTokenSource

	newSessionID func() string
	runFn        func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)
	events       *EventRecorder
}

// NewReadyFlipRunner creates a ReadyFlipRunner.
func NewReadyFlipRunner(
	cfg *config.Config,
	home string,
	store ReadyFlipStore,
	metricsStore ReadyFlipMetrics,
	poster ReadyFlipCommentPoster,
	tokenSource InstallationTokenSource,
) *ReadyFlipRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &ReadyFlipRunner{
		cfg:          cfg,
		home:         home,
		logDir:       filepath.Join(home, ".config", "symphony", "logs", "ready"),
		hc:           hc,
		store:        store,
		metricsStore: metricsStore,
		poster:       poster,
		tokenSource:  tokenSource,
		newSessionID: uuid.NewString,
	}
}

// WithRunFn overrides the underlying runner.RunBot call for tests.
func (r *ReadyFlipRunner) WithRunFn(fn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)) *ReadyFlipRunner {
	r.runFn = fn
	return r
}

// WithEventRecorder attaches a bot_events recorder.
func (r *ReadyFlipRunner) WithEventRecorder(ev *EventRecorder) *ReadyFlipRunner {
	r.events = ev
	return r
}

// Dispatch implements ReadyFlipDispatcher.
func (r *ReadyFlipRunner) Dispatch(ctx context.Context, item Item) error {
	if r.runFn == nil {
		r.runFn = runner.RunBot
	}

	owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("ready flip: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	lastSeen, err := r.store.GetLastSeenStatus(ctx, item.Thread)
	if err != nil {
		return fmt.Errorf("ready flip: get last seen status: %w", err)
	}

	// Re-entry guard: already dispatched for this Ready transition.
	if lastSeen == r.cfg.GetString("status_ready_id") {
		slog.InfoContext(ctx, "ready flip: already dispatched, skipping",
			"item", item.ProjectItemID, "thread", item.Thread.String(), "event", "bot.ready_flip.skip")
		r.events.Record(ctx, item.Thread, "bot.ready_flip.skip", WithEventActor("system"))
		return nil
	}

	// Update last_seen_status to Ready immediately to prevent re-fire.
	if setErr := r.store.SetLastSeenStatus(ctx, item.Thread, r.cfg.GetString("status_ready_id")); setErr != nil {
		slog.WarnContext(ctx, "ready flip: set last seen status failed",
			"item", item.ProjectItemID, "error", setErr)
	}

	// Fetch issue body to detect skip-tasks marker (#206) and tasks-link marker.
	var tasksCommentID int64
	issueBody, fetchErr := FetchIssueBody(ctx, r.hc, owner, repo, item.Thread.Number)
	if fetchErr != nil {
		slog.WarnContext(ctx, "ready flip: issue fetch failed",
			"item", item.ProjectItemID, "error", fetchErr)
	} else {
		// #206: skip-tasks fast path defers impl to symphony.Poller (which reads
		// the body directly via context_fetcher). Bail out so we don't post a
		// misleading "Tasks コメントが見つかりません" warning or fire a parallel
		// bot impl session.
		if HasSkipTasksMarker(issueBody) {
			slog.InfoContext(ctx, "ready flip: skip-tasks marker detected, deferring to symphony poller",
				"item", item.ProjectItemID, "thread", item.Thread.String(), "event", "bot.ready_flip.skip_tasks")
			r.events.Record(ctx, item.Thread, "bot.ready_flip.skip_tasks", WithEventActor("system"))
			return nil
		}
		if id, ok := ParseTasksLinkMarker(issueBody); ok {
			tasksCommentID = id
		}
	}

	if tasksCommentID == 0 {
		alias := "symphony"
		if len(r.cfg.GetStringSlice("bot.mention_aliases")) > 0 {
			alias = strings.TrimPrefix(r.cfg.GetStringSlice("bot.mention_aliases")[0], "@")
		}
		msg := fmt.Sprintf("Tasks コメントが見つかりません。先に `@%s:opus tasks` を実行してください。", alias)
		if postErr := r.poster.Post(ctx, item.Thread, msg); postErr != nil {
			slog.WarnContext(ctx, "ready flip: post warning failed", "item", item.ProjectItemID, "error", postErr)
		}
		return nil
	}

	issueURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, item.Thread.Number)
	tasksCommentURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d#issuecomment-%d",
		owner, repo, item.Thread.Number, tasksCommentID)

	prompt := fmt.Sprintf("Tasks を実装してください。\n\nTasks comment: %s", tasksCommentURL)

	workDir := filepath.Join(r.home, ".config", "symphony", "ready", safeFilename(item.Thread.String()))
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return r.postError(ctx, item, fmt.Errorf("mkdir work dir: %w", err))
	}
	projectsDir, err := EnsureClaudeProjectsDir(r.home, workDir)
	if err != nil {
		return r.postError(ctx, item, fmt.Errorf("ensure projects dir: %w", err))
	}

	if r.tokenSource == nil {
		return r.postError(ctx, item, fmt.Errorf("no installation token source configured"))
	}
	installToken, mintErr := r.tokenSource.InstallationTokenWithMinTTL(ctx, 10*time.Minute)
	if mintErr != nil {
		return r.postError(ctx, item, fmt.Errorf("mint installation token: %w", mintErr))
	}

	sessionID := r.newSessionID()
	logPath := filepath.Join(r.logDir, fmt.Sprintf("ready-%s-%d.log",
		safeFilename(item.Thread.String()), time.Now().Unix()))
	_ = os.MkdirAll(r.logDir, 0o700)
	// #201: same SYMPHONY_EVENT_LOG contract as the other dispatchers; the
	// fallback would write `.symphony-events.jsonl` into the bot worktree.
	eventsLogPath, eventsErr := ensureEventsLogPath(logPath)
	if eventsErr != nil {
		return r.postError(ctx, item, fmt.Errorf("ensure events log: %w", eventsErr))
	}

	const readyModelAlias = "opus"
	resolvedModel := runner.ResolveModel(r.cfg, readyModelAlias)

	progressMsg := fmt.Sprintf("🔄 Ready フリップを検知しました。実装を開始します (model: %s)。完了までしばらくお待ちください。", resolvedModel)
	if progressErr := r.poster.Post(ctx, item.Thread, progressMsg); progressErr != nil {
		slog.WarnContext(ctx, "ready flip: progress comment post failed",
			"item", item.ProjectItemID, "error", progressErr)
	}

	slog.InfoContext(ctx, "ready flip: dispatching run",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"event", "bot.ready_flip.start",
	)
	r.events.Record(ctx, item.Thread, "bot.ready_flip.start", WithEventActor("bot"))

	startedAt := time.Now()
	res, runErr := r.runFn(ctx, runner.BotRunOptions{
		Cfg:               r.cfg,
		Home:              r.home,
		WorktreePath:      workDir,
		ClaudeProjectsDir: projectsDir,
		SessionID:         sessionID,
		Resume:            false,
		Prompt:            prompt,
		LogPath:           logPath,
		EventsLogPath:     eventsLogPath,
		Timeout:           DefaultBotTimeout,
		InstallationToken: installToken,
		ModelAlias:        readyModelAlias,
	})
	finishedAt := time.Now()

	status := "success"
	if runErr != nil {
		status = "error"
	}
	_ = r.metricsStore.Insert(ctx, metrics.Row{
		ItemID:       item.ProjectItemID,
		IssueURL:     issueURL,
		Repo:         item.Thread.NameWithOwner,
		IssueKind:    "ready_flip",
		Model:        resolvedModel,
		InputTokens:  res.InputTokens,
		OutputTokens: res.OutputTokens,
		DurationSec:  int64(finishedAt.Sub(startedAt).Seconds()),
		ExitCode:     res.ExitCode,
		Status:       status,
		StartedAt:    startedAt.Format(time.RFC3339),
		FinishedAt:   finishedAt.Format(time.RFC3339),
		Attempt:      1,
	})

	if runErr != nil {
		return r.postError(ctx, item, runErr)
	}

	if res.Reply == "" {
		slog.InfoContext(ctx, "ready flip: run complete (no reply to post)",
			"item", item.ProjectItemID, "thread", item.Thread.String())
	} else {
		if _, postErr := r.poster.PostGetID(ctx, item.Thread, res.Reply); postErr != nil {
			slog.WarnContext(ctx, "ready flip: result comment post failed",
				"item", item.ProjectItemID, "error", postErr)
		}
	}

	slog.InfoContext(ctx, "ready flip: run complete",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"event", "bot.ready_flip.complete",
		"input_tokens", res.InputTokens,
		"output_tokens", res.OutputTokens,
	)
	r.events.Record(ctx, item.Thread, "bot.ready_flip.complete", WithEventActor("bot"))
	return nil
}

// postError posts an error comment and returns the original error.
func (r *ReadyFlipRunner) postError(ctx context.Context, item Item, cause error) error {
	body := fmt.Sprintf("⚠️ Ready フリップ処理中にエラーが発生しました (cause: %s)。", cause)
	if postErr := r.poster.Post(ctx, item.Thread, body); postErr != nil {
		slog.WarnContext(ctx, "ready flip: error comment post failed",
			"item", item.ProjectItemID, "error", postErr)
	}
	return cause
}
