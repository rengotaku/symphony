package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"symphony/internal/config"
	"symphony/internal/runner"
)

// NissueDispatcher dispatches a /nissue (new-issue) run for one mention event.
// It is wired into the bot Dispatcher so the `/nissue` slash command can
// trigger issue creation without the dispatcher importing runner directly.
type NissueDispatcher interface {
	Dispatch(ctx context.Context, ev MentionEvent) error
}

// NissueRunner implements NissueDispatcher. It:
//  1. Fetches the thread's issue body + recent comments as context.
//  2. Runs Claude to generate a new issue title, body, and optional parent number.
//  3. Creates the new GitHub issue via REST API.
//  4. If a parent issue was inferred, links the new issue as a sub-issue.
//  5. Posts a success/failure comment to the triggering thread.
//  6. Records bot.nissue.created / bot.nissue.failed events.
type NissueRunner struct {
	cfg         *config.Config
	home        string
	logDir      string
	hc          *http.Client // classic token for reads
	poster      CommentPoster
	tokenSource InstallationTokenSource

	newSessionID func() string
	runFn        func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)
	events       *EventRecorder
}

// NewNissueRunner creates a NissueRunner.
func NewNissueRunner(
	cfg *config.Config,
	home string,
	poster CommentPoster,
	tokenSource InstallationTokenSource,
) *NissueRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &NissueRunner{
		cfg:          cfg,
		home:         home,
		logDir:       filepath.Join(home, ".config", "symphony", "logs", "nissue"),
		hc:           hc,
		poster:       poster,
		tokenSource:  tokenSource,
		newSessionID: uuid.NewString,
	}
}

// WithRunFn overrides the underlying runner.RunBot call for tests.
func (r *NissueRunner) WithRunFn(fn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)) *NissueRunner {
	r.runFn = fn
	return r
}

// WithEventRecorder attaches a bot_events recorder.
func (r *NissueRunner) WithEventRecorder(ev *EventRecorder) *NissueRunner {
	r.events = ev
	return r
}

// WithReadClient overrides the HTTP client used for read operations. Used in
// tests to intercept GitHub API calls without a real token.
func (r *NissueRunner) WithReadClient(hc *http.Client) *NissueRunner {
	r.hc = hc
	return r
}

// Dispatch implements NissueDispatcher. SlashArgs are intentionally ignored
// per #464 — /nissue takes no arguments and infers everything from context.
func (r *NissueRunner) Dispatch(ctx context.Context, ev MentionEvent) error {
	owner, repo, ok := splitNameWithOwner(ev.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("nissue: invalid NameWithOwner %q", ev.Thread.NameWithOwner)
	}

	issueBody, err := FetchIssueBody(ctx, r.hc, owner, repo, ev.Thread.Number)
	if err != nil {
		slog.WarnContext(ctx, "nissue: issue body fetch failed, falling back to title",
			"thread", ev.Thread.String(), "error", err)
		issueBody = ev.IssueTitle
	}

	comments, err := FetchIssueCommentsSince(ctx, r.hc, owner, repo, ev.Thread.Number, time.Time{})
	if err != nil {
		slog.WarnContext(ctx, "nissue: comments fetch failed, proceeding without comments",
			"thread", ev.Thread.String(), "error", err)
		comments = nil
	}

	prompt := buildNissuePrompt(ev.IssueTitle, issueBody, comments)

	r.events.Record(ctx, ev.Thread, "bot.nissue.start", WithEventActor("bot"))

	return r.runGeneration(ctx, ev, owner, repo, prompt)
}

