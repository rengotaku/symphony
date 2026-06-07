package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"symphony/internal/eventlog"
	"symphony/internal/metrics"
)

// issuesStore is the subset of metrics.Store the Issues API depends on.
// Defined as an interface so tests can inject a fake without spinning up
// a real SQLite file.
type issuesStore interface {
	ListThreadSummaries(ctx context.Context, limit, offset int) ([]metrics.ThreadSummary, error)
	CountThreadSummaries(ctx context.Context) (int64, error)
	GetThreadSummary(ctx context.Context, threadKey string) (metrics.ThreadSummary, bool, error)
	ListBotEvents(ctx context.Context, threadKey string, limit int) ([]metrics.BotEvent, error)
	ItemIDForIssueURL(ctx context.Context, issueURL string) (string, error)
	ListIssuePRs(ctx context.Context, threadKey string) ([]metrics.IssuePR, error)
	ListLatestIssuePRsByThreadKeys(ctx context.Context, threadKeys []string) (map[string]metrics.IssuePR, error)
	ListIssueWorktrees(ctx context.Context, threadKey string, activeOnly bool) ([]metrics.IssueWorktreeRow, error)
	ListBotSessionsByThread(ctx context.Context, threadKey string) (map[string]string, error)
}

// IssuesAPI wires the `/api/issues*` endpoints (#154 / #165).
//
// Store may be nil before the daemon writes any bot_threads row — the
// handlers respond with empty arrays rather than 500 so the SPA's first
// render does not show a banner. Per-issue worktree and PR rows are read
// from SQLite (bot_issue_worktrees / bot_issue_prs), not the live
// filesystem — the WorktreeManager keeps the table accurate via its
// create / recreate / invalidate write points and a startup backfill.
type IssuesAPI struct {
	Store issuesStore
	// Log is the jsonl event log (#382). When non-nil, the detail
	// handler reads per-thread events from `bot-events/<sanitized>/*.jsonl`
	// instead of bot_events. When nil (legacy / tests), Store's
	// ListBotEvents is used so the old behavior is preserved.
	Log *eventlog.Log
}

func (a *IssuesAPI) register(r *gin.Engine) {
	g := r.Group("/api/issues")
	g.GET("", a.list)
	g.GET("/:owner/:repo/:number", a.detail)
}

// IssueSummary is one row in GET /api/issues. Mirrors metrics.ThreadSummary
// with snake_case JSON keys plus the parsed owner/repo/number triple so the
// SPA does not need to re-parse thread_key client-side. WorktreePath is
// intentionally omitted (#167) — the persisted path drifts away from the
// on-disk reality, and the Worktrees section already lists live entries.
//
// Token fields:
//   - total_*:  QA + impl combined (the canonical cost total)
//   - qa_*:     bot Q&A turns only (bot_quota mode=issue_ops|pr_ops)
//   - impl_*:   implementation runs only (metrics table)
type IssueSummary struct {
	ThreadKey         string `json:"thread_key"`
	Owner             string `json:"owner"`
	Repo              string `json:"repo"`
	Number            int    `json:"number"`
	LastSeenStatus    string `json:"last_seen_status"`
	LastResponseAt    string `json:"last_response_at"`
	UpdatedAt         string `json:"updated_at"`
	SessionID         string `json:"session_id"`
	TotalInputTokens  int64  `json:"total_input_tokens"`
	TotalOutputTokens int64  `json:"total_output_tokens"`
	QAInputTokens     int64  `json:"qa_input_tokens"`
	QAOutputTokens    int64  `json:"qa_output_tokens"`
	ImplInputTokens   int64  `json:"impl_input_tokens"`
	ImplOutputTokens  int64  `json:"impl_output_tokens"`
	LastActionAt      string `json:"last_action_at"`
	ItemID            string `json:"item_id,omitempty"`
	PRNumber          int    `json:"pr_number"`
	PRURL             string `json:"pr_url"`
}

// IssueWorktreeRow is a single worktree shown on the detail page. It is a
// subset of WorktreeRow (no status fields the detail page does not use)
// but adds CreatedAt so the timeline header can show "X 日前".
// RemovedAt is non-empty for soft-deleted (archived) rows; the SPA uses
// this field to render archived rows with a distinct visual style (#500).
type IssueWorktreeRow struct {
	Path      string `json:"path"`
	Branch    string `json:"branch"`
	Head      string `json:"head"`
	SessionID string `json:"session_id"`
	CreatedAt string `json:"created_at"`
	RemovedAt string `json:"removed_at"`
}

