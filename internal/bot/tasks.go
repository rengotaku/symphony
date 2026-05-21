package bot

import (
	"context"
	"encoding/json"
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

// TasksDispatcher dispatches Tasks generation runs for Project v2 items and
// records observed statuses for non-Tasks items so Discussion → Tasks
// re-entry triggers re-generation (#145).
type TasksDispatcher interface {
	// Dispatch processes a Tasks-status item: generates a task breakdown
	// comment on first/re-entry, or silent-skips on subsequent ticks.
	Dispatch(ctx context.Context, item Item) error
	// RecordStatus updates the observed status for a non-Tasks item so that
	// a future Discussion → Tasks transition is correctly detected. Called
	// by the poller for every item NOT in Tasks status.
	RecordStatus(ctx context.Context, item Item) error
}

// tasksKind is the issue_kind value stored in the metrics table for Tasks runs.
const tasksKind = "tasks"

// tasksCommentHeader is the fixed prefix on every Tasks breakdown comment.
const tasksCommentHeader = "📋 Tasks 自動生成"

// TasksStore is the DB interface the Tasks runner needs for thread-level state.
// An interface keeps the dependency injectable for tests.
type TasksStore interface {
	// GetTasksState returns last_seen_status and tasks_comment_id for a thread.
	// Returns ("", 0, nil) when the row does not exist.
	GetTasksState(ctx context.Context, key ThreadKey) (lastSeenStatus string, tasksCommentID int64, err error)
	// SetLastSeenStatus updates only last_seen_status for a thread.
	SetLastSeenStatus(ctx context.Context, key ThreadKey, status string) error
	// SetTasksState updates both last_seen_status and tasks_comment_id.
	SetTasksState(ctx context.Context, key ThreadKey, lastSeenStatus string, tasksCommentID int64) error
}

// TasksMetrics records one metrics row per Tasks run. Keeping it separate from
// TasksStore lets the caller provide ThreadStore and metrics.Store independently.
type TasksMetrics interface {
	Insert(ctx context.Context, row metrics.Row) error
}

// TasksCommentPoster extends CommentPoster with PostGetID so the Tasks runner
// can retrieve the GitHub comment ID for storage in bot_threads.
type TasksCommentPoster interface {
	CommentPoster
	PostGetID(ctx context.Context, thread ThreadKey, body string) (int64, error)
}

// TasksStateReader is the subset of ThreadStore the Dispatcher uses to look
// up tasks_comment_id for injecting the Tasks comment URL as
// --append-system-prompt on In Progress mentions (#145).
type TasksStateReader interface {
	GetTasksCommentID(ctx context.Context, key ThreadKey) (int64, error)
}

// TasksRunner implements TasksDispatcher. It:
//  1. Compares current status with last_seen_status to decide generate vs skip.
//  2. Fetches the issue body from GitHub REST API.
//  3. Runs Claude in QA (non-streaming) mode via runner.RunBot.
//  4. Posts the result comment and stores the GitHub comment ID.
//  5. Records the run in the metrics table.
type TasksRunner struct {
	cfg          *config.Config
	home         string
	logDir       string
	hc           *http.Client
	store        TasksStore
	metricsStore TasksMetrics
	poster       TasksCommentPoster
	tokenSource  InstallationTokenSource

	newSessionID func() string
	runFn        func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)

	events *EventRecorder
}

// NewTasksRunner creates a TasksRunner.
func NewTasksRunner(
	cfg *config.Config,
	home string,
	store TasksStore,
	metricsStore TasksMetrics,
	poster TasksCommentPoster,
	tokenSource InstallationTokenSource,
) *TasksRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GHClassicToken}}
	return &TasksRunner{
		cfg:          cfg,
		home:         home,
		logDir:       filepath.Join(home, ".config", "symphony", "logs", "tasks"),
		hc:           hc,
		store:        store,
		metricsStore: metricsStore,
		poster:       poster,
		tokenSource:  tokenSource,
		newSessionID: uuid.NewString,
	}
}

// WithRunFn overrides the underlying runner.RunBot call for tests.
func (r *TasksRunner) WithRunFn(fn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)) *TasksRunner {
	r.runFn = fn
	return r
}

// WithEventRecorder attaches a bot_events recorder so Tasks lifecycle events
// (skip / start / complete / status.transition) land in the per-issue
// timeline alongside the existing slog lines.
func (r *TasksRunner) WithEventRecorder(ev *EventRecorder) *TasksRunner {
	r.events = ev
	return r
}