// buildNissuePrompt constructs the Claude prompt for /nissue. The prompt
// embeds the full thread context (issue body + comments) and asks Claude to
// output a structured TITLE / PARENT / BODY block.
func buildNissuePrompt(issueTitle, issueBody string, comments []ghIssueComment) string {
	var sb strings.Builder
	sb.WriteString(`以下のGitHub Issueスレッドの文脈を元に、新しいGitHub Issueを作成するための情報を生成してください。

# 指示

スレッドの内容を分析し、新しいIssueとして切り出すべき課題を特定してください。
親Issueが文脈から推定できる場合はその番号（数字のみ）を記載し、推定できない場合は空にしてください。

# 出力形式

必ず以下の形式で出力してください:

=== NISSUE TITLE ===
<新しいIssueのタイトル（簡潔かつ具体的に）>
=== END NISSUE TITLE ===

=== NISSUE PARENT ===
<親IssueのIssue番号（数字のみ）または空>
=== END NISSUE PARENT ===

=== NISSUE BODY ===
<新しいIssueの本文（Markdown形式。背景・要件・受け入れ条件を含む）>
=== END NISSUE BODY ===

---

# スレッド文脈

`)
	if issueTitle != "" {
		sb.WriteString("## Issue タイトル\n\n")
		sb.WriteString(issueTitle)
		sb.WriteString("\n\n")
	}
	sb.WriteString("## Issue 本文\n\n")
	sb.WriteString(issueBody)
	sb.WriteString("\n\n## コメント\n\n")
	for _, c := range comments {
		isBot := c.User != nil && (c.User.Type == "Bot" || strings.HasSuffix(c.User.Login, "[bot]"))
		kind := "ユーザー"
		if isBot {
			kind = "bot"
		}
		login := ""
		if c.User != nil {
			login = c.User.Login
		}
		fmt.Fprintf(&sb, "### コメント (ID: %d, %s: %s, %s)\n\n%s\n\n",
			c.ID, kind, login, c.CreatedAt.Format(time.RFC3339), c.Body)
	}
	return sb.String()
}

// nissueTitleRe matches the === NISSUE TITLE === ... === END NISSUE TITLE === block.
var nissueTitleRe = regexp.MustCompile(`(?s)=== NISSUE TITLE ===\s*\n(.*?)\n=== END NISSUE TITLE ===`)

// nissueParentRe matches the === NISSUE PARENT === ... === END NISSUE PARENT === block.
var nissueParentRe = regexp.MustCompile(`(?s)=== NISSUE PARENT ===\s*\n(.*?)\n=== END NISSUE PARENT ===`)

// nissueBodyRe matches the === NISSUE BODY === ... === END NISSUE BODY === block.
var nissueBodyRe = regexp.MustCompile(`(?s)=== NISSUE BODY ===\s*\n(.*?)\n=== END NISSUE BODY ===`)

// nissueOutput is the parsed result of Claude's nissue generation.
type nissueOutput struct {
	Title        string
	Body         string
	ParentNumber int // 0 if not inferred
}

// parseNissueOutput extracts the structured nissue fields from Claude's reply.
// Returns an error when TITLE or BODY sections are missing; PARENT is optional.
func parseNissueOutput(reply string) (*nissueOutput, error) {
	titleM := nissueTitleRe.FindStringSubmatch(reply)
	if titleM == nil {
		return nil, fmt.Errorf("nissue: TITLE section not found in Claude reply")
	}
	bodyM := nissueBodyRe.FindStringSubmatch(reply)
	if bodyM == nil {
		return nil, fmt.Errorf("nissue: BODY section not found in Claude reply")
	}

	out := &nissueOutput{
		Title: strings.TrimSpace(titleM[1]),
		Body:  strings.TrimSpace(bodyM[1]),
	}

	if parentM := nissueParentRe.FindStringSubmatch(reply); parentM != nil {
		parentStr := strings.TrimSpace(parentM[1])
		if parentStr != "" {
			var n int
			if _, err := fmt.Sscanf(parentStr, "%d", &n); err == nil && n > 0 {
				out.ParentNumber = n
			}
		}
	}

	return out, nil
}

