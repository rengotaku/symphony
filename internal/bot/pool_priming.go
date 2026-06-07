package bot

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"symphony/internal/runner/pool"
)

// IssuePrimingProvider implements pool.PrimingProvider by snapshotting the
// issue body and the latest N comments at pool spawn time. The snapshot is
// baked into --append-system-prompt so the long-running pool process holds
// prior thread context from turn 1, surviving pool process boundaries
// (max-process-age rotation, mode-switch restart, idle-timeout eviction,
// crash respawn) that would otherwise drop the context held only in the
// dead process's session JSONL. (#646)
//
// Wire-up:
//
//	provider := bot.NewIssuePrimingProvider(hc, 0, 0, 0)
//	mgrCfg.Priming = provider
//
// hc must be an authenticated http.Client (e.g. NewTokenedClient) so the
// REST calls succeed against private repositories.
type IssuePrimingProvider struct {
	hc *http.Client

	// maxComments caps how many of the most recent comments are included.
	// 0 means "use the default" (defaultPrimingMaxComments).
	maxComments int
	// commentBodyMaxChars truncates per-comment body. 0 → default.
	commentBodyMaxChars int
	// issueBodyMaxChars truncates the issue body. 0 → default.
	issueBodyMaxChars int
}

const (
	// defaultPrimingMaxComments is the cap on how many of the most-recent
	// comments get baked into the priming snapshot. Sized to cover a
	// typical Q&A discussion (a few user mentions interleaved with bot
	// replies) without exploding the system prompt budget. Bot self-
	// replies are not filtered: rediscovering "what I said last time" is
	// the whole point of #646.
	defaultPrimingMaxComments = 10

	// defaultPrimingCommentBodyMaxChars truncates each comment body to
	// keep the priming block bounded. 1500 chars ≈ one bot self-reply or
	// a moderately long human comment; bodies beyond this are summarized
	// with a "[truncated, see <html_url>]" tail so the model knows where
	// to fetch the full text.
	defaultPrimingCommentBodyMaxChars = 1500

	// defaultPrimingIssueBodyMaxChars truncates the issue body. The body
	// is fetched separately on every spawn — the user may have edited it
	// since the last process spawn, so a freshly-snapshot is cheaper than
	// the model running `gh api` on the first turn.
	defaultPrimingIssueBodyMaxChars = 3000

	// primingTruncationMarker is appended when a body is truncated. Kept
	// short so it does not consume the budget it is supposed to enforce.
	primingTruncationMarker = "…[truncated]"
)

// NewIssuePrimingProvider constructs an IssuePrimingProvider. Pass zero for
// any limit to use the corresponding default.
//
// hc is the authenticated GitHub REST client (NewTokenedClient at the daemon
// layer). A nil hc would cause Priming to fail on every call — the daemon
// must wire a real client.
func NewIssuePrimingProvider(hc *http.Client, maxComments, commentBodyMaxChars, issueBodyMaxChars int) *IssuePrimingProvider {
	if maxComments <= 0 {
		maxComments = defaultPrimingMaxComments
	}
	if commentBodyMaxChars <= 0 {
		commentBodyMaxChars = defaultPrimingCommentBodyMaxChars
	}
	if issueBodyMaxChars <= 0 {
		issueBodyMaxChars = defaultPrimingIssueBodyMaxChars
	}
	return &IssuePrimingProvider{
		hc:                  hc,
		maxComments:         maxComments,
		commentBodyMaxChars: commentBodyMaxChars,
		issueBodyMaxChars:   issueBodyMaxChars,
	}
}

// Priming implements pool.PrimingProvider. It hits GET /repos/{o}/{r}/issues/{N}
// for the body and GET /repos/{o}/{r}/issues/{N}/comments for the comment
// list, then returns a formatted snapshot.
//
// Errors are returned as-is; the Manager logs them and continues with no
// priming. A successful call may still return "" — when the issue body is
// empty AND there are no comments, there is nothing useful to prime, and
// an empty string is the correct "no-op" shape (the Spawner skips the
// injection).
func (p *IssuePrimingProvider) Priming(ctx context.Context, key pool.Key) (string, error) {
	if p == nil || p.hc == nil {
		return "", fmt.Errorf("priming: http client is nil")
	}

	// Fetch body and comments in series — pool spawn is already off the
	// hot path (the user is waiting for the FIRST turn, not steady-state),
	// and serial keeps the error path simple. If this becomes a latency
	// problem, parallelize with errgroup later.
	body, bodyErr := FetchIssueBody(ctx, p.hc, key.Owner, key.Repo, key.IssueNumber)
	if bodyErr != nil {
		return "", fmt.Errorf("fetch issue body for %s: %w", key, bodyErr)
	}

	// since=zero → FetchIssueCommentsSince skips the `since=` query
	// parameter and returns the full comment list.
	comments, commErr := FetchIssueCommentsSince(ctx, p.hc, key.Owner, key.Repo, key.IssueNumber, time.Time{})
	if commErr != nil {
		return "", fmt.Errorf("fetch comments for %s: %w", key, commErr)
	}

	return FormatPriming(key, body, comments, p.maxComments, p.commentBodyMaxChars, p.issueBodyMaxChars), nil
}