// IssueEvent is one event row on the detail page's timeline. Mirrors
// metrics.BotEvent with snake_case JSON keys.
type IssueEvent struct {
	ID        int64  `json:"id"`
	Event     string `json:"event"`
	Actor     string `json:"actor"`
	CommentID int64  `json:"comment_id"`
	Body      string `json:"body"`
	At        string `json:"at"`
}

// IssuePR is one PR linked to an issue (#274). Mirrors metrics.IssuePR with
// snake_case JSON keys plus the fully-qualified GitHub URL constructed in
// the backend so the SPA never re-derives it.
type IssuePR struct {
	PRNumber  int    `json:"pr_number"`
	PRURL     string `json:"pr_url"`
	CreatedAt string `json:"created_at"`
}

// IssueDetailMeta carries pagination/truncation hints for the detail endpoint.
type IssueDetailMeta struct {
	EventsTruncated bool `json:"events_truncated"`
}

// IssueDetail is the payload for GET /api/issues/:owner/:repo/:number.
type IssueDetail struct {
	Summary   IssueSummary       `json:"summary"`
	PRs       []IssuePR          `json:"prs"`
	Worktrees []IssueWorktreeRow `json:"worktrees"`
	Events    []IssueEvent       `json:"events"`
	Meta      IssueDetailMeta    `json:"meta"`
}

const (
	defaultIssueListLimit  = 20
	defaultIssueEventLimit = 20
	maxIssueEventLimit     = 500
)

// list returns the latest bot_threads as IssueSummary rows with pagination.
// A nil store yields `{"data": [], "meta": {...}}` so a fresh install renders cleanly.
func (a *IssuesAPI) list(c *gin.Context) {
	limit := defaultIssueListLimit
	if lStr := c.Query("limit"); lStr != "" {
		if l, err := strconv.Atoi(lStr); err == nil && l > 0 {
			limit = l
		}
	}
	page := 1
	if pStr := c.Query("page"); pStr != "" {
		if p, err := strconv.Atoi(pStr); err == nil && p > 0 {
			page = p
		}
	}
	offset := (page - 1) * limit

	emptyMeta := gin.H{"total": int64(0), "page": page, "limit": limit}
	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{"data": []IssueSummary{}, "meta": emptyMeta})
		return
	}

	total, err := a.Store.CountThreadSummaries(c.Request.Context())
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeListFailed, err.Error())
		return
	}
	summaries, err := a.Store.ListThreadSummaries(c.Request.Context(), limit, offset)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeListFailed, err.Error())
		return
	}
	out := make([]IssueSummary, 0, len(summaries))
	for i := range summaries {
		row, ok := toIssueSummary(summaries[i])
		if !ok {
			continue
		}
		out = append(out, row)
	}
	if len(out) > 0 {
		threadKeys := make([]string, len(out))
		for i := range out {
			threadKeys[i] = out[i].ThreadKey
		}
		latestPRs, prErr := a.Store.ListLatestIssuePRsByThreadKeys(c.Request.Context(), threadKeys)
		if prErr != nil {
			WriteError(c, http.StatusInternalServerError, ErrCodeListFailed, prErr.Error())
			return
		}
		for i := range out {
			if pr, ok := latestPRs[out[i].ThreadKey]; ok {
				out[i].PRNumber = pr.PRNumber
				url := pr.PRURL
				if url == "" {
					url = buildPRURL(out[i].Owner, out[i].Repo, pr.PRNumber)
				}
				out[i].PRURL = url
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"data": out,
		"meta": gin.H{"total": total, "page": page, "limit": limit},
	})
}