// Dispatch implements TasksDispatcher for Tasks-status items.
//
// Re-entry detection (#145 案 P): last_seen_status is compared with the
// current Tasks status ID. When they match the item has been in Tasks since
// the previous tick → silent skip. When they differ the item just entered
// Tasks → generate. RecordStatus keeps last_seen_status current during
// Discussion (and other non-Tasks) periods so Discussion → Tasks transitions
// are correctly detected.
func (r *TasksRunner) Dispatch(ctx context.Context, item Item) error {
	owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("tasks: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	lastSeenStatus, _, err := r.store.GetTasksState(ctx, item.Thread)
	if err != nil {
		return fmt.Errorf("tasks: get tasks state: %w", err)
	}

	// Silent skip: item was already in Tasks on the previous tick.
	if lastSeenStatus == r.cfg.StatusTasksID {
		slog.InfoContext(ctx, "tasks: already in Tasks on previous tick, skipping",
			"item", item.ProjectItemID, "thread", item.Thread.String(), "event", "bot.tasks.skip")
		r.events.Record(ctx, item.Thread, "bot.tasks.skip", WithEventActor("system"))
		return nil
	}

	slog.InfoContext(ctx, "tasks: generating task breakdown",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"event", "bot.tasks.start",
		"last_seen_status", lastSeenStatus,
	)
	r.events.Record(ctx, item.Thread, "bot.tasks.start",
		WithEventActor("bot"),
		WithEventBody(fmt.Sprintf("last_seen_status=%s", config.StatusName(lastSeenStatus))),
	)

	issuePayload, err := r.fetchIssue(ctx, owner, repo, item.Thread.Number)
	if err != nil {
		slog.WarnContext(ctx, "tasks: issue fetch failed, using project item title",
			"item", item.ProjectItemID, "error", err)
		issuePayload = &ghIssuePayload{
			Number: item.Thread.Number,
			Title:  item.Title,
		}
	}

	input := runner.TasksInput{
		IssueOwner:  owner,
		IssueRepo:   repo,
		IssueNumber: item.Thread.Number,
		IssueTitle:  item.Title,
		IssueBody:   issuePayload.Body,
	}

	return r.runBreakdown(ctx, item, input)
}

// RecordStatus implements TasksDispatcher for non-Tasks items. It updates
// last_seen_status to the item's current status so Discussion → Tasks
// transitions are detected on the next Tasks tick. Issue #154: on an
// actual status change (prev != current) emit a `status.transition` event
// tagged with `thread=` so the per-issue timeline can be reconstructed
// from `journalctl --output=json | jq` without joining against the
// Projects v2 audit log.
func (r *TasksRunner) RecordStatus(ctx context.Context, item Item) error {
	prev, _, getErr := r.store.GetTasksState(ctx, item.Thread)
	if getErr != nil {
		slog.WarnContext(ctx, "tasks: previous last_seen_status fetch failed; skipping status.transition event",
			"thread", item.Thread.String(),
			"err", getErr,
		)
	}
	if err := r.store.SetLastSeenStatus(ctx, item.Thread, item.StatusOptionID); err != nil {
		return fmt.Errorf("tasks: record status: %w", err)
	}
	if getErr == nil && prev != "" && prev != item.StatusOptionID {
		slog.InfoContext(ctx, "status transition observed",
			"thread", item.Thread.String(),
			"event", "status.transition",
			"status_from", prev,
			"status_to", item.StatusOptionID,
		)
		r.events.Record(ctx, item.Thread, "status.transition",
			WithEventActor("system"),
			WithEventBody(fmt.Sprintf("%s → %s", config.StatusName(prev), config.StatusName(item.StatusOptionID))),
		)
	}
	return nil
}

// runBreakdown executes Claude and posts the task breakdown comment.
func (r *TasksRunner) runBreakdown(ctx context.Context, item Item, input runner.TasksInput) error {
	if r.runFn == nil {
		r.runFn = runner.RunBot
	}

	owner, repo, _ := splitNameWithOwner(item.Thread.NameWithOwner)
	issueURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, item.Thread.Number)

	prompt := runner.BuildTasksPrompt(input)

	workDir := filepath.Join(r.home, ".config", "symphony", "tasks", safeFilename(item.Thread.String()))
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
	logPath := filepath.Join(r.logDir, fmt.Sprintf("tasks-%s-%d.log",
		safeFilename(item.Thread.String()), time.Now().Unix()))
	// #201: ensure SYMPHONY_EVENT_LOG so log-event.sh writes here instead of
	// falling back to $PWD/.symphony-events.jsonl inside the worktree.
	eventsLogPath, eventsErr := ensureEventsLogPath(logPath)
	if eventsErr != nil {
		return r.postError(ctx, item, fmt.Errorf("ensure events log: %w", eventsErr))
	}

	const tasksModelAlias = "opus"
	resolvedModel := runner.ResolveModel(r.cfg, tasksModelAlias)

	progressMsg := fmt.Sprintf("🔄 Tasks 自動生成を開始しました (model: %s)。完了までしばらくお待ちください。", resolvedModel)
	if progressErr := r.poster.Post(ctx, item.Thread, progressMsg); progressErr != nil {
		slog.WarnContext(ctx, "tasks: progress comment post failed",
			"item", item.ProjectItemID, "error", progressErr)
	}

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
		ModelAlias:        tasksModelAlias,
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
		IssueKind:    tasksKind,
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

	if leakErr := AssertNoLeak(res.Reply); leakErr != nil {
		slog.WarnContext(ctx, "tasks: reply failed leak guard",
			"item", item.ProjectItemID, "error", leakErr)
		return r.postError(ctx, item, leakErr)
	}

	var commentBody string
	if res.Reply == "" {
		commentBody = fmt.Sprintf("%s (model: %s)\n\nタスクリストを生成できませんでした。issue 本文を確認のうえ手動で作成してください。",
			tasksCommentHeader, resolvedModel)
	} else {
		commentBody = fmt.Sprintf("%s (model: %s)\n\n%s",
			tasksCommentHeader, resolvedModel, res.Reply)
	}

	commentID, postErr := r.poster.PostGetID(ctx, item.Thread, commentBody)
	if postErr != nil {
		slog.WarnContext(ctx, "tasks: comment post failed",
			"item", item.ProjectItemID, "error", postErr)
		return fmt.Errorf("post tasks comment: %w", postErr)
	}

	if storeErr := r.store.SetTasksState(ctx, item.Thread, r.cfg.StatusTasksID, commentID); storeErr != nil {
		slog.WarnContext(ctx, "tasks: failed to store tasks state",
			"item", item.ProjectItemID, "comment_id", commentID, "error", storeErr)
	}

	slog.InfoContext(ctx, "tasks: breakdown complete",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"event", "bot.tasks.complete",
		"comment_id", commentID,
		"input_tokens", res.InputTokens,
		"output_tokens", res.OutputTokens,
	)
	r.events.Record(ctx, item.Thread, "bot.tasks.complete",
		WithEventActor("bot"),
		WithEventCommentID(commentID),
	)
	return nil
}