// FormatPriming renders the system-prompt snapshot. Exported so unit tests
// can drive the formatter without an HTTP client. The output starts with a
// stable "[Symphony]" header so the model recognizes it as a system-level
// instruction rather than a user message.
//
// Truncation rules:
//   - Issue body is capped at issueBodyMaxChars; the tail is replaced with
//     primingTruncationMarker.
//   - Each comment body is capped at commentBodyMaxChars (same marker).
//   - At most maxComments of the *most recent* comments survive; older
//     ones are dropped with a "(M-N earlier comments omitted)" note when
//     applicable.
//
// Comments are sorted ascending by CreatedAt so the output reads
// chronologically. When all comments are bot self-replies the snapshot is
// still useful (rediscovering "what I said last time" is the #646 point).
func FormatPriming(key pool.Key, issueBody string, comments []ghIssueComment, maxComments, commentBodyMaxChars, issueBodyMaxChars int) string {
	if maxComments <= 0 {
		maxComments = defaultPrimingMaxComments
	}
	if commentBodyMaxChars <= 0 {
		commentBodyMaxChars = defaultPrimingCommentBodyMaxChars
	}
	if issueBodyMaxChars <= 0 {
		issueBodyMaxChars = defaultPrimingIssueBodyMaxChars
	}

	trimmedBody := strings.TrimSpace(issueBody)
	hasBody := trimmedBody != ""
	hasComments := len(comments) > 0

	if !hasBody && !hasComments {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Symphony pool priming — %s/%s#%d\n\n", key.Owner, key.Repo, key.IssueNumber)
	b.WriteString("以下は pool process 起動時点の thread snapshot です (#646)。\n")
	b.WriteString("最新の状態は `gh api` で再取得してください。snapshot は1度きりで、以降の comment 追加は反映されません。\n\n")

	if hasBody {
		b.WriteString("## Issue body\n\n")
		b.WriteString(truncateBody(trimmedBody, issueBodyMaxChars))
		b.WriteString("\n\n")
	}

	if hasComments {
		// Sort by CreatedAt ascending. The API returns ascending by default
		// (direction=asc in FetchIssueCommentsSince), but resorting is cheap
		// and removes any dependency on caller ordering for unit tests.
		sorted := make([]ghIssueComment, len(comments))
		copy(sorted, comments)
		sort.SliceStable(sorted, func(i, j int) bool {
			return sorted[i].CreatedAt.Before(sorted[j].CreatedAt)
		})
		total := len(sorted)
		var kept []ghIssueComment
		if total > maxComments {
			kept = sorted[total-maxComments:]
		} else {
			kept = sorted
		}
		dropped := total - len(kept)

		if dropped > 0 {
			fmt.Fprintf(&b, "## Recent comments (latest %d of %d; %d earlier omitted)\n\n", len(kept), total, dropped)
		} else {
			fmt.Fprintf(&b, "## Recent comments (all %d)\n\n", len(kept))
		}
		for _, c := range kept {
			author := "unknown"
			if c.User != nil && c.User.Login != "" {
				author = c.User.Login
			}
			ts := c.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")
			fmt.Fprintf(&b, "### @%s — %s\n\n", author, ts)
			b.WriteString(truncateBody(strings.TrimSpace(c.Body), commentBodyMaxChars))
			b.WriteString("\n\n")
		}
	}

	return strings.TrimRight(b.String(), "\n") + "\n"
}

// truncateBody trims s to at most max runes, appending primingTruncationMarker
// when truncated. Counts runes (not bytes) so multibyte text — Japanese
// comment bodies, in particular — measures correctly. Returns s unchanged
// when within budget.
func truncateBody(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	// Walk the rune boundary so we don't slice in the middle of a multibyte
	// sequence.
	runes := 0
	for i := range s {
		if runes == limit {
			return s[:i] + primingTruncationMarker
		}
		runes++
	}
	return s + primingTruncationMarker
}