// detail joins the persisted ThreadSummary, filesystem worktrees, and the
// bot_events timeline into a single response. 404 when no bot_threads row
// AND no on-disk worktree exists for the thread.
func (a *IssuesAPI) detail(c *gin.Context) {
	owner := strings.TrimSpace(c.Param("owner"))
	repo := strings.TrimSpace(c.Param("repo"))
	numberStr := strings.TrimSpace(c.Param("number"))
	if owner == "" || repo == "" || numberStr == "" {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam,
			"owner / repo / number are required")
		return
	}
	number, err := strconv.Atoi(numberStr)
	if err != nil || number <= 0 {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam,
			"number must be a positive integer")
		return
	}
	threadKey := fmt.Sprintf("%s/%s#%d", owner, repo, number)

	summary := IssueSummary{
		ThreadKey: threadKey,
		Owner:     owner,
		Repo:      repo,
		Number:    number,
	}
	hadThread := false
	if a.Store != nil {
		raw, ok, err := a.Store.GetThreadSummary(c.Request.Context(), threadKey)
		if err != nil {
			WriteError(c, http.StatusInternalServerError, ErrCodeDetailFailed, err.Error())
			return
		}
		if ok {
			hadThread = true
			row, rowOK := toIssueSummary(raw)
			if rowOK {
				summary = row
			}
		}
	}

	// Resolve the most recent item_id for this issue so the SPA can load
	// the past-runs history (#187). Missing entry → empty string (not an error).
	issueURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, number)
	if a.Store != nil {
		if id, idErr := a.Store.ItemIDForIssueURL(c.Request.Context(), issueURL); idErr == nil && id != "" {
			summary.ItemID = id
		}
	}

	// ?archived=true opts in to showing soft-deleted worktrees alongside
	// active ones, for observability when diagnosing orphan PRs (#500).
	activeOnly := c.Query("archived") != "true"
	worktrees, err := a.loadIssueWorktrees(c.Request.Context(), threadKey, activeOnly)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeDetailFailed, err.Error())
		return
	}

	prs, err := a.loadIssuePRs(c.Request.Context(), threadKey, owner, repo)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeDetailFailed, err.Error())
		return
	}
	if len(prs) > 0 {
		summary.PRNumber = prs[0].PRNumber
		summary.PRURL = prs[0].PRURL
	}

	if !hadThread && len(worktrees) == 0 && len(prs) == 0 {
		WriteError(c, http.StatusNotFound, ErrCodeNotFound,
			fmt.Sprintf("no bot thread, worktree or PR for %s", threadKey))
		return
	}

	eventsLimit := defaultIssueEventLimit
	if elStr := c.Query("events_limit"); elStr != "" {
		if el, err := strconv.Atoi(elStr); err == nil && el > 0 {
			if el > maxIssueEventLimit {
				el = maxIssueEventLimit
			}
			eventsLimit = el
		}
	}

	events := []IssueEvent{}
	eventsTruncated := false
	// #382: prefer the jsonl event log when wired. Falls back to SQLite
	// only when Log is nil (tests / legacy deployments).
	if a.Log != nil {
		raw, err := a.Log.ListBotEvents(c.Request.Context(), threadKey, eventsLimit+1)
		if err != nil {
			WriteError(c, http.StatusInternalServerError, ErrCodeDetailFailed, err.Error())
			return
		}
		eventsTruncated = len(raw) > eventsLimit
		if eventsTruncated {
			raw = raw[:eventsLimit]
		}
		for _, e := range raw {
			events = append(events, IssueEvent{
				ID:        e.LegacyID,
				Event:     e.Event,
				Actor:     e.Actor,
				CommentID: e.CommentID,
				Body:      e.Body,
				At:        e.At,
			})
		}
	} else if a.Store != nil {
		raw, err := a.Store.ListBotEvents(c.Request.Context(), threadKey, eventsLimit+1)
		if err != nil {
			WriteError(c, http.StatusInternalServerError, ErrCodeDetailFailed, err.Error())
			return
		}
		eventsTruncated = len(raw) > eventsLimit
		if eventsTruncated {
			raw = raw[:eventsLimit]
		}
		for _, e := range raw {
			events = append(events, IssueEvent{
				ID:        e.ID,
				Event:     e.Event,
				Actor:     e.Actor,
				CommentID: e.CommentID,
				Body:      e.Body,
				At:        e.At,
			})
		}
	}

	c.JSON(http.StatusOK, IssueDetail{
		Summary:   summary,
		PRs:       prs,
		Worktrees: worktrees,
		Events:    events,
		Meta:      IssueDetailMeta{EventsTruncated: eventsTruncated},
	})
}