// HandleCommand handles @symphony:opus tasks or @symphony:opus tasks --force
// from a mention event. Unlike Dispatch (which is auto-fired by the poller),
// HandleCommand is explicitly triggered by the user.
func (r *TasksRunner) HandleCommand(ctx context.Context, ev MentionEvent, hc *http.Client) error {
	owner, repo, ok := splitNameWithOwner(ev.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("tasks command: invalid NameWithOwner %q", ev.Thread.NameWithOwner)
	}

	forced := strings.HasSuffix(strings.TrimSpace(ev.Body), " tasks --force")

	issuePayload, err := r.fetchIssue(ctx, owner, repo, ev.Thread.Number)
	if err != nil {
		slog.WarnContext(ctx, "tasks command: issue fetch failed", "thread", ev.Thread.String(), "error", err)
		issuePayload = &ghIssuePayload{
			Number: ev.Thread.Number,
			Title:  ev.IssueTitle,
		}
	}

	// If not forced, check for recent comments since last sync-checkpoint.
	if !forced {
		if ts, ok := ParseSyncCheckpoint(issuePayload.Body); ok {
			comments, fetchErr := FetchIssueCommentsSince(ctx, hc, owner, repo, ev.Thread.Number, ts)
			if fetchErr != nil {
				slog.WarnContext(ctx, "tasks command: fetch comments since checkpoint failed", "error", fetchErr)
			} else if len(comments) > 0 {
				// Filter bot comments and the triggering mention itself.
				var humanComments []ghIssueComment
				for _, c := range comments {
					if c.User != nil && (c.User.Type == "Bot" || strings.HasSuffix(c.User.Login, "[bot]")) {
						continue
					}
					if ev.CommentID != 0 && c.ID == ev.CommentID {
						continue
					}
					humanComments = append(humanComments, c)
				}
				if len(humanComments) > 0 {
					msg := fmt.Sprintf("%d 件の未同期コメントがあります。`--force` フラグを付けて実行するか、先に `@symphony:opus /sync` を実行して同期してください。", len(humanComments))
					return r.poster.Post(ctx, ev.Thread, msg)
				}
			}
		}
	}

	fakeItem := Item{
		ProjectItemID:  ev.ProjectItemID,
		URL:            fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, ev.Thread.Number),
		Title:          ev.IssueTitle,
		StatusOptionID: ev.ItemStatusOptionID,
		Thread:         ev.Thread,
	}

	input := runner.TasksInput{
		IssueOwner:  owner,
		IssueRepo:   repo,
		IssueNumber: ev.Thread.Number,
		IssueTitle:  ev.IssueTitle,
		IssueBody:   issuePayload.Body,
	}

	return r.runBreakdownWithIssueUpdate(ctx, fakeItem, input, hc)
}