// runGeneration executes Claude to generate the issue, then creates it on GitHub.
func (r *NissueRunner) runGeneration(ctx context.Context, ev MentionEvent, owner, repo, prompt string) error {
	if r.runFn == nil {
		r.runFn = runner.RunBot
	}

	if r.tokenSource == nil {
		err := fmt.Errorf("nissue: installation token source not configured")
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(err.Error()))
		return r.postFailureComment(ctx, ev, err, "")
	}

	installToken, mintErr := r.tokenSource.InstallationTokenWithMinTTL(ctx, 10*time.Minute)
	if mintErr != nil {
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(mintErr.Error()))
		return r.postFailureComment(ctx, ev, fmt.Errorf("mint installation token: %w", mintErr), "")
	}

	workDir := filepath.Join(r.home, ".config", "symphony", "nissue", safeFilename(ev.Thread.String()))
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(err.Error()))
		return r.postFailureComment(ctx, ev, fmt.Errorf("mkdir: %w", err), "")
	}

	projectsDir, err := EnsureClaudeProjectsDir(r.home, workDir)
	if err != nil {
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(err.Error()))
		return r.postFailureComment(ctx, ev, fmt.Errorf("ensure projects dir: %w", err), "")
	}

	sessionID := r.newSessionID()
	logPath := filepath.Join(r.logDir, fmt.Sprintf("nissue-%s-%d.log",
		safeFilename(ev.Thread.String()), time.Now().Unix()))
	_ = os.MkdirAll(r.logDir, 0o700)
	eventsLogPath, eventsErr := ensureEventsLogPath(logPath)
	if eventsErr != nil {
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(eventsErr.Error()))
		return r.postFailureComment(ctx, ev, fmt.Errorf("ensure events log: %w", eventsErr), sessionID)
	}

	slog.InfoContext(ctx, "nissue: running issue generation",
		"thread", ev.Thread.String(),
		"event", "bot.nissue.generating",
	)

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
	})
	if runErr != nil {
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(runErr.Error()))
		return r.postFailureComment(ctx, ev, fmt.Errorf("claude run: %w", runErr), sessionID)
	}

	if res.Reply == "" {
		err := fmt.Errorf("nissue: claude returned empty reply")
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(err.Error()))
		return r.postFailureComment(ctx, ev, err, sessionID)
	}

	parsed, parseErr := parseNissueOutput(res.Reply)
	if parseErr != nil {
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(parseErr.Error()))
		return r.postFailureComment(ctx, ev, parseErr, sessionID)
	}

	// Build a write client with the installation token for GitHub mutations.
	// Inherit r.hc's base transport so test seams (redirect transports) also
	// apply to write calls — same pattern as SyncRunner.writeClient.
	baseTransport := r.hc.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	writeHC := &http.Client{Transport: &classicTokenTransport{token: installToken, base: baseTransport}}

	newIssueNumber, createErr := createGitHubIssue(ctx, writeHC, owner, repo, parsed.Title, parsed.Body)
	if createErr != nil {
		r.events.Record(ctx, ev.Thread, "bot.nissue.failed",
			WithEventActor("bot"), WithEventBody(createErr.Error()))
		return r.postFailureComment(ctx, ev, fmt.Errorf("create issue: %w", createErr), sessionID)
	}

	issueURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, newIssueNumber)
	slog.InfoContext(ctx, "nissue: issue created",
		"thread", ev.Thread.String(),
		"new_issue", newIssueNumber,
		"url", issueURL,
		"event", "bot.nissue.created",
	)

	// Link as sub-issue when parent was inferred from context. Best-effort:
	// a link failure does not fail the overall command; the issue already exists.
	if parsed.ParentNumber > 0 {
		r.tryLinkSubIssue(ctx, ev, writeHC, owner, repo, parsed.ParentNumber, newIssueNumber)
	}

	r.events.Record(ctx, ev.Thread, "bot.nissue.created",
		WithEventActor("bot"),
		WithEventBody(issueURL),
	)

	var msg strings.Builder
	fmt.Fprintf(&msg, "✅ 新しいIssueを作成しました: %s", issueURL)
	if parsed.ParentNumber > 0 {
		fmt.Fprintf(&msg, " (親Issue #%d にリンク済み)", parsed.ParentNumber)
	}
	body := runner.AppendSessionFooter(runner.FormatReplyTo(msg.String(), ev.HTMLURL), sessionID)
	return r.poster.Post(ctx, ev.Thread, body)
}