// loadIssueWorktrees returns worktree rows for the given thread. When
// activeOnly=true (the default) only live rows are returned; activeOnly=false
// also includes soft-deleted (archived) rows so the SPA can show them with a
// distinct visual style when ?archived=true is supplied (#500).
//
// Each row is enriched with the session_id from bot_sessions (#307).
// Worktrees that pre-date the bot_sessions migration return empty string.
func (a *IssuesAPI) loadIssueWorktrees(ctx context.Context, threadKey string, activeOnly bool) ([]IssueWorktreeRow, error) {
	if a.Store == nil {
		return []IssueWorktreeRow{}, nil
	}
	rows, err := a.Store.ListIssueWorktrees(ctx, threadKey, activeOnly)
	if err != nil {
		return nil, fmt.Errorf("list issue worktrees: %w", err)
	}
	sessions, err := a.Store.ListBotSessionsByThread(ctx, threadKey)
	if err != nil {
		return nil, fmt.Errorf("list bot sessions: %w", err)
	}
	out := make([]IssueWorktreeRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, IssueWorktreeRow{
			Path:      r.Path,
			Branch:    r.Branch,
			Head:      r.Head,
			SessionID: sessions[r.Path],
			CreatedAt: r.CreatedAt,
			RemovedAt: r.RemovedAt,
		})
	}
	return out, nil
}

// loadIssuePRs returns every PR linked to this thread (#274). Rows store
// only pr_number / pr_url; we re-emit a fully-qualified GitHub URL when the
// stored value is empty so the SPA can always render a clickable link
// regardless of when the row was inserted.
func (a *IssuesAPI) loadIssuePRs(ctx context.Context, threadKey, owner, repo string) ([]IssuePR, error) {
	if a.Store == nil {
		return []IssuePR{}, nil
	}
	rows, err := a.Store.ListIssuePRs(ctx, threadKey)
	if err != nil {
		return nil, fmt.Errorf("list issue prs: %w", err)
	}
	out := make([]IssuePR, 0, len(rows))
	for _, r := range rows {
		url := r.PRURL
		if url == "" {
			url = buildPRURL(owner, repo, r.PRNumber)
		}
		out = append(out, IssuePR{
			PRNumber:  r.PRNumber,
			PRURL:     url,
			CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

// buildPRURL constructs the full GitHub PR URL from owner, repo and PR number.
// Returns "" when prNumber is 0 (no PR created yet). Owner/repo resolution
// is intentionally kept in the backend so the frontend never has to interpret
// thread_key or owner/repo itself.
func buildPRURL(owner, repo string, prNumber int) string {
	if prNumber <= 0 {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, prNumber)
}

// toIssueSummary parses a ThreadSummary.ThreadKey back into owner/repo/number
// and re-attaches the persisted fields. Malformed keys are dropped (returns
// ok=false) so a corrupt row cannot 500 the list endpoint.
func toIssueSummary(s metrics.ThreadSummary) (IssueSummary, bool) {
	owner, repo, number, ok := parseIssueThreadKey(s.ThreadKey)
	if !ok {
		return IssueSummary{}, false
	}
	return IssueSummary{
		ThreadKey:         s.ThreadKey,
		Owner:             owner,
		Repo:              repo,
		Number:            number,
		LastSeenStatus:    s.LastSeenStatus,
		LastResponseAt:    s.LastResponseAt,
		UpdatedAt:         s.UpdatedAt,
		SessionID:         s.SessionID,
		TotalInputTokens:  s.TotalInputTokens,
		TotalOutputTokens: s.TotalOutputTokens,
		QAInputTokens:     s.QAInputTokens,
		QAOutputTokens:    s.QAOutputTokens,
		ImplInputTokens:   s.ImplInputTokens,
		ImplOutputTokens:  s.ImplOutputTokens,
		LastActionAt:      s.LastActionAt,
		ItemID:            s.ItemID,
	}, true
}

// parseIssueThreadKey is the inverse of bot.ThreadKey.String(): it parses
// "<owner>/<repo>#<number>" without importing the bot package (web→bot
// would introduce a cycle for the daemon test that imports both).
func parseIssueThreadKey(key string) (owner, repo string, number int, ok bool) {
	repoPart, numPart, found := strings.Cut(key, "#")
	if !found {
		return "", "", 0, false
	}
	n, err := strconv.Atoi(numPart)
	if err != nil || n <= 0 {
		return "", "", 0, false
	}
	o, r, found := strings.Cut(repoPart, "/")
	if !found || o == "" || r == "" {
		return "", "", 0, false
	}
	return o, r, n, true
}
