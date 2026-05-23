package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"symphony/internal/config"
	"symphony/internal/contextdoc"
	"symphony/internal/metrics"
	"symphony/internal/runner"
)

// FirstThingDispatcher dispatches a First thing verification run for one Project v2 item.
// It is injected into the bot Poller via WithFirstThingDispatcher so the poller
// can trigger verification without importing metrics or runner directly.
type FirstThingDispatcher interface {
	Dispatch(ctx context.Context, item Item) error
}

// firstThingKind is the issue_kind value stored in the metrics table for
// First thing runs. It is kept separate from bot Q&A quota counters so
// the mention-driven BotMaxTurnsPerWindow cap is unaffected.
const firstThingKind = "first_thing"

// firstThingCommentHeader is the fixed prefix on every verification comment.
// The model name and attempt count are appended at posting time.
const firstThingCommentHeader = "🤔 First thing 自動検証"

// ghIssuePayload is the subset of the GitHub Issues REST response needed
// by the First thing runner.
type ghIssuePayload struct {
	Number         int    `json:"number"`
	Title          string `json:"title"`
	Body           string `json:"body"`
	ParentIssueURL string `json:"parent_issue_url"`
}

// ghSubIssuePayload is one entry from the /sub_issues REST response.
type ghSubIssuePayload struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	State  string `json:"state"`
}

// FirstThingStore is the slice of metrics.Store the FirstThingRunner needs.
// Using an interface keeps the dependency injectable for tests.
type FirstThingStore interface {
	HasFirstThingRun(ctx context.Context, itemID string) (bool, error)
	Insert(ctx context.Context, row metrics.Row) error
}

// FirstThingProjectUpdater allows the FirstThingRunner to check and update
// Project v2 item status for automatic transitions (success → Discussion,
// failure → Backlog rollback). Production wires a thin adapter that bakes
// in projectID and statusFieldID from config.
type FirstThingProjectUpdater interface {
	// CurrentStatus returns the current status option ID for a project item.
	// Used to guard against races where the user manually changed status
	// during a long Claude verification run.
	CurrentStatus(ctx context.Context, itemID string) (string, error)
	// FlipStatus sets the project status for an item.
	FlipStatus(ctx context.Context, itemID, optionID string) error
}

// FirstThingRunner implements FirstThingDispatcher. It:
//  1. Checks the one-run-per-item cap via the metrics store.
//  2. Fetches parent issue + closed sibling sub-issues from GitHub REST API.
//  3. Runs Claude in QA (non-streaming) mode via runner.RunBot using the
//     same bot worktree as mention-driven Q&A (via WorktreeResolver).
//  4. Posts the result comment to the issue.
//  5. Records the run in the metrics table.
//  6. On success: transitions status First thing → Discussion.
//  7. On failure (a/c): rolls back status to Backlog and posts ⚠️ comment.
//     On failure (b, token mint): logs only, stays at First thing.
type FirstThingRunner struct {
	cfg         *config.Config
	home        string
	logDir      string
	hc          *http.Client // authenticated with GH_CLASSIC_TOKEN for REST reads
	store       FirstThingStore
	poster      CommentPoster
	tokenSource InstallationTokenSource
	// projectUpdater transitions Project v2 status on success/failure.
	// When nil, status transitions are skipped (degraded mode).
	projectUpdater FirstThingProjectUpdater
	// worktrees resolves (and creates) the bot worktree for this issue.
	// Using the same WorktreeResolver as the mention dispatcher ensures the
	// verification run and subsequent @-mention Q&A share one worktree and
	// one Claude session — the standalone ~/.config/symphony/first-thing/
	// directory is no longer used.
	worktrees WorktreeResolver

	// newSessionID mints a fresh UUID for each verification run.
	// Matches the same injectable pattern used by SessionManager.newID.
	// In production it is uuid.NewString; tests may override for determinism.
	newSessionID func() string

	// runFn allows tests to inject a fake runner.RunBot.
	runFn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)

	// events persists timeline events for the Issues UI (#165). Optional.
	events *EventRecorder
}

