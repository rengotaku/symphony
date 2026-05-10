package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
)

// IssueResponseClient posts response comments to GitHub issues authenticated
// as the GitHub App installation. Posts go out as the configured bot identity
// (cfg.BotName + `[bot]` suffix) automatically because the http client's
// transport injects the installation token; no per-request login fiddling
// is needed.
//
// Lives next to CommentClient (which only reads) so the bot has a single
// place to look for "talking to /repos/.../issues/.../comments".
type IssueResponseClient struct {
	hc      *http.Client
	baseURL string
}

// NewIssueResponseClient wires a poster on top of an authenticated http
// client. baseURL defaults to https://api.github.com when empty so
// production callers can construct with a single argument.
func NewIssueResponseClient(hc *http.Client) *IssueResponseClient {
	return &IssueResponseClient{hc: hc, baseURL: "https://api.github.com"}
}

// withBaseURL is a test seam.
func (c *IssueResponseClient) withBaseURL(u string) *IssueResponseClient {
	c.baseURL = u
	return c
}

// botLeakPattern catches content that must not appear in a GitHub comment.
// Path guards (home, .ssh, Workspace) block host-specific paths unconditionally.
// Token guards require a value to follow the identifier (= or : separator) so
// that discussing a token name like GH_TOKEN in prose is allowed while actual
// assignments such as GH_TOKEN=ghp_... are still blocked.
var botLeakPattern = regexp.MustCompile(`(?i)/home/[^/\s]+|Workspace/|\.ssh/|[A-Z][A-Z_]*_(TOKEN|PAT|SECRET|KEY)\s*[=:]\s*\S+`)

// AssertNoLeak returns an error when body matches a forbidden pattern. The
// dispatcher should call this before posting any reply built from claude
// output.
func AssertNoLeak(body string) error {
	if loc := botLeakPattern.FindString(body); loc != "" {
		return fmt.Errorf("comment leak guard: %q matched", loc)
	}
	return nil
}

// Post creates a new comment on the given thread. Returns an error when the
// HTTP status is not 2xx; the body of non-2xx responses is included so
// 422 / 403 are easy to diagnose without re-running.
func (c *IssueResponseClient) Post(ctx context.Context, thread ThreadKey, body string) error {
	if err := AssertNoLeak(body); err != nil {
		return err
	}

	endpoint := fmt.Sprintf("%s/repos/%s/issues/%d/comments", c.baseURL, thread.NameWithOwner, thread.Number)

	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return fmt.Errorf("marshal comment: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("post comment: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("post comment %s: HTTP %d body=%s",
			thread.String(), resp.StatusCode, string(respBody))
	}
	return nil
}

// PostReviewReply posts a reply to an existing PR review-line comment,
// landing it inside the same Files-changed-tab thread instead of the PR
// conversation. Per parent #37 ②, a `@symphony` mention dropped on a
// specific diff line gets answered next to that line so reviewers do not
// have to scroll between tabs.
//
// pr.Number is the PR number; inReplyToID is the review_comment id the
// user mentioned on. The endpoint is
// /repos/{owner}/{repo}/pulls/{N}/comments/{review_comment_id}/replies —
// GitHub returns 201 with the new comment payload, which we discard.
func (c *IssueResponseClient) PostReviewReply(ctx context.Context, pr ThreadKey, inReplyToID int64, body string) error {
	if err := AssertNoLeak(body); err != nil {
		return err
	}
	if inReplyToID <= 0 {
		return fmt.Errorf("post review reply: in_reply_to id required")
	}

	endpoint := fmt.Sprintf("%s/repos/%s/pulls/%d/comments/%d/replies",
		c.baseURL, pr.NameWithOwner, pr.Number, inReplyToID)

	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return fmt.Errorf("marshal review reply: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("post review reply: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("post review reply %s#%d (in_reply_to=%d): HTTP %d body=%s",
			pr.String(), pr.Number, inReplyToID, resp.StatusCode, string(respBody))
	}
	return nil
}

// FormatFallback is the user-facing reply posted when a Q&A turn fails
// before claude could produce text. The wording is intentionally generic so
// it does not leak the underlying error class (timeout vs. exit-code) into
// a public GitHub thread.
func FormatFallback() string {
	return "⚠️ 応答生成に失敗しました。再度メンションするか、しばらく待ってからお試しください。"
}
