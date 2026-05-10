package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ReviewComment is the subset of GitHub's pull-request review-comment
// payload the bot needs. Field tags match
// https://docs.github.com/en/rest/pulls/comments so json.Unmarshal can
// decode the API response directly.
//
// Unlike Comment (which lives under /issues/comments and lacks diff
// anchoring), a review comment carries Path / Line / DiffHunk so the bot
// can render the exact code the user is asking about. PullRequestURL is
// the API URL of the parent PR (.../pulls/{N}); the bot maps a review
// comment back to its PR number by parsing the trailing segment, mirroring
// Comment.IssueNumber.
type ReviewComment struct {
	ID              int64        `json:"id"`
	Body            string       `json:"body"`
	HTMLURL         string       `json:"html_url"`
	PullRequestURL  string       `json:"pull_request_url"`
	Path            string       `json:"path"`
	Line            int          `json:"line"`
	OriginalLine    int          `json:"original_line"`
	DiffHunk        string       `json:"diff_hunk"`
	InReplyToID     int64        `json:"in_reply_to_id"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
	User            *CommentUser `json:"user,omitempty"`
}

// PRNumber returns the PR number embedded in c.PullRequestURL, parsed as
// the trailing /pulls/{N} segment. Returns (0, false) on a malformed or
// empty URL — callers must drop the comment in that case.
func (c *ReviewComment) PRNumber() (int, bool) {
	if c == nil {
		return 0, false
	}
	const sep = "/pulls/"
	idx := strings.LastIndex(c.PullRequestURL, sep)
	if idx < 0 {
		return 0, false
	}
	tail := c.PullRequestURL[idx+len(sep):]
	if tail == "" {
		return 0, false
	}
	n, err := strconv.Atoi(tail)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// IsBot mirrors Comment.IsBot — the bot must never re-process its own
// review-comment posts.
func (c *ReviewComment) IsBot() bool {
	if c == nil || c.User == nil {
		return false
	}
	if c.User.Type == "Bot" {
		return true
	}
	return strings.HasSuffix(c.User.Login, "[bot]")
}

// ResolvedLine returns Line if it is still anchored to the current diff,
// otherwise OriginalLine. GitHub sets Line to 0 when a review comment
// becomes outdated (the file changed under the anchor); the bot still
// surfaces a best-effort line number so the prompt can show "outdated"
// instead of dropping the location entirely.
func (c *ReviewComment) ResolvedLine() int {
	if c == nil {
		return 0
	}
	if c.Line > 0 {
		return c.Line
	}
	return c.OriginalLine
}

// ReviewFetchResult mirrors FetchResult for the /pulls/comments stream.
// Keeping the shape symmetric lets the poller reuse the same 200/304 /
// ETag / X-Poll-Interval handling for both streams.
type ReviewFetchResult struct {
	Comments     []ReviewComment
	NewETag      string
	NotModified  bool
	PollInterval time.Duration
	StatusCode   int
}

// FetchPRReviewStream retrieves all PR review-line comments newer than
// `since` across the entire repo via
// /repos/{owner}/{repo}/pulls/comments. Same diff-poll semantics as
// FetchRepoStream — see that method's docstring for the rationale around
// since-rounding, ETag handling, and the empty-etag first-call behaviour.
func (c *CommentClient) FetchPRReviewStream(ctx context.Context, repo string, since time.Time, etag string) (*ReviewFetchResult, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/pulls/comments", c.baseURL, repo)
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}
	q := u.Query()
	q.Set("per_page", "100")
	q.Set("sort", "updated")
	q.Set("direction", "asc")
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pulls-stream request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	fr := &ReviewFetchResult{
		NewETag:    resp.Header.Get("ETag"),
		StatusCode: resp.StatusCode,
	}
	if pi := resp.Header.Get("X-Poll-Interval"); pi != "" {
		if n, err := strconv.Atoi(pi); err == nil && n > 0 {
			fr.PollInterval = time.Duration(n) * time.Second
		}
	}

	switch resp.StatusCode {
	case http.StatusNotModified:
		if fr.NewETag == "" {
			fr.NewETag = etag
		}
		fr.NotModified = true
		return fr, nil
	case http.StatusOK:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("read pulls-stream body: %w", err)
		}
		if err := json.Unmarshal(body, &fr.Comments); err != nil {
			return nil, fmt.Errorf("decode pulls-stream: %w", err)
		}
		return fr, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("pulls-stream fetch %s: status=%d body=%s", repo, resp.StatusCode, string(body))
	}
}