// NewFirstThingRunner creates a FirstThingRunner that uses the classic token
// for GitHub REST reads and the App installation token for Claude's sandbox.
// worktrees must be the same WorktreeResolver used by the mention dispatcher
// so verification runs and subsequent @-mention Q&A share one worktree.
func NewFirstThingRunner(
	cfg *config.Config,
	home string,
	store FirstThingStore,
	poster CommentPoster,
	tokenSource InstallationTokenSource,
	worktrees WorktreeResolver,
) *FirstThingRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GHClassicToken}}
	return &FirstThingRunner{
		cfg:          cfg,
		home:         home,
		logDir:       filepath.Join(home, ".config", "symphony", "logs", "first-thing"),
		hc:           hc,
		store:        store,
		poster:       poster,
		tokenSource:  tokenSource,
		worktrees:    worktrees,
		newSessionID: uuid.NewString,
	}
}

// WithRunFn overrides the underlying runner.RunBot call for tests.
func (r *FirstThingRunner) WithRunFn(fn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)) *FirstThingRunner {
	r.runFn = fn
	return r
}

// WithProjectUpdater sets the project status updater for automatic transitions.
func (r *FirstThingRunner) WithProjectUpdater(pu FirstThingProjectUpdater) *FirstThingRunner {
	r.projectUpdater = pu
	return r
}

// WithEventRecorder wires the bot_events persistence layer (#165).
func (r *FirstThingRunner) WithEventRecorder(ev *EventRecorder) *FirstThingRunner {
	r.events = ev
	return r
}

