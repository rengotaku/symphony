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

// ClarifyDispatcher dispatches a Clarify (specification review) run for one
// mention event. It is wired into the bot Dispatcher so the `/clarify` slash
// command can trigger the review without the dispatcher importing metrics or
// runner directly.
type ClarifyDispatcher interface {
	Dispatch(ctx context.Context, ev MentionEvent) error
}

// clarifyKind is the issue_kind value stored in the metrics table for
// Clarify runs. It is kept separate from bot Q&A quota counters so the
// mention-driven BotMaxTurnsPerWindow cap is unaffected.
const clarifyKind = "clarify"

// clarifyCommentHeader is the fixed prefix on every clarify result comment.
// The model name and attempt count are appended at posting time.
const clarifyCommentHeader = "🤔 /clarify 仕様レビュー"

// ghIssuePayload is the subset of the GitHub Issues REST response needed
// by the Clarify runner.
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

// ClarifyStore is the slice of metrics.Store the ClarifyRunner needs.
// Using an interface keeps the dependency injectable for tests.
type ClarifyStore interface {
	Insert(ctx context.Context, row metrics.Row) error
}

// ClarifyRunner implements ClarifyDispatcher. It:
//  1. Fetches parent issue + closed sibling sub-issues from GitHub REST API.
//  2. Runs Claude in QA (non-streaming) mode via runner.RunBot using the
//     same bot worktree as mention-driven Q&A (via WorktreeResolver).
//  3. Posts the result comment to the issue thread.
//  4. Records the run in the metrics table (issue_kind = "clarify") so the
//     Q&A turn quota stays untouched.
//
// Unlike the previous Status-triggered flow, the runner does not flip the
// Project v2 Status: `/clarify` works regardless of status and never moves
// the item.
type ClarifyRunner struct {
	cfg         *config.Config
	home        string
	logDir      string
	hc          *http.Client // authenticated with GH_CLASSIC_TOKEN for REST reads
	store       ClarifyStore
	poster      CommentPoster
	tokenSource InstallationTokenSource
	// worktrees resolves (and creates) the bot worktree for this issue.
	// Using the same WorktreeResolver as the mention dispatcher ensures the
	// clarify run and subsequent @-mention Q&A share one worktree and one
	// Claude session.
	worktrees WorktreeResolver

	// newSessionID mints a fresh UUID for each clarify run. In production it
	// is uuid.NewString; tests may override for determinism.
	newSessionID func() string

	// runFn allows tests to inject a fake runner.RunBot.
	runFn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)

	// events persists timeline events for the Issues UI. Optional.
	events *EventRecorder
}

// NewClarifyRunner creates a ClarifyRunner that uses the classic token for
// GitHub REST reads and the App installation token for Claude's sandbox.
// worktrees must be the same WorktreeResolver used by the mention dispatcher
// so the clarify run and subsequent @-mention Q&A share one worktree.
func NewClarifyRunner(
	cfg *config.Config,
	home string,
	store ClarifyStore,
	poster CommentPoster,
	tokenSource InstallationTokenSource,
	worktrees WorktreeResolver,
) *ClarifyRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &ClarifyRunner{
		cfg:          cfg,
		home:         home,
		logDir:       filepath.Join(home, ".config", "symphony", "logs", "clarify"),
		hc:           hc,
		store:        store,
		poster:       poster,
		tokenSource:  tokenSource,
		worktrees:    worktrees,
		newSessionID: uuid.NewString,
	}
}

// WithRunFn overrides the underlying runner.RunBot call for tests.
func (r *ClarifyRunner) WithRunFn(fn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)) *ClarifyRunner {
	r.runFn = fn
	return r
}

// WithEventRecorder wires the bot_events persistence layer.
func (r *ClarifyRunner) WithEventRecorder(ev *EventRecorder) *ClarifyRunner {
	r.events = ev
	return r
}

