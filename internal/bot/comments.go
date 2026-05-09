package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// BotMentionLogin is the bare GitHub login the bot listens for. The literal
// string users type in a comment is `@symphony-bot-rengotaku` (no `[bot]`
// suffix); the `[bot]` suffix only appears in API responses for self-comment
// detection. See parent #12 Decision Log #6 and #18's "やってはいけないこと".
const BotMentionLogin = "symphony-bot-rengotaku"

// mentionPattern matches `@symphony-bot-rengotaku` only when it stands alone
// as a mention. RE2 lacks lookarounds, so the regex captures one boundary
// char on each side instead — the caller does not need the boundary text,
// only the match index, so this is sufficient.
//
// Boundaries: GitHub usernames may contain [A-Za-z0-9-]. To prevent
// `@symphony-bot-rengotaku-foo` from matching, the trailing char must not be
// alphanumeric, underscore, or hyphen. The leading boundary blocks
// `foo@symphony-bot-rengotaku` (mid-word `@` is not a mention).
var mentionPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])@symphony-bot-rengotaku(?:[^A-Za-z0-9_-]|$)`)

// ContainsMention reports whether s contains a `@symphony-bot-rengotaku`
// mention. Exposed for tests and for callers that already have the comment
// body in hand.
func ContainsMention(s string) bool {
	return mentionPattern.MatchString(s)
}

// Comment is the subset of GitHub's issue-comment payload the bot needs.
// Field tags match https://docs.github.com/en/rest/issues/comments?#list-issue-comments
// so json.Unmarshal can decode the API response directly.
type Comment struct {
	ID        int64        `json:"id"`
	Body      string       `json:"body"`
	HTMLURL   string       `json:"html_url"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
	User      *CommentUser `json:"user,omitempty"`
}

// CommentUser is the trimmed `user` object on a comment.
type CommentUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// IsBot reports whether the comment was authored by a GitHub App or other
// bot account. Decision Log #13 mandates this be detected via author.type
// or login `[bot]` suffix rather than a hardcoded login, so the bot does
// not loop on its own posts even if its login changes.
func (c *Comment) IsBot() bool {
	if c == nil || c.User == nil {
		return false
	}
	if c.User.Type == "Bot" {
		return true
	}
	return strings.HasSuffix(c.User.Login, "[bot]")
}

// FetchResult bundles everything one diff-poll of a thread's comments
// returns: the (possibly empty) list of comments newer than `since`, the new
// validator for the next request, whether the server responded 304, and the
// X-Poll-Interval hint.
type FetchResult struct {
	Comments     []Comment
	NewETag      string
	NotModified  bool
	PollInterval time.Duration
	StatusCode   int
}

// MentionEvent is the bot's neutral handoff format. The dispatch pipeline
// added in #20 consumes these to drive the Claude Q&A run; the poller
// produces them.
//
// IssueTitle and ItemStatusOptionID are populated by the poller from the
// containing Project v2 item so the dispatcher does not need a second
// round-trip just to know which worktree resolution path to take
// (Backlog → create, In Review → find symphony's). Both can be empty when
// the producer doesn't have item metadata (e.g. in unit tests that drive
// MentionSink.Handle directly).
type MentionEvent struct {
	Thread             ThreadKey
	CommentID          int64
	AuthorLogin        string
	HTMLURL            string
	Body               string
	CreatedAt          time.Time
	IssueTitle         string
	ItemStatusOptionID string
}

// ExtractMentions filters comments to only those that (a) were not authored
// by a bot and (b) contain a `@symphony-bot-rengotaku` mention. Comments
// whose ID is not strictly greater than minCommentID are dropped, which
// guards against re-emission when `since` is rounded down to the second by
// the GitHub API and a previously-seen comment slips back into the response.
func ExtractMentions(thread ThreadKey, comments []Comment, minCommentID int64) []MentionEvent {
	out := make([]MentionEvent, 0, len(comments))
	for _, c := range comments {
		if c.ID <= minCommentID {
			continue
		}
		if c.IsBot() {
			continue
		}
		if !ContainsMention(c.Body) {
			continue
		}
		var login string
		if c.User != nil {
			login = c.User.Login
		}
		out = append(out, MentionEvent{
			Thread:      thread,
			CommentID:   c.ID,
			AuthorLogin: login,
			HTMLURL:     c.HTMLURL,
			Body:        c.Body,
			CreatedAt:   c.CreatedAt,
		})
	}
	return out
}

// CommentClient hits the REST issue-comments endpoint with diff polling
// (since=) + ETag (If-None-Match) so a steady-state thread costs zero rate
// limit budget. The HTTP client is expected to inject a GitHub App
// installation token; build it via bot.NewClient.
type CommentClient struct {
	hc      *http.Client
	baseURL string
}

// NewCommentClient wires a CommentClient on top of an authenticated http
// client. baseURL defaults to https://api.github.com when empty so production
// callers can construct with a single argument.
func NewCommentClient(hc *http.Client) *CommentClient {
	return &CommentClient{hc: hc, baseURL: "https://api.github.com"}
}

// withBaseURL is a test seam: production code uses NewCommentClient.
func (c *CommentClient) withBaseURL(u string) *CommentClient {
	c.baseURL = u
	return c
}

// FetchSince retrieves issue comments newer than `since` for one thread. An
// empty etag disables If-None-Match (first call). A zero `since` skips the
// since query parameter entirely, which makes the API return up to per_page
// most-recent comments — callers should avoid this except on first poll
// where they intend to seed the cursor and discard the body.
func (c *CommentClient) FetchSince(ctx context.Context, thread ThreadKey, since time.Time, etag string) (*FetchResult, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/issues/%d/comments", c.baseURL, thread.NameWithOwner, thread.Number)
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}
	q := u.Query()
	q.Set("per_page", "100")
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
		return nil, fmt.Errorf("comments request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	fr := &FetchResult{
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
		// Per GitHub's docs a 304 leaves the previous ETag valid. Some test
		// servers still echo it back, but real GitHub does not — so preserve
		// the inbound etag for the cursor write when the response omits it.
		if fr.NewETag == "" {
			fr.NewETag = etag
		}
		fr.NotModified = true
		return fr, nil
	case http.StatusOK:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("read comments body: %w", err)
		}
		if err := json.Unmarshal(body, &fr.Comments); err != nil {
			return nil, fmt.Errorf("decode comments: %w", err)
		}
		return fr, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("comments fetch %s/%d: status=%d body=%s", thread.NameWithOwner, thread.Number, resp.StatusCode, string(body))
	}
}