// Dispatch implements FirstThingDispatcher.
func (r *FirstThingRunner) Dispatch(ctx context.Context, item Item) error {
	owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("first thing: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	// One-run-per-item cap.
	ran, err := r.store.HasFirstThingRun(ctx, item.ProjectItemID)
	if err != nil {
		return fmt.Errorf("first thing: cap check: %w", err)
	}
	if ran {
		slog.InfoContext(ctx, "first thing: already verified, skipping",
			"item", item.ProjectItemID, "thread", item.Thread.String(), "event", "bot.first_thing.skip")
		r.events.Record(ctx, item.Thread, "bot.first_thing.skip", WithEventActor("system"))
		return nil
	}

	// Fetch the issue body (may differ from the Project item's body for large issues).
	issuePayload, err := r.fetchIssue(ctx, owner, repo, item.Thread.Number)
	if err != nil {
		slog.WarnContext(ctx, "first thing: issue fetch failed, using project item body",
			"item", item.ProjectItemID, "error", err)
		issuePayload = &ghIssuePayload{
			Number: item.Thread.Number,
			Title:  item.Title,
		}
	}

	input := runner.FirstThingInput{
		ItemID:      item.ProjectItemID,
		IssueOwner:  owner,
		IssueRepo:   repo,
		IssueNumber: item.Thread.Number,
		IssueTitle:  item.Title,
		IssueBody:   issuePayload.Body,
	}

	// Fetch parent + closed siblings when this is a sub-issue.
	if issuePayload.ParentIssueURL != "" {
		parentNum, pOwner, pRepo, parseErr := parseGHIssueURL(issuePayload.ParentIssueURL)
		if parseErr != nil {
			slog.WarnContext(ctx, "first thing: parent URL parse failed, continuing without parent",
				"item", item.ProjectItemID, "url", issuePayload.ParentIssueURL, "error", parseErr)
		} else {
			parentPayload, fetchErr := r.fetchIssue(ctx, pOwner, pRepo, parentNum)
			if fetchErr != nil {
				slog.WarnContext(ctx, "first thing: parent fetch failed, continuing without parent",
					"item", item.ProjectItemID, "error", fetchErr)
			} else {
				input.ParentIssue = &runner.IssueRef{
					Owner:  pOwner,
					Repo:   pRepo,
					Number: parentNum,
					Title:  parentPayload.Title,
					Body:   parentPayload.Body,
				}
				siblings, sibErr := r.fetchClosedSubIssues(ctx, pOwner, pRepo, parentNum)
				if sibErr != nil {
					slog.WarnContext(ctx, "first thing: sibling fetch failed, continuing without siblings",
						"item", item.ProjectItemID, "error", sibErr)
				}
				for _, sib := range siblings {
					if sib.Number != item.Thread.Number {
						input.DoneSiblings = append(input.DoneSiblings, sib)
					}
				}
			}
		}
	}

	// #261: ensure the per-top-level-parent context document directory
	// exists on disk so the sandbox ro-bind in runVerification has
	// something to mount. Failures here are non-fatal — the first_thing
	// run still proceeds with inline-injected bodies.
	if syncRes, syncErr := r.syncContextDocs(ctx, owner, repo, item.Thread.Number, issuePayload); syncErr != nil {
		slog.WarnContext(ctx, "first thing: context docs sync failed, continuing without context dir",
			"item", item.ProjectItemID, "error", syncErr)
	} else if syncRes != nil {
		input.ContextDocsDir = syncRes.Dir
		input.TopLevelParentIssueNumber = syncRes.TopLevel.Number
		if syncRes.WroteIndex {
			slog.InfoContext(ctx, "first thing: context docs generated",
				"item", item.ProjectItemID,
				"top_parent", syncRes.TopLevel.Number,
				"sub_count", len(syncRes.WroteSubIssue),
				"event", "bot.first_thing.context_docs.write")
		}
	}

	slog.DebugContext(ctx, "first thing: running verification",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"event", "bot.first_thing.start",
		"has_parent", input.ParentIssue != nil,
		"done_siblings", len(input.DoneSiblings),
		"context_docs_dir", input.ContextDocsDir,
	)
	r.events.Record(ctx, item.Thread, "bot.first_thing.start", WithEventActor("bot"))

	return r.runVerification(ctx, item, input)
}

// syncContextDocs resolves the top-level parent of the dispatched item and
// materializes the per-parent-issue context directory under
// ~/.symphony/context/<owner>/<repo>/<parent>/ when it does not already
// exist. Returns nil when the GitHub fetch fails or no top-level parent
// can be resolved — the caller treats nil as "no context dir available"
// and skips the sandbox ro-bind.
func (r *FirstThingRunner) syncContextDocs(ctx context.Context, owner, repo string, issueNumber int, fetched *ghIssuePayload) (*contextdoc.SyncResult, error) {
	// Reuse the data we already have from fetchIssue when possible: if the
	// payload already shows ParentIssueURL we can skip an extra issue fetch
	// inside FetchTree (it would re-fetch the same issue immediately). The
	// generic flow still works because FetchTree starts by fetching
	// startNumber — but giving it our own number is fine.
	_ = fetched // signature kept for symmetry; the actual walk uses the GH API
	return contextdoc.SyncFromGitHub(ctx, r.hc, r.home, owner, repo, issueNumber, false)
}

// runVerification executes Claude and posts the verification result.
// Failure categories:
//
//	(a) transient (Claude run rate-limit/timeout/context-cancel) → rollback to Backlog
//	(b) token mint failure (GitHub API unreachable) → First thing 滞留, slog.Error only
//	(c) structural (worktree resolve, leak guard, etc.) → rollback to Backlog
func (r *FirstThingRunner) runVerification(ctx context.Context, item Item, input runner.FirstThingInput) error {
	if r.runFn == nil {
		r.runFn = runner.RunBot
	}

	owner, repo, _ := splitNameWithOwner(item.Thread.NameWithOwner)
	issueURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, item.Thread.Number)

	prompt := runner.BuildFirstThingPrompt(input)

	// (b) token mint failure: GitHub API unreachable, assume rollback API also
	// unavailable. Log only; do not attempt comment or rollback.
	if r.tokenSource == nil {
		slog.ErrorContext(ctx, "first thing: token source not configured",
			"item", item.ProjectItemID)
		return fmt.Errorf("first thing: no installation token source configured")
	}
	installToken, mintErr := r.tokenSource.InstallationTokenWithMinTTL(ctx, 10*time.Minute)
	if mintErr != nil {
		slog.ErrorContext(ctx, "first thing: installation token mint failed — staying at First thing",
			"item", item.ProjectItemID, "error", mintErr)
		return fmt.Errorf("mint installation token: %w", mintErr)
	}

	// Resolve the shared bot worktree so that the verification run and any
	// subsequent @-mention Q&A sessions share the same cwd and Claude session.
	workDir, resolveErr := r.worktrees.Resolve(ctx, item.Thread, config.StatusFirstThing, installToken)
	if resolveErr != nil {
		return r.rollbackToBacklog(ctx, item, fmt.Errorf("get worktree: %w", resolveErr))
	}
	projectsDir, err := EnsureClaudeProjectsDir(r.home, workDir)
	if err != nil {
		return r.rollbackToBacklog(ctx, item, fmt.Errorf("ensure projects dir: %w", err))
	}

	// Fresh session UUID per run — verification runs never resume past sessions.
	sessionID := r.newSessionID()
	logPath := filepath.Join(r.logDir, fmt.Sprintf("ft-%s-%d.log",
		safeFilename(item.Thread.String()), time.Now().Unix()))
	// #201: claude hook events を logPath と隣接した host path に書き出す。
	// 未設定だと log-event.sh が $PWD/.symphony-events.jsonl にフォールバック
	// して worktree を汚し、次回 impl の ArchiveQAWorktrees が落ちる。
	eventsLogPath, eventsErr := ensureEventsLogPath(logPath)
	if eventsErr != nil {
		return r.rollbackToBacklog(ctx, item, fmt.Errorf("ensure events log: %w", eventsErr))
	}

	// First thing always runs on opus for thorough analysis.
	const firstThingModelAlias = "opus"
	resolvedModel := runner.ResolveModel(r.cfg, firstThingModelAlias)

	// Post progress notification before launching Claude so the issue is not
	// silent during the potentially long verification run.
	progressMsg := fmt.Sprintf("🔄 First thing 自動検証を開始しました (model: %s)。完了までしばらくお待ちください。", resolvedModel)
	if progressErr := r.poster.Post(ctx, item.Thread, progressMsg); progressErr != nil {
		slog.WarnContext(ctx, "first thing: progress comment post failed",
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
		ModelAlias:        firstThingModelAlias,
		ContextDocsDir:    input.ContextDocsDir,
	})
	finishedAt := time.Now()

	if runErr != nil {
		// (a) transient failure: insert error row (cap stays unset) then rollback.
		_ = r.store.Insert(ctx, metrics.Row{
			ItemID:       item.ProjectItemID,
			IssueURL:     issueURL,
			Repo:         item.Thread.NameWithOwner,
			IssueKind:    firstThingKind,
			Model:        resolvedModel,
			InputTokens:  res.InputTokens,
			OutputTokens: res.OutputTokens,
			DurationSec:  int64(finishedAt.Sub(startedAt).Seconds()),
			ExitCode:     res.ExitCode,
			Status:       "error",
			StartedAt:    startedAt.Format(time.RFC3339),
			FinishedAt:   finishedAt.Format(time.RFC3339),
			Attempt:      1,
		})
		return r.rollbackToBacklog(ctx, item, runErr)
	}

	// (c) Leak guard before posting.
	if leakErr := AssertNoLeak(res.Reply); leakErr != nil {
		slog.WarnContext(ctx, "first thing: reply failed leak guard",
			"item", item.ProjectItemID, "error", leakErr)
		_ = r.store.Insert(ctx, metrics.Row{
			ItemID:       item.ProjectItemID,
			IssueURL:     issueURL,
			Repo:         item.Thread.NameWithOwner,
			IssueKind:    firstThingKind,
			Model:        resolvedModel,
			InputTokens:  res.InputTokens,
			OutputTokens: res.OutputTokens,
			DurationSec:  int64(finishedAt.Sub(startedAt).Seconds()),
			ExitCode:     res.ExitCode,
			Status:       "error",
			StartedAt:    startedAt.Format(time.RFC3339),
			FinishedAt:   finishedAt.Format(time.RFC3339),
			Attempt:      1,
		})
		return r.rollbackToBacklog(ctx, item, leakErr)
	}

	// Count decision points and emit observability events.
	decisionCount := countFirstThingDecisionPoints(res.Reply)
	switch {
	case decisionCount == 0:
		slog.InfoContext(ctx, "first thing: 0 decision points — spec is complete",
			"item", item.ProjectItemID, "decision_count", 0, "event", "bot.first_thing.empty")
		r.events.Record(ctx, item.Thread, "bot.first_thing.empty", WithEventActor("bot"))
	case decisionCount <= 3:
		slog.InfoContext(ctx, "first thing: decision points within cap",
			"item", item.ProjectItemID, "decision_count", decisionCount, "event", "bot.first_thing.normal")
		r.events.Record(ctx, item.Thread, "bot.first_thing.normal", WithEventActor("bot"))
	default:
		slog.WarnContext(ctx, "first thing: decision points exceed cap of 3",
			"item", item.ProjectItemID, "decision_count", decisionCount, "event", "bot.first_thing.over_cap")
		r.events.Record(ctx, item.Thread, "bot.first_thing.over_cap", WithEventActor("bot"))
	}

	var commentBody string
	if res.Reply == "" {
		commentBody = fmt.Sprintf("%s (model: %s, attempt: 1)\n\n仕様判断ポイントは検出されませんでした。",
			firstThingCommentHeader, resolvedModel)
	} else {
		commentBody = fmt.Sprintf("%s (model: %s, attempt: 1)\n\n%s",
			firstThingCommentHeader, resolvedModel, res.Reply)
	}

	if postErr := r.poster.Post(ctx, item.Thread, commentBody); postErr != nil {
		slog.WarnContext(ctx, "first thing: comment post failed",
			"item", item.ProjectItemID, "error", postErr)
		_ = r.store.Insert(ctx, metrics.Row{
			ItemID:        item.ProjectItemID,
			IssueURL:      issueURL,
			Repo:          item.Thread.NameWithOwner,
			IssueKind:     firstThingKind,
			Model:         resolvedModel,
			InputTokens:   res.InputTokens,
			OutputTokens:  res.OutputTokens,
			DurationSec:   int64(finishedAt.Sub(startedAt).Seconds()),
			ExitCode:      res.ExitCode,
			Status:        "error",
			StartedAt:     startedAt.Format(time.RFC3339),
			FinishedAt:    finishedAt.Format(time.RFC3339),
			Attempt:       1,
			DecisionCount: decisionCount,
		})
		return r.rollbackToBacklog(ctx, item, postErr)
	}

	// Full success: insert success row (cap is set here), then transition to Discussion.
	_ = r.store.Insert(ctx, metrics.Row{
		ItemID:        item.ProjectItemID,
		IssueURL:      issueURL,
		Repo:          item.Thread.NameWithOwner,
		IssueKind:     firstThingKind,
		Model:         resolvedModel,
		InputTokens:   res.InputTokens,
		OutputTokens:  res.OutputTokens,
		DurationSec:   int64(finishedAt.Sub(startedAt).Seconds()),
		ExitCode:      res.ExitCode,
		Status:        "success",
		StartedAt:     startedAt.Format(time.RFC3339),
		FinishedAt:    finishedAt.Format(time.RFC3339),
		Attempt:       1,
		DecisionCount: decisionCount,
	})

	slog.InfoContext(ctx, "first thing: verification complete",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"event", "bot.first_thing.complete",
		"input_tokens", res.InputTokens,
		"output_tokens", res.OutputTokens,
	)
	r.events.Record(ctx, item.Thread, "bot.first_thing.complete", WithEventActor("bot"))
	return r.transitionToDiscussion(ctx, item)
}