// Dispatch implements ClarifyDispatcher. The MentionEvent's Thread and
// ItemStatusOptionID drive worktree resolution; everything else (issue
// title, parent / sibling references, context docs) is fetched from
// GitHub at run time.
func (r *ClarifyRunner) Dispatch(ctx context.Context, ev MentionEvent) error {
	owner, repo, ok := splitNameWithOwner(ev.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("clarify: invalid NameWithOwner %q", ev.Thread.NameWithOwner)
	}

	issuePayload, err := r.fetchIssue(ctx, owner, repo, ev.Thread.Number)
	if err != nil {
		slog.WarnContext(ctx, "clarify: issue fetch failed, using mention metadata",
			"thread", ev.Thread.String(), "error", err)
		issuePayload = &ghIssuePayload{
			Number: ev.Thread.Number,
			Title:  ev.IssueTitle,
		}
	}

	issueTitle := issuePayload.Title
	if issueTitle == "" {
		issueTitle = ev.IssueTitle
	}

	input := runner.ClarifyInput{
		ItemID:      ev.ProjectItemID,
		IssueOwner:  owner,
		IssueRepo:   repo,
		IssueNumber: ev.Thread.Number,
		IssueTitle:  issueTitle,
		IssueBody:   issuePayload.Body,
	}

	if issuePayload.ParentIssueURL != "" {
		parentNum, pOwner, pRepo, parseErr := parseGHIssueURL(issuePayload.ParentIssueURL)
		if parseErr != nil {
			slog.WarnContext(ctx, "clarify: parent URL parse failed, continuing without parent",
				"thread", ev.Thread.String(), "url", issuePayload.ParentIssueURL, "error", parseErr)
		} else {
			parentPayload, fetchErr := r.fetchIssue(ctx, pOwner, pRepo, parentNum)
			if fetchErr != nil {
				slog.WarnContext(ctx, "clarify: parent fetch failed, continuing without parent",
					"thread", ev.Thread.String(), "error", fetchErr)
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
					slog.WarnContext(ctx, "clarify: sibling fetch failed, continuing without siblings",
						"thread", ev.Thread.String(), "error", sibErr)
				}
				for _, sib := range siblings {
					if sib.Number != ev.Thread.Number {
						input.DoneSiblings = append(input.DoneSiblings, sib)
					}
				}
			}
		}
	}

	// #261: ensure the per-top-level-parent context document directory exists
	// on disk so the sandbox ro-bind in runVerification has something to
	// mount. Failures here are non-fatal — the clarify run still proceeds
	// with inline-injected bodies.
	if syncRes, syncErr := r.syncContextDocs(ctx, owner, repo, ev.Thread.Number, issuePayload); syncErr != nil {
		slog.WarnContext(ctx, "clarify: context docs sync failed, continuing without context dir",
			"thread", ev.Thread.String(), "error", syncErr)
	} else if syncRes != nil {
		input.ContextDocsDir = syncRes.Dir
		input.TopLevelParentIssueNumber = syncRes.TopLevel.Number
		if syncRes.WroteIndex {
			slog.InfoContext(ctx, "clarify: context docs generated",
				"thread", ev.Thread.String(),
				"top_parent", syncRes.TopLevel.Number,
				"sub_count", len(syncRes.WroteSubIssue),
				"event", "bot.clarify.context_docs.write")
		}
	}

	slog.DebugContext(ctx, "clarify: running review",
		"thread", ev.Thread.String(),
		"event", "bot.clarify.start",
		"has_parent", input.ParentIssue != nil,
		"done_siblings", len(input.DoneSiblings),
		"context_docs_dir", input.ContextDocsDir,
	)
	r.events.Record(ctx, ev.Thread, "bot.clarify.start", WithEventActor("bot"))

	return r.runVerification(ctx, ev, issueTitle, input)
}

// syncContextDocs resolves the top-level parent of the dispatched item and
// materializes the per-parent-issue context directory under
// ~/.symphony/context/<owner>/<repo>/<parent>/ when it does not already
// exist. Returns nil when the GitHub fetch fails or no top-level parent
// can be resolved — the caller treats nil as "no context dir available"
// and skips the sandbox ro-bind.
func (r *ClarifyRunner) syncContextDocs(ctx context.Context, owner, repo string, issueNumber int, fetched *ghIssuePayload) (*contextdoc.SyncResult, error) {
	_ = fetched // signature kept for symmetry; the actual walk uses the GH API
	return contextdoc.SyncFromGitHub(ctx, r.hc, r.home, owner, repo, issueNumber, false)
}

