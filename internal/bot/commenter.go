package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"

	"symphony/internal/runner"
)

// IssueResponseClient posts response comments to GitHub issues authenticated
// as the GitHub App installation. Posts go out as the configured bot identity
// (cfg.GetString("bot.bot_name") + `[bot]` suffix) automatically because the http client's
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

// botLeakHostHomePattern matches host home-directory prefixes such as
// /home/takuya. Replaced with ~ so /home/takuya/.symphony/foo becomes
// ~/.symphony/foo — the path structure stays, the operator-specific
// username disappears. Worktree / log / sandbox paths are routinely
// quoted in bot replies, so this is sanitized rather than blocked (#276).
var botLeakHostHomePattern = regexp.MustCompile(`(?i)/home/[^/\s]+`)

// botLeakTokenAssignmentPattern matches secret-bearing env-var assignments
// (TOKEN/PAT/SECRET/KEY suffix followed by `=` or `:` and a value). The
// value is redacted to *** while the variable name and separator are
// preserved so "GH_TOKEN=ghp_xxx" becomes "GH_TOKEN=***". Bare token
// names without a separator ("GH_TOKEN is required") do not match — the
// dispatcher must be able to discuss env vars by name (#269).
var botLeakTokenAssignmentPattern = regexp.MustCompile(`([A-Z][A-Z_]*_(?:TOKEN|PAT|SECRET|KEY))(\s*[=:]\s*)(\S+)`)

// SanitizeLeak returns body with leak-pattern matches replaced by safe
// placeholders, along with the list of original matches that were replaced.
//
// Replaces:
//   - /home/<user>          → ~
//   - VAR_TOKEN=<value>     → VAR_TOKEN=*** (same for PAT/SECRET/KEY, with = or :)
//
// Returns (body, nil) when nothing matches. Issue #276: the previous
// AssertNoLeak blocked posts entirely, which discarded bot replies that
// merely quoted worktree paths or env-var names. Sanitizing instead lets
// the reply through after redaction, so users keep their answer and
// operators still see what was masked in the structured log.
func SanitizeLeak(body string) (sanitized string, hits []string) {
	sanitized = botLeakHostHomePattern.ReplaceAllStringFunc(body, func(match string) string {
		hits = append(hits, match)
		return "~"
	})
	sanitized = botLeakTokenAssignmentPattern.ReplaceAllStringFunc(sanitized, func(match string) string {
		sub := botLeakTokenAssignmentPattern.FindStringSubmatch(match)
		hits = append(hits, match)
		return sub[1] + sub[2] + "***"
	})
	return sanitized, hits
}

// sanitizeAndLogLeak runs SanitizeLeak on body and emits a structured warn
// log when any hits were redacted. Returns the sanitized body so callers
// can post it as-is. operation/thread are included so operators can trace
// which comment surface tripped the guard.
func sanitizeAndLogLeak(ctx context.Context, body, operation string, thread ThreadKey) string {
	sanitized, hits := SanitizeLeak(body)
	if len(hits) > 0 {
		slog.WarnContext(ctx, "bot comment sanitized for leak",
			"operation", operation,
			"thread", thread.String(),
			"hits", hits,
		)
	}
	return sanitized
}