// rollbackToBacklog rolls back the item's status to Backlog and posts a
// ⚠️ comment. Used for failure categories (a) and (c). When the project
// updater is not configured, logs a warning and returns the original error.
func (r *FirstThingRunner) rollbackToBacklog(ctx context.Context, item Item, cause error) error {
	if r.projectUpdater == nil {
		slog.WarnContext(ctx, "first thing: no project updater — rollback skipped",
			"item", item.ProjectItemID, "error", cause)
		return cause
	}

	if flipErr := r.projectUpdater.FlipStatus(ctx, item.ProjectItemID, config.StatusBacklog); flipErr != nil {
		slog.ErrorContext(ctx, "first thing: Backlog rollback failed — staying at First thing",
			"item", item.ProjectItemID, "original_error", cause, "flip_error", flipErr)
		return cause
	}

	// Best-effort ⚠️ comment. If posting fails, log a warning and record metrics only.
	rollbackMsg := "⚠️ First thing 検証に失敗したため Backlog に戻しました。修正後、再度 First thing にフリップしてください。"
	if postErr := r.poster.Post(ctx, item.Thread, rollbackMsg); postErr != nil {
		slog.WarnContext(ctx, "first thing: rollback comment post failed",
			"item", item.ProjectItemID, "error", postErr)
	}

	return cause
}

