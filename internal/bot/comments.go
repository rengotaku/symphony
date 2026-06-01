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

// KnownSlashCommands is the set of `/<command>` words accepted after the
// alias (with or without a model suffix), per #78/#195. A mention whose
// first line contains `/<command>` is parsed into SlashCmd=<command> and
// dispatched to the dedicated command handler (NOT the Q&A run). Unknown
// commands are silent-dropped — same rationale as the unknown-model-suffix
// rule (#55): a typo'd command should surface as silence so the author
// notices, not be misrouted to Q&A.
var KnownSlashCommands = map[string]bool{
	"clarify":   true,
	"clear":     true,
	"codereset": true,
	"nissue":    true,
	"retry":     true,
}

// ParseMention is the structured form of the #29 first-line-only trigger
// rule, extended by #55 (model alias), #78 (slash commands), and #195
// (slash-only unification). All commands now use the `/<command>` form
// regardless of whether a model alias is present, making slash and model
// alias orthogonal.
//
// BNF (first line only; trailing lines are ignored):
//
//	mention := "@" alias [":" model] [" /" command [" " args]]
//
// Valid forms:
//
//   - `@<alias>`                              → Q&A, no model
//   - `@<alias> /<command> [args]`            → slash command, no model
//   - `@<alias>:<model>`                      → Q&A with model
//   - `@<alias>:<model> /<command> [args]`    → slash command with model
//
// args are space-separated tokens passed verbatim to the command handler.
// No `--` prefix is accepted (use `/tasks force`, not `/tasks --force`).
//
// legacyForm is true when the old `@<alias>:<model> command` (non-slash)
// form is detected. These were valid before #195 and are now rejected so
// callers can fire observability events and post hint comments.
//
// aliases are bare names ("symphony", "s") or "@symphony" forms; both are
// accepted because the matcher always strips a leading "@".
// validModelAliases is the set of suffix strings that count as valid —
// production passes cfg.BotModelAliases(); nil means no `:<suffix>` form
// is accepted.
//
//nolint:gocritic // tooManyResults: parser returns six named values intentionally — keeping positional returns avoids churning every caller (poller.go × 3, comments.go × 2, tests × 14).
func ParseMention(s string, aliases, validModelAliases []string) (matched bool, modelAlias, slashCmd, slashArgs, slashBody string, legacyForm bool) {
	if len(aliases) == 0 {
		return false, "", "", "", "", false
	}
	firstLine, bodyRest, _ := strings.Cut(s, "\n")
	slashBody = strings.TrimSpace(bodyRest)
	firstLine = strings.TrimSpace(firstLine)
	firstLine = strings.TrimRight(firstLine, "\r")

	for _, a := range aliases {
		alias := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(a), "@"))
		if alias == "" {
			continue
		}
		bare := "@" + alias

		// Case 1: bare alias exactly → Q&A
		if firstLine == bare {
			return true, "", "", "", slashBody, false
		}

		// Case 2: @alias /command [args] — bare alias + slash command
		slashPfx := bare + " /"
		if strings.HasPrefix(firstLine, slashPfx) {
			rest := firstLine[len(slashPfx):]
			if rest == "" {
				// "@alias /" alone — empty command; reject
				return false, "", "", "", "", false
			}
			cmd, args, _ := strings.Cut(rest, " ")
			if KnownSlashCommands[cmd] {
				return true, "", cmd, args, slashBody, false
			}
			// Unknown slash command — silent-drop (no legacyForm)
			return false, "", "", "", "", false
		}

		// Case 3: @alias:<model> or @alias:<model> /command [args]
		colonPfx := bare + ":"
		if !strings.HasPrefix(firstLine, colonPfx) {
			continue
		}
		suffix := firstLine[len(colonPfx):]
		if suffix == "" {
			// "@alias:" with no model — reject
			return false, "", "", "", "", false
		}

		for _, m := range validModelAliases {
			// Exact model match: @alias:model → Q&A with model
			if suffix == m {
				return true, m, "", "", slashBody, false
			}
			// @alias:model followed by space
			if !strings.HasPrefix(suffix, m+" ") {
				continue
			}
			rest := strings.TrimSpace(suffix[len(m):])
			if strings.HasPrefix(rest, "/") {
				// @alias:model /command [args] — new unified form
				rest2 := rest[1:] // strip leading slash
				if rest2 == "" {
					return false, "", "", "", "", false
				}
				cmd, args, _ := strings.Cut(rest2, " ")
				if KnownSlashCommands[cmd] {
					return true, m, cmd, args, slashBody, false
				}
				return false, "", "", "", "", false
			}
			// @alias:model command (non-slash) — legacy form (#195)
			return false, m, "", "", "", true
		}
		// Unknown model suffix — reject (not legacyForm; user may have
		// typo'd the model name)
		return false, "", "", "", "", false
	}
	return false, "", "", "", "", false
}