// tryLinkSubIssue best-effort links newIssueNumber as a sub-issue of parentNumber.
// Failures are logged as warnings but do not abort the command.
func (r *NissueRunner) tryLinkSubIssue(ctx context.Context, ev MentionEvent, hc *http.Client, owner, repo string, parentNumber, newIssueNumber int) {
	nodeID, nodeErr := FetchIssueNodeID(ctx, hc, owner, repo, newIssueNumber)
	if nodeErr != nil {
		slog.WarnContext(ctx, "nissue: fetch new issue node ID failed",
			"thread", ev.Thread.String(),
			"new_issue", newIssueNumber,
			"error", nodeErr,
		)
		return
	}
	if linkErr := addSubIssue(ctx, hc, owner, repo, parentNumber, nodeID); linkErr != nil {
		slog.WarnContext(ctx, "nissue: sub-issue link failed",
			"thread", ev.Thread.String(),
			"new_issue", newIssueNumber,
			"parent", parentNumber,
			"error", linkErr,
		)
		return
	}
	slog.InfoContext(ctx, "nissue: sub-issue linked",
		"thread", ev.Thread.String(),
		"new_issue", newIssueNumber,
		"parent", parentNumber,
		"event", "bot.nissue.sub_linked",
	)
}

// postFailureComment posts a ⚠️ comment when the nissue run fails.
// sessionID is appended as a session footer when non-empty.
func (r *NissueRunner) postFailureComment(ctx context.Context, ev MentionEvent, cause error, sessionID string) error {
	msg := fmt.Sprintf("⚠️ /nissue の実行が失敗しました: %s", cause)
	body := runner.AppendSessionFooter(runner.FormatReplyTo(msg, ev.HTMLURL), sessionID)
	if postErr := r.poster.Post(ctx, ev.Thread, body); postErr != nil {
		slog.WarnContext(ctx, "nissue: failure comment post failed",
			"thread", ev.Thread.String(), "error", postErr)
	}
	return cause
}

// ghCreateIssueResponse is the subset of GitHub's Issues CREATE response needed
// to obtain the new issue number.
type ghCreateIssueResponse struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
}

// createGitHubIssue creates a new GitHub issue via the REST API and returns
// the assigned issue number. hc must carry write credentials (installation token).
func createGitHubIssue(ctx context.Context, hc *http.Client, owner, repo, title, body string) (int, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues", owner, repo)
	payload, err := json.Marshal(map[string]string{
		"title": title,
		"body":  body,
	})
	if err != nil {
		return 0, fmt.Errorf("marshal payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("create issue request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return 0, fmt.Errorf("GitHub API create issue %s/%s: status=%d body=%s", owner, repo, resp.StatusCode, b)
	}
	var result ghCreateIssueResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return 0, fmt.Errorf("decode create issue response: %w", err)
	}
	if result.Number <= 0 {
		return 0, fmt.Errorf("GitHub API returned invalid issue number: %d", result.Number)
	}
	return result.Number, nil
}

// addSubIssue links the issue identified by subIssueNodeID as a sub-issue of
// parentNumber via the GitHub sub-issues REST API. hc must carry write
// credentials (installation token).
func addSubIssue(ctx context.Context, hc *http.Client, owner, repo string, parentNumber int, subIssueNodeID string) error {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d/sub_issues", owner, repo, parentNumber)
	payload, err := json.Marshal(map[string]string{
		"sub_issue_id": subIssueNodeID,
	})
	if err != nil {
		return fmt.Errorf("marshal payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("add sub-issue request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return fmt.Errorf("GitHub API sub_issues %s/%s#%d: status=%d body=%s", owner, repo, parentNumber, resp.StatusCode, b)
	}
	return nil
}