// transitionToDiscussion moves the item from First thing to Discussion after
// a successful verification run. Re-fetches current status first to guard
// against races where the user manually changed status during the Claude run.
// When the project updater is not configured, logs and returns nil (no-op).
// When the status update API itself fails, logs an error and returns nil
// (First thing 滞留容認, per 論点7).
func (r *FirstThingRunner) transitionToDiscussion(ctx context.Context, item Item) error {
	if r.projectUpdater == nil {
		slog.InfoContext(ctx, "first thing: no project updater — Discussion transition skipped",
			"item", item.ProjectItemID)
		return nil
	}

	// Race guard: re-fetch current status to detect user manual changes.
	currentStatus, fetchErr := r.projectUpdater.CurrentStatus(ctx, item.ProjectItemID)
	if fetchErr != nil {
		slog.WarnContext(ctx, "first thing: current status fetch failed — Discussion transition skipped",
			"item", item.ProjectItemID, "error", fetchErr)
		return nil
	}
	if currentStatus != r.cfg.StatusFirstThingID {
		slog.InfoContext(ctx, "first thing: status changed during run — Discussion transition skipped",
			"item", item.ProjectItemID, "current_status", currentStatus)
		return nil
	}

	if flipErr := r.projectUpdater.FlipStatus(ctx, item.ProjectItemID, r.cfg.StatusDiscussionID); flipErr != nil {
		// Status update API failure: log error, stay at First thing (論点7).
		slog.ErrorContext(ctx, "first thing: Discussion transition failed — staying at First thing",
			"item", item.ProjectItemID, "error", flipErr)
		return nil
	}

	slog.InfoContext(ctx, "first thing: status transitioned to Discussion",
		"item", item.ProjectItemID)
	return nil
}