// hasAliasPrefix reports whether the first line of s starts with
// "@<alias>" followed by ":", " ", or end-of-string, indicating the alias
// was at least partially recognized. Used to decide whether to fire
// bot.mention.unrecognized hint events for unmatched comments.
func hasAliasPrefix(firstLine string, aliases []string) bool {
	for _, a := range aliases {
		alias := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(a), "@"))
		if alias == "" {
			continue
		}
		pfx := "@" + alias
		if firstLine == pfx ||
			strings.HasPrefix(firstLine, pfx+":") ||
			strings.HasPrefix(firstLine, pfx+" ") {
			return true
		}
	}
	return false
}

// HandleMentionUnrecognized records observability events for a comment
// where the alias was at least partially recognized but the mention form
// was invalid. legacyForm must come from a prior ParseMention call on the
// same comment (true when the old `@alias:model command` form was used).
//
// When aliasMatched: fires bot.mention.unrecognized for all cases, and
// bot.mention.legacy_form additionally when legacyForm is true. Returns
// true when events were fired (alias recognized), false for truly silent
// drops (alias not recognized).
//
// Call only AFTER ParseMention returned matched=false so double-dispatch is
// impossible.
func HandleMentionUnrecognized(ctx context.Context, rec *EventRecorder, thread ThreadKey, c Comment, aliases []string, legacyForm bool) bool {
	firstLine, _, _ := strings.Cut(c.Body, "\n")
	firstLine = strings.TrimRight(strings.TrimSpace(firstLine), "\r")
	if !hasAliasPrefix(firstLine, aliases) {
		return false
	}
	var login string
	if c.User != nil {
		login = c.User.Login
	}
	if legacyForm {
		rec.Record(ctx, thread, "bot.mention.legacy_form",
			WithEventActor("user:"+login),
			WithEventCommentID(c.ID),
		)
	}
	rec.Record(ctx, thread, "bot.mention.unrecognized",
		WithEventActor("user:"+login),
		WithEventCommentID(c.ID),
	)
	return true
}

// ContainsMention reports whether s is a bot trigger under #29's strict
// rule. It is a thin wrapper over ParseMention preserved for legacy
// callers (the dispatcher tests, and historical poller code paths that
// don't need the model alias). Callers that need the model alias should
// call ParseMention directly with the configured validModelAliases set.
//
// Passing nil for validModelAliases means "no `:<suffix>` form accepted"
// — i.e. behaviorally identical to pre-#55 ContainsMention, where
// `@symphony:opus` would have failed the exact-match check anyway.
func ContainsMention(s string, aliases []string) bool {
	matched, _, _, _, _, _ := ParseMention(s, aliases, nil)
	return matched
}