// runBreakdownWithIssueUpdate runs the breakdown and updates the issue body
// with the tasks-link marker and ## Tasks section after success.
func (r *TasksRunner) runBreakdownWithIssueUpdate(ctx context.Context, item Item, input runner.TasksInput, writeHC *http.Client) error {
	err := r.runBreakdown(ctx, item, input)
	if err != nil {
		return err
	}

	// After successful breakdown, refresh tasks_comment_id from DB.
	_, tasksCommentID, dbErr := r.store.GetTasksState(ctx, item.Thread)
	if dbErr != nil || tasksCommentID == 0 {
		// Not fatal — just skip the body update.
		return nil
	}

	owner, repo, _ := splitNameWithOwner(item.Thread.NameWithOwner)

	// Fetch current issue body.
	currentBody, fetchErr := FetchIssueBody(ctx, r.hc, owner, repo, item.Thread.Number)
	if fetchErr != nil {
		slog.WarnContext(ctx, "tasks command: fetch issue for marker update failed", "thread", item.Thread.String(), "error", fetchErr)
		return nil
	}

	// Upsert tasks-link marker and ## Tasks section.
	const tasksModelAlias = "opus"
	resolvedModel := runner.ResolveModel(r.cfg, tasksModelAlias)
	newBody := UpsertTasksLink(currentBody, tasksCommentID, time.Now().UTC(), resolvedModel)
	newBody = UpsertTasksSection(newBody, owner, repo, item.Thread.Number, tasksCommentID)

	hcToUse := writeHC
	if hcToUse == nil {
		hcToUse = r.hc
	}

	if patchErr := PatchIssueBody(ctx, hcToUse, owner, repo, item.Thread.Number, newBody); patchErr != nil {
		slog.WarnContext(ctx, "tasks command: patch issue body failed", "thread", item.Thread.String(), "error", patchErr)
		msg := fmt.Sprintf(
			"⚠️ tasks の issue 本文マーカー追加に失敗しました: %v\n\n手動で issue body 末尾に次を追記してください:\n```\n<!-- symphony:tasks-link comment_id=%d generated_at=%s model=%s -->\n```",
			patchErr, tasksCommentID, time.Now().UTC().Format(time.RFC3339), resolvedModel,
		)
		if postErr := r.poster.Post(ctx, item.Thread, msg); postErr != nil {
			slog.WarnContext(ctx, "tasks command: failure notice post failed", "thread", item.Thread.String(), "error", postErr)
		}
	}
	return nil
}

// postError posts an error comment to the issue and returns the original error.
func (r *TasksRunner) postError(ctx context.Context, item Item, cause error) error {
	body := fmt.Sprintf("⚠️ Tasks 生成中にエラー (cause: %s)。Status は Tasks のままです。手動で確認のうえ Ready に進めてください。", cause)
	if postErr := r.poster.Post(ctx, item.Thread, body); postErr != nil {
		slog.WarnContext(ctx, "tasks: error comment post failed",
			"item", item.ProjectItemID, "error", postErr)
	}
	return cause
}

// fetchIssue retrieves title/body for one GitHub issue. Reuses the same HTTP
// client and response type as FirstThingRunner.
func (r *TasksRunner) fetchIssue(ctx context.Context, owner, repo string, number int) (*ghIssuePayload, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d", owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := r.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch issue: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API %d for %s/%s#%d", resp.StatusCode, owner, repo, number)
	}

	var payload ghIssuePayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode issue: %w", err)
	}
	return &payload, nil
}