// fetchIssue retrieves title/body/parent_issue_url for one GitHub issue.
func (r *FirstThingRunner) fetchIssue(ctx context.Context, owner, repo string, number int) (*ghIssuePayload, error) {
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
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return nil, fmt.Errorf("GitHub API %d for %s/%s#%d: %s", resp.StatusCode, owner, repo, number, body)
	}
	var payload ghIssuePayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode issue: %w", err)
	}
	return &payload, nil
}

// fetchClosedSubIssues retrieves all closed sub-issues of a parent issue.
// Returns nil slice (not an error) when the sub_issues endpoint is not found.
func (r *FirstThingRunner) fetchClosedSubIssues(ctx context.Context, owner, repo string, parentNumber int) ([]runner.IssueRef, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d/sub_issues?state=closed&per_page=100",
		owner, repo, parentNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build sub_issues request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := r.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch sub_issues: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil // sub_issues feature not available or no sub-issues
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return nil, fmt.Errorf("GitHub API sub_issues %d for %s/%s#%d: %s",
			resp.StatusCode, owner, repo, parentNumber, body)
	}

	var subs []ghSubIssuePayload
	if err := json.NewDecoder(resp.Body).Decode(&subs); err != nil {
		return nil, fmt.Errorf("decode sub_issues: %w", err)
	}

	refs := make([]runner.IssueRef, 0, len(subs))
	for _, s := range subs {
		if s.State == "closed" {
			refs = append(refs, runner.IssueRef{
				Owner:  owner,
				Repo:   repo,
				Number: s.Number,
				Title:  s.Title,
				Body:   s.Body,
			})
		}
	}
	return refs, nil
}

// parseGHIssueURL extracts (number, owner, repo) from a GitHub issue URL such
// as "https://github.com/owner/repo/issues/42".
func parseGHIssueURL(u string) (number int, owner, repo string, err error) {
	s := strings.TrimPrefix(u, "https://github.com/")
	s = strings.TrimPrefix(s, "http://github.com/")
	parts := strings.Split(s, "/")
	if len(parts) < 4 || parts[2] != "issues" {
		return 0, "", "", fmt.Errorf("invalid GitHub issue URL: %q", u)
	}
	n, parseErr := strconv.Atoi(parts[3])
	if parseErr != nil {
		return 0, "", "", fmt.Errorf("issue number in URL %q: %w", u, parseErr)
	}
	return n, parts[0], parts[1], nil
}

// countFirstThingDecisionPoints counts the number of "### 決断ポイント" headings in
// a First thing reply. Used to classify the reply as empty / normal / over_cap and
// to persist decision_count in the metrics table.
func countFirstThingDecisionPoints(reply string) int {
	return strings.Count(reply, "### 決断ポイント")
}

// classicTokenTransport injects the GitHub classic token as Bearer authorization.
type classicTokenTransport struct {
	token string
	base  http.RoundTripper
}

func (t *classicTokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}
