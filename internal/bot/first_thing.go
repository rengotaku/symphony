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

// FirstThingRunner implements FirstThingDispatcher. It:
//  1. Checks the one-run-per-item cap via the metrics store.
//  2. Fetches parent issue + closed sibling sub-issues from GitHub REST API.
//  3. Runs Claude in QA (non-streaming) mode via runner.RunBot using the
//     same bot worktree as mention-driven Q&A (via WorktreeResolver).
//  4. Posts the result comment to the issue.
//  5. Records the run in the metrics table.
type FirstThingRunner struct {
	cfg         *config.Config
	home        string
	logDir      string
	hc          *http.Client // authenticated with GH_CLASSIC_TOKEN for REST reads
	store       FirstThingStore
	poster      CommentPoster
	tokenSource InstallationTokenSource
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
			"item", item.ProjectItemID, "thread", item.Thread.String())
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

	slog.DebugContext(ctx, "first thing: running verification",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"has_parent", input.ParentIssue != nil,
		"done_siblings", len(input.DoneSiblings),
	)

	return r.runVerification(ctx, item, input)
}

// runVerification executes Claude and posts the verification result.
func (r *FirstThingRunner) runVerification(ctx context.Context, item Item, input runner.FirstThingInput) error {
	if r.runFn == nil {
		r.runFn = runner.RunBot
	}

	owner, repo, _ := splitNameWithOwner(item.Thread.NameWithOwner)
	issueURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, item.Thread.Number)

	prompt := runner.BuildFirstThingPrompt(input)

	if r.tokenSource == nil {
		return r.postError(ctx, item, fmt.Errorf("no installation token source configured"))
	}
	installToken, mintErr := r.tokenSource.InstallationTokenWithMinTTL(ctx, 10*time.Minute)
	if mintErr != nil {
		return r.postError(ctx, item, fmt.Errorf("mint installation token: %w", mintErr))
	}

	// Resolve the shared bot worktree so that the verification run and any
	// subsequent @-mention Q&A sessions share the same cwd and Claude session.
	workDir, resolveErr := r.worktrees.Resolve(ctx, item.Thread, config.StatusFirstThing, installToken)
	if resolveErr != nil {
		return r.postError(ctx, item, fmt.Errorf("get worktree: %w", resolveErr))
	}
	projectsDir, err := EnsureClaudeProjectsDir(r.home, workDir)
	if err != nil {
		return r.postError(ctx, item, fmt.Errorf("ensure projects dir: %w", err))
	}

	// Fresh session UUID per run — verification runs never resume past sessions.
	sessionID := r.newSessionID()
	logPath := filepath.Join(r.logDir, fmt.Sprintf("ft-%s-%d.log",
		safeFilename(item.Thread.String()), time.Now().Unix()))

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
		Timeout:           DefaultBotTimeout,
		InstallationToken: installToken,
		ModelAlias:        firstThingModelAlias,
	})
	finishedAt := time.Now()

	// Record the run regardless of error so the cap fires correctly on re-flip.
	status := "success"
	if runErr != nil {
		status = "error"
	}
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
		Status:       status,
		StartedAt:    startedAt.Format(time.RFC3339),
		FinishedAt:   finishedAt.Format(time.RFC3339),
		Attempt:      1,
	})

	if runErr != nil {
		return r.postError(ctx, item, runErr)
	}

	// Leak guard before posting.
	if leakErr := AssertNoLeak(res.Reply); leakErr != nil {
		slog.WarnContext(ctx, "first thing: reply failed leak guard",
			"item", item.ProjectItemID, "error", leakErr)
		return r.postError(ctx, item, leakErr)
	}

	var commentBody string
	if res.Reply == "" {
		commentBody = fmt.Sprintf("%s (model: %s, attempt: 1)\n\n不明点は検出されませんでした。Ready に進めて問題ありません。",
			firstThingCommentHeader, resolvedModel)
	} else {
		commentBody = fmt.Sprintf("%s (model: %s, attempt: 1)\n\n%s",
			firstThingCommentHeader, resolvedModel, res.Reply)
	}

	if postErr := r.poster.Post(ctx, item.Thread, commentBody); postErr != nil {
		slog.WarnContext(ctx, "first thing: comment post failed",
			"item", item.ProjectItemID, "error", postErr)
		return fmt.Errorf("post first thing comment: %w", postErr)
	}

	slog.InfoContext(ctx, "first thing: verification complete",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"input_tokens", res.InputTokens,
		"output_tokens", res.OutputTokens,
	)
	return nil
}

// postError posts an error comment to the issue and returns the original error.
// Status stays First thing — only the human decides when to move forward.
func (r *FirstThingRunner) postError(ctx context.Context, item Item, cause error) error {
	body := fmt.Sprintf("⚠️ First thing 検証中にエラー (cause: %s)。Status は First thing のままです。手動で確認のうえ Ready に進めてください。", cause)
	if postErr := r.poster.Post(ctx, item.Thread, body); postErr != nil {
		slog.WarnContext(ctx, "first thing: error comment post failed",
			"item", item.ProjectItemID, "error", postErr)
	}
	return cause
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
