package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PRReview is the subset of GitHub's pull-request review payload the bot needs.
// Field tags match https://docs.github.com/en/rest/pulls/reviews so
// json.Unmarshal can decode the API response directly.
//
// Unlike ReviewComment (which lives under /pulls/comments and carries diff
// context), a PRReview is the top-level review submission body posted via the
// "Review changes" UI or `gh pr review --body "..."`. The State field
// distinguishes APPROVED / CHANGES_REQUESTED / COMMENTED / DISMISSED / PENDING.
type PRReview struct {
	ID          int64        `json:"id"`
	Body        string       `json:"body"`
	State       string       `json:"state"`
	HTMLURL     string       `json:"html_url"`
	SubmittedAt time.Time    `json:"submitted_at"`
	User        *CommentUser `json:"user,omitempty"`
}

// IsBot mirrors Comment.IsBot — the bot must never re-process its own review
// submissions.
func (r *PRReview) IsBot() bool {
	if r == nil || r.User == nil {
		return false
	}
	if r.User.Type == "Bot" {
		return true
	}
	return strings.HasSuffix(r.User.Login, "[bot]")
}

// IsPending reports whether this review is still in draft state (PENDING).
// PENDING reviews have not been submitted yet and must be excluded from
// dispatch to avoid acting on unsubmitted content (#137 論点 B).
func (r *PRReview) IsPending() bool {
	return r != nil && r.State == "PENDING"
}

// PRReviewsFetchResult is the result of fetching reviews for a single PR via
// /repos/{owner}/{repo}/pulls/{prNumber}/reviews.
type PRReviewsFetchResult struct {
	Reviews []PRReview
}

// IssuePRLister resolves an Issue thread key to the PR numbers linked to it
// via bot_issue_prs. When nil, collectPRNumbersFromScope falls back to
// scope-URL-only discovery (pre-#311 behaviour). Satisfied by *metrics.Store
// via a thin adapter in cmd/daemon.go.
type IssuePRLister interface {
	ListIssuePRsByThread(ctx context.Context, threadKey string) ([]int, error)
}

// PRReviewBodyFetcher fetches review submission bodies for a specific PR.
// The interface is kept narrow — only what pollPRReviewSubmissionStream needs —
// so tests can substitute a lightweight fake without an HTTP server.
type PRReviewBodyFetcher interface {
	FetchPRReviews(ctx context.Context, repo string, prNumber int) (*PRReviewsFetchResult, error)
}

// FetchPRReviews retrieves all reviews for a single PR via
// /repos/{owner}/{repo}/pulls/{prNumber}/reviews with per_page=100.
//
// Unlike FetchRepoStream and FetchPRReviewStream, this endpoint does not
// support ETag conditional GETs or `since` filtering, so the poller relies
// on ID-based dedup (LastSeenCommentID in the cursor) rather than
// server-side diff responses.
func (c *CommentClient) FetchPRReviews(ctx context.Context, repo string, prNumber int) (*PRReviewsFetchResult, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/pulls/%d/reviews", c.baseURL, repo, prNumber)
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}
	q := u.Query()
	q.Set("per_page", "100")
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pr-reviews request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("read pr-reviews body: %w", err)
		}
		var result PRReviewsFetchResult
		if err := json.Unmarshal(body, &result.Reviews); err != nil {
			return nil, fmt.Errorf("decode pr-reviews: %w", err)
		}
		return &result, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("pr-reviews fetch %s#%d: status=%d body=%s",
			repo, prNumber, resp.StatusCode, string(body))
	}
}

// collectPRNumbersFromScope returns sorted, deduplicated PR numbers for repo by
// examining scope items two ways:
//  1. Items whose URL contains "/pull/" are PR items directly registered in the
//     Project (rare but valid) — key.Number is the PR number.
//  2. For Issue items, lister.ListIssuePRsByThread resolves the Issue thread key
//     to its linked PRs in bot_issue_prs (#311 fix). When lister is nil, only
//     path 1 applies (pre-#311 fallback).
//
// The sort gives deterministic iteration order for tests and log output.
func collectPRNumbersFromScope(ctx context.Context, lister IssuePRLister, repo string, scope map[ThreadKey]Item) []int {
	seen := make(map[int]bool)
	var prs []int
	add := func(n int) {
		if !seen[n] {
			seen[n] = true
			prs = append(prs, n)
		}
	}
	for key, item := range scope {
		if key.NameWithOwner != repo {
			continue
		}
		if strings.Contains(item.URL, "/pull/") {
			// PR directly registered in the Project (key.Number == PR number).
			add(key.Number)
			continue
		}
		// Issue item: resolve linked PRs from bot_issue_prs.
		if lister == nil {
			continue
		}
		nums, err := lister.ListIssuePRsByThread(ctx, key.String())
		if err != nil {
			slog.WarnContext(ctx, "bot reviews-stream: issue PR lookup failed",
				"thread", key.String(), "error", err)
			continue
		}
		for _, n := range nums {
			add(n)
		}
	}
	// insertion-sort: N is always tiny (scope is a handful of in-flight PRs)
	for i := 1; i < len(prs); i++ {
		for j := i; j > 0 && prs[j] < prs[j-1]; j-- {
			prs[j], prs[j-1] = prs[j-1], prs[j]
		}
	}
	return prs
}