// Post creates a new comment on the given thread. Returns an error when the
// HTTP status is not 2xx; the body of non-2xx responses is included so
// 422 / 403 are easy to diagnose without re-running.
func (c *IssueResponseClient) Post(ctx context.Context, thread ThreadKey, body string) error {
	body = sanitizeAndLogLeak(ctx, body, "Post", thread)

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

// ghCommentID is the subset of the GitHub Issues REST response used by PostGetID
// to extract the newly-created comment's database ID.
type ghCommentID struct {
	ID int64 `json:"id"`
}

// PostGetID creates a new comment on the given thread and returns the GitHub
// comment ID assigned to it.
func (c *IssueResponseClient) PostGetID(ctx context.Context, thread ThreadKey, body string) (int64, error) {
	body = sanitizeAndLogLeak(ctx, body, "PostGetID", thread)

	endpoint := fmt.Sprintf("%s/repos/%s/issues/%d/comments", c.baseURL, thread.NameWithOwner, thread.Number)

	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return 0, fmt.Errorf("marshal comment: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("post comment: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return 0, fmt.Errorf("post comment %s: HTTP %d body=%s",
			thread.String(), resp.StatusCode, string(respBody))
	}

	var response ghCommentID
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return 0, fmt.Errorf("decode comment response: %w", err)
	}
	return response.ID, nil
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
	if inReplyToID <= 0 {
		return fmt.Errorf("post review reply: in_reply_to id required")
	}
	body = sanitizeAndLogLeak(ctx, body, "PostReviewReply", pr)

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

// AddMentionReaction posts a 👀 (eyes) reaction to the mention comment so
// the user sees "拾われた / 処理中" before the bot's reply arrives. Covers
// all mention surfaces: PR conversation (issues/comments), PR review-line
// (pulls/comments), and Issue conversation (issues/comments). Uses
// allowIssueConversation=true — the same policy as AddCooldownReaction —
// so the user gets visual feedback on every surface (#109, #46 policy
// change).
//
// Best-effort by design: caller logs warnings on failure but does NOT
// abort dispatch. A missing reaction is cosmetic; failing the run because
// GitHub returned 5xx on the reaction endpoint would be a regression on
// the silent-mention problem this is solving.
func (c *IssueResponseClient) AddMentionReaction(ctx context.Context, ev MentionEvent) error {
	endpoint, source, ok := c.reactionEndpoint(ev, true)
	if !ok {
		return nil
	}
	return c.postReaction(ctx, endpoint, source, ev.CommentID, "eyes")
}

// AddCooldownReaction posts a 😕 (confused) reaction to a mention that the
// dispatcher silently dropped because of the per-thread cooldown (#87) or
// because the in-process mutex was already held by a concurrent mention on
// the same thread (#93). The dispatcher does not post a reply comment on
// these silent-drop paths (intentional — bursty re-mentions should not pile
// up extra noise), so without this reaction the user can't tell whether the
// bot saw the mention at all.
//
// Unlike AddMentionReaction, this fires for every comment-bearing source
// kind including Issue conversation: cooldown and concurrent-processing drops
// happen there too, and without a reaction the user sees no feedback on
// Issue threads.
//
// GitHub's Reactions API is idempotent on (user, content, comment_id) so
// repeated POSTs on the same comment (e.g. a 3-burst all inside the same
// cooldown window) are safe — duplicates return 200 instead of 201 and
// both are treated as success.
//
// Best-effort by design: caller logs warnings on failure but does NOT
// abort dispatch — a missing reaction is cosmetic.
func (c *IssueResponseClient) AddCooldownReaction(ctx context.Context, ev MentionEvent) error {
	endpoint, source, ok := c.reactionEndpoint(ev, true)
	if !ok {
		return nil
	}
	return c.postReaction(ctx, endpoint, source, ev.CommentID, "confused")
}

// reactionEndpoint resolves the GitHub Reactions endpoint for a mention
// event. allowIssueConversation gates SourceKindIssueConversation: both
// AddMentionReaction and AddCooldownReaction now pass true so all mention
// surfaces receive a reaction. The boolean is retained for callsite
// clarity and future flexibility (e.g. temporarily restricting back to
// PR-only requires changing only the caller, not the switch).
//
// History: #46 introduced 👀 for PR surfaces only; AddMentionReaction
// passed false here, skipping Issue conversation. #109 reversed that
// decision — Issue mentions now also get 👀 so the user has immediate
// feedback on every surface.
//
// Returns ok=false when the event lacks a comment id or resolved source —
// in those cases the caller must no-op.
func (c *IssueResponseClient) reactionEndpoint(ev MentionEvent, allowIssueConversation bool) (string, ThreadKey, bool) {
	if ev.CommentID == 0 {
		return "", ThreadKey{}, false
	}
	source := ev.ResolvedSource()
	if source.NameWithOwner == "" {
		return "", ThreadKey{}, false
	}
	switch ev.SourceKind {
	case SourceKindPRConversation:
		return fmt.Sprintf("%s/repos/%s/issues/comments/%d/reactions",
			c.baseURL, source.NameWithOwner, ev.CommentID), source, true
	case SourceKindPRReviewLine:
		return fmt.Sprintf("%s/repos/%s/pulls/comments/%d/reactions",
			c.baseURL, source.NameWithOwner, ev.CommentID), source, true
	case SourceKindPRReviewBody:
		// Reaction on a review submission goes to the review-level reactions
		// endpoint. source.Number is the PR number; ev.CommentID is the review ID.
		return fmt.Sprintf("%s/repos/%s/pulls/%d/reviews/%d/reactions",
			c.baseURL, source.NameWithOwner, source.Number, ev.CommentID), source, true
	case SourceKindIssueConversation:
		if !allowIssueConversation {
			return "", ThreadKey{}, false
		}
		return fmt.Sprintf("%s/repos/%s/issues/comments/%d/reactions",
			c.baseURL, source.NameWithOwner, ev.CommentID), source, true
	default:
		return "", ThreadKey{}, false
	}
}

// postReaction is the shared HTTP path for AddMentionReaction /
// AddCooldownReaction. 200 (already reacted) and 201 (newly created) are
// both treated as success because the Reactions API is idempotent on
// (user, content, comment_id).
func (c *IssueResponseClient) postReaction(ctx context.Context, endpoint string, source ThreadKey, commentID int64, content string) error {
	payload, err := json.Marshal(map[string]string{"content": content})
	if err != nil {
		return fmt.Errorf("marshal reaction: %w", err)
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
		return fmt.Errorf("post reaction: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("post reaction %s comment_id=%d content=%s: HTTP %d body=%s",
			source.String(), commentID, content, resp.StatusCode, string(respBody))
	}
	return nil
}

// SessionCommentPoster wraps a CommentPoster to append a session ID footer to
// every posted comment body. It implements CommentPoster and is used where a
// session ID is known at dispatch time (clarify, nissue, Q&A reply paths).
// When sessionID is empty the wrapper is a pass-through (no footer appended).
type SessionCommentPoster struct {
	inner     CommentPoster
	sessionID string
}

// NewSessionCommentPoster returns a CommentPoster that appends a session hash
// footer (via runner.AppendSessionFooter) to every body before delegating to
// inner. When sessionID is empty, returns inner unchanged to avoid a needless
// wrapper allocation.
func NewSessionCommentPoster(inner CommentPoster, sessionID string) CommentPoster {
	if sessionID == "" {
		return inner
	}
	return &SessionCommentPoster{inner: inner, sessionID: sessionID}
}

// Post appends the session footer and delegates to the wrapped poster.
func (p *SessionCommentPoster) Post(ctx context.Context, thread ThreadKey, body string) error {
	return p.inner.Post(ctx, thread, runner.AppendSessionFooter(body, p.sessionID))
}

// FormatFallback is the user-facing reply posted when a Q&A turn fails
// before claude could produce text. stage is the pipeline step that failed
// ("worktree resolve", "claude run", …) and is surfaced so users can
// self-triage or report the right information to an operator.
// For the "worktree resolve" stage an extra hint is appended because the
// most common cause — the worktree directory was externally deleted — has
// a straightforward manual recovery path.
func FormatFallback(stage string) string {
	base := "⚠️ 応答生成に失敗しました (stage: " + stage + ")。再度メンションするか、しばらく待ってからお試しください。"
	if stage == "worktree resolve" || stage == "worktree_resolve" {
		base += "\nworktree が見つからない場合は手動で `git worktree add` してください。"
	}
	return base
}