// Comment is the subset of GitHub's issue-comment payload the bot needs.
// Field tags match https://docs.github.com/en/rest/issues/comments?#list-issue-comments
// so json.Unmarshal can decode the API response directly.
//
// IssueURL is the API URL of the parent issue/PR
// (e.g. https://api.github.com/repos/owner/repo/issues/123). The repo-stream
// endpoint returns it on every comment so the poller can map a comment back
// to its containing thread without a second round-trip; the per-thread
// endpoint also includes it harmlessly.
type Comment struct {
	ID        int64        `json:"id"`
	Body      string       `json:"body"`
	HTMLURL   string       `json:"html_url"`
	IssueURL  string       `json:"issue_url"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
	User      *CommentUser `json:"user,omitempty"`
}

// IssueNumber returns the issue/PR number embedded in c.IssueURL, parsed as
// the trailing /issues/{N} segment. Returns (0, false) if the URL is empty
// or malformed; callers must drop the comment in that case rather than
// guessing at the number.
//
// Both real issue comments and PR conversation comments share this URL
// scheme. Review-line comments don't (they live under /pulls/), but the bot
// does not poll that endpoint per parent #12 scope.
func (c *Comment) IssueNumber() (int, bool) {
	return parseIssueNumberFromURL(c.IssueURL)
}

// parseIssueNumberFromURL extracts the trailing /issues/{N} segment from a
// GitHub issue API URL. The split is on the literal "/issues/" so PR URLs
// (which also live under that path) work transparently.
func parseIssueNumberFromURL(u string) (int, bool) {
	if u == "" {
		return 0, false
	}
	const sep = "/issues/"
	idx := strings.LastIndex(u, sep)
	if idx < 0 {
		return 0, false
	}
	tail := u[idx+len(sep):]
	if tail == "" {
		return 0, false
	}
	n, err := strconv.Atoi(tail)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// CommentUser is the trimmed `user` object on a comment.
type CommentUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// IsPullRequest reports whether the comment lives on a PR thread rather
// than an Issue thread. GitHub returns both kinds via
// /repos/{owner}/{repo}/issues/comments, but their HTMLURL differs
// (.../pull/N#issuecomment-X vs .../issues/N#issuecomment-X). The
// distinction matters for #37: a PR comment needs parent-Issue resolution
// before the dispatcher can route it.
func (c *Comment) IsPullRequest() bool {
	if c == nil {
		return false
	}
	return strings.Contains(c.HTMLURL, "/pull/")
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
// Thread is the **state key**: sessions, worktree, throttle, cost-cap, and
// the Project v2 Processing lock are all keyed on this. For a PR-direct
// mention (#37) Thread points at the **parent Issue** so the bot's
// existing #29 lock and #19 worktree reuse keep working unchanged.
//
// Source is **where the comment actually lives** — Source == Thread for an
// Issue comment, but Source.Number = PR number for a PR-direct mention.
// The dispatcher uses Source to post the reply and to fetch the recent
// comment history that goes into the prompt. When the producer leaves
// Source as the zero value (legacy unit tests) callers fall back to
// Thread via ResolvedSource.
//
// IssueTitle, ItemStatusOptionID, and ProjectItemID are populated by the
// poller from the **parent Issue's** Project v2 item so the dispatcher does
// not need a second round-trip just to know which worktree resolution path
// to take (Backlog → create, In Review → find symphony's), nor a separate
// lookup for #29's Processing transition. Any of the three may be empty
// when the producer doesn't have item metadata (e.g. unit tests that drive
// MentionSink.Handle directly).
//
// SourceKind distinguishes the conversation channel the mention came from:
// Issue conversation, PR conversation (= Conversation tab), or PR review
// line (= Files changed tab). The dispatcher routes the reply via the
// right endpoint and feeds review-line context (path / diff_hunk / line)
// into the prompt only when SourceKind == SourceKindPRReviewLine.
type MentionEvent struct {
	Thread             ThreadKey
	Source             ThreadKey
	SourceKind         SourceKind
	ReviewContext      ReviewLineContext
	CommentID          int64
	AuthorLogin        string
	HTMLURL            string
	Body               string
	CreatedAt          time.Time
	IssueTitle         string
	ItemStatusOptionID string
	ProjectItemID      string

	// ModelAlias is the optional `:<suffix>` from the mention (e.g.
	// "opus" / "sonnet") parsed by ParseMention. Empty means "no suffix
	// supplied" — the runner falls back to cfg.GetStringMap("bot.models")["sonnet"] (the
	// default). The dispatcher does NOT rewrite this field anywhere
	// downstream; #55 requires the propagation path to be unidirectional
	// (poller → MentionEvent → dispatcher → BotRunInput → runner) so the
	// user-specified value and the actually-used value never diverge.
	ModelAlias string

	// SlashCmd is the optional `/<command>` token (e.g. "codereset",
	// "retry") parsed by ParseMention per #78/#195. Empty means a
	// regular Q&A mention; non-empty routes the event to the
	// dispatcher's dedicated command handler instead of the claude run.
	// Only values in KnownSlashCommands ever reach this field —
	// unknown commands are silent-dropped at parse time.
	SlashCmd string

	// SlashArgs is the space-separated argument string following the
	// slash command (e.g. "force" for `/tasks force`). Empty when no
	// args were provided. No `--` prefix is used — handlers receive raw tokens.
	SlashArgs string

	// SlashBody is the free-form text on lines 2+ of the mention comment,
	// captured by ParseMention per #463. When non-empty and SlashCmd is
	// also non-empty, the dispatcher runs the body as a standalone Q&A
	// turn before executing the slash command (fail-fast: slash command is
	// skipped if the body Q&A fails). Empty for Q&A mentions (no SlashCmd)
	// and for slash commands with no trailing body.
	SlashBody string

	// LegacyForm is true when ParseMention detected the old
	// `@alias:model command` (non-slash) form that was valid before
	// #195. The event is never dispatched (matched=false), but the
	// field lets the poller fire observability events and post hint
	// comments for frequency monitoring.
	LegacyForm bool

	// AutoTriggered is true when this event was synthesised by an internal
	// system path (e.g. InReviewCIRunner) rather than posted by a human user.
	// User-origin mentions (AutoTriggered=false, the default) bypass the
	// cooldown guard so a mention posted while the bot was processing a prior
	// turn is never silently dropped (#412 案D).
	AutoTriggered bool

	// DetectionKind overrides the kind stored in detection_events for this event.
	// When empty, runWorkItem defaults to "issue_comment". Set to "synthetic" by
	// InReviewCIRunner for auto-generated mentions (#450).
	DetectionKind string

	// DetectionExternalID is the external_id pre-recorded in detection_events
	// by the event producer. When empty, runWorkItem derives it from CommentID.
	// Set by InReviewCIRunner alongside DetectionKind (#450).
	DetectionExternalID string
}

// detectionKind returns the detection_events.kind for this event,
// applying the same defaulting logic as runWorkItem (#517).
func (ev MentionEvent) detectionKind() string {
	if ev.DetectionKind != "" {
		return ev.DetectionKind
	}
	return "issue_comment"
}

// detectionExternalID returns the detection_events.external_id for this event,
// applying the same defaulting logic as runWorkItem (#517).
func (ev MentionEvent) detectionExternalID() string {
	if ev.DetectionExternalID != "" {
		return ev.DetectionExternalID
	}
	return fmt.Sprintf("%d", ev.CommentID)
}

// SourceKind enumerates the GitHub surface a mention came from. Issue and
// PR conversation comments are both reachable via /issues/comments so they
// share the polling code path; PR review-line comments live on
// /pulls/comments and carry diff context.
type SourceKind string

const (
	SourceKindIssueConversation SourceKind = "issue_conversation"
	SourceKindPRConversation    SourceKind = "pr_conversation"
	SourceKindPRReviewLine      SourceKind = "pr_review_line"
	// SourceKindPRReviewBody is a review submission body posted via
	// /repos/{o}/{r}/pulls/{n}/reviews (the "Review changes" submit form in
	// the GitHub UI). Reply goes to /issues/{n}/comments (PR conversation);
	// reaction goes to /pulls/{n}/reviews/{review_id}/reactions.
	SourceKindPRReviewBody SourceKind = "pr_review_body"
)

// ReviewLineContext carries the diff-anchored fields of a PR review-line
// comment so the prompt can show Claude exactly which lines the user is
// asking about. All fields are empty for non-review-line mentions.
type ReviewLineContext struct {
	Path        string // file path within the PR
	Line        int    // line number in the new file (or 0 for outdated)
	DiffHunk    string // the diff hunk the comment is anchored to
	InReplyToID int64  // review_comment id this is a reply to (0 for top-level)
}

// ResolvedSource returns the thread the dispatcher should treat as "where
// the conversation is happening". When Source is the zero value (legacy
// producers that pre-date #37) it falls back to Thread so old single-
// thread semantics keep working.
func (e MentionEvent) ResolvedSource() ThreadKey {
	if e.Source.NameWithOwner == "" || e.Source.Number == 0 {
		return e.Thread
	}
	return e.Source
}

// ExtractMentions filters comments to only those that (a) were not authored
// by a bot, (b) match one of `aliases` per the #29 first-line-only rule
// (including the optional `:<model-alias>` suffix from #55 when the suffix
// is in validModelAliases), and (c) were authored by a login in
// allowedAuthors (#75 — silent-drop everyone else so third-party
// prompt-injection attempts see no signal). Comments whose ID is not
// strictly greater than minCommentID are dropped, which guards against
// re-emission when `since` is rounded down to the second by the GitHub
// API and a previously-seen comment slips back into the response.
//
// allowedAuthors must already be resolved (lowercased, repo-owner default
// applied) by the caller via resolveAllowedAuthors. Passing nil drops
// every mention, which is the safer default — callers that have not
// wired the allowlist yet will see silence rather than fall back to "wide
// open". Comparison is case-insensitive (GitHub logins are
// case-insensitive).
//
// Callers that don't need model-alias support (legacy tests) may pass nil
// for validModelAliases; this preserves the pre-#55 behavior because
// `@<alias>` with no suffix still matches and unknown suffixes were
// already rejected.
func ExtractMentions(thread ThreadKey, comments []Comment, minCommentID int64, aliases, validModelAliases, allowedAuthors []string) []MentionEvent {
	out := make([]MentionEvent, 0, len(comments))
	for _, c := range comments {
		if c.ID <= minCommentID {
			continue
		}
		if c.IsBot() {
			continue
		}
		matched, modelAlias, slashCmd, slashArgs, slashBody, legacyForm := ParseMention(c.Body, aliases, validModelAliases)
		if !matched {
			continue
		}
		var login string
		if c.User != nil {
			login = c.User.Login
		}
		if !authorAllowed(login, allowedAuthors) {
			continue
		}
		out = append(out, MentionEvent{
			Thread:      thread,
			Source:      thread,
			SourceKind:  SourceKindIssueConversation,
			CommentID:   c.ID,
			AuthorLogin: login,
			HTMLURL:     c.HTMLURL,
			Body:        c.Body,
			CreatedAt:   c.CreatedAt,
			ModelAlias:  modelAlias,
			SlashCmd:    slashCmd,
			SlashArgs:   slashArgs,
			SlashBody:   slashBody,
			LegacyForm:  legacyForm,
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

// FetchRepoStream retrieves all issue/PR comments newer than `since` across
// the entire repo via /repos/{owner}/{repo}/issues/comments. This is the
// poll path adopted by parent #12 Decision Log (6) update: one request per
// repository per cycle scales as O(repos) rather than O(threads).
//
// An empty etag disables If-None-Match (first call). A zero `since` skips
// the since query parameter — callers should avoid this except on first
// poll where they intend to seed the cursor and discard the body. Comments
// are returned sorted ascending by `updated_at` so the caller can advance a
// monotonic per-repo cursor.
func (c *CommentClient) FetchRepoStream(ctx context.Context, repo string, since time.Time, etag string) (*FetchResult, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/issues/comments", c.baseURL, repo)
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
		return nil, fmt.Errorf("repo-stream request: %w", err)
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
		if fr.NewETag == "" {
			fr.NewETag = etag
		}
		fr.NotModified = true
		return fr, nil
	case http.StatusOK:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("read repo-stream body: %w", err)
		}
		if err := json.Unmarshal(body, &fr.Comments); err != nil {
			return nil, fmt.Errorf("decode repo-stream: %w", err)
		}
		return fr, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("repo-stream fetch %s: status=%d body=%s", repo, resp.StatusCode, string(body))
	}
}