// runVerification executes Claude and posts the clarify result comment. The
// metrics row uses issue_kind = "clarify" so the Q&A turn quota is unaffected.
// Status transitions are not performed — `/clarify` works on any status and
// leaves the item where it is.
func (r *ClarifyRunner) runVerification(ctx context.Context, ev MentionEvent, issueTitle string, input runner.ClarifyInput) error {
	if r.runFn == nil {
		r.runFn = runner.RunBot
	}

	_ = issueTitle // currently unused beyond the prompt builder; reserved for future event payloads

	owner, repo, _ := splitNameWithOwner(ev.Thread.NameWithOwner)
	issueURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, ev.Thread.Number)

	prompt := runner.BuildClarifyPrompt(input)

	if r.tokenSource == nil {
		slog.ErrorContext(ctx, "clarify: token source not configured",
			"thread", ev.Thread.String())
		return fmt.Errorf("clarify: no installation token source configured")
	}
	installToken, mintErr := r.tokenSource.InstallationTokenWithMinTTL(ctx, 10*time.Minute)
	if mintErr != nil {
		slog.ErrorContext(ctx, "clarify: installation token mint failed",
			"thread", ev.Thread.String(), "error", mintErr)
		return fmt.Errorf("mint installation token: %w", mintErr)
	}

	// Resolve the shared bot worktree so that the clarify run and any
	// subsequent @-mention Q&A sessions share the same cwd and Claude session.
	workDir, resolveErr := r.worktrees.Resolve(ctx, ev.Thread, ev.ItemStatusOptionID, installToken)
	if resolveErr != nil {
		return r.postFailureComment(ctx, ev, fmt.Errorf("get worktree: %w", resolveErr), "")
	}
	projectsDir, err := EnsureClaudeProjectsDir(r.home, workDir)
	if err != nil {
		return r.postFailureComment(ctx, ev, fmt.Errorf("ensure projects dir: %w", err), "")
	}

	// Fresh session UUID per run — clarify runs never resume past sessions.
	sessionID := r.newSessionID()
	logPath := filepath.Join(r.logDir, fmt.Sprintf("clarify-%s-%d.log",
		safeFilename(ev.Thread.String()), time.Now().Unix()))
	eventsLogPath, eventsErr := ensureEventsLogPath(logPath)
	if eventsErr != nil {
		return r.postFailureComment(ctx, ev, fmt.Errorf("ensure events log: %w", eventsErr), sessionID)
	}

	// Clarify always runs on opus for thorough analysis.
	const clarifyModelAlias = "opus"
	resolvedModel := runner.ResolveModel(r.cfg, clarifyModelAlias)

	progressMsg := fmt.Sprintf("🔄 /clarify 仕様レビューを開始しました (model: %s)。完了までしばらくお待ちください。", resolvedModel)
	progressBody := runner.AppendSessionFooter(runner.FormatReplyTo(progressMsg, ev.HTMLURL), sessionID)
	if progressErr := r.poster.Post(ctx, ev.Thread, progressBody); progressErr != nil {
		slog.WarnContext(ctx, "clarify: progress comment post failed",
			"thread", ev.Thread.String(), "error", progressErr)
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
		ModelAlias:        clarifyModelAlias,
		ContextDocsDir:    input.ContextDocsDir,
	})
	finishedAt := time.Now()

	if runErr != nil {
		_ = r.store.Insert(ctx, metrics.Row{
			ItemID:       ev.ProjectItemID,
			IssueURL:     issueURL,
			Repo:         ev.Thread.NameWithOwner,
			IssueKind:    clarifyKind,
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
		return r.postFailureComment(ctx, ev, runErr, sessionID)
	}

	decisionCount := countClarifyDecisionPoints(res.Reply)
	switch {
	case decisionCount == 0:
		slog.InfoContext(ctx, "clarify: 0 decision points — spec is complete",
			"thread", ev.Thread.String(), "decision_count", 0, "event", "bot.clarify.empty")
		r.events.Record(ctx, ev.Thread, "bot.clarify.empty", WithEventActor("bot"))
	case decisionCount <= 3:
		slog.InfoContext(ctx, "clarify: decision points within cap",
			"thread", ev.Thread.String(), "decision_count", decisionCount, "event", "bot.clarify.normal")
		r.events.Record(ctx, ev.Thread, "bot.clarify.normal", WithEventActor("bot"))
	default:
		slog.WarnContext(ctx, "clarify: decision points exceed cap of 3",
			"thread", ev.Thread.String(), "decision_count", decisionCount, "event", "bot.clarify.over_cap")
		r.events.Record(ctx, ev.Thread, "bot.clarify.over_cap", WithEventActor("bot"))
	}

	var commentBody string
	if res.Reply == "" {
		commentBody = fmt.Sprintf("%s (model: %s, attempt: 1)\n\n仕様判断ポイントは検出されませんでした。",
			clarifyCommentHeader, resolvedModel)
	} else {
		commentBody = fmt.Sprintf("%s (model: %s, attempt: 1)\n\n%s",
			clarifyCommentHeader, resolvedModel, res.Reply)
	}

	resultBody := runner.AppendSessionFooter(runner.FormatReplyTo(commentBody, ev.HTMLURL), sessionID)
	if postErr := r.poster.Post(ctx, ev.Thread, resultBody); postErr != nil {
		slog.WarnContext(ctx, "clarify: comment post failed",
			"thread", ev.Thread.String(), "error", postErr)
		_ = r.store.Insert(ctx, metrics.Row{
			ItemID:        ev.ProjectItemID,
			IssueURL:      issueURL,
			Repo:          ev.Thread.NameWithOwner,
			IssueKind:     clarifyKind,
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
		return postErr
	}

	_ = r.store.Insert(ctx, metrics.Row{
		ItemID:        ev.ProjectItemID,
		IssueURL:      issueURL,
		Repo:          ev.Thread.NameWithOwner,
		IssueKind:     clarifyKind,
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

	slog.InfoContext(ctx, "clarify: review complete",
		"thread", ev.Thread.String(),
		"event", "bot.clarify.complete",
		"input_tokens", res.InputTokens,
		"output_tokens", res.OutputTokens,
	)
	r.events.Record(ctx, ev.Thread, "bot.clarify.complete", WithEventActor("bot"))
	return nil
}

// postFailureComment posts a ⚠️ comment when the clarify run fails before
// completing. Status is never flipped — `/clarify` is a slash command and
// leaves the item in place regardless of outcome. Best-effort: if the
// comment post itself fails the original cause is still returned so the
// caller's error log captures it.
// sessionID is appended as a session footer when non-empty.
func (r *ClarifyRunner) postFailureComment(ctx context.Context, ev MentionEvent, cause error, sessionID string) error {
	msg := fmt.Sprintf("⚠️ /clarify 仕様レビューが失敗しました (cause: %s)。", cause)
	body := runner.AppendSessionFooter(runner.FormatReplyTo(msg, ev.HTMLURL), sessionID)
	if postErr := r.poster.Post(ctx, ev.Thread, body); postErr != nil {
		slog.WarnContext(ctx, "clarify: failure comment post failed",
			"thread", ev.Thread.String(), "error", postErr)
	}
	return cause
}

// fetchIssue retrieves title/body/parent_issue_url for one GitHub issue.
func (r *ClarifyRunner) fetchIssue(ctx context.Context, owner, repo string, number int) (*ghIssuePayload, error) {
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
func (r *ClarifyRunner) fetchClosedSubIssues(ctx context.Context, owner, repo string, parentNumber int) ([]runner.IssueRef, error) {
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

// countClarifyDecisionPoints counts the number of "### 決断ポイント" headings
// in a Clarify reply. Used to classify the reply as empty / normal /
// over_cap and to persist decision_count in the metrics table.
func countClarifyDecisionPoints(reply string) int {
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
